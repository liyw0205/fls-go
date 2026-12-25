package bots

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/notify"
	"fls-go/internal/store"
)

var (
	ErrLLMInvalid       = errors.New("invalid LLM configuration")
	ErrLLMUnavailable   = errors.New("LLM service unavailable")
	ErrLLMNotConfigured = errors.New("LLM is not configured")
)

type LLMSettings struct {
	Revision   int64  `json:"revision"`
	BaseURL    string `json:"base_url"`
	Model      string `json:"model"`
	KeySet     bool   `json:"key_set"`
	Configured bool   `json:"configured"`
	Persona    string `json:"persona"`
}

const llmPersonaKey = "bot_llm_persona"

func (s *LLMService) readPersona(ctx context.Context) string {
	var raw string
	if err := s.db.DB.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE singleton=1").Scan(&raw); err != nil {
		return ""
	}
	var all map[string]any
	if json.Unmarshal([]byte(raw), &all) != nil {
		return ""
	}
	if v, ok := all[llmPersonaKey].(string); ok {
		return v
	}
	return ""
}

func (s *LLMService) writePersona(ctx context.Context, tx *sql.Tx, persona string) error {
	var rev int64
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&rev, &raw); err != nil {
		return err
	}
	all := map[string]any{}
	_ = json.Unmarshal([]byte(raw), &all)
	all[llmPersonaKey] = persona
	data, err := json.Marshal(all)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE settings SET value_json=?, revision=? WHERE singleton=1", string(data), rev+1)
	return err
}

type LLMSettingsInput struct {
	Revision int64        `json:"revision"`
	BaseURL  string       `json:"base_url"`
	Model    string       `json:"model"`
	APIKey   notify.Patch `json:"api_key"`
	Persona  *string      `json:"persona"`
}

type LLMService struct {
	db     *store.Store
	client *http.Client
}

func NewLLMService(database *store.Store) *LLMService {
	return &LLMService{db: database, client: &http.Client{Timeout: 70 * time.Second}}
}

// normalizeLLMBaseURL accepts a bare domain or a domain with a path such as
// /v1. A bare domain means the common OpenAI-compatible /v1 base.
func normalizeLLMBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > 2048 || !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		return "", ErrLLMInvalid
	}
	if !strings.Contains(raw, "://") {
		scheme := "https"
		hostPart := strings.SplitN(raw, "/", 2)[0]
		host := hostPart
		if parsedHost, _, splitErr := net.SplitHostPort(hostPart); splitErr == nil {
			host = parsedHost
		}
		host = strings.Trim(host, "[]")
		if strings.EqualFold(host, "localhost") {
			scheme = "http"
		} else if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsPrivate()) {
			scheme = "http"
		}
		raw = scheme + "://" + raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", ErrLLMInvalid
	}
	path := strings.TrimRight(parsed.Path, "/")
	for _, suffix := range []string{"/chat/completions", "/models"} {
		if strings.HasSuffix(path, suffix) {
			path = strings.TrimSuffix(path, suffix)
			path = strings.TrimRight(path, "/")
		}
	}
	if path == "" {
		path = "/v1"
	}
	parsed.Path, parsed.RawPath = path, ""
	return parsed.String(), nil
}

func validLLMModel(value string) bool {
	return len(value) <= 300 && utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool { return r < 32 || r == 127 })
}

func validLLMKey(value string) bool {
	return len(value) >= 1 && len(value) <= 8192 && utf8.ValidString(value) && !strings.ContainsFunc(value, func(r rune) bool { return r < 33 || r > 126 })
}

func (s *LLMService) load(ctx context.Context) (LLMSettings, string, error) {
	settings := LLMSettings{}
	var raw string
	var cipher []byte
	if err := s.db.DB.QueryRowContext(ctx, "SELECT revision,base_url,model,api_key_cipher FROM bot_llm WHERE id=1").Scan(&settings.Revision, &raw, &settings.Model, &cipher); err != nil {
		return settings, "", err
	}
	// Older rows may store an unnormalized value if the schema was edited by hand.
	normalized, err := normalizeLLMBaseURL(raw)
	if err != nil {
		return settings, "", ErrLLMInvalid
	}
	settings.BaseURL = normalized
	key := ""
	if len(cipher) > 0 {
		plain, err := s.db.OpenSecret("bot_llm", "settings", "api_key", cipher)
		if err != nil {
			return settings, "", err
		}
		key = string(plain)
	}
	settings.KeySet = key != ""
	settings.Configured = settings.BaseURL != "" && settings.Model != ""
	settings.Persona = s.readPersona(ctx)
	return settings, key, nil
}

func (s *LLMService) Read(ctx context.Context) (LLMSettings, error) {
	settings, _, err := s.load(ctx)
	return settings, err
}

func (s *LLMService) Write(ctx context.Context, input LLMSettingsInput) (LLMSettings, error) {
	if input.Revision < 1 || input.Revision > 1<<62 {
		return LLMSettings{}, ErrLLMInvalid
	}
	base, err := normalizeLLMBaseURL(input.BaseURL)
	if err != nil {
		return LLMSettings{}, err
	}
	model := strings.TrimSpace(input.Model)
	if !validLLMModel(model) {
		return LLMSettings{}, ErrLLMInvalid
	}
	patch := input.APIKey
	if input.Persona != nil && (utf8.RuneCountInString(*input.Persona) > 4000 || strings.ContainsRune(*input.Persona, 0)) {
		return LLMSettings{}, ErrLLMInvalid
	}
	if patch.Mode != "keep" && patch.Mode != "clear" && patch.Mode != "replace" || patch.Mode == "replace" && (patch.Value == nil || !validLLMKey(strings.TrimSpace(*patch.Value))) || patch.Mode != "replace" && patch.Value != nil {
		return LLMSettings{}, ErrLLMInvalid
	}
	tx, err := s.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return LLMSettings{}, err
	}
	defer tx.Rollback()
	var revision int64
	var raw string
	var cipher []byte
	if err = tx.QueryRowContext(ctx, "SELECT revision,base_url,api_key_cipher FROM bot_llm WHERE id=1").Scan(&revision, &raw, &cipher); err != nil {
		return LLMSettings{}, err
	}
	if revision != input.Revision {
		return LLMSettings{}, operationsStale()
	}
	key := ""
	if len(cipher) > 0 {
		plain, openErr := s.db.OpenSecret("bot_llm", "settings", "api_key", cipher)
		if openErr != nil {
			return LLMSettings{}, openErr
		}
		key = string(plain)
	}
	if patch.Mode == "clear" {
		key = ""
	}
	if patch.Mode == "replace" {
		key = strings.TrimSpace(*patch.Value)
	}
	var nextCipher []byte
	if key != "" {
		nextCipher, err = s.db.SealSecret("bot_llm", "settings", "api_key", []byte(key))
		if err != nil {
			return LLMSettings{}, err
		}
	}
	result, err := tx.ExecContext(ctx, "UPDATE bot_llm SET revision=revision+1,base_url=?,model=?,api_key_cipher=?,updated_at=? WHERE id=1 AND revision=?", base, model, nextCipher, time.Now().UTC().Format(time.RFC3339Nano), revision)
	if err != nil {
		return LLMSettings{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return LLMSettings{}, err
	}
	if count != 1 {
		return LLMSettings{}, operationsStale()
	}
	if input.Persona != nil {
		if err = s.writePersona(ctx, tx, strings.TrimSpace(*input.Persona)); err != nil {
			return LLMSettings{}, err
		}
	}
	if err = tx.Commit(); err != nil {
		return LLMSettings{}, err
	}
	return s.Read(ctx)
}

func (s *LLMService) Models(ctx context.Context, rawBase, apiKey string) ([]string, error) {
	base, err := normalizeLLMBaseURL(rawBase)
	if err != nil {
		return nil, err
	}
	if base == "" {
		return nil, ErrLLMInvalid
	}
	key := strings.TrimSpace(apiKey)
	if key == "" {
		_, stored, loadErr := s.load(ctx)
		if loadErr != nil {
			return nil, loadErr
		}
		key = stored
	}
	requestContext, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodGet, base+"/models", nil)
	if err != nil {
		return nil, ErrLLMInvalid
	}
	request.Header.Set("Accept", "application/json")
	if key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return nil, ErrLLMUnavailable
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 2<<20))
	if err != nil || response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, ErrLLMUnavailable
	}
	var parsed struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &parsed) != nil {
		return nil, ErrLLMUnavailable
	}
	seen := map[string]bool{}
	models := make([]string, 0, len(parsed.Data))
	for _, item := range parsed.Data {
		id := strings.TrimSpace(item.ID)
		if id == "" || len(id) > 300 || !validLLMModel(id) || seen[id] {
			continue
		}
		seen[id] = true
		models = append(models, id)
	}
	sort.Strings(models)
	if len(models) > 1000 {
		models = models[:1000]
	}
	return models, nil
}

type LLMToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type LLMTool struct {
	Type     string          `json:"type"`
	Function LLMToolFunction `json:"function"`
}

type LLMToolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type LLMToolCall struct {
	ID       string              `json:"id"`
	Type     string              `json:"type"`
	Function LLMToolCallFunction `json:"function"`
}

type LLMMessage struct {
	Role       string        `json:"role"`
	Content    any           `json:"content"`
	ToolCalls  []LLMToolCall `json:"tool_calls,omitempty"`
	ToolCallID string        `json:"tool_call_id,omitempty"`
	Name       string        `json:"name,omitempty"`
}

func (s *LLMService) Complete(ctx context.Context, messages []LLMMessage, tools []LLMTool) (LLMMessage, error) {
	settings, key, err := s.load(ctx)
	if err != nil {
		return LLMMessage{}, err
	}
	if !settings.Configured {
		return LLMMessage{}, ErrLLMNotConfigured
	}
	requestBody := map[string]any{
		"model":       settings.Model,
		"messages":    messages,
		"temperature": 0.2,
	}
	if len(tools) > 0 {
		requestBody["tools"] = tools
		requestBody["tool_choice"] = "auto"
	}
	encoded, err := json.Marshal(requestBody)
	if err != nil {
		return LLMMessage{}, ErrLLMInvalid
	}
	requestContext, cancel := context.WithTimeout(ctx, 70*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodPost, settings.BaseURL+"/chat/completions", bytes.NewReader(encoded))
	if err != nil {
		return LLMMessage{}, ErrLLMInvalid
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return LLMMessage{}, ErrLLMUnavailable
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	if err != nil {
		return LLMMessage{}, ErrLLMUnavailable
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return LLMMessage{}, ErrLLMUnavailable
	}
	var parsed struct {
		Choices []struct {
			Message LLMMessage `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(body, &parsed) != nil || len(parsed.Choices) == 0 {
		return LLMMessage{}, ErrLLMUnavailable
	}
	message := parsed.Choices[0].Message
	if message.Role == "" {
		message.Role = "assistant"
	}
	return message, nil
}

func operationsStale() error { return ErrLLMStale }

var ErrLLMStale = errors.New("LLM configuration revision changed")
