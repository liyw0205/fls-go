package bots

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"github.com/gorilla/websocket"
)

var errOneBotRejected = errors.New("OneBot action rejected")
var errOneBotUnknown = errors.New("OneBot action result unknown")

func validOneBotIdentity(value string, user bool) bool {
	if user {
		return validID(value, true)
	}
	scene, target, ok := strings.Cut(value, ":")
	return ok && (scene == "private" || scene == "group") && validID(target, true)
}
func sameOneBotScene(user, chat string) bool {
	return strings.HasPrefix(chat, "group:") || chat == "private:"+user
}
func normalizeOneBot(config Configuration) (Configuration, error) {
	if config.APIBase != "" || config.AppID != "" || config.Sandbox != nil || config.SelfID != "" && !validID(config.SelfID, true) || config.Users == nil || config.Chats == nil || len(config.Users) > 100 || len(config.Chats) > 100 {
		return config, ErrInvalid
	}
	for _, list := range []struct {
		values []string
		user   bool
	}{{config.Users, true}, {config.Chats, false}} {
		seen := map[string]bool{}
		for _, value := range list.values {
			if !validOneBotIdentity(value, list.user) || seen[value] {
				return config, ErrInvalid
			}
			seen[value] = true
		}
	}
	if config.Sources == nil {
		config.Sources = []string{"127.0.0.1/32", "::1/128"}
	}
	if len(config.Sources) < 1 || len(config.Sources) > 32 {
		return config, ErrInvalid
	}
	sources := make([]string, 0, len(config.Sources))
	seen := map[string]bool{}
	for _, source := range config.Sources {
		prefix, err := netip.ParsePrefix(source)
		if err != nil {
			address, parseErr := netip.ParseAddr(source)
			if parseErr != nil || address.Zone() != "" {
				return config, ErrInvalid
			}
			address = address.Unmap()
			prefix = netip.PrefixFrom(address, address.BitLen())
		}
		if prefix.Addr().Is4In6() || prefix.Addr().Zone() != "" {
			return config, ErrInvalid
		}
		value := prefix.Masked().String()
		if seen[value] {
			return config, ErrInvalid
		}
		seen[value] = true
		sources = append(sources, value)
	}
	config.Users = append([]string{}, config.Users...)
	config.Chats = append([]string{}, config.Chats...)
	config.Sources = sources
	sort.Strings(config.Users)
	sort.Strings(config.Chats)
	sort.Strings(config.Sources)
	return normalizeAdminIDs("onebot-v11", config)
}

func oneBotNumber(raw json.RawMessage, positive bool) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return "", ErrInvalid
	}
	var text string
	switch v := value.(type) {
	case string:
		text = v
	case json.Number:
		text = string(v)
	default:
		return "", ErrInvalid
	}
	if positive {
		if !validID(text, true) {
			return "", ErrInvalid
		}
	} else {
		number, err := strconv.ParseInt(text, 10, 64)
		if err != nil || strconv.FormatInt(number, 10) != text {
			return "", ErrInvalid
		}
	}
	return text, nil
}

type onebotFrame struct {
	Echo        json.RawMessage `json:"echo"`
	Status      string          `json:"status"`
	Retcode     *int            `json:"retcode"`
	Data        json.RawMessage `json:"data"`
	PostType    string          `json:"post_type"`
	SelfID      json.RawMessage `json:"self_id"`
	MessageID   json.RawMessage `json:"message_id"`
	UserID      json.RawMessage `json:"user_id"`
	GroupID     json.RawMessage `json:"group_id"`
	MessageType string          `json:"message_type"`
	Message     json.RawMessage `json:"message"`
}
type onebotReply struct {
	data json.RawMessage
	err  error
}
type onebotSession struct {
	conn     *websocket.Conn
	ctx      context.Context
	cancel   context.CancelFunc
	write    chan struct{}
	mu       sync.Mutex
	pending  map[string]chan onebotReply
	verified bool
	events   chan onebotFrame
}

func (p *onebotSession) call(ctx context.Context, action string, params any) (json.RawMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	echo, err := id()
	if err != nil {
		return nil, errOneBotUnknown
	}
	response := make(chan onebotReply, 1)
	p.mu.Lock()
	if len(p.pending) >= 16 {
		p.mu.Unlock()
		return nil, errOneBotRejected
	}
	p.pending[echo] = response
	p.mu.Unlock()
	defer func() { p.mu.Lock(); delete(p.pending, echo); p.mu.Unlock() }()
	select {
	case p.write <- struct{}{}:
	case <-ctx.Done():
		return nil, errOneBotUnknown
	case <-p.ctx.Done():
		return nil, errOneBotUnknown
	}
	err = ctx.Err()
	if err == nil {
		err = p.ctx.Err()
	}
	if err == nil {
		deadline, _ := ctx.Deadline()
		err = p.conn.SetWriteDeadline(deadline)
	}
	if err == nil {
		err = p.conn.WriteJSON(map[string]any{"action": action, "params": params, "echo": echo})
	}
	<-p.write
	if err != nil {
		return nil, errOneBotUnknown
	}
	select {
	case <-ctx.Done():
		return nil, errOneBotUnknown
	case <-p.ctx.Done():
		return nil, errOneBotUnknown
	case result := <-response:
		return result.data, result.err
	}
}

func (p *onebotSession) read() {
	defer p.cancel()
	defer p.conn.Close()
	p.conn.SetReadLimit(1 << 20)
	reset := func() error { return p.conn.SetReadDeadline(time.Now().Add(60 * time.Second)) }
	if reset() != nil {
		return
	}
	p.conn.SetPongHandler(func(string) error { return reset() })
	for {
		kind, raw, err := p.conn.ReadMessage()
		if err != nil || kind != websocket.TextMessage || reset() != nil {
			return
		}
		var frame onebotFrame
		if json.Unmarshal(raw, &frame) != nil {
			return
		}
		if len(frame.Echo) > 0 && !bytes.Equal(frame.Echo, []byte("null")) {
			var echo string
			if json.Unmarshal(frame.Echo, &echo) != nil {
				return
			}
			p.mu.Lock()
			target := p.pending[echo]
			p.mu.Unlock()
			if target == nil {
				continue
			}
			result := onebotReply{data: frame.Data}
			switch {
			case frame.Status == "ok" && frame.Retcode != nil && *frame.Retcode == 0:
			case frame.Status == "failed" && frame.Retcode != nil && *frame.Retcode != 0:
				result.err = errOneBotRejected
			default:
				result.err = errOneBotUnknown
			}
			select {
			case target <- result:
			default:
			}
			continue
		}
		select {
		case p.events <- frame:
		default:
			return
		}
	}
}

func oneBotIdentity(data json.RawMessage, expected string) bool {
	var result struct {
		UserID json.RawMessage `json:"user_id"`
	}
	if json.Unmarshal(data, &result) != nil {
		return false
	}
	actual, err := oneBotNumber(result.UserID, true)
	return err == nil && actual == expected
}

// /ws is a protocol endpoint, not a panel session endpoint. Authenticate and
// constrain the actual TCP peer before upgrading; never trust proxy headers.
func (s *Service) ServeOneBot(w http.ResponseWriter, r *http.Request, queue *jobs.Service) {
	w.Header().Set("Cache-Control", "no-store")
	deny := func(status int) { http.Error(w, http.StatusText(status), status) }
	if s.kind != "onebot-v11" || queue == nil {
		deny(503)
		return
	}
	if r.Method != "GET" || r.URL.Path != "/ws" || r.URL.RawPath != "" || r.URL.RawQuery != "" || len(r.Header.Values("Origin")) != 0 || len(r.Header.Values("Cookie")) != 0 {
		deny(400)
		return
	}
	for _, name := range []string{"Forwarded", "X-Forwarded-For", "X-Real-IP"} {
		if len(r.Header.Values(name)) > 0 {
			deny(403)
			return
		}
	}
	s.control.Lock()
	tx, err := s.db.DB.BeginTx(r.Context(), nil)
	if err != nil {
		s.control.Unlock()
		deny(503)
		return
	}
	state, secret, err := s.load(r.Context(), tx)
	err = errors.Join(err, tx.Rollback())
	if err != nil {
		s.control.Unlock()
		deny(503)
		return
	}
	authorizations := r.Header.Values("Authorization")
	if len(authorizations) != 1 || !strings.HasPrefix(authorizations[0], "Bearer ") || secret == "" || subtle.ConstantTimeCompare([]byte(authorizations[0][7:]), []byte(secret)) != 1 {
		s.control.Unlock()
		deny(401)
		return
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	source, parseErr := netip.ParseAddr(host)
	permitted := false
	if err == nil && parseErr == nil {
		for _, allowed := range state.Sources {
			prefix, _ := netip.ParsePrefix(allowed)
			if prefix.Contains(source.Unmap()) {
				permitted = true
				break
			}
		}
	}
	if !permitted {
		s.control.Unlock()
		deny(403)
		return
	}
	if len(r.Header.Values("X-Self-ID")) != 1 || r.Header.Get("X-Self-ID") != state.SelfID || len(r.Header.Values("X-Client-Role")) != 1 || r.Header.Get("X-Client-Role") != "Universal" {
		s.control.Unlock()
		deny(400)
		return
	}
	s.mu.Lock()
	active, revision, occupied := s.active, s.activeRevision, s.onebotSession != nil
	s.mu.Unlock()
	if !state.Enabled {
		s.control.Unlock()
		deny(409)
		return
	}
	if active == nil || active.Err() != nil || revision != state.Revision {
		s.control.Unlock()
		deny(503)
		return
	}
	if occupied {
		s.control.Unlock()
		deny(409)
		return
	}
	upgrader := websocket.Upgrader{HandshakeTimeout: 5 * time.Second, ReadBufferSize: 4096, WriteBufferSize: 4096}
	connection, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		s.control.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(active)
	peer := &onebotSession{conn: connection, ctx: ctx, cancel: cancel, write: make(chan struct{}, 1), pending: map[string]chan onebotReply{}, events: make(chan onebotFrame, 8)}
	s.mu.Lock()
	s.onebotSession = peer
	s.mu.Unlock()
	s.control.Unlock()
	closeSocket := context.AfterFunc(ctx, func() { connection.Close() })
	var workers sync.WaitGroup
	workers.Go(peer.read)
	workers.Go(func() {
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if connection.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)) != nil {
					cancel()
					return
				}
			}
		}
	})
	defer func() {
		cancel()
		connection.Close()
		closeSocket()
		workers.Wait()
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.onebotSession == peer {
			s.onebotSession = nil
			if s.activeRevision == state.Revision && s.runtime != "failed" {
				s.runtime, s.runtimeCode = "connecting", ""
			}
		}
	}()
	data, err := peer.call(ctx, "get_login_info", map[string]any{})
	if err != nil || !oneBotIdentity(data, state.SelfID) {
		s.setRuntime(state.Revision, "failed", "bot_identity_mismatch")
		return
	}
	peer.mu.Lock()
	peer.verified = true
	peer.mu.Unlock()
	s.setRuntime(state.Revision, "running", "")
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-peer.events:
			if err := s.receiveOneBot(ctx, queue, state, event); err != nil {
				s.setRuntime(state.Revision, "failed", "bot_command_pending")
				s.mu.Lock()
				if s.cancel != nil {
					s.cancel()
				}
				s.mu.Unlock()
				return
			}
		}
	}
}

func oneBotText(raw json.RawMessage, self string) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		if len(text) <= 8192 && !strings.Contains(text, "[CQ:") {
			return text
		}
		return ""
	}
	var segments []struct {
		Type string `json:"type"`
		Data struct {
			Text string `json:"text"`
			QQ   string `json:"qq"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &segments) != nil || len(segments) > 100 {
		return ""
	}
	var body strings.Builder
	for _, segment := range segments {
		switch {
		case segment.Type == "text":
			body.WriteString(segment.Data.Text)
		case segment.Type == "at" && segment.Data.QQ == self:
			body.WriteByte(' ')
		default:
			return ""
		}
		if body.Len() > 8192 {
			return ""
		}
	}
	return body.String()
}
func (s *Service) receiveOneBot(ctx context.Context, queue *jobs.Service, state State, frame onebotFrame) error {
	self, err := oneBotNumber(frame.SelfID, true)
	if err != nil || self != state.SelfID {
		return ErrInvalid
	}
	if frame.PostType != "message" {
		return nil
	}
	messageID, err := oneBotNumber(frame.MessageID, false)
	if err != nil {
		return err
	}
	user, _ := oneBotNumber(frame.UserID, true)
	chat := "private:" + user
	if frame.MessageType == "group" {
		group, _ := oneBotNumber(frame.GroupID, true)
		chat = "group:" + group
	} else if frame.MessageType != "private" {
		return ErrInvalid
	}
	direct := frame.MessageType != "group" || oneBotMentions(frame.Message, self)
	return s.receiveMessage(ctx, queue, state, messageID, user, chat, oneBotText(frame.Message, self), user == self, direct)
}

func oneBotMentions(raw json.RawMessage, self string) bool {
	var segments []struct {
		Type string `json:"type"`
		Data struct {
			QQ string `json:"qq"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &segments) != nil {
		return false
	}
	for _, segment := range segments {
		if segment.Type == "at" && segment.Data.QQ == self {
			return true
		}
	}
	return false
}
func (s *Service) oneBotTestHandler(ctx context.Context, job jobs.Job) (operations.Change, error) {
	var input struct {
		Revision int64 `json:"revision"`
	}
	if job.Kind != OneBotTestKind || job.ResourceType != "bot_test" || job.ResourceID == nil || *job.ResourceID != s.kind || json.Unmarshal(job.Input, &input) != nil || input.Revision < 1 {
		return operations.Change{}, operations.ErrCorrupt
	}
	s.control.Lock()
	state, err := s.Get(ctx)
	s.mu.Lock()
	peer := s.onebotSession
	s.mu.Unlock()
	s.control.Unlock()
	if err != nil {
		return operations.Change{}, err
	}
	if state.Revision != input.Revision {
		return operations.Change{State: "failed", Phase: "test", Code: "bot_changed"}, nil
	}
	if peer == nil || peer.ctx.Err() != nil {
		return operations.Change{State: "failed", Phase: "test", Code: "bot_not_connected"}, nil
	}
	data, err := peer.call(ctx, "get_login_info", map[string]any{})
	if err != nil || !oneBotIdentity(data, state.SelfID) {
		return operations.Change{State: "failed", Phase: "test", Code: "bot_identity_mismatch"}, nil
	}
	result, _ := json.Marshal(map[string]any{"kind": s.kind, "revision": state.Revision, "self_id": state.SelfID, "tested": true})
	return operations.Change{State: "succeeded", Phase: "test", Result: result}, nil
}
func (s *Service) replyOneBot(ctx context.Context, spec command, text string) (operations.Change, error) {
	s.mu.Lock()
	peer := s.onebotSession
	s.mu.Unlock()
	if peer == nil {
		return operations.Change{State: "failed", Phase: "reply", Code: "bot_not_connected"}, nil
	}
	return sendOneBotMessage(ctx, peer, spec.ChatID, text), nil
}

func sendOneBotMessage(ctx context.Context, peer *onebotSession, chat, text string) operations.Change {
	peer.mu.Lock()
	verified := peer.verified
	peer.mu.Unlock()
	if !verified {
		return operations.Change{State: "failed", Phase: "reply", Code: "bot_not_connected"}
	}
	scene, target, _ := strings.Cut(chat, ":")
	action, field := "send_private_msg", "user_id"
	if scene == "group" {
		action, field = "send_group_msg", "group_id"
	}
	data, err := peer.call(ctx, action, map[string]any{field: json.Number(target), "message": []map[string]any{{"type": "text", "data": map[string]string{"text": text}}}})
	if errors.Is(err, errOneBotRejected) {
		return operations.Change{State: "failed", Phase: "reply", Code: "bot_reply_failed"}
	}
	var result struct {
		MessageID json.RawMessage `json:"message_id"`
	}
	if err != nil || json.Unmarshal(data, &result) != nil {
		return operations.Change{State: "unknown", Phase: "reply", Code: "bot_reply_unknown"}
	}
	if _, err := oneBotNumber(result.MessageID, false); err != nil {
		return operations.Change{State: "unknown", Phase: "reply", Code: "bot_reply_unknown"}
	}
	return operations.Change{State: "succeeded", Phase: "reply", Result: json.RawMessage(`{"replied":true}`)}
}
