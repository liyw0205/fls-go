package bots

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	telegram "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// The SDK confirms dispatch, not commit. Never send its next offset until the
// entire previous batch has a durable cursor, including ignored messages.
type pollBarrier struct {
	mu                 sync.Mutex
	pending, committed int64
	wake               chan struct{}
}

func (b *pollBarrier) wait(ctx context.Context) error {
	for {
		b.mu.Lock()
		ready, wake := b.committed >= b.pending, b.wake
		b.mu.Unlock()
		if ready {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		}
	}
}
func (b *pollBarrier) confirm(update int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.committed = max(b.committed, update)
	close(b.wake)
	b.wake = make(chan struct{})
}

type boundedClient struct {
	client  *http.Client
	barrier *pollBarrier
}

func (c boundedClient) Do(request *http.Request) (*http.Response, error) {
	poll := strings.HasSuffix(request.URL.Path, "/getUpdates")
	if poll && c.barrier != nil {
		if err := c.barrier.wait(request.Context()); err != nil {
			return nil, err
		}
	}
	response, err := c.client.Do(request)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	closeErr := response.Body.Close()
	if readErr != nil || closeErr != nil || len(data) > 1<<20 {
		return nil, errors.New("bot response unavailable or too large")
	}
	var envelope struct {
		OK     *bool           `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(data, &envelope) != nil || envelope.OK == nil || *envelope.OK && (response.StatusCode != 200 || len(envelope.Result) == 0 || bytes.Equal(envelope.Result, []byte("null"))) {
		return nil, errors.New("bot response invalid")
	}
	if *envelope.OK && poll {
		var updates []*models.Update
		if json.Unmarshal(envelope.Result, &updates) != nil || updates == nil || len(updates) > 100 {
			return nil, errors.New("bot update response invalid")
		}
		var previous int64
		for _, update := range updates {
			if update == nil || update.ID <= 0 || update.ID == math.MaxInt64 || update.ID < previous {
				return nil, errors.New("bot update order invalid")
			}
			previous = update.ID
		}
		if c.barrier != nil {
			c.barrier.mu.Lock()
			c.barrier.pending = previous
			c.barrier.mu.Unlock()
		}
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	return response, nil
}
func protocol(config State, token string, barrier *pollBarrier, options ...telegram.Option) (*telegram.Bot, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = botProxyURLFunc()
	client := &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	base := []telegram.Option{telegram.WithSkipGetMe(), telegram.WithServerURL(strings.TrimSuffix(config.APIBase, "/")), telegram.WithHTTPClient(11*time.Second, boundedClient{client, barrier}), telegram.WithErrorsHandler(func(error) {}), telegram.WithWorkers(1), telegram.WithNotAsyncHandlers(), telegram.WithUpdatesChannelCap(1), telegram.WithInitialOffset(config.Cursor - 1), telegram.WithAllowedUpdates(telegram.AllowedUpdates{"message"})}
	return telegram.New(token, append(base, options...)...)
}
func protocolCode(err error) string {
	switch {
	case errors.Is(err, telegram.ErrorUnauthorized):
		return "bot_unauthorized"
	case errors.Is(err, telegram.ErrorForbidden):
		return "bot_forbidden"
	case errors.Is(err, telegram.ErrorConflict):
		return "bot_consumer_conflict"
	}
	var limited *telegram.TooManyRequestsError
	if errors.As(err, &limited) {
		return "bot_rate_limited"
	}
	return "bot_connection_unavailable"
}
func (s *Service) setRuntime(revision int64, state, code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.activeRevision == revision {
		s.runtime, s.runtimeCode = state, code
	}
}
func identity(ctx context.Context, client *telegram.Bot, token string) (int64, string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	me, err := client.GetMe(ctx)
	if err != nil {
		return 0, "", err
	}
	expected, _ := strconv.ParseInt(strings.SplitN(token, ":", 2)[0], 10, 64)
	if me == nil || me.ID <= 0 || me.ID != expected || !me.IsBot || me.Username == "" {
		return 0, "", ErrInvalid
	}
	return me.ID, me.Username, nil
}
func (s *Service) Run(ctx context.Context, queue *jobs.Service) {
	if s.qq == nil {
		s.run(ctx, queue)
		return
	}
	var children sync.WaitGroup
	for _, adapter := range []*Service{s.qq, s.onebot} {
		children.Go(func() { adapter.run(ctx, queue) })
	}
	s.run(ctx, queue)
	children.Wait()
}
func (s *Service) run(ctx context.Context, queue *jobs.Service) {
	for ctx.Err() == nil {
		s.control.Lock()
		select {
		case <-s.wake:
		default:
		}
		tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		var config State
		var token string
		if err == nil {
			config, token, err = s.load(ctx, tx)
			err = errors.Join(err, tx.Rollback())
		}
		if err == nil && config.Enabled {
			run, cancel := context.WithCancel(ctx)
			s.mu.Lock()
			s.active, s.cancel, s.activeRevision, s.runtime, s.runtimeCode = run, cancel, config.Revision, "connecting", ""
			s.mu.Unlock()
			s.control.Unlock()
			if s.kind == "onebot-v11" {
				<-run.Done()
			} else if s.kind == "qq" {
				s.serveQQ(run, cancel, queue, config, token)
			} else {
				s.serve(run, cancel, queue, config, token)
			}
			cancel()
		} else if err != nil {
			s.mu.Lock()
			s.runtime, s.runtimeCode = "failed", "maintenance_required"
			s.mu.Unlock()
			s.control.Unlock()
		} else {
			s.control.Unlock()
		}
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		}
	}
}
func (s *Service) serve(ctx context.Context, cancel context.CancelFunc, queue *jobs.Service, config State, token string) {
	var username string
	barrier := &pollBarrier{wake: make(chan struct{})}
	client, err := protocol(config, token, barrier,
		telegram.WithErrorsHandler(func(err error) {
			if ctx.Err() != nil {
				return
			}
			code := protocolCode(err)
			if code == "bot_unauthorized" || code == "bot_forbidden" || code == "bot_consumer_conflict" {
				s.setRuntime(config.Revision, "failed", code)
				cancel()
				return
			}
			s.setRuntime(config.Revision, "reconnecting", code)
		}),
		telegram.WithDefaultHandler(func(ctx context.Context, _ *telegram.Bot, update *models.Update) {
			if err := s.receive(ctx, queue, config, username, update); err != nil {
				s.setRuntime(config.Revision, "failed", "bot_command_pending")
				cancel()
				return
			}
			barrier.confirm(update.ID)
			s.setRuntime(config.Revision, "running", "")
		}))
	if err != nil {
		s.setRuntime(config.Revision, "failed", "invalid_configuration")
		return
	}
	_, username, err = identity(ctx, client, token)
	if err != nil {
		s.setRuntime(config.Revision, "failed", protocolCode(err))
		return
	}
	s.setRuntime(config.Revision, "running", "")
	client.Start(ctx)
}

type command struct {
	Revision  int64  `json:"revision"`
	Epoch     int64  `json:"epoch"`
	UpdateID  int64  `json:"update_id"`
	UserID    string `json:"user_id"`
	ChatID    string `json:"chat_id"`
	Name      string `json:"command"`
	Page      int    `json:"page"`
	Argument  string `json:"argument,omitempty"`
	Text      string `json:"text,omitempty"`
	MessageID string `json:"message_id,omitempty"`
}

func parse(text, username string) (string, int, string) {
	if len(text) > 512 {
		return "", 0, ""
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", 0, ""
	}
	name, rest, _ := strings.Cut(trimmed, " ")
	rest = strings.TrimSpace(rest)
	parts := strings.Fields(trimmed)
	if strings.Contains(name, "@") {
		before, after, _ := strings.Cut(name, "@")
		if !strings.EqualFold(after, username) {
			return "", 0, ""
		}
		name = before
	}
	switch name {
	case "/help", "/status":
		if len(parts) == 1 {
			return name[1:], 0, ""
		}
	case "/tasks":
		return parsePage(parts, "tasks")
	case "/runs":
		return parsePage(parts, "runs")
	case "/bind":
		if len(parts) == 2 && operations.ValidRequestID(parts[1]) {
			return "bind", 0, parts[1]
		}
	case "/task", "/run", "/stop", "/enable", "/disable", "/pin", "/unpin":
		if rest != "" && len([]rune(rest)) <= 200 && !strings.ContainsAny(rest, "\r\n\x00") {
			return name[1:], 0, rest
		}
	case "/llm":
		if rest != "" && len([]rune(rest)) <= 4000 && utf8.ValidString(rest) && !strings.ContainsRune(rest, 0) {
			return "llm", 0, rest
		}
	}
	return "", 0, ""
}

func parsePage(parts []string, name string) (string, int, string) {
	if len(parts) == 1 {
		return name, 1, ""
	}
	if len(parts) == 2 {
		page, err := strconv.Atoi(parts[1])
		if err == nil && page > 0 && page <= 1000000 && strconv.Itoa(page) == parts[1] {
			return name, page, ""
		}
	}
	return "", 0, ""
}

func (s *Service) advance(ctx context.Context, config State, update int64) error {
	result, err := s.db.DB.ExecContext(ctx, "UPDATE bots SET cursor=max(cursor,?) WHERE kind='telegram' AND enabled=1 AND revision=? AND epoch=?", update+1, config.Revision, config.Epoch)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return operations.ErrStale
	}
	return nil
}
func (s *Service) receive(ctx context.Context, queue *jobs.Service, config State, username string, update *models.Update) error {
	if update == nil || update.ID <= 0 || update.ID == math.MaxInt64 {
		return ErrInvalid
	}
	m := update.Message
	if m == nil || m.From == nil || m.From.IsBot || m.SenderChat != nil || m.ForwardOrigin != nil || m.From.ID <= 0 || m.Chat.ID == 0 || m.Chat.Type != "private" && m.Chat.Type != "group" && m.Chat.Type != "supergroup" {
		return s.advance(ctx, config, update.ID)
	}
	name, page, argument := parse(m.Text, username)
	code := argument
	user, chat := strconv.FormatInt(m.From.ID, 10), strconv.FormatInt(m.Chat.ID, 10)
	llmText := ""
	if name == "" {
		direct := m.Chat.Type == "private" || username != "" && strings.Contains(m.Text, "@"+username)
		llmText = s.naturalLanguageInput(ctx, m.Text, direct)
		if llmText != "" && m.Chat.Type != "private" && username != "" {
			llmText = strings.TrimSpace(strings.ReplaceAll(llmText, "@"+username, ""))
		}
		if llmText == "" && m.Chat.Type != "private" {
			return s.advance(ctx, config, update.ID)
		}
		if llmText != "" {
			name = "llm"
		}
	}
	if name == "" {
		return s.advance(ctx, config, update.ID)
	}
	if name == "bind" {
		argument = ""
	}
	if name == "llm" {
		argument, page = "", 0
	}
	spec := command{Revision: config.Revision, Epoch: config.Epoch, UpdateID: update.ID, UserID: user, ChatID: chat, Name: name, Page: page, Argument: argument, Text: llmText}
	data, _ := json.Marshal(spec)
	// Update identity, not message text, determines the original request across restart.
	digest := sha256.Sum256([]byte(fmt.Sprintf("telegram:%d:%d", config.Epoch, update.ID)))
	key := hex.EncodeToString(digest[:16])
	request := operations.Request{Principal: "admin", RequestID: key, Key: key, Intent: operations.Intent{Kind: CommandKind, ResourceType: "bot_command", Options: data}}
	_, err := queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		current, _, err := s.load(ctx, tx)
		if err != nil {
			return nil, nil, err
		}
		if !current.Enabled || current.Revision != config.Revision || current.Epoch != config.Epoch {
			return nil, nil, operations.ErrStale
		}
		if current.Cursor > update.ID {
			return nil, nil, ErrBinding
		}
		if name != "bind" && !allowed(current.Configuration, user, chat) {
			return nil, nil, ErrBinding
		}
		if err := s.claimIdentity(ctx, tx, current, user, chat, name, code); err != nil {
			return nil, nil, err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE bots SET cursor=? WHERE kind='telegram'", update.ID+1); err != nil {
			return nil, nil, err
		}
		kind := "telegram"
		return data, &kind, nil
	})
	if errors.Is(err, ErrBinding) {
		return s.advance(ctx, config, update.ID)
	}
	return err
}
func (s *Service) consumeBinding(ctx context.Context, tx *sql.Tx, state State, user, chat, code string) error {
	type challenge struct {
		id, principal, user, chat string
	}
	var found challenge
	hash := sha256.Sum256([]byte(code))
	err := tx.QueryRowContext(ctx, "SELECT id,principal,user_id,chat_id FROM bot_binding_challenges WHERE kind=? AND revision=? AND epoch=? AND code_hash=? AND expires_at>? AND ((user_id=? AND chat_id=?) OR (user_id='' AND chat_id='')) ORDER BY CASE WHEN user_id='' THEN 1 ELSE 0 END LIMIT 1", s.kind, state.Revision, state.Epoch, hash[:], s.now().Unix(), user, chat).Scan(&found.id, &found.principal, &found.user, &found.chat)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrBinding
	}
	if err != nil {
		return err
	}
	if found.principal != "admin" {
		return ErrBinding
	}
	var count int
	if err = tx.QueryRowContext(ctx, "SELECT count(*) FROM bot_bindings").Scan(&count); err != nil {
		return err
	}
	if count >= 100 {
		return operations.ErrCapacity
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM bot_binding_challenges WHERE id=?", found.id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, "DELETE FROM bot_bindings WHERE kind=? AND epoch=? AND user_id=? AND chat_id=?", s.kind, state.Epoch, user, chat); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO bot_bindings(id,kind,epoch,principal,user_id,chat_id,created_at) VALUES(?,?,?,?,?,?,?)", found.id, s.kind, state.Epoch, found.principal, user, chat, s.now().UTC().Format(time.RFC3339Nano))
	if err != nil || found.user != "" || found.chat != "" {
		return err
	}
	// A code-only challenge discovers the real identity. Allowlist the discovered
	// sender and chat so notification targets and later commands keep the same
	// explicit-allowlist invariant as manually configured identities.
	var raw string
	if err = tx.QueryRowContext(ctx, "SELECT config_json FROM bots WHERE kind=?", s.kind).Scan(&raw); err != nil {
		return err
	}
	var config Configuration
	if err = json.Unmarshal([]byte(raw), &config); err != nil {
		return operations.ErrCorrupt
	}
	if !contains(config.Users, user) {
		config.Users = append(config.Users, user)
	}
	if !contains(config.Chats, chat) {
		config.Chats = append(config.Chats, chat)
	}
	config, err = normalizeFor(s.kind, config)
	if err != nil {
		return operations.ErrCorrupt
	}
	encoded, err := json.Marshal(config)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE bots SET config_json=? WHERE kind=?", string(encoded), s.kind)
	return err
}
func (s *Service) claimIdentity(ctx context.Context, tx *sql.Tx, state State, user, chat, name, code string) error {
	if name != "bind" && !allowed(state.Configuration, user, chat) {
		return ErrBinding
	}
	if name == "bind" {
		if err := s.consumeBinding(ctx, tx, state, user, chat, code); err != nil {
			return err
		}
	}
	var principal string
	var start int64
	var count int
	err := tx.QueryRowContext(ctx, "SELECT principal,window_start,window_count FROM bot_bindings WHERE kind=? AND epoch=? AND user_id=? AND chat_id=?", s.kind, state.Epoch, user, chat).Scan(&principal, &start, &count)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrBinding
	}
	if err != nil {
		return err
	}
	if principal != "admin" {
		return ErrBinding
	}
	now := s.now().Unix()
	if now-start >= 60 {
		start, count = now, 0
	}
	if count >= 10 {
		return ErrBinding
	}
	_, err = tx.ExecContext(ctx, "UPDATE bot_bindings SET window_start=?,window_count=? WHERE kind=? AND epoch=? AND user_id=? AND chat_id=?", start, count+1, s.kind, state.Epoch, user, chat)
	return err
}
func (s *Service) TestHandler(ctx context.Context, job jobs.Job, _ jobs.Progress) (operations.Change, error) {
	if s.kind == "onebot-v11" {
		return s.oneBotTestHandler(ctx, job)
	}
	if s.kind == "qq" {
		return s.qqTestHandler(ctx, job)
	}
	var spec struct {
		Revision int64 `json:"revision"`
	}
	if job.Kind != TestKind || job.ResourceType != "bot_test" || job.ResourceID == nil || *job.ResourceID != "telegram" || json.Unmarshal(job.Input, &spec) != nil || spec.Revision < 1 {
		return operations.Change{}, operations.ErrCorrupt
	}
	state, err := s.Get(ctx)
	if err != nil {
		return operations.Change{}, err
	}
	if state.Revision != spec.Revision {
		return operations.Change{State: "failed", Phase: "test", Code: "bot_changed"}, nil
	}
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return operations.Change{}, err
	}
	state, token, err := s.load(ctx, tx)
	err = errors.Join(err, tx.Rollback())
	if err != nil {
		return operations.Change{}, err
	}
	if state.Revision != spec.Revision {
		return operations.Change{State: "failed", Phase: "test", Code: "bot_changed"}, nil
	}
	client, err := protocol(state, token, nil)
	if err != nil {
		return operations.Change{State: "failed", Phase: "test", Code: "invalid_configuration"}, nil
	}
	self, _, err := identity(ctx, client, token)
	if err != nil {
		return operations.Change{State: "failed", Phase: "test", Code: protocolCode(err)}, nil
	}
	result, _ := json.Marshal(map[string]any{"kind": "telegram", "revision": state.Revision, "self_id": strconv.FormatInt(self, 10), "tested": true})
	return operations.Change{State: "succeeded", Phase: "test", Result: result}, nil
}
