package notify

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

type Field struct {
	Key       string   `json:"key"`
	Label     string   `json:"label"`
	Sensitive bool     `json:"sensitive"`
	Kind      string   `json:"kind"`
	Options   []string `json:"options"`
	Multiline bool     `json:"multiline"`
	MaxLength int      `json:"max_length"`
}
type Definition struct {
	ID     string  `json:"id"`
	Name   string  `json:"name"`
	Fields []Field `json:"fields"`
}

func fields(pairs ...string) []Field {
	result := make([]Field, 0, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		f := Field{Key: pairs[i], Label: pairs[i+1], Sensitive: true, Kind: "secret", Options: []string{}, MaxLength: 4096}
		switch f.Key {
		case "BARK_GROUP", "BARK_SOUND", "SMTP_NAME", "WEBHOOK_CONTENT_TYPE":
			f.Sensitive, f.Kind = false, "text"
		case "PUSH_PLUS_TEMPLATE":
			f.Sensitive, f.Kind, f.Options = false, "select", []string{"html", "markdown", "txt"}
		case "SMTP_SSL":
			f.Sensitive, f.Kind, f.Options = false, "boolean", []string{"true", "false"}
		case "NTFY_PRIORITY":
			f.Sensitive, f.Kind, f.Options = false, "select", []string{"1", "2", "3", "4", "5"}
		case "GOTIFY_PRIORITY":
			f.Sensitive, f.Kind = false, "integer"
		case "WEBHOOK_METHOD":
			f.Sensitive, f.Kind, f.Options = false, "select", []string{"POST", "GET", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS"}
		case "WEBHOOK_HEADERS", "WEBHOOK_BODY":
			f.Multiline, f.MaxLength = true, 16384
		}
		if !f.Sensitive {
			f.MaxLength = 500
		}
		result = append(result, f)
	}
	return result
}

func Schema() []Definition {
	return []Definition{
		{"bark", "Bark", fields("BARK_PUSH", "地址或设备码", "BARK_GROUP", "分组", "BARK_SOUND", "声音", "BARK_URL", "跳转地址")},
		{"serverj", "Server 酱", fields("PUSH_KEY", "SendKey")},
		{"pushplus", "PushPlus", fields("PUSH_PLUS_TOKEN", "Token", "PUSH_PLUS_USER", "群组编码", "PUSH_PLUS_TEMPLATE", "模板")},
		{"telegram", "Telegram", fields("TG_BOT_TOKEN", "Bot Token", "TG_USER_ID", "Chat ID", "TG_API_HOST", "API 地址")},
		{"qywxbot", "企业微信", fields("QYWX_KEY", "机器人 Key", "QYWX_ORIGIN", "API 地址")},
		{"dingding", "钉钉", fields("DD_BOT_TOKEN", "Access Token", "DD_BOT_SECRET", "签名 Secret")},
		{"feishu", "飞书", fields("FSKEY", "Webhook Key", "FSSECRET", "签名 Secret")},
		{"smtp", "SMTP", fields("SMTP_SERVER", "服务器", "SMTP_SSL", "SSL", "SMTP_EMAIL", "邮箱", "SMTP_PASSWORD", "密码或授权码", "SMTP_NAME", "发件人名称", "SMTP_TO", "收件人")},
		{"ntfy", "Ntfy", fields("NTFY_URL", "服务地址", "NTFY_TOPIC", "Topic", "NTFY_PRIORITY", "优先级", "NTFY_TOKEN", "Token")},
		{"wxpusher", "WxPusher", fields("WXPUSHER_APP_TOKEN", "App Token", "WXPUSHER_TOPIC_IDS", "Topic IDs", "WXPUSHER_UIDS", "UIDs")},
		{"gotify", "Gotify", fields("GOTIFY_URL", "服务地址", "GOTIFY_TOKEN", "应用 Token", "GOTIFY_PRIORITY", "优先级")},
		{"pushdeer", "PushDeer", fields("DEER_KEY", "Key", "DEER_URL", "服务地址")},
		{"webhook", "Webhook", fields("WEBHOOK_URL", "请求地址", "WEBHOOK_METHOD", "请求方法", "WEBHOOK_CONTENT_TYPE", "Content-Type", "WEBHOOK_HEADERS", "请求头", "WEBHOOK_BODY", "请求体")},
		{"bot", "Bot 通知目标", []Field{
			{Key: "BOT_KIND", Label: "适配器", Kind: "select", Options: []string{"telegram", "qq", "onebot-v11"}, MaxLength: 20},
			{Key: "BOT_BINDING_ID", Label: "身份绑定", Kind: "text", Options: []string{}, MaxLength: 40},
			{Key: "BOT_REVISION", Label: "Bot 配置修订", Kind: "integer", Options: []string{}, MaxLength: 19},
		}},
	}
}

func definition(id string) (Definition, bool) {
	for _, d := range Schema() {
		if d.ID == id {
			return d, true
		}
	}
	return Definition{}, false
}

func validText(value string, max int, multiline bool) bool {
	return utf8.ValidString(value) && len(value) <= max && !strings.ContainsFunc(value, func(r rune) bool {
		return unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\r' || r == '\t'))
	})
}

func validField(f Field, value string) bool {
	if !validText(value, f.MaxLength, f.Multiline) {
		return false
	}
	if value == "" {
		return true
	}
	if len(f.Options) > 0 {
		for _, option := range f.Options {
			if value == option {
				return true
			}
		}
		return false
	}
	if f.Kind == "integer" {
		n, err := strconv.ParseInt(value, 10, 32)
		return err == nil && n >= 0
	}
	return true
}
