package proxies

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

var (
	ErrInvalid    = errors.New("invalid proxy configuration")
	ErrStale      = errors.New("proxy revision changed")
	ErrReferenced = errors.New("proxy is referenced by tasks")
	ErrDisabled   = errors.New("selected proxy is disabled")
)

type Proxy struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Type        string    `json:"type"`
	Host        string    `json:"host"`
	Port        *int      `json:"port"`
	Username    string    `json:"username"`
	PasswordSet bool      `json:"password_set"`
	URL         string    `json:"url"`
	Enabled     bool      `json:"enabled"`
	Revision    int64     `json:"revision"`
	TaskCount   int       `json:"task_count"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Input struct {
	Name         string  `json:"name"`
	Type         string  `json:"type"`
	Host         string  `json:"host"`
	Port         *int    `json:"port"`
	Username     string  `json:"username"`
	URL          string  `json:"url"`
	Enabled      bool    `json:"enabled"`
	PasswordMode string  `json:"password_mode"`
	Password     *string `json:"password"`
}

type Page struct {
	Items    []Proxy `json:"items"`
	Page     int     `json:"page"`
	PageSize int     `json:"page_size"`
	Total    int     `json:"total"`
}

type Service struct {
	database *store.Store
	ops      *operations.Service
}

func New(database *store.Store, receipts *operations.Service) *Service {
	return &Service{database: database, ops: receipts}
}

var resourceID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)
var hostname = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

func text(value string, max int, required bool) bool {
	return utf8.ValidString(value) && len(value) <= max && (!required || value != "") && !strings.ContainsFunc(value, unicode.IsControl)
}

func normalize(input Input) (Input, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Host = strings.TrimSpace(input.Host)
	input.URL = strings.TrimSpace(input.URL)
	if !text(input.Name, 200, true) || !text(input.Username, 200, false) {
		return Input{}, ErrInvalid
	}
	if input.PasswordMode == "" {
		input.PasswordMode = "keep"
	}
	switch input.PasswordMode {
	case "keep", "clear":
		if input.Password != nil {
			return Input{}, ErrInvalid
		}
	case "replace":
		if input.Password == nil || !utf8.ValidString(*input.Password) || len(*input.Password) == 0 || len(*input.Password) > 16384 || strings.ContainsRune(*input.Password, 0) {
			return Input{}, ErrInvalid
		}
	default:
		return Input{}, ErrInvalid
	}
	if input.Type == "github" {
		u, err := url.Parse(input.URL)
		if err != nil || !text(input.URL, 2000, true) || strings.ContainsAny(input.URL, "\\?#") || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.ForceQuery {
			return Input{}, ErrInvalid
		}
		if input.Host != "" || input.Port != nil || input.Username != "" || input.PasswordMode == "replace" {
			return Input{}, ErrInvalid
		}
		input.URL = strings.TrimRight(u.String(), "/")
		return input, nil
	}
	switch input.Type {
	case "http", "https", "socks4", "socks5", "socks5h":
	default:
		return Input{}, ErrInvalid
	}
	if input.URL != "" || !text(input.Host, 253, true) || input.Port == nil || *input.Port < 1 || *input.Port > 65535 {
		return Input{}, ErrInvalid
	}
	if ip := net.ParseIP(strings.Trim(input.Host, "[]")); ip != nil {
		input.Host = ip.String()
	} else if !hostname.MatchString(input.Host) || strings.Contains(input.Host, "..") {
		return Input{}, ErrInvalid
	}
	return input, nil
}

func load(ctx context.Context, tx *sql.Tx, id string) (Proxy, []byte, error) {
	var result Proxy
	var cipher []byte
	var created, updated string
	err := tx.QueryRowContext(ctx, `SELECT p.id,p.name,p.type,p.host,p.port,p.username,p.password_cipher,p.url,p.enabled,p.revision,
(SELECT count(*) FROM tasks WHERE proxy_id=p.id),p.created_at,p.updated_at FROM proxies p WHERE p.id=?`, id).Scan(&result.ID, &result.Name, &result.Type, &result.Host, &result.Port, &result.Username, &cipher, &result.URL, &result.Enabled, &result.Revision, &result.TaskCount, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return Proxy{}, nil, operations.ErrNotFound
	}
	if err != nil {
		return Proxy{}, nil, err
	}
	if _, err := normalize(Input{Name: result.Name, Type: result.Type, Host: result.Host, Port: result.Port, Username: result.Username, URL: result.URL, Enabled: result.Enabled}); err != nil || result.Revision < 1 {
		return Proxy{}, nil, operations.ErrCorrupt
	}
	result.PasswordSet = len(cipher) > 0
	result.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
	if err != nil {
		return Proxy{}, nil, operations.ErrCorrupt
	}
	result.UpdatedAt, err = time.Parse(time.RFC3339Nano, updated)
	if err != nil {
		return Proxy{}, nil, operations.ErrCorrupt
	}
	return result, cipher, nil
}

func (s *Service) Get(ctx context.Context, id string) (Proxy, error) {
	if !resourceID.MatchString(id) {
		return Proxy{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Proxy{}, err
	}
	defer tx.Rollback()
	proxy, _, err := load(ctx, tx, id)
	if err != nil {
		return Proxy{}, err
	}
	return proxy, tx.Commit()
}

func (s *Service) List(ctx context.Context, page, size int, q string) (Page, error) {
	if page < 1 || page > 1000000 || size < 1 || size > 100 || !text(q, 200, false) {
		return Page{}, ErrInvalid
	}
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Page{}, err
	}
	defer tx.Rollback()
	result := Page{Items: []Proxy{}, Page: page, PageSize: size}
	// Proxy Management lists HTTP/SOCKS proxies only; GitHub URL accelerators live
	// in the dedicated accelerator picker for panel updates and online scripts.
	where := `type != 'github' AND (?='' OR instr(lower(name),lower(?))>0 OR instr(lower(host),lower(?))>0)`
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM proxies WHERE "+where, q, q, q).Scan(&result.Total); err != nil {
		return Page{}, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM proxies WHERE "+where+" ORDER BY created_at DESC,id DESC LIMIT ? OFFSET ?", q, q, q, size, (page-1)*size)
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
		proxy, _, err := load(ctx, tx, id)
		if err != nil {
			return Page{}, err
		}
		result.Items = append(result.Items, proxy)
	}
	return result, tx.Commit()
}

func (s *Service) Write(ctx context.Context, request operations.Request, id string, revision int64, input Input) (operations.Receipt, error) {
	if id != "" && (!resourceID.MatchString(id) || revision < 1) || id == "" && revision != 0 {
		return operations.Receipt{}, ErrInvalid
	}
	input, err := normalize(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	kind := "proxies.create"
	if id != "" {
		kind = "proxies.update"
	}
	// Execute persists only the intent digest, not these password-bearing options.
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: kind, ResourceType: "proxy", ResourceID: id, Revisions: map[string]int64{"proxy": revision}, Options: options}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		var cipher []byte
		if id != "" {
			proxy, previous, err := load(ctx, tx, id)
			if err != nil {
				return operations.Change{}, err
			}
			if proxy.Revision != revision {
				return operations.Change{}, ErrStale
			}
			cipher = previous
		} else {
			var count int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM proxies").Scan(&count); err != nil {
				return operations.Change{}, err
			}
			if count >= 4096 {
				return operations.Change{}, operations.ErrCapacity
			}
			var random [16]byte
			if _, err := rand.Read(random[:]); err != nil {
				return operations.Change{}, err
			}
			id = "proxy_" + hex.EncodeToString(random[:])
		}
		if input.PasswordMode == "clear" || input.Type == "github" {
			cipher = nil
		}
		if input.PasswordMode == "replace" {
			cipher, err = s.database.SealSecret("proxies", id, "password", []byte(*input.Password))
			if err != nil {
				return operations.Change{}, err
			}
		}
		now := time.Now().UTC().Format(time.RFC3339Nano)
		if kind == "proxies.create" {
			_, err = tx.ExecContext(ctx, `INSERT INTO proxies(id,name,type,host,port,username,password_cipher,url,enabled,revision,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,1,?,?)`, id, input.Name, input.Type, input.Host, input.Port, input.Username, cipher, input.URL, input.Enabled, now, now)
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE proxies SET name=?,type=?,host=?,port=?,username=?,password_cipher=?,url=?,enabled=?,revision=revision+1,updated_at=? WHERE id=?`, input.Name, input.Type, input.Host, input.Port, input.Username, cipher, input.URL, input.Enabled, now, id)
		}
		if err != nil {
			return operations.Change{}, err
		}
		proxy, _, err := load(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"proxy": proxy})
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
}

func (s *Service) Delete(ctx context.Context, request operations.Request, id string, revision int64) (operations.Receipt, error) {
	if !resourceID.MatchString(id) || revision < 1 {
		return operations.Receipt{}, ErrInvalid
	}
	request.Intent = operations.Intent{Kind: "proxies.delete", ResourceType: "proxy", ResourceID: id, Revisions: map[string]int64{"proxy": revision}}
	return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		proxy, _, err := load(ctx, tx, id)
		if err != nil {
			return operations.Change{}, err
		}
		if proxy.Revision != revision {
			return operations.Change{}, ErrStale
		}
		var channelBound bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM notification_channels WHERE proxy_id=?)", id).Scan(&channelBound); err != nil {
			return operations.Change{}, err
		}
		if proxy.TaskCount > 0 || channelBound {
			return operations.Change{}, ErrReferenced
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM proxies WHERE id=?", id); err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"id": id, "deleted": true})
		return operations.Change{ResourceID: &id, Result: result}, nil
	})
}
