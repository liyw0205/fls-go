package bots

import (
	"strconv"
	"testing"
)

func TestLLMBaseURLNormalization(t *testing.T) {
	cases := map[string]string{
		"api.openai.com":    "https://api.openai.com/v1",
		"api.openai.com/v1": "https://api.openai.com/v1",
		"https://api.openai.com/v1/chat/completions": "https://api.openai.com/v1",
		"http://127.0.0.1:11434":                     "http://127.0.0.1:11434/v1",
		"localhost:8080/v1":                          "http://localhost:8080/v1",
		"https://example.test/compatible-mode/v1":    "https://example.test/compatible-mode/v1",
	}
	for input, want := range cases {
		got, err := normalizeLLMBaseURL(input)
		if err != nil || got != want {
			t.Fatalf("normalizeLLMBaseURL(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	for _, input := range []string{"ftp://example.test", "https://user:pass@example.test", "https://example.test?x=1", "https://example.test#x"} {
		if _, err := normalizeLLMBaseURL(input); err == nil {
			t.Fatalf("normalizeLLMBaseURL accepted %q", input)
		}
	}
}

func TestBotAdminAndCommandParsing(t *testing.T) {
	empty := Configuration{Users: []string{"7"}, Chats: []string{"10"}}
	if !isAdmin(empty, "7") || !isAdmin(empty, "8") {
		t.Fatal("empty admin list must allow every bound user")
	}
	restricted := Configuration{Users: []string{"7"}, Chats: []string{"10"}, AdminUsers: []string{"7"}}
	if !isAdmin(restricted, "7") || isAdmin(restricted, "8") || !allowed(restricted, "7", "10") || allowed(restricted, "8", "10") {
		t.Fatal("separate admin IDs must not admit ordinary users")
	}
	for input, want := range map[string][3]string{
		"/help":        {"help", "0", ""},
		"/tasks 2":     {"tasks", "2", ""},
		"/run 每日 任务":   {"run", "0", "每日 任务"},
		"/bind abcdef": {"", "0", ""},
		"/llm 查看任务":    {"llm", "0", "查看任务"},
		"自然语言":         {"", "0", ""},
	} {
		name, page, arg := parse(input, "")
		got := [3]string{name, strconv.Itoa(page), arg}
		if got != want {
			t.Fatalf("parse(%q) = %v; want %v", input, got, want)
		}
	}
}
