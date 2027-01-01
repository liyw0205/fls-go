package notify

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

var (
	ErrStale      = errors.New("notification revision changed")
	ErrReferenced = errors.New("notification channel is referenced")
	ErrAuthBound  = errors.New("notification channel is bound to authentication")
	ErrDisabled   = errors.New("notification channel is disabled")
)
var channelID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)
var proxyIDPattern = regexp.MustCompile(`^(?:proxy_)?[0-9a-f]{32}$`)

type Patch struct {
	Mode  string  `json:"mode"`
	Value *string `json:"value,omitempty"`
}
type Input struct {
	Name        string           `json:"name"`
	Channel     string           `json:"channel"`
	Enabled     bool             `json:"enabled"`
	LogMode     string           `json:"log_mode"`
	ResetFields bool             `json:"reset_fields"`
	ProxyID     string           `json:"proxy_id"`
	Fields      map[string]Patch `json:"fields"`
}
type Channel struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Channel   string            `json:"channel"`
	Enabled   bool              `json:"enabled"`
	LogMode   string            `json:"log_mode"`
	Revision  int64             `json:"revision"`
	Fields    map[string]string `json:"fields"`
	SecretSet map[string]bool   `json:"secret_set"`
	ProxyID   string            `json:"proxy_id"`
	AuthBound bool              `json:"auth_bound"`
	TaskCount int               `json:"task_count"`
	Default   bool              `json:"default"`
	CreatedAt string            `json:"created_at"`
	UpdatedAt string            `json:"updated_at"`
}
type Page struct {
	Items    []Channel `json:"items"`
	Page     int       `json:"page"`
	PageSize int       `json:"page_size"`
	Total    int       `json:"total"`
}
type Defaults struct {
	IDs      []string `json:"ids"`
	Revision int64    `json:"revision"`
}
type Service struct {
	database  *store.Store
	ops       *operations.Service
	sender    *ChannelSender
	bots      BotSender
	now       func() time.Time
	runSecret []byte
}

func New(database *store.Store, ops *operations.Service) *Service {
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		panic("notify: cannot initialize run token secret")
	}
	return &Service{database: database, ops: ops, sender: NewChannelSender(), now: time.Now, runSecret: secret}
}

func normalize(input Input) (Input, error) {
	input.Name = strings.TrimSpace(input.Name)
	d, ok := definition(input.Channel)
	if !ok || input.Name == "" || !validText(input.Name, 200, false) {
		return Input{}, ErrConfig
	}
	if input.LogMode == "" {
		input.LogMode = "full"
	}
	if input.LogMode != "full" && input.LogMode != "trimmed" {
		return Input{}, ErrConfig
	}
	if input.ProxyID != "" && !proxyIDPattern.MatchString(input.ProxyID) {
		return Input{}, ErrConfig
	}
	allowed := map[string]Field{}
	for _, f := range d.Fields {
		allowed[f.Key] = f
	}
	for key, p := range input.Fields {
		f, ok := allowed[key]
		if !ok {
			return Input{}, ErrConfig
		}
		switch p.Mode {
		case "keep", "clear":
			if p.Value != nil {
				return Input{}, ErrConfig
			}
		case "replace":
			if p.Value == nil || !validField(f, *p.Value) {
				return Input{}, ErrConfig
			}
		default:
			return Input{}, ErrConfig
		}
	}
	return input, nil
}

func (s *Service) load(ctx context.Context, tx *sql.Tx, id string) (Channel, map[string]string, error) {
	c := Channel{Fields: map[string]string{}, SecretSet: map[string]bool{}}
	var fields string
	var cipher []byte
	err := tx.QueryRowContext(ctx, `SELECT c.id,c.name,c.channel,c.enabled,c.log_mode,c.revision,c.fields_json,c.secrets_cipher,c.proxy_id,c.created_at,c.updated_at,
EXISTS(SELECT 1 FROM auth_notification WHERE channel_id=c.id),
(SELECT count(*) FROM tasks t WHERE EXISTS(SELECT 1 FROM json_each(t.notify_json,'$.ids') WHERE value=c.id)),
EXISTS(SELECT 1 FROM notification_defaults WHERE channel_id=c.id) FROM notification_channels c WHERE c.id=?`, id).Scan(&c.ID, &c.Name, &c.Channel, &c.Enabled, &c.LogMode, &c.Revision, &fields, &cipher, &c.ProxyID, &c.CreatedAt, &c.UpdatedAt, &c.AuthBound, &c.TaskCount, &c.Default)
	if errors.Is(err, sql.ErrNoRows) {
		return c, nil, operations.ErrNotFound
	}
	if err != nil {
		return c, nil, err
	}
	d, ok := definition(c.Channel)
	if !ok || !channelID.MatchString(c.ID) || c.Revision < 1 {
		return c, nil, operations.ErrCorrupt
	}
	config := map[string]string{}
	if json.Unmarshal([]byte(fields), &config) != nil || config == nil {
		return c, nil, operations.ErrCorrupt
	}
	if len(cipher) > 0 {
		plain, err := s.database.OpenSecret("notification_channels", id, "secrets", cipher)
		if err != nil {
			return c, nil, operations.ErrCorrupt
		}
		var secrets map[string]string
		if json.Unmarshal(plain, &secrets) != nil || secrets == nil {
			return c, nil, operations.ErrCorrupt
		}
		for key, value := range secrets {
			config[key] = value
		}
	}
	// Authentication and imported channels have different field representations.
	if c.AuthBound {
		config["TG_BOT_TOKEN"], config["TG_API_HOST"], config["TG_USER_ID"] = config["bot_token"], config["api_base"], config["chat_id"]
	}
	for _, f := range d.Fields {
		if f.Sensitive {
			c.SecretSet[f.Key] = config[f.Key] != ""
		} else {
			c.Fields[f.Key] = config[f.Key]
		}
	}
	return c, config, nil
}

func (s *Service) Get(ctx context.Context, id string) (Channel, error) {
	if !channelID.MatchString(id) {
		return Channel{}, ErrConfig
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Channel{}, err
	}
	defer tx.Rollback()
	c, _, err := s.load(ctx, tx, id)
	if err != nil {
		return Channel{}, err
	}
	return c, tx.Commit()
}

func (s *Service) List(ctx context.Context, page, size int, q string) (Page, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 100 || !validText(q, 200, false) {
		return Page{}, ErrConfig
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()
	result := Page{Items: []Channel{}, Page: page, PageSize: size}
	where := `(?='' OR instr(lower(name),lower(?))>0)`
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM notification_channels WHERE "+where, q, q).Scan(&result.Total); err != nil {
		return Page{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM notification_channels WHERE "+where+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?", q, q, size, (page-1)*size)
	if err != nil {
		return Page{}, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return Page{}, err
		}
		ids = append(ids, id)
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return Page{}, err
	}
	for _, id := range ids {
		c, _, err := s.load(ctx, tx, id)
		if err != nil {
			return Page{}, err
		}
		result.Items = append(result.Items, c)
	}
	return result, tx.Commit()
}

func (s *Service) Write(ctx context.Context, request operations.Request, id string, revision int64, input Input) (operations.Receipt, error) {
	if id == "" && revision != 0 || id != "" && (!channelID.MatchString(id) || revision < 1) {
		return operations.Receipt{}, ErrConfig
	}
	input, err := normalize(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	kind := "notifications.create"
	if id != "" {
		kind = "notifications.update"
	}
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: kind, ResourceType: "notification", ResourceID: id, Revisions: map[string]int64{"channel": revision}, Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		config := map[string]string{}
		if id != "" {
			current, previous, err := s.load(ctx, tx, id)
			if err != nil {
				return operations.Change{}, err
			}
			if current.AuthBound {
				return operations.Change{}, ErrAuthBound
			}
			if current.Revision != revision {
				return operations.Change{}, ErrStale
			}
			if current.Channel != input.Channel && !input.ResetFields {
				return operations.Change{}, ErrConfig
			}
			if !input.ResetFields {
				config = previous
			}
		} else {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM notification_channels").Scan(&count); err != nil {
				return operations.Change{}, err
			}
			if count >= 4096 {
				return operations.Change{}, operations.ErrCapacity
			}
			var random [16]byte
			if _, err := rand.Read(random[:]); err != nil {
				return operations.Change{}, err
			}
			id = "notify_" + hex.EncodeToString(random[:])
		}
		d, _ := definition(input.Channel)
		public, secrets := map[string]string{}, map[string]string{}
		for _, f := range d.Fields {
			p := input.Fields[f.Key]
			value := config[f.Key]
			if p.Mode == "clear" {
				value = ""
			}
			if p.Mode == "replace" {
				value = *p.Value
			}
			if !validField(f, value) {
				return operations.Change{}, ErrConfig
			}
			if f.Sensitive {
				if value != "" {
					secrets[f.Key] = value
				}
			} else {
				public[f.Key] = value
			}
		}
		fields, _ := json.Marshal(public)
		if input.Channel == "bot" {
			if _, err := botTarget(public); err != nil {
				return operations.Change{}, err
			}
			if input.Enabled {
				if err := s.validateBotTx(ctx, tx, request.Principal, Channel{Channel: "bot", Fields: public}); err != nil {
					return operations.Change{}, err
				}
			}
		}
		plain, _ := json.Marshal(secrets)
		if len(plain) > 60000 {
			return operations.Change{}, ErrConfig
		}
		var cipher []byte
		if len(secrets) > 0 {
			cipher, err = s.database.SealSecret("notification_channels", id, "secrets", plain)
			if err != nil {
				return operations.Change{}, err
			}
		}
		// SMTP and the existing OneBot socket do not use an HTTP transport.
		if input.Channel == "smtp" || input.Channel == "bot" && public["BOT_KIND"] == "onebot-v11" {
			input.ProxyID = ""
		}
		if input.ProxyID != "" {
			// A proxy that was later disabled or deleted must not block editing
			// unrelated channel fields (name, token, etc.). Keep an unchanged
			// binding (delivery falls back to direct); clear a newly submitted
			// binding that points at an unavailable proxy.
			var usable bool
			err := tx.QueryRowContext(ctx, "SELECT enabled=1 AND type != 'github' FROM proxies WHERE id=?", input.ProxyID).Scan(&usable)
			if errors.Is(err, sql.ErrNoRows) {
				usable = false
			} else if err != nil {
				return operations.Change{}, err
			}
			if !usable {
				unchanged := false
				if id != "" {
					if checkErr := tx.QueryRowContext(ctx, "SELECT proxy_id=? FROM notification_channels WHERE id=?", input.ProxyID, id).Scan(&unchanged); checkErr != nil && !errors.Is(checkErr, sql.ErrNoRows) {
						return operations.Change{}, checkErr
					}
				}
				if !unchanged {
					input.ProxyID = ""
				}
			}
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if revision == 0 {
			_, err = tx.ExecContext(ctx, `INSERT INTO notification_channels(id,name,channel,enabled,log_mode,fields_json,secrets_cipher,proxy_id,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)`, id, input.Name, input.Channel, input.Enabled, input.LogMode, string(fields), cipher, input.ProxyID, now, now)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE notification_channels SET name=?,channel=?,enabled=?,log_mode=?,fields_json=?,secrets_cipher=?,proxy_id=?,revision=revision+1,updated_at=? WHERE id=? AND revision=?`, input.Name, input.Channel, input.Enabled, input.LogMode, string(fields), cipher, input.ProxyID, now, id, revision)
		}
		if err != nil {
			return operations.Change{}, err
		}
		c, _, err := s.load(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]Channel{"channel": c})
		return operations.Change{Result: result, ResourceID: &id}, nil
	})
}

func (s *Service) Delete(ctx context.Context, request operations.Request, id string, revision int64) (operations.Receipt, error) {
	if !channelID.MatchString(id) || revision < 1 {
		return operations.Receipt{}, ErrConfig
	}
	request.Intent = operations.Intent{Kind: "notifications.delete", ResourceType: "notification", ResourceID: id, Revisions: map[string]int64{"channel": revision}}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		c, _, err := s.load(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		if c.AuthBound {
			return operations.Change{}, ErrAuthBound
		}
		if c.Revision != revision {
			return operations.Change{}, ErrStale
		}
		if c.TaskCount > 0 || c.Default {
			return operations.Change{}, ErrReferenced
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM notification_channels WHERE id=?", id); err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"id": id, "deleted": true})
		return operations.Change{Result: result, ResourceID: &id}, nil
	})
}

func readDefaults(ctx context.Context, tx *sql.Tx) (Defaults, error) {
	result := Defaults{IDs: []string{}}
	if err := tx.QueryRowContext(ctx, "SELECT revision FROM notification_policy WHERE singleton=1").Scan(&result.Revision); err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT channel_id FROM notification_defaults ORDER BY channel_id")
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return result, err
		}
		result.IDs = append(result.IDs, id)
	}
	return result, errors.Join(rows.Err(), rows.Close())
}
func (s *Service) Defaults(ctx context.Context) (Defaults, error) {
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Defaults{}, err
	}
	defer tx.Rollback()
	result, err := readDefaults(ctx, tx)
	if err != nil {
		return Defaults{}, err
	}
	return result, tx.Commit()
}
func (s *Service) SetDefaults(ctx context.Context, request operations.Request, revision int64, ids []string, revisions map[string]int64) (operations.Receipt, error) {
	if revision < 1 || ids == nil || len(ids) > 100 || len(revisions) != len(ids) {
		return operations.Receipt{}, ErrConfig
	}
	ids = append([]string{}, ids...)
	sort.Strings(ids)
	for i, id := range ids {
		if !channelID.MatchString(id) || revisions[id] < 1 || i > 0 && ids[i-1] == id {
			return operations.Receipt{}, ErrConfig
		}
	}
	options, _ := json.Marshal(map[string]any{"ids": ids, "revisions": revisions})
	request.Intent = operations.Intent{Kind: "notifications.defaults", ResourceType: "notification_policy", ResourceID: "default", Revisions: map[string]int64{"policy": revision}, Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		current, err := readDefaults(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		if current.Revision != revision {
			return operations.Change{}, ErrStale
		}
		for _, id := range ids {
			c, _, err := s.load(ctx, tx, id)
			if err != nil {
				return operations.Change{}, err
			}
			if c.AuthBound {
				return operations.Change{}, ErrAuthBound
			}
			if c.Revision != revisions[id] {
				return operations.Change{}, ErrStale
			}
			if !c.Enabled {
				return operations.Change{}, ErrDisabled
			}
			if err := s.validateBotTx(ctx, tx, request.Principal, c); err != nil {
				return operations.Change{}, err
			}
		}
		want := map[string]bool{}
		for _, id := range ids {
			want[id] = true
		}
		for _, id := range current.IDs {
			if !want[id] {
				if _, err := tx.ExecContext(ctx, "DELETE FROM notification_defaults WHERE channel_id=?", id); err != nil {
					return operations.Change{}, err
				}
			}
			delete(want, id)
		}
		for _, id := range ids {
			if want[id] {
				if _, err := tx.ExecContext(ctx, "INSERT INTO notification_defaults(channel_id) VALUES(?)", id); err != nil {
					return operations.Change{}, err
				}
			}
		}
		result, err := readDefaults(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		data, _ := json.Marshal(result)
		return operations.Change{Result: data}, nil
	})
}
