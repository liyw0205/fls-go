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
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	qqapi "github.com/ProgramCX/GoQQBot/pkg/api"
	qqconfig "github.com/ProgramCX/GoQQBot/pkg/config"
	"github.com/ProgramCX/GoQQBot/pkg/goqqrobot"
	"github.com/ProgramCX/GoQQBot/pkg/message"
	"github.com/ProgramCX/GoQQBot/shared/types"
)

var qqOpenID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
var qqAppID = regexp.MustCompile(`^[1-9][0-9]{0,19}$`)

func qqBase(sandbox bool) string {
	if sandbox {
		return "https://sandbox.api.sgroup.qq.com"
	}
	return qqapi.BaseURL
}
func validIdentityFor(kind, value string, user bool) bool {
	if kind == "onebot-v11" {
		return validOneBotIdentity(value, user)
	}
	if kind != "qq" {
		return validID(value, user)
	}
	scene, openid, ok := strings.Cut(value, ":")
	return ok && (scene == "c2c" || scene == "group") && qqOpenID.MatchString(openid)
}
func normalizeAdminIDs(kind string, config Configuration) (Configuration, error) {
	if config.AdminUsers == nil {
		config.AdminUsers = []string{}
	}
	if len(config.AdminUsers) > 100 {
		return config, ErrInvalid
	}
	values := append([]string{}, config.AdminUsers...)
	seen := map[string]bool{}
	for _, value := range values {
		if !validIdentityFor(kind, value, true) || seen[value] {
			return config, ErrInvalid
		}
		seen[value] = true
	}
	sort.Strings(values)
	config.AdminUsers = values
	return config, nil
}
func sameQQScene(user, chat string) bool {
	return strings.HasPrefix(user, "group:") && strings.HasPrefix(chat, "group:") || strings.HasPrefix(user, "c2c:") && user == chat
}
func normalizeFor(kind string, config Configuration) (Configuration, error) {
	if kind == "onebot-v11" {
		return normalizeOneBot(config)
	}
	if config.SelfID != "" || config.Sources != nil {
		return config, ErrInvalid
	}
	if kind != "qq" {
		if config.AppID != "" || config.Sandbox != nil {
			return config, ErrInvalid
		}
		return normalize(config)
	}
	if config.Users == nil || config.Chats == nil || len(config.Users) > 100 || len(config.Chats) > 100 || config.AppID != "" && !qqAppID.MatchString(config.AppID) {
		return config, ErrInvalid
	}
	for _, list := range [][]string{config.Users, config.Chats} {
		seen := map[string]bool{}
		for _, value := range list {
			if !validIdentityFor(kind, value, true) || seen[value] {
				return config, ErrInvalid
			}
			seen[value] = true
		}
	}
	sandbox := config.Sandbox != nil && *config.Sandbox
	config.Sandbox = &sandbox
	if config.APIBase != "" && config.APIBase != qqBase(sandbox) {
		return config, ErrInvalid
	}
	config.APIBase = qqBase(sandbox)
	config.Users = append([]string{}, config.Users...)
	config.Chats = append([]string{}, config.Chats...)
	sort.Strings(config.Users)
	sort.Strings(config.Chats)
	return normalizeAdminIDs(kind, config)
}
func validSecret(kind string, config Configuration, secret string) bool {
	if kind == "onebot-v11" {
		return validID(config.SelfID, true) && len(secret) >= 16 && len(secret) <= 256 && !strings.ContainsFunc(secret, func(r rune) bool { return r < 33 || r > 126 })
	}
	if kind != "qq" {
		return (notify.Telegram{APIBase: config.APIBase, ChatID: "1", BotToken: secret}).Validate() == nil
	}
	if !qqAppID.MatchString(config.AppID) || len(secret) < 8 || len(secret) > 256 {
		return false
	}
	for _, r := range secret {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}

// The SDK owns token refresh and the gateway protocol. Bound its injectable HTTP
// transport before it reads a body, and never redirect credentials or log payloads.
type qqTransport struct {
	base      http.RoundTripper
	sandbox   bool
	appID     string
	onGateway func()
}

func (t qqTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if request.URL.Scheme != "https" || request.URL.Host != "api.bot.qq.com" || request.URL.User != nil || request.URL.RawQuery != "" {
		return nil, ErrInvalid
	}
	req := request.Clone(request.Context())
	u := *request.URL
	req.URL = &u
	if u.Path != "/app/getAppAccessToken" {
		if t.sandbox {
			req.URL.Host = "sandbox.api.sgroup.qq.com"
		}
		req.Header.Set("X-Union-Appid", t.appID)
		if u.Path == "/gateway" && t.onGateway != nil {
			t.onGateway()
		}
	}
	response, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, errors.New("QQ connection unavailable")
	}
	data, readErr := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
	closeErr := response.Body.Close()
	var body map[string]json.RawMessage
	if readErr != nil || closeErr != nil || len(data) > 1<<20 || json.Unmarshal(data, &body) != nil || body == nil || response.StatusCode >= 300 && response.StatusCode < 400 {
		return nil, errors.New("QQ response invalid or unavailable")
	}
	response.Body = io.NopCloser(bytes.NewReader(data))
	return response, nil
}
func (s *Service) qqProtocol(state State, secret string, observe bool) *qqapi.Client {
	transport := s.qqHTTP
	if transport == nil {
		native := http.DefaultTransport.(*http.Transport).Clone()
		native.Proxy = nil
		native.Proxy = botProxyURLFunc()
		transport = native
	}
	var onGateway func()
	if observe {
		onGateway = func() { s.setRuntime(state.Revision, "reconnecting", "") }
	}
	client := &http.Client{Transport: qqTransport{transport, *state.Sandbox, state.AppID, onGateway}, Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return qqapi.NewClient(state.AppID, secret, qqapi.WithHTTPClient(client))
}
func qqCode(err error) string {
	var apiErr *qqapi.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.StatusCode {
		case 401:
			return "bot_unauthorized"
		case 403:
			return "bot_forbidden"
		case 429:
			return "bot_rate_limited"
		}
	}
	return "bot_connection_unavailable"
}
func qqIdentity(ctx context.Context, client *qqapi.Client) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	data, err := client.Get(ctx, "/users/@me")
	if err != nil {
		return "", err
	}
	var me struct {
		ID  string `json:"id"`
		Bot *bool  `json:"bot"`
	}
	if json.Unmarshal(data, &me) != nil || !qqOpenID.MatchString(me.ID) || me.Bot != nil && !*me.Bot {
		return "", ErrInvalid
	}
	return me.ID, nil
}
func (s *Service) serveQQ(ctx context.Context, cancel context.CancelFunc, queue *jobs.Service, state State, secret string) {
	client := s.qqProtocol(state, secret, true)
	if _, err := qqIdentity(ctx, client); err != nil {
		s.setRuntime(state.Revision, "failed", qqCode(err))
		return
	}
	s.mu.Lock()
	s.qqClient = client
	s.mu.Unlock()
	cfg := qqconfig.Config{Bot: qqconfig.Bot{AppId: state.AppID, AppSecret: secret}, Connection: qqconfig.Connection{Mode: "websocket", WebSocket: qqconfig.WebSocket{Intents: []string{"GROUP_AND_C2C_EVENT"}, DialTimeout: 5 * time.Second}}, Runtime: qqconfig.Runtime{Pool: qqconfig.ServerPool{Workers: 1, QueueSize: 1}, ShutdownTimeout: 5 * time.Second}}
	bot, err := goqqrobot.NewWithConfig(cfg, nil, goqqrobot.WithAPIClient(client), goqqrobot.WithErrorHandler(func(*types.Context, error) { s.setRuntime(state.Revision, "failed", "bot_command_pending"); cancel() }))
	if err != nil {
		s.setRuntime(state.Revision, "failed", "invalid_configuration")
		return
	}
	for _, event := range []message.EventId{message.C2C_MESSAGE_CREATE, message.GROUP_AT_MESSAGE_CREATE} {
		bot.OnMessage(event, func(event *types.Context) error {
			if err := s.receiveQQ(event.RequestContext(), queue, state, event); err != nil {
				s.setRuntime(state.Revision, "failed", "bot_command_pending")
				cancel()
				return err
			}
			s.setRuntime(state.Revision, "running", "")
			return nil
		})
	}
	if err := bot.Run(ctx); err != nil && ctx.Err() == nil {
		s.setRuntime(state.Revision, "failed", qqCode(err))
	}
}
func (s *Service) qqSeen(ctx context.Context, tx *sql.Tx, state State, messageID string) (bool, error) {
	var count int
	err := tx.QueryRowContext(ctx, "SELECT count(*) FROM bot_messages WHERE kind=? AND epoch=? AND message_id=?", s.kind, state.Epoch, messageID).Scan(&count)
	return count == 1, err
}
func (s *Service) rememberQQ(ctx context.Context, tx *sql.Tx, state State, messageID string) error {
	var count int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM bot_messages WHERE kind=?", s.kind).Scan(&count); err != nil {
		return err
	}
	if count >= operations.MaxOperations {
		return operations.ErrCapacity
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO bot_messages(kind,epoch,message_id) VALUES(?,?,?)", s.kind, state.Epoch, messageID)
	return err
}
func validMessageID(value string) bool {
	if value == "" || len(value) > 256 {
		return false
	}
	for _, r := range value {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}
func (s *Service) receiveQQ(ctx context.Context, queue *jobs.Service, state State, event *types.Context) error {
	m, err := event.Message()
	if err != nil || !validMessageID(m.ID) {
		return ErrInvalid
	}
	user, chat := "c2c:"+m.Author.UserOpenID, "c2c:"+m.Author.UserOpenID
	if event.Payload.T == message.GROUP_AT_MESSAGE_CREATE {
		user, chat = "group:"+m.Author.MemberOpenID, "group:"+m.GroupOpenID
	}
	return s.receiveMessage(ctx, queue, state, m.ID, user, chat, event.Text(), m.Author.Bot, true)
}

func (s *Service) receiveMessage(ctx context.Context, queue *jobs.Service, state State, messageID, user, chat, text string, bot, direct bool) error {
	name, page, argument := parse(text, "")
	code := argument
	llmText := ""
	if name == "" {
		llmText = s.naturalLanguageInput(ctx, text, direct)
		if llmText != "" {
			name = "llm"
		}
	}
	tx, err := s.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, _, err := s.load(ctx, tx)
	if err != nil {
		return err
	}
	if current.Revision != state.Revision || current.Epoch != state.Epoch || !current.Enabled {
		return operations.ErrStale
	}
	seen, err := s.qqSeen(ctx, tx, state, messageID)
	if err != nil || seen {
		return err
	}
	if bot || !validIdentityFor(s.kind, user, true) || !validIdentityFor(s.kind, chat, false) || name == "" {
		if err := s.rememberQQ(ctx, tx, state, messageID); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err := tx.Rollback(); err != nil {
		return err
	}
	if name == "bind" {
		argument = ""
	}
	if name == "llm" {
		argument, page = "", 0
	}
	spec := command{Revision: state.Revision, Epoch: state.Epoch, UserID: user, ChatID: chat, Name: name, Page: page, Argument: argument, Text: llmText, MessageID: messageID}
	data, _ := json.Marshal(spec)
	digest := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%s", s.kind, state.Epoch, messageID)))
	key := hex.EncodeToString(digest[:16])
	request := operations.Request{Principal: "admin", RequestID: key, Key: key, Intent: operations.Intent{Kind: s.commandKind(), ResourceType: "bot_command", Options: data}}
	_, err = queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		current, _, err := s.load(ctx, tx)
		if err != nil {
			return nil, nil, err
		}
		if !current.Enabled || current.Revision != state.Revision || current.Epoch != state.Epoch {
			return nil, nil, operations.ErrStale
		}
		seen, err := s.qqSeen(ctx, tx, state, messageID)
		if err != nil {
			return nil, nil, err
		}
		if seen {
			return nil, nil, ErrBinding
		}
		if err := s.claimIdentity(ctx, tx, current, user, chat, name, code); err != nil {
			return nil, nil, err
		}
		if err := s.rememberQQ(ctx, tx, state, messageID); err != nil {
			return nil, nil, err
		}
		kind := s.kind
		return data, &kind, nil
	})
	if errors.Is(err, ErrBinding) {
		tx, err := s.db.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		current, _, err := s.load(ctx, tx)
		if err != nil {
			return err
		}
		if current.Revision != state.Revision || current.Epoch != state.Epoch || !current.Enabled {
			return operations.ErrStale
		}
		seen, err := s.qqSeen(ctx, tx, state, messageID)
		if err != nil || seen {
			return err
		}
		if err := s.rememberQQ(ctx, tx, state, messageID); err != nil {
			return err
		}
		return tx.Commit()
	}
	return err
}
func (s *Service) qqTestHandler(ctx context.Context, job jobs.Job) (operations.Change, error) {
	var input struct {
		Revision int64 `json:"revision"`
	}
	if job.Kind != QQTestKind || job.ResourceType != "bot_test" || job.ResourceID == nil || *job.ResourceID != "qq" || json.Unmarshal(job.Input, &input) != nil || input.Revision < 1 {
		return operations.Change{}, operations.ErrCorrupt
	}
	tx, err := s.db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return operations.Change{}, err
	}
	defer tx.Rollback()
	state, secret, err := s.load(ctx, tx)
	if err != nil {
		return operations.Change{}, err
	}
	if state.Revision != input.Revision {
		return operations.Change{State: "failed", Phase: "test", Code: "bot_changed"}, nil
	}
	if err := tx.Commit(); err != nil {
		return operations.Change{}, err
	}
	self, err := qqIdentity(ctx, s.qqProtocol(state, secret, false))
	if err != nil {
		return operations.Change{State: "failed", Phase: "test", Code: qqCode(err)}, nil
	}
	result, _ := json.Marshal(map[string]any{"kind": "qq", "revision": state.Revision, "self_id": self, "tested": true})
	return operations.Change{State: "succeeded", Phase: "test", Result: result}, nil
}
func (s *Service) replyQQ(ctx context.Context, spec command, text string) (operations.Change, error) {
	s.mu.Lock()
	client := s.qqClient
	s.mu.Unlock()
	if client == nil {
		return operations.Change{State: "failed", Phase: "reply", Code: "bot_stopped"}, nil
	}
	return sendQQMessage(ctx, client, spec.ChatID, text, spec.MessageID), nil
}

func sendQQMessage(ctx context.Context, client *qqapi.Client, chat, text, replyID string) operations.Change {
	scene, openid, _ := strings.Cut(chat, ":")
	path := "/v2/users/" + openid + "/messages"
	if scene == "group" {
		path = "/v2/groups/" + openid + "/messages"
	}
	input := map[string]any{"content": text, "msg_type": 0}
	if replyID != "" {
		input["msg_id"], input["msg_seq"] = replyID, 1
	}
	data, err := client.Post(ctx, path, input)
	change := operations.Change{State: "succeeded", Phase: "reply", Result: json.RawMessage(`{"replied":true}`)}
	var apiErr *qqapi.APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode != http.StatusRequestTimeout && apiErr.StatusCode < http.StatusInternalServerError {
		return operations.Change{State: "failed", Phase: "reply", Code: qqCode(err)}
	}
	var result struct {
		ID string `json:"id"`
	}
	if err != nil || json.Unmarshal(data, &result) != nil || !validMessageID(result.ID) {
		change.State, change.Code, change.Result = "unknown", "bot_reply_unknown", nil
	}
	return change
}

type roundTripperFuncBot func(*http.Request) (*http.Response, error)

func (f roundTripperFuncBot) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
