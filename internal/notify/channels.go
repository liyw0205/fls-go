package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/http"
	"net/mail"
	"net/smtp"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type ChannelSender struct {
	client   *http.Client
	telegram Sender
}

func NewChannelSender() *ChannelSender {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.Proxy = nil
	transport.DisableKeepAlives = true
	s := &ChannelSender{client: &http.Client{Transport: transport, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, telegram: NewTelegramSender()}
	applyProxyToSender(s)
	return s
}

func endpoint(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || !validText(raw, 16384, false) || strings.Contains(raw, "\\") || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, ErrConfig
	}
	if u.Port() != "" {
		n, err := strconv.Atoi(u.Port())
		if err != nil || n < 1 || n > 65535 {
			return nil, ErrConfig
		}
	}
	return u, nil
}
func value(c map[string]string, key, fallback string) string {
	if c[key] != "" {
		return c[key]
	}
	return fallback
}
func message(title, content string) string {
	if title == "" {
		return content
	}
	return title + "\n\n" + content
}

var serverKey = regexp.MustCompile(`^sctp([0-9]+)t`)

func signature(key, text string) string {
	h := hmac.New(sha256.New, []byte(key))
	h.Write([]byte(text))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func buildRequest(ctx context.Context, channel string, c map[string]string, title, content string) (*http.Request, error) {
	method, raw, typ := "POST", "", "application/json"
	var body []byte
	var payload any
	form := url.Values{}
	headers := http.Header{}
	require := func(keys ...string) bool {
		for _, key := range keys {
			if c[key] == "" {
				return false
			}
		}
		return true
	}
	switch channel {
	case "bark":
		if !require("BARK_PUSH") {
			return nil, ErrConfig
		}
		raw = c["BARK_PUSH"]
		if !strings.Contains(raw, "://") {
			raw = "https://api.day.app/" + url.PathEscape(raw)
		}
		data := map[string]string{"title": title, "body": content}
		for key, field := range map[string]string{"group": "BARK_GROUP", "sound": "BARK_SOUND", "url": "BARK_URL"} {
			if c[field] != "" {
				data[key] = c[field]
			}
		}
		payload = data
	case "serverj":
		if !require("PUSH_KEY") {
			return nil, ErrConfig
		}
		key := c["PUSH_KEY"]
		raw = "https://sctapi.ftqq.com/" + url.PathEscape(key) + ".send"
		if m := serverKey.FindStringSubmatch(key); m != nil {
			raw = "https://" + m[1] + ".push.ft07.com/send/" + url.PathEscape(key) + ".send"
		}
		form.Set("text", title)
		form.Set("desp", strings.ReplaceAll(content, "\n", "\n\n"))
	case "pushplus":
		if !require("PUSH_PLUS_TOKEN") {
			return nil, ErrConfig
		}
		raw = "https://www.pushplus.plus/send"
		payload = map[string]string{"token": c["PUSH_PLUS_TOKEN"], "title": title, "content": content, "topic": c["PUSH_PLUS_USER"], "template": value(c, "PUSH_PLUS_TEMPLATE", "html")}
	case "qywxbot":
		if !require("QYWX_KEY") {
			return nil, ErrConfig
		}
		raw = strings.TrimRight(value(c, "QYWX_ORIGIN", "https://qyapi.weixin.qq.com"), "/") + "/cgi-bin/webhook/send?" + url.Values{"key": {c["QYWX_KEY"]}}.Encode()
		payload = map[string]any{"msgtype": "text", "text": map[string]string{"content": message(title, content)}}
	case "dingding":
		if !require("DD_BOT_TOKEN", "DD_BOT_SECRET") {
			return nil, ErrConfig
		}
		ts := strconv.FormatInt(time.Now().UnixMilli(), 10)
		raw = "https://oapi.dingtalk.com/robot/send?" + url.Values{"access_token": {c["DD_BOT_TOKEN"]}, "timestamp": {ts}, "sign": {signature(c["DD_BOT_SECRET"], ts+"\n"+c["DD_BOT_SECRET"])}}.Encode()
		payload = map[string]any{"msgtype": "text", "text": map[string]string{"content": message(title, content)}}
	case "feishu":
		if !require("FSKEY") {
			return nil, ErrConfig
		}
		raw = "https://open.feishu.cn/open-apis/bot/v2/hook/" + url.PathEscape(c["FSKEY"])
		data := map[string]any{"msg_type": "text", "content": map[string]string{"text": message(title, content)}}
		if c["FSSECRET"] != "" {
			ts := strconv.FormatInt(time.Now().Unix(), 10)
			data["timestamp"] = ts
			data["sign"] = signature(ts+"\n"+c["FSSECRET"], "")
		}
		payload = data
	case "ntfy":
		if !require("NTFY_URL", "NTFY_TOPIC") {
			return nil, ErrConfig
		}
		raw = strings.TrimRight(c["NTFY_URL"], "/") + "/" + url.PathEscape(c["NTFY_TOPIC"])
		typ = "text/plain; charset=utf-8"
		body = []byte(content)
		headers.Set("Title", mime.BEncoding.Encode("UTF-8", title))
		headers.Set("Priority", value(c, "NTFY_PRIORITY", "3"))
		if c["NTFY_TOKEN"] != "" {
			headers.Set("Authorization", "Bearer "+c["NTFY_TOKEN"])
		}
	case "wxpusher":
		if !require("WXPUSHER_APP_TOKEN") {
			return nil, ErrConfig
		}
		topics := []int64{}
		uids := []string{}
		for _, part := range strings.Split(c["WXPUSHER_TOPIC_IDS"], ";") {
			if part = strings.TrimSpace(part); part != "" {
				n, err := strconv.ParseInt(part, 10, 64)
				if err != nil || n < 1 {
					return nil, ErrConfig
				}
				topics = append(topics, n)
			}
		}
		for _, part := range strings.Split(c["WXPUSHER_UIDS"], ";") {
			if part = strings.TrimSpace(part); part != "" {
				uids = append(uids, part)
			}
		}
		if len(topics)+len(uids) == 0 || len(topics)+len(uids) > 100 {
			return nil, ErrConfig
		}
		raw = "https://wxpusher.zjiecode.com/api/send/message"
		summary := []rune(title)
		if len(summary) > 96 {
			summary = summary[:96]
		}
		payload = map[string]any{"appToken": c["WXPUSHER_APP_TOKEN"], "content": "<h2>" + html.EscapeString(title) + "</h2><pre>" + html.EscapeString(content) + "</pre>", "summary": string(summary), "contentType": 2, "topicIds": topics, "uids": uids, "verifyPayType": 0}
	case "gotify":
		if !require("GOTIFY_URL", "GOTIFY_TOKEN") {
			return nil, ErrConfig
		}
		raw = strings.TrimRight(c["GOTIFY_URL"], "/") + "/message?" + url.Values{"token": {c["GOTIFY_TOKEN"]}}.Encode()
		form.Set("title", title)
		form.Set("message", content)
		form.Set("priority", value(c, "GOTIFY_PRIORITY", "0"))
	case "pushdeer":
		if !require("DEER_KEY") {
			return nil, ErrConfig
		}
		raw = value(c, "DEER_URL", "https://api2.pushdeer.com/message/push")
		form.Set("pushkey", c["DEER_KEY"])
		form.Set("text", title)
		form.Set("desp", content)
		form.Set("type", "markdown")
	case "webhook":
		if !require("WEBHOOK_URL") {
			return nil, ErrConfig
		}
		method = value(c, "WEBHOOK_METHOD", "POST")
		typ = value(c, "WEBHOOK_CONTENT_TYPE", "application/json")
		raw = strings.NewReplacer("$title", url.QueryEscape(title), "$content", url.QueryEscape(content)).Replace(c["WEBHOOK_URL"])
		if c["WEBHOOK_BODY"] != "" {
			media, _, err := mime.ParseMediaType(typ)
			if err != nil {
				return nil, ErrConfig
			}
			switch media {
			case "application/json":
				var data any
				decoder := json.NewDecoder(strings.NewReader(c["WEBHOOK_BODY"]))
				decoder.UseNumber()
				if !json.Valid([]byte(c["WEBHOOK_BODY"])) || decoder.Decode(&data) != nil {
					return nil, ErrConfig
				}
				payload = templateJSON(data, title, content)
			case "application/x-www-form-urlencoded":
				values, err := url.ParseQuery(c["WEBHOOK_BODY"])
				if err != nil {
					return nil, ErrConfig
				}
				for key, items := range values {
					for i, item := range items {
						items[i] = strings.NewReplacer("$title", title, "$content", content).Replace(item)
					}
					values[key] = items
				}
				body = []byte(values.Encode())
			default:
				body = []byte(strings.NewReplacer("$title", title, "$content", content).Replace(c["WEBHOOK_BODY"]))
			}
		} else if method != "GET" && method != "HEAD" {
			media, _, err := mime.ParseMediaType(typ)
			if err != nil {
				return nil, ErrConfig
			}
			if media == "application/json" {
				payload = map[string]string{"title": title, "content": content}
			} else if media == "application/x-www-form-urlencoded" {
				form.Set("title", title)
				form.Set("content", content)
			} else {
				body = []byte(message(title, content))
			}
		}
		for _, line := range strings.Split(c["WEBHOOK_HEADERS"], "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			key, v, ok := strings.Cut(line, ":")
			key = strings.TrimSpace(key)
			v = strings.TrimSpace(v)
			if !ok || !validHeaderName(key) || !validText(v, 4096, false) || len(headers.Values(key)) > 0 {
				return nil, ErrConfig
			}
			switch strings.ToLower(key) {
			case "host", "content-length", "connection", "transfer-encoding", "trailer", "upgrade", "idempotency-key", "x-idempotency-key":
				return nil, ErrConfig
			}
			headers.Set(key, v)
		}
	default:
		return nil, ErrConfig
	}
	u, err := endpoint(raw)
	if err != nil {
		return nil, err
	}
	if payload != nil {
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, ErrConfig
		}
	}
	if len(form) > 0 {
		body = []byte(form.Encode())
		typ = "application/x-www-form-urlencoded"
	}
	request, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, ErrConfig
	}
	request.Header = headers
	if request.Header.Get("Content-Type") == "" {
		request.Header.Set("Content-Type", typ)
	}
	request.GetBody = nil
	return request, nil
}
func templateJSON(data any, title, content string) any {
	switch v := data.(type) {
	case string:
		return strings.NewReplacer("$title", title, "$content", content).Replace(v)
	case []any:
		for i, item := range v {
			v[i] = templateJSON(item, title, content)
		}
	case map[string]any:
		for key, item := range v {
			v[key] = templateJSON(item, title, content)
		}
	}
	return data
}
func validHeaderName(key string) bool {
	if key == "" {
		return false
	}
	for _, r := range key {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", r)) {
			return false
		}
	}
	return true
}

func confirmation(channel string, status int, body []byte) error {
	if channel == "webhook" {
		if status >= 200 && status < 300 {
			return nil
		}
		if status >= 400 && status < 500 && status != 408 {
			return ErrFailed
		}
		return ErrUnknown
	}
	var data map[string]any
	if json.Unmarshal(body, &data) != nil || data == nil {
		return ErrUnknown
	}
	check := func(key string, want float64) error {
		n, ok := data[key].(float64)
		if !ok {
			return ErrUnknown
		}
		if n == want {
			if status >= 200 && status < 300 {
				return nil
			}
			return ErrUnknown
		}
		return ErrFailed
	}
	switch channel {
	case "bark", "pushplus":
		return check("code", 200)
	case "serverj":
		if _, ok := data["errno"]; ok {
			return check("errno", 0)
		}
		return check("code", 0)
	case "qywxbot", "dingding":
		return check("errcode", 0)
	case "feishu":
		if _, ok := data["code"]; ok {
			return check("code", 0)
		}
		return check("StatusCode", 0)
	case "wxpusher":
		return check("code", 1000)
	case "ntfy":
		if id, ok := data["id"].(string); ok && id != "" && data["event"] == "message" && status >= 200 && status < 300 {
			return nil
		}
		return ErrUnknown
	case "gotify":
		if id, ok := data["id"].(float64); ok && id > 0 && id == float64(int64(id)) && status >= 200 && status < 300 {
			return nil
		}
		return ErrUnknown
	case "pushdeer":
		if _, ok := data["code"]; ok {
			if err := check("code", 0); err != nil {
				return err
			}
		}
		if content, ok := data["content"].(map[string]any); ok {
			if items, ok := content["result"].([]any); ok && len(items) > 0 && status >= 200 && status < 300 {
				return nil
			}
		}
		return ErrUnknown
	}
	return ErrUnknown
}

func (s *ChannelSender) Send(ctx context.Context, channel string, c map[string]string, title, content string) error {
	d, ok := definition(channel)
	if !ok || !validText(title, 200, false) || !validText(content, 12000, true) || title == "" && content == "" {
		return ErrConfig
	}
	for _, f := range d.Fields {
		if !validField(f, c[f.Key]) {
			return ErrConfig
		}
	}
	if channel == "telegram" {
		return s.telegram.Send(ctx, Telegram{APIBase: c["TG_API_HOST"], ChatID: c["TG_USER_ID"], BotToken: c["TG_BOT_TOKEN"]}, message(title, content))
	}
	for _, key := range []string{"QYWX_ORIGIN", "NTFY_URL", "GOTIFY_URL"} {
		if c[key] != "" {
			u, err := endpoint(c[key])
			if err != nil || u.RawQuery != "" || u.ForceQuery {
				return ErrConfig
			}
		}
	}
	if channel == "smtp" {
		return sendMail(ctx, c, title, content)
	}
	request, err := buildRequest(ctx, channel, c, title, content)
	if err != nil {
		return err
	}
	response, err := s.client.Do(request)
	if err != nil {
		return ErrUnknown
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 16*1024+1))
	if err != nil || len(body) > 16*1024 {
		return ErrUnknown
	}
	return confirmation(channel, response.StatusCode, body)
}

func sendMail(ctx context.Context, c map[string]string, title, content string) error {
	from, err := mail.ParseAddress(c["SMTP_EMAIL"])
	if err != nil || c["SMTP_PASSWORD"] == "" || c["SMTP_SERVER"] == "" {
		return ErrConfig
	}
	recipients, err := mail.ParseAddressList(value(c, "SMTP_TO", from.Address))
	if err != nil || len(recipients) == 0 || len(recipients) > 100 {
		return ErrConfig
	}
	host, port, err := net.SplitHostPort(c["SMTP_SERVER"])
	if err != nil {
		host = c["SMTP_SERVER"]
		port = "25"
		if c["SMTP_SSL"] == "true" {
			port = "465"
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 || host == "" || strings.ContainsAny(host, "/\\\r\n") {
		return ErrConfig
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return ErrFailed
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	conn.SetDeadline(deadline)
	rawConn := conn
	stop := context.AfterFunc(ctx, func() { rawConn.Close() })
	defer stop()
	secure := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if c["SMTP_SSL"] == "true" {
		encrypted := tls.Client(conn, secure)
		if encrypted.HandshakeContext(ctx) != nil {
			return ErrFailed
		}
		conn = encrypted
	}
	client, err := smtp.NewClient(conn, host)
	if err != nil {
		return ErrFailed
	}
	defer client.Close()
	if c["SMTP_SSL"] != "true" {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if client.StartTLS(secure) != nil {
				return ErrFailed
			}
		} else if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
			return ErrConfig
		}
	}
	if client.Auth(smtp.PlainAuth("", from.Address, c["SMTP_PASSWORD"], host)) != nil || client.Mail(from.Address) != nil {
		return ErrFailed
	}
	to := make([]string, 0, len(recipients))
	for _, address := range recipients {
		if client.Rcpt(address.Address) != nil {
			return ErrFailed
		}
		to = append(to, address.String())
	}
	writer, err := client.Data()
	if err != nil {
		return ErrFailed
	}
	var msg bytes.Buffer
	from.Name = value(c, "SMTP_NAME", from.Name)
	msg.WriteString("From: " + from.String() + "\r\nTo: " + strings.Join(to, ", ") + "\r\nSubject: " + mime.BEncoding.Encode("UTF-8", title) + "\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
	encoded := quotedprintable.NewWriter(&msg)
	if _, err = encoded.Write([]byte(content)); err != nil {
		return ErrUnknown
	}
	if encoded.Close() != nil {
		return ErrUnknown
	}
	if _, err = writer.Write(msg.Bytes()); err != nil {
		return ErrUnknown
	}
	if writer.Close() != nil {
		return ErrUnknown
	}
	return nil
}
