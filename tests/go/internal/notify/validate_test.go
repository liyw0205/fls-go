package notify

import (
	"context"
	"strings"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func TestValidateConfigReportsRequiredFieldsWithoutValues(t *testing.T) {
	for _, channel := range []string{"webhook", "telegram", "dingding", "smtp", "ntfy"} {
		config := map[string]string{"WEBHOOK_URL": "http://127.0.0.1/secret-path?token=abc"}
		if channel == "webhook" {
			// Valid URL but an invalid body: the value must still never leak.
			config = map[string]string{"WEBHOOK_URL": "http://127.0.0.1/secret-path?token=abc", "WEBHOOK_BODY": "{bad"}
		}
		issues := ValidateConfig(channel, config)
		if len(issues) == 0 {
			t.Fatalf("%s accepted empty configuration", channel)
		}
		for _, issue := range issues {
			if issue.Field == "" || issue.Message == "" {
				t.Fatalf("%s produced an empty issue: %+v", channel, issue)
			}
			text := issue.Field + " " + issue.Message
			if strings.Contains(text, "secret-path") || strings.Contains(text, "token=abc") {
				t.Fatalf("%s leaked configuration value: %s", channel, text)
			}
		}
	}
}

func TestValidateConfigAcceptsCompleteChannels(t *testing.T) {
	cases := map[string]map[string]string{
		"webhook":  {"WEBHOOK_URL": "https://example.test/hook", "WEBHOOK_CONTENT_TYPE": "application/json", "WEBHOOK_BODY": `{"title":"$title","content":"$content"}`},
		"telegram": {"TG_BOT_TOKEN": "123456789:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "TG_USER_ID": "12345"},
		"dingding": {"DD_BOT_TOKEN": "token", "DD_BOT_SECRET": "secret"},
		"feishu":   {"FSKEY": "key", "FSSECRET": "secret"},
		"smtp":     {"SMTP_SERVER": "smtp.example.test:587", "SMTP_EMAIL": "sender@example.test", "SMTP_PASSWORD": "secret", "SMTP_TO": "a@example.test,b@example.test"},
		"ntfy":     {"NTFY_URL": "https://ntfy.example.test", "NTFY_TOPIC": "alerts"},
		"bark":     {"BARK_PUSH": "device-key"},
		"gotify":   {"GOTIFY_URL": "https://gotify.example.test", "GOTIFY_TOKEN": "token"},
		"wxpusher": {"WXPUSHER_APP_TOKEN": "app", "WXPUSHER_TOPIC_IDS": "1;2"},
		"serverj":  {"PUSH_KEY": "sctp123tkey"},
		"pushplus": {"PUSH_PLUS_TOKEN": "token"},
		"qywxbot":  {"QYWX_KEY": "key"},
		"pushdeer": {"DEER_KEY": "key"},
	}
	for channel, config := range cases {
		if issues := ValidateConfig(channel, config); len(issues) != 0 {
			t.Fatalf("%s unexpectedly invalid: %+v", channel, issues)
		}
	}
}

func TestValidateConfigRejectsMalformedFields(t *testing.T) {
	for _, row := range []struct {
		channel string
		config  map[string]string
		field   string
	}{
		{"webhook", map[string]string{"WEBHOOK_URL": "ftp://example.test/hook"}, "WEBHOOK_URL"},
		{"webhook", map[string]string{"WEBHOOK_URL": "https://example.test/hook", "WEBHOOK_BODY": "{bad json", "WEBHOOK_CONTENT_TYPE": "application/json"}, "WEBHOOK_BODY"},
		{"webhook", map[string]string{"WEBHOOK_URL": "https://example.test/hook", "WEBHOOK_HEADERS": "Host: evil.test"}, "WEBHOOK_BODY"},
		{"telegram", map[string]string{"TG_BOT_TOKEN": "bad", "TG_USER_ID": "123"}, "TG_BOT_TOKEN"},
		{"smtp", map[string]string{"SMTP_SERVER": "smtp.test:99999", "SMTP_EMAIL": "sender@example.test", "SMTP_PASSWORD": "x"}, "SMTP_SERVER"},
		{"gotify", map[string]string{"GOTIFY_URL": "https://gotify.example.test?x=1", "GOTIFY_TOKEN": "t"}, "GOTIFY_URL"},
		{"wxpusher", map[string]string{"WXPUSHER_APP_TOKEN": "app"}, ""},
	} {
		issues := ValidateConfig(row.channel, row.config)
		if len(issues) == 0 {
			t.Fatalf("%s accepted malformed config %v", row.channel, row.config)
		}
		if row.field != "" {
			found := false
			for _, issue := range issues {
				found = found || issue.Field == row.field
			}
			if !found {
				t.Fatalf("%s missing field %s: %+v", row.channel, row.field, issues)
			}
		}
	}
	if issues := ValidateConfig("unknown", map[string]string{}); len(issues) != 1 || issues[0].Message == "" {
		t.Fatalf("unknown channel: %+v", issues)
	}
}

func TestValidateChannelLoadsSecretsAndRejectsUnsupported(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	service := New(database, operations.New(database))
	value := "http://127.0.0.1/hook?private=secret"
	created, err := service.Write(ctx, notifyRequest(1), "", 0, Input{
		Name: "Hook", Channel: "webhook", Enabled: true, LogMode: "full",
		Fields: map[string]Patch{"WEBHOOK_URL": {Mode: "replace", Value: &value}},
	})
	if err != nil {
		t.Fatal(err)
	}
	channelID := *created.ResourceID
	result, err := service.ValidateChannel(ctx, channelID)
	if err != nil || !result.Valid || result.ID != channelID || result.Channel != "webhook" || len(result.Issues) != 0 {
		t.Fatalf("valid saved channel rejected: %+v %v", result, err)
	}
	if strings.Contains(result.ID+result.Channel, "secret") {
		t.Fatal("validation echoed configuration")
	}
	if _, err := service.ValidateChannel(ctx, "notify_missing"); err == nil {
		t.Fatal("missing channel accepted")
	}
	// A saved disabled channel is still validated; validation never sends.
	value = "not a url"
	_, err = service.Write(ctx, notifyRequest(2), channelID, 1, Input{
		Name: "Hook", Channel: "webhook", Enabled: false, LogMode: "full",
		Fields: map[string]Patch{"WEBHOOK_URL": {Mode: "replace", Value: &value}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err = service.ValidateChannel(ctx, channelID)
	if err != nil || result.Valid || len(result.Issues) != 1 || result.Issues[0].Field != "WEBHOOK_URL" {
		t.Fatalf("broken channel not reported: %+v %v", result, err)
	}
}
