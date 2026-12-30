package notify

import (
	"context"
	"database/sql"
	"mime"
	"net"
	"net/mail"
	"strings"
)

// ValidationIssue names a field and a secret-free reason. It never carries the
// configured value, so a validation response cannot leak a stored secret.
type ValidationIssue struct {
	Field   string `json:"field"`
	Message string `json:"message"`
}

type ChannelValidation struct {
	ID      string            `json:"id"`
	Channel string            `json:"channel"`
	Valid   bool              `json:"valid"`
	Issues  []ValidationIssue `json:"issues"`
}

// requiredFields mirrors the browser's required-field table. It is only a
// presence check; the sender remains the final authority.
var requiredFields = map[string][]string{
	"bark":     {"BARK_PUSH"},
	"serverj":  {"PUSH_KEY"},
	"pushplus": {"PUSH_PLUS_TOKEN"},
	"telegram": {"TG_BOT_TOKEN", "TG_USER_ID"},
	"qywxbot":  {"QYWX_KEY"},
	"dingding": {"DD_BOT_TOKEN", "DD_BOT_SECRET"},
	"feishu":   {"FSKEY"},
	"smtp":     {"SMTP_SERVER", "SMTP_EMAIL", "SMTP_PASSWORD"},
	"ntfy":     {"NTFY_URL", "NTFY_TOPIC"},
	"wxpusher": {"WXPUSHER_APP_TOKEN"},
	"gotify":   {"GOTIFY_URL", "GOTIFY_TOKEN"},
	"pushdeer": {"DEER_KEY"},
	"webhook":  {"WEBHOOK_URL"},
}

// ValidateChannel checks a saved channel against the same local rules the
// sender applies, without opening a connection or decrypting anything beyond
// the channel's own secrets. Bot targets and authentication-bound channels are
// reported as unsupported because their validation needs a send-time lookup.
func (s *Service) ValidateChannel(ctx context.Context, id string) (ChannelValidation, error) {
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ChannelValidation{}, err
	}
	defer tx.Rollback()
	c, config, err := s.load(ctx, tx, id)
	if err != nil {
		return ChannelValidation{}, err
	}
	result := ChannelValidation{ID: c.ID, Channel: c.Channel, Issues: []ValidationIssue{}}
	if err := tx.Commit(); err != nil {
		return ChannelValidation{}, err
	}
	if c.AuthBound {
		result.Issues = append(result.Issues, ValidationIssue{Field: "", Message: "登录验证渠道由账户安全页配置，请在那里检查。"})
		return result, nil
	}
	if c.Channel == "bot" {
		result.Issues = append(result.Issues, ValidationIssue{Field: "", Message: "机器人通知目标需要绑定与检测，不能离线校验。"})
		return result, nil
	}
	result.Issues = append(result.Issues, ValidateConfig(c.Channel, config)...)
	result.Valid = len(result.Issues) == 0
	return result, nil
}

// ValidateConfig validates a channel type and its effective (non-secret-masked)
// configuration map. It performs no I/O and never includes values in issues.
func ValidateConfig(channel string, config map[string]string) []ValidationIssue {
	issues := []ValidationIssue{}
	d, ok := definition(channel)
	if !ok {
		return append(issues, ValidationIssue{Field: "", Message: "不支持的渠道类型"})
	}
	if channel != "bot" {
		for _, key := range requiredFields[channel] {
			if strings.TrimSpace(config[key]) == "" {
				issues = append(issues, ValidationIssue{Field: key, Message: "必填项不能为空"})
			}
		}
	}
	for _, f := range d.Fields {
		value := config[f.Key]
		if value == "" {
			continue
		}
		if !validField(f, value) {
			issues = append(issues, ValidationIssue{Field: f.Key, Message: "字段格式或长度无效"})
		}
	}
	switch channel {
	case "telegram":
		if err := (Telegram{APIBase: config["TG_API_HOST"], ChatID: config["TG_USER_ID"], BotToken: config["TG_BOT_TOKEN"]}).Validate(); err != nil {
			issues = append(issues, ValidationIssue{Field: "TG_BOT_TOKEN", Message: "Bot Token、Chat ID 或 API 地址格式无效"})
		}
	case "smtp":
		if _, err := mail.ParseAddress(config["SMTP_EMAIL"]); err != nil {
			issues = append(issues, ValidationIssue{Field: "SMTP_EMAIL", Message: "发件人邮箱格式无效"})
		}
		to := config["SMTP_TO"]
		if to == "" {
			to = config["SMTP_EMAIL"]
		}
		if addresses, err := mail.ParseAddressList(to); err != nil || len(addresses) == 0 || len(addresses) > 100 {
			issues = append(issues, ValidationIssue{Field: "SMTP_TO", Message: "收件人邮箱格式无效或数量超出限制"})
		}
		host, port, err := net.SplitHostPort(config["SMTP_SERVER"])
		if err != nil {
			host, port = config["SMTP_SERVER"], "25"
			if config["SMTP_SSL"] == "true" {
				port = "465"
			}
		}
		if host == "" || strings.ContainsAny(host, "/\\\r\n") || !validPort(port) {
			issues = append(issues, ValidationIssue{Field: "SMTP_SERVER", Message: "服务器地址或端口无效"})
		}
	case "webhook":
		urlInvalid, contentTypeInvalid := false, false
		if _, err := endpoint(config["WEBHOOK_URL"]); err != nil {
			urlInvalid = true
			issues = append(issues, ValidationIssue{Field: "WEBHOOK_URL", Message: "请求地址必须是有效的 http(s) URL"})
		}
		if typ := value(config, "WEBHOOK_CONTENT_TYPE", "application/json"); typ != "" {
			if _, _, err := mime.ParseMediaType(typ); err != nil {
				contentTypeInvalid = true
				issues = append(issues, ValidationIssue{Field: "WEBHOOK_CONTENT_TYPE", Message: "Content-Type 格式无效"})
			}
		}
		if !urlInvalid && !contentTypeInvalid {
			if _, err := buildRequest(context.Background(), channel, config, "校验标题", "校验正文"); err != nil {
				issues = append(issues, ValidationIssue{Field: "WEBHOOK_BODY", Message: "请求体、请求头或 URL 格式无效"})
			}
		}
	case "bark":
		raw := config["BARK_PUSH"]
		if !strings.Contains(raw, "://") {
			if strings.ContainsAny(raw, " \t\r\n") {
				issues = append(issues, ValidationIssue{Field: "BARK_PUSH", Message: "设备码不能包含空白字符"})
			}
		} else if _, err := endpoint(raw); err != nil {
			issues = append(issues, ValidationIssue{Field: "BARK_PUSH", Message: "地址必须是有效的 http(s) URL"})
		}
	default:
		for _, key := range []string{"QYWX_ORIGIN", "NTFY_URL", "GOTIFY_URL", "DEER_URL"} {
			if config[key] == "" {
				continue
			}
			u, err := endpoint(config[key])
			if err != nil || u.RawQuery != "" || u.ForceQuery {
				issues = append(issues, ValidationIssue{Field: key, Message: "地址必须是有效的 http(s) URL 且不带查询参数"})
			}
		}
		if _, err := buildRequest(context.Background(), channel, config, "校验标题", "校验正文"); err != nil && len(issues) == 0 {
			issues = append(issues, ValidationIssue{Field: "", Message: "配置不完整或格式无效"})
		}
	}
	// Keep one issue per field and preserve the definition-driven order.
	seen := map[string]bool{}
	deduplicated := make([]ValidationIssue, 0, len(issues))
	for _, issue := range issues {
		if issue.Field != "" && seen[issue.Field] {
			continue
		}
		if issue.Field != "" {
			seen[issue.Field] = true
		}
		deduplicated = append(deduplicated, issue)
	}
	return deduplicated
}

func validPort(port string) bool {
	n := 0
	for _, character := range port {
		if character < '0' || character > '9' || n > 65535 {
			return false
		}
		n = n*10 + int(character-'0')
	}
	return n >= 1 && n <= 65535
}
