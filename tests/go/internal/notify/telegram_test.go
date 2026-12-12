package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testBot = "12345:synthetic_test_bot_token_123456"

func TestTelegramProtocolAndDeliveryEvidence(t *testing.T) {
	for _, row := range []struct {
		name, body string
		status     int
		want       error
	}{
		{"accepted", `{"ok":true,"result":{"message_id":7}}`, 200, nil},
		{"rejected", `{"ok":false,"description":"secret-provider-detail"}`, 400, ErrFailed},
		{"not-json", `<html>secret-provider-detail</html>`, 200, ErrUnknown},
		{"missing-evidence", `{"ok":true}`, 200, ErrUnknown},
		{"missing-ok", `{"result":{"message_id":7}}`, 200, ErrUnknown},
		{"wrong-status", `{"ok":true,"result":{"message_id":7}}`, 500, ErrUnknown},
		{"oversized", strings.Repeat("x", 16*1024+1), 200, ErrUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/bot"+testBot+"/sendMessage" || r.Header.Get("Content-Type") != "application/json" {
					t.Error("wrong protocol")
				}
				var body map[string]string
				if json.NewDecoder(r.Body).Decode(&body) != nil || body["chat_id"] != "-12345" || body["text"] != "synthetic code 123456" || len(body) != 2 {
					t.Error("wrong payload")
				}
				w.WriteHeader(row.status)
				w.Write([]byte(row.body))
			}))
			defer server.Close()
			err := NewTelegramSender().Send(context.Background(), Telegram{server.URL, "-12345", testBot}, "synthetic code 123456")
			if !errors.Is(err, row.want) {
				t.Fatal(err, row.want)
			}
			if err != nil && (strings.Contains(err.Error(), testBot) || strings.Contains(err.Error(), "secret-provider-detail") || strings.Contains(err.Error(), server.URL)) {
				t.Fatal("secret in diagnostic")
			}
		})
	}
}

func TestTelegramRejectsUnsafeConfiguration(t *testing.T) {
	for _, base := range []string{"http://example.test", "http://localhost", "https://user:pass@example.test", "https://example.test/path", "https://example.test?secret=1", "https://example.test#secret", "file:///tmp/test", "https://example.test:99999", "http://127.0.0.1:0"} {
		if (Telegram{base, "123", testBot}).Validate() == nil {
			t.Fatal("unsafe endpoint accepted", base)
		}
	}
	for _, c := range []Telegram{{"", "123", "bad/token"}, {"", "bad\nchat", testBot}} {
		if c.Validate() == nil {
			t.Fatal("invalid channel accepted")
		}
	}
	if (Telegram{"", "@test_channel", testBot}).Validate() != nil {
		t.Fatal("default endpoint rejected")
	}
}

func TestTelegramNoRedirectRetryOrProxyAndCancellation(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "/secret-leak")
		w.WriteHeader(307)
	}))
	defer server.Close()
	s := NewTelegramSender()
	if s.client.Transport.(*http.Transport).Proxy != nil {
		t.Fatal("environment proxy enabled")
	}
	if err := s.Send(context.Background(), Telegram{server.URL, "123", testBot}, "test"); !errors.Is(err, ErrUnknown) || calls.Load() != 1 {
		t.Fatal("redirect or retry", calls.Load(), err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Send(ctx, Telegram{server.URL, "123", testBot}, "test"); !errors.Is(err, ErrUnknown) || calls.Load() != 1 {
		t.Fatal("cancelled send", err)
	}
	delayed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(100 * time.Millisecond):
		}
	}))
	defer delayed.Close()
	ctx, cancel = context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := s.Send(ctx, Telegram{delayed.URL, "123", testBot}, "test"); !errors.Is(err, ErrUnknown) {
		t.Fatal("timeout became success", err)
	}
}
