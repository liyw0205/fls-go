package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	ErrConfig  = errors.New("invalid notification configuration")
	ErrFailed  = errors.New("notification was rejected")
	ErrUnknown = errors.New("notification delivery is unknown")
)

type Telegram struct {
	APIBase  string `json:"api_base"`
	ChatID   string `json:"chat_id"`
	BotToken string `json:"bot_token"`
}

var botTokenPattern = regexp.MustCompile(`^[0-9]{1,20}:[A-Za-z0-9_-]{20,128}$`)
var chatPattern = regexp.MustCompile(`^(?:-?[0-9]{1,20}|@[A-Za-z0-9_]{5,64})$`)

func (c Telegram) Validate() error {
	if !botTokenPattern.MatchString(c.BotToken) || !chatPattern.MatchString(c.ChatID) {
		return ErrConfig
	}
	base := c.APIBase
	if base == "" {
		base = "https://api.telegram.org"
	}
	if len(base) > 2048 {
		return ErrConfig
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" || u.Path != "" && u.Path != "/" {
		return ErrConfig
	}
	if u.Scheme != "https" {
		ip := net.ParseIP(u.Hostname())
		if u.Scheme != "http" || ip == nil || !ip.IsLoopback() {
			return ErrConfig
		}
	}
	if port := u.Port(); port != "" {
		value, err := strconv.Atoi(port)
		if err != nil || value < 1 || value > 65535 {
			return ErrConfig
		}
	}
	return nil
}

type Sender interface {
	Send(context.Context, Telegram, string) error
}

type TelegramSender struct{ client *http.Client }

func NewTelegramSender() *TelegramSender {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	ts := &TelegramSender{client: &http.Client{Transport: transport, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	applyProxyToTelegram(ts)
	return ts
}

func (s *TelegramSender) Send(ctx context.Context, c Telegram, text string) error {
	if c.Validate() != nil || text == "" || len(text) > 4096 {
		return ErrConfig
	}
	base := c.APIBase
	if base == "" {
		base = "https://api.telegram.org"
	}
	body, err := json.Marshal(struct {
		ChatID string `json:"chat_id"`
		Text   string `json:"text"`
	}{c.ChatID, text})
	if err != nil {
		return ErrConfig
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(base, "/")+"/bot"+c.BotToken+"/sendMessage", bytes.NewReader(body))
	if err != nil {
		return ErrConfig
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := s.client.Do(request)
	if err != nil {
		return ErrUnknown
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 16*1024+1))
	if err != nil || len(data) > 16*1024 {
		return ErrUnknown
	}
	var result struct {
		OK     *bool `json:"ok"`
		Result struct {
			MessageID int64 `json:"message_id"`
		} `json:"result"`
	}
	if json.Unmarshal(data, &result) != nil || result.OK == nil {
		return ErrUnknown
	}
	if !*result.OK {
		return ErrFailed
	}
	if response.StatusCode != 200 || result.Result.MessageID <= 0 {
		return ErrUnknown
	}
	return nil
}
