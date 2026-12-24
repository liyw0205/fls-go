package bots

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"fls-go/internal/dependencies"
	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
	qqapi "github.com/ProgramCX/GoQQBot/pkg/api"
)

const TestKind = "bots.telegram.test"
const CommandKind = "bots.telegram.command"
const QQTestKind = "bots.qq.test"
const QQCommandKind = "bots.qq.command"
const OneBotTestKind = "bots.onebot-v11.test"
const OneBotCommandKind = "bots.onebot-v11.command"

var ErrInvalid = errors.New("invalid bot configuration")
var ErrDisabled = errors.New("bot is disabled")
var ErrBinding = errors.New("bot identity binding is unavailable")
var numericID = regexp.MustCompile(`^-?[1-9][0-9]{0,18}$`)
var bindingID = regexp.MustCompile(`^binding_[a-f0-9]{32}$`)

type Configuration struct {
	APIBase    string   `json:"api_base"`
	Users      []string `json:"allowed_users"`
	Chats      []string `json:"allowed_chats"`
	AdminUsers []string `json:"admin_users"`
	AppID      string   `json:"app_id,omitempty"`
	Sandbox    *bool    `json:"sandbox,omitempty"`
	SelfID     string   `json:"self_id,omitempty"`
	Sources    []string `json:"allowed_sources,omitempty"`
}
type Input struct {
	Revision int64 `json:"revision"`
	Enabled  bool  `json:"enabled"`
	Configuration
	Token notify.Patch `json:"bot_token"`
}
type Binding struct {
	ID        string `json:"id"`
	UserID    string `json:"user_id"`
	ChatID    string `json:"chat_id"`
	CreatedAt string `json:"created_at"`
}
type State struct {
	Kind       string `json:"kind"`
	Available  bool   `json:"available"`
	Configured bool   `json:"configured"`
	Enabled    bool   `json:"enabled"`
	Revision   int64  `json:"revision"`
	TokenSet   bool   `json:"token_set"`
	Configuration
	Bindings     []Binding `json:"bindings"`
	RuntimeState string    `json:"runtime_state"`
	Code         string    `json:"code"`
	Epoch        int64     `json:"-"`
	Cursor       int64     `json:"-"`
}
type Challenge struct {
	Operation operations.Receipt `json:"operation"`
	Code      string             `json:"code,omitempty"`
}

func (s State) MarshalJSON() ([]byte, error) {
	type state State
	if s.Kind == "onebot-v11" {
		return json.Marshal(struct {
			state
			SelfID  string   `json:"self_id"`
			Sources []string `json:"allowed_sources"`
		}{state(s), s.SelfID, s.Sources})
	}
	if s.Kind != "qq" {
		return json.Marshal(state(s))
	}
	return json.Marshal(struct {
		state
		AppID   string `json:"app_id"`
		Sandbox bool   `json:"sandbox"`
	}{state(s), s.AppID, s.Sandbox != nil && *s.Sandbox})
}

type Service struct {
	kind                 string
	qq                   *Service
	onebot               *Service
	onebotSession        *onebotSession
	qqHTTP               http.RoundTripper
	qqClient             *qqapi.Client
	db                   *store.Store
	ops                  *operations.Service
	sender               notify.Sender
	tasks                *tasks.Service
	runner               *runner.Service
	queue                *jobs.Service
	dependencies         *dependencies.Service
	llm                  *LLMService
	control              sync.Mutex
	mu                   sync.Mutex
	wake                 chan struct{}
	active               context.Context
	cancel               context.CancelFunc
	activeRevision       int64
	runtime, runtimeCode string
	now                  func() time.Time
	conversationMu       sync.Mutex
	conversations        map[string][]LLMMessage
}

func New(database *store.Store, receipts *operations.Service) *Service {
	s := &Service{kind: "telegram", db: database, ops: receipts, sender: notify.NewTelegramSender(), wake: make(chan struct{}, 1), now: time.Now}
	s.qq = &Service{kind: "qq", db: database, ops: receipts, wake: make(chan struct{}, 1), now: time.Now}
	s.onebot = &Service{kind: "onebot-v11", db: database, ops: receipts, wake: make(chan struct{}, 1), now: time.Now}
	return s
}

// SetCommandRuntime wires the panel services used by bot commands and the
// natural-language agent. The same instances are shared by every adapter.
func (s *Service) SetCommandRuntime(taskService *tasks.Service, runnerService *runner.Service, queue *jobs.Service, dependencyService *dependencies.Service) {
	for _, adapter := range []*Service{s, s.qq, s.onebot} {
		adapter.tasks, adapter.runner, adapter.queue, adapter.dependencies = taskService, runnerService, queue, dependencyService
	}
}
func (s *Service) SetLLMService(llm *LLMService) {
	for _, adapter := range []*Service{s, s.qq, s.onebot} {
		adapter.llm = llm
	}
}
func (s *Service) ForKind(kind string) *Service {
	if kind == s.kind {
		return s
	}
	if kind == "qq" {
		return s.qq
	}
	if kind == "onebot-v11" {
		return s.onebot
	}
	return nil
}
func (s *Service) testKind() string {
	if s.kind == "onebot-v11" {
		return OneBotTestKind
	}
	if s.kind == "qq" {
		return QQTestKind
	}
	return TestKind
}
func (s *Service) commandKind() string {
	if s.kind == "onebot-v11" {
		return OneBotCommandKind
	}
	if s.kind == "qq" {
		return QQCommandKind
	}
	return CommandKind
}
func id() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}
func validID(value string, user bool) bool {
	if !numericID.MatchString(value) || user && value[0] == '-' {
		return false
	}
	_, err := strconv.ParseInt(value, 10, 64)
	return err == nil
}
func normalize(config Configuration) (Configuration, error) {
	if config.Users == nil || config.Chats == nil || len(config.Users) > 100 || len(config.Chats) > 100 {
		return config, ErrInvalid
	}
	for _, list := range []struct {
		values []string
		user   bool
	}{{config.Users, true}, {config.Chats, false}} {
		seen := map[string]bool{}
		for _, value := range list.values {
			if !validID(value, list.user) || seen[value] {
				return config, ErrInvalid
			}
			seen[value] = true
		}
	}
	config.Users = append([]string{}, config.Users...)
	config.Chats = append([]string{}, config.Chats...)
	if config.AdminUsers == nil {
		config.AdminUsers = []string{}
	}
	config.AdminUsers = append([]string{}, config.AdminUsers...)
	sort.Strings(config.Users)
	sort.Strings(config.Chats)
	sort.Strings(config.AdminUsers)
	if len(config.AdminUsers) > 100 {
		return config, ErrInvalid
	}
	admins := map[string]bool{}
	for _, value := range config.AdminUsers {
		if !validID(value, true) || admins[value] {
			return config, ErrInvalid
		}
		admins[value] = true
	}
	if config.APIBase == "" {
		config.APIBase = "https://api.telegram.org"
	}
	if (notify.Telegram{APIBase: config.APIBase, ChatID: "1", BotToken: "1:aaaaaaaaaaaaaaaaaaaa"}).Validate() != nil {
		return config, ErrInvalid
	}
	return config, nil
}
func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
func allowed(config Configuration, user, chat string) bool {
	return (contains(config.Users, user) || contains(config.AdminUsers, user)) && contains(config.Chats, chat) && (config.Sandbox == nil || sameQQScene(user, chat)) && (config.Sources == nil || sameOneBotScene(user, chat))
}
func isAdmin(config Configuration, user string) bool {
	return len(config.AdminUsers) == 0 || contains(config.AdminUsers, user)
}
func (s *Service) load(ctx context.Context, tx *sql.Tx) (State, string, error) {
	state := State{Kind: s.kind, Available: true, Bindings: []Binding{}, Configuration: Configuration{Users: []string{}, Chats: []string{}, AdminUsers: []string{}}}
	var config string
	var cipher []byte
	if err := tx.QueryRowContext(ctx, "SELECT enabled,revision,epoch,config_json,token_cipher,cursor FROM bots WHERE kind=?", s.kind).Scan(&state.Enabled, &state.Revision, &state.Epoch, &config, &cipher, &state.Cursor); err != nil {
		return state, "", err
	}
	if json.Unmarshal([]byte(config), &state.Configuration) != nil {
		return state, "", operations.ErrCorrupt
	}
	if state.Users == nil {
		state.Users = []string{}
	}
	if state.Chats == nil {
		state.Chats = []string{}
	}
	normalized, err := normalizeFor(s.kind, state.Configuration)
	if err != nil {
		return state, "", operations.ErrCorrupt
	}
	state.Configuration = normalized
	token := ""
	if len(cipher) > 0 {
		plain, err := s.db.OpenSecret("bots", s.kind, "token", cipher)
		if err != nil {
			return state, "", operations.ErrCorrupt
		}
		token = string(plain)
	}
	state.TokenSet = token != ""
	state.Configured = state.TokenSet && (s.kind != "qq" || state.AppID != "") && (s.kind != "onebot-v11" || state.SelfID != "")
	if state.TokenSet && !validSecret(s.kind, state.Configuration, token) || state.Enabled && !state.Configured {
		return state, "", operations.ErrCorrupt
	}
	rows, err := tx.QueryContext(ctx, "SELECT id,user_id,chat_id,created_at FROM bot_bindings WHERE kind=? AND epoch=? ORDER BY created_at,id LIMIT 101", s.kind, state.Epoch)
	if err != nil {
		return state, "", err
	}
	for rows.Next() {
		var b Binding
		if err := rows.Scan(&b.ID, &b.UserID, &b.ChatID, &b.CreatedAt); err != nil {
			rows.Close()
			return state, "", err
		}
		if allowed(state.Configuration, b.UserID, b.ChatID) {
			state.Bindings = append(state.Bindings, b)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return state, "", err
	}
	if len(state.Bindings) > 100 {
		return state, "", operations.ErrCorrupt
	}
	state.RuntimeState = "disabled"
	s.mu.Lock()
	if state.Enabled {
		state.RuntimeState = "stopped"
		if s.activeRevision == state.Revision {
			state.RuntimeState, state.Code = s.runtime, s.runtimeCode
		}
	}
	s.mu.Unlock()
	return state, token, nil
}
func (s *Service) Get(ctx context.Context) (State, error) {
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return State{}, err
	}
	defer tx.Rollback()
	state, _, err := s.load(ctx, tx)
	if err != nil {
		return state, err
	}
	return state, tx.Commit()
}
func (s *Service) List(ctx context.Context) ([]State, error) {
	state, err := s.Get(ctx)
	if err != nil {
		return nil, err
	}
	qq, err := s.qq.Get(ctx)
	if err != nil {
		return nil, err
	}
	onebot, err := s.onebot.Get(ctx)
	if err != nil {
		return nil, err
	}
	return []State{state, qq, onebot}, nil
}
func (s *Service) changed() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
func (s *Service) Write(ctx context.Context, request operations.Request, input Input) (operations.Receipt, error) {
	s.control.Lock()
	defer s.control.Unlock()
	if input.Revision < 1 {
		return operations.Receipt{}, ErrInvalid
	}
	config, err := normalizeFor(s.kind, input.Configuration)
	if err != nil {
		return operations.Receipt{}, err
	}
	input.Configuration = config
	p := input.Token
	if p.Mode != "keep" && p.Mode != "clear" && p.Mode != "replace" || p.Mode == "replace" && (p.Value == nil || !validSecret(s.kind, config, *p.Value)) || p.Mode != "replace" && p.Value != nil {
		return operations.Receipt{}, ErrInvalid
	}
	options, _ := json.Marshal(input)
	request.Intent = operations.Intent{Kind: "bots.configure", ResourceType: "bot", ResourceID: s.kind, Revisions: map[string]int64{"bot": input.Revision}, Options: options}
	modified := false
	receipt, err := s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		state, token, err := s.load(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		if state.Revision != input.Revision {
			return operations.Change{}, operations.ErrStale
		}
		previous := token
		if p.Mode == "clear" {
			token = ""
		}
		if p.Mode == "replace" {
			token = *p.Value
		}
		if token != "" && !validSecret(s.kind, config, token) || input.Enabled && token == "" {
			return operations.Change{}, ErrInvalid
		}
		var cipher []byte
		if token != "" {
			cipher, err = s.db.SealSecret("bots", s.kind, "token", []byte(token))
			if err != nil {
				return operations.Change{}, err
			}
		}
		data, _ := json.Marshal(config)
		epoch, cursor := state.Epoch, state.Cursor
		if previous != token || s.kind == "qq" && (state.AppID != config.AppID || *state.Sandbox != *config.Sandbox) || s.kind == "onebot-v11" && state.SelfID != config.SelfID {
			epoch++
			cursor = 0
			if _, err = tx.ExecContext(ctx, "DELETE FROM bot_bindings WHERE kind=?", s.kind); err != nil {
				return operations.Change{}, err
			}
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM bot_binding_challenges WHERE kind=?", s.kind); err != nil {
			return operations.Change{}, err
		}
		_, err = tx.ExecContext(ctx, "UPDATE bots SET enabled=?,revision=revision+1,epoch=?,config_json=?,token_cipher=?,cursor=?,updated_at=? WHERE kind=?", input.Enabled, epoch, string(data), cipher, cursor, s.now().UTC().Format(time.RFC3339Nano), s.kind)
		if err != nil {
			return operations.Change{}, err
		}
		state, _, err = s.load(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]State{"bot": state})
		modified = true
		return operations.Change{Phase: "configure", Result: result}, nil
	})
	if err == nil && modified {
		s.changed()
	}
	return receipt, err
}
func (s *Service) CreateBinding(ctx context.Context, request operations.Request, revision int64, user, chat string) (Challenge, error) {
	unknown := user == "" && chat == ""
	if revision < 1 || !unknown && (!validIdentityFor(s.kind, user, true) || !validIdentityFor(s.kind, chat, false) || s.kind == "qq" && !sameQQScene(user, chat) || s.kind == "onebot-v11" && !sameOneBotScene(user, chat)) {
		return Challenge{}, ErrInvalid
	}
	code, err := id()
	if err != nil {
		return Challenge{}, err
	}
	challengeID, err := id()
	if err != nil {
		return Challenge{}, err
	}
	challengeID = "binding_" + challengeID
	options, _ := json.Marshal(map[string]any{"revision": revision, "user_id": user, "chat_id": chat})
	request.Intent = operations.Intent{Kind: "bots.binding.create", ResourceType: "bot", ResourceID: s.kind, Options: options}
	created := false
	receipt, err := s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		state, _, err := s.load(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		if state.Revision != revision {
			return operations.Change{}, operations.ErrStale
		}
		if !state.Enabled {
			return operations.Change{}, ErrDisabled
		}
		if !unknown && !allowed(state.Configuration, user, chat) {
			return operations.Change{}, ErrBinding
		}
		if _, err = tx.ExecContext(ctx, "DELETE FROM bot_binding_challenges WHERE expires_at<=?", s.now().Unix()); err != nil {
			return operations.Change{}, err
		}
		var count int
		if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM bot_binding_challenges").Scan(&count); err != nil {
			return operations.Change{}, err
		}
		if count >= 8 {
			return operations.Change{}, operations.ErrCapacity
		}
		hash := sha256.Sum256([]byte(code))
		expires := s.now().Add(5 * time.Minute).Unix()
		_, err = tx.ExecContext(ctx, "INSERT INTO bot_binding_challenges VALUES(?,?,?,?,?,?,?,?,?)", challengeID, s.kind, revision, state.Epoch, request.Principal, user, chat, hash[:], expires)
		if err != nil {
			return operations.Change{}, err
		}
		result, _ := json.Marshal(map[string]any{"challenge_id": challengeID, "user_id": user, "chat_id": chat, "expires_at": time.Unix(expires, 0).UTC().Format(time.RFC3339)})
		created = true
		return operations.Change{Phase: "binding", Result: result}, nil
	})
	if err != nil {
		return Challenge{}, err
	}
	if !created {
		code = ""
	}
	return Challenge{Operation: receipt, Code: code}, nil
}
func (s *Service) DeleteBinding(ctx context.Context, request operations.Request, revision int64, binding string) (operations.Receipt, error) {
	s.control.Lock()
	defer s.control.Unlock()
	if revision < 1 || !bindingID.MatchString(binding) {
		return operations.Receipt{}, ErrInvalid
	}
	request.Intent = operations.Intent{Kind: "bots.binding.delete", ResourceType: "bot_binding", ResourceID: binding, Revisions: map[string]int64{"bot": revision}}
	modified := false
	receipt, err := s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
		state, _, err := s.load(ctx, tx)
		if err != nil {
			return operations.Change{}, err
		}
		if state.Revision != revision {
			return operations.Change{}, operations.ErrStale
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM bot_bindings WHERE id=? AND kind=? AND principal=?", binding, s.kind, request.Principal)
		if err != nil {
			return operations.Change{}, err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return operations.Change{}, err
		}
		if count != 1 {
			return operations.Change{}, operations.ErrNotFound
		}
		modified = true
		return operations.Change{Phase: "delete", Result: json.RawMessage(`{"deleted":true}`)}, nil
	})
	if err == nil && modified {
		s.changed()
	}
	return receipt, err
}
func (s *Service) Test(ctx context.Context, request operations.Request, queue *jobs.Service, revision int64) (jobs.Submission, error) {
	if revision < 1 {
		return jobs.Submission{}, ErrInvalid
	}
	data, _ := json.Marshal(map[string]int64{"revision": revision})
	request.Intent = operations.Intent{Kind: s.testKind(), ResourceType: "bot_test", Options: data}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		state, _, err := s.load(ctx, tx)
		if err != nil {
			return nil, nil, err
		}
		if state.Revision != revision {
			return nil, nil, operations.ErrStale
		}
		if !state.TokenSet {
			return nil, nil, ErrInvalid
		}
		kind := s.kind
		return data, &kind, nil
	})
}
