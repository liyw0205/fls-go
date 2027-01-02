package onlinescripts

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
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
	"fls-go/internal/serviceproxy"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

const (
	RefreshKind      = "scripts.online_refresh"
	InstallKind      = "scripts.online_install"
	defaultSourceID  = "default"
	defaultSourceURL = "https://cdn.jsdelivr.net/gh/liyw0205/fls-scripts@main/index.json"
	maxSourceBytes   = 4 << 20
	maxSourceItems   = 1000
	// uncategorizedFilter 是「未分类」chip 传给 category 的查询值。
	uncategorizedFilter = "未分类"
	// maxCategoryRunes 与脚本源 README 约定的分类长度一致，超长视为源数据异常。
	maxCategoryRunes = 40
)

var (
	ErrInvalid      = errors.New("invalid online script request")
	ErrBusy         = errors.New("online script source refresh is already active")
	ErrCorrupt      = errors.New("online script source data is corrupt")
	sourceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)
	envName         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,199}$`)
)

type Service struct {
	db            *store.Store
	proxyMgr      *serviceproxy.Manager
	client        *http.Client
	installClient *http.Client
	runtimeRoot   string
	scriptsRoot   *os.Root
	logRoot       *os.Root
}

func (s *Service) Close() error {
	var err error
	if s.scriptsRoot != nil {
		err = errors.Join(err, s.scriptsRoot.Close())
		s.scriptsRoot = nil
	}
	if s.logRoot != nil {
		err = errors.Join(err, s.logRoot.Close())
		s.logRoot = nil
	}
	return err
}

func New(database *store.Store, client *http.Client) (*Service, error) {
	if database == nil || database.DB == nil {
		return nil, operations.ErrInvalid
	}
	if client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		client = &http.Client{Timeout: 15 * time.Second, Transport: transport}
	}
	if client.Timeout <= 0 || client.Timeout > 60*time.Second {
		return nil, operations.ErrInvalid
	}
	clientCopy := *client
	previousRedirect := client.CheckRedirect
	clientCopy.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) >= 3 || request.URL.Scheme != "https" || len(via) > 0 && !strings.EqualFold(request.URL.Host, via[0].URL.Host) {
			return http.ErrUseLastResponse
		}
		if previousRedirect != nil {
			return previousRedirect(request, via)
		}
		return nil
	}
	installClient := clientCopy
	installClient.Timeout = 60 * time.Second
	return &Service{db: database, client: &clientCopy, installClient: &installClient}, nil
}

func (s *Service) EnsureDefault(ctx context.Context) error {
	version := digest(nil)
	_, err := s.db.DB.ExecContext(ctx, `INSERT INTO online_sources(id,url,version,cache_json,sync_result_json,created_at,updated_at)
VALUES(?,?,?,'{}','{}',?,?) ON CONFLICT(id) DO NOTHING`, defaultSourceID, defaultSourceURL, version, time.Now().UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
	return err
}

func (s *Service) List(ctx context.Context, page, pageSize int, query, category string) (Catalog, error) {
	if page < 1 || page > 1000000 || pageSize < 1 || pageSize > 100 || !validFilterText(query) || !validFilterText(category) {
		return Catalog{}, ErrInvalid
	}
	var source Source
	var cache, syncResult, synced sql.NullString
	err := s.db.DB.QueryRowContext(ctx, `SELECT id,url,version,cache_json,sync_result_json,last_synced_at FROM online_sources WHERE id=?`, defaultSourceID).
		Scan(&source.ID, &source.URL, &source.Version, &cache, &syncResult, &synced)
	if errors.Is(err, sql.ErrNoRows) {
		return Catalog{}, operations.ErrNotFound
	}
	if err != nil {
		return Catalog{}, err
	}
	if !validDigest(source.Version) || validateSourceURL(source.URL) != nil || !cache.Valid || !syncResult.Valid {
		return Catalog{}, ErrCorrupt
	}
	var envelope struct {
		Items []sourceItem `json:"items"`
	}
	if err := json.Unmarshal([]byte(cache.String), &envelope); err != nil || envelope.Items == nil && cache.String != `{}` || len(envelope.Items) > maxSourceItems {
		return Catalog{}, ErrCorrupt
	}
	versions := make(map[string]string, len(envelope.Items))
	versionRows, err := s.db.DB.QueryContext(ctx, "SELECT id,version FROM online_scripts WHERE source_id=?", source.ID)
	if err != nil {
		return Catalog{}, err
	}
	for versionRows.Next() {
		var id, version string
		if err := versionRows.Scan(&id, &version); err != nil {
			versionRows.Close()
			return Catalog{}, err
		}
		if !validDigest(version) {
			versionRows.Close()
			return Catalog{}, ErrCorrupt
		}
		versions[id] = version
	}
	if err := errors.Join(versionRows.Err(), versionRows.Close()); err != nil {
		return Catalog{}, err
	}
	source.Presets = PresetSources()
	var state struct {
		Status  string `json:"status"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(syncResult.String), &state) != nil || len(state.Message) > 200 || state.Status != "" && state.Status != "succeeded" && state.Status != "failed" && state.Status != "cancelled" {
		return Catalog{}, ErrCorrupt
	}
	source.SyncStatus, source.SyncMessage = state.Status, state.Message
	if synced.Valid {
		value, err := time.Parse(time.RFC3339Nano, synced.String)
		if err != nil {
			return Catalog{}, ErrCorrupt
		}
		source.LastSyncedAt = &value
	}
	items := make([]Script, 0, len(envelope.Items))
	needle := strings.ToLower(query)
	// 分类计数只跟随搜索词收窄，不受当前选中的分类影响，这样切换分类时
	// 其他 chip 的数量和存在性保持稳定。
	counts := make(map[string]int, len(envelope.Items))
	wanted := strings.ToLower(strings.TrimSpace(category))
	for _, item := range envelope.Items {
		if !validSourceItem(item) {
			return Catalog{}, ErrCorrupt
		}
		item.Version = versions[item.ID]
		if !validDigest(item.Version) {
			return Catalog{}, ErrCorrupt
		}
		if needle != "" && !strings.Contains(strings.ToLower(item.Name), needle) && !strings.Contains(strings.ToLower(item.ID), needle) && !strings.Contains(strings.ToLower(item.Category), needle) {
			continue
		}
		counts[item.Category]++
		if matchesCategory(item.Category, wanted) {
			items = append(items, item.public())
		}
	}
	categories := make([]ScriptCategory, 0, len(counts))
	for name, count := range counts {
		categories = append(categories, ScriptCategory{Name: name, Count: count})
	}
	sort.Slice(categories, func(i, j int) bool {
		if (categories[i].Name == "") != (categories[j].Name == "") {
			return categories[j].Name == ""
		}
		return categories[i].Name < categories[j].Name
	})
	result := Catalog{Source: source, Page: page, PageSize: pageSize, Total: len(items), Items: make([]Script, 0), Categories: categories}
	start := (page - 1) * pageSize
	if start < len(items) {
		end := start + pageSize
		if end > len(items) {
			end = len(items)
		}
		result.Items = items[start:end]
	}
	return result, nil
}

// validFilterText 用于 q 与 category 两个查询参数：允许中文，拒绝控制字符与超长值。
func validFilterText(value string) bool {
	return len(value) <= 200 && utf8.ValidString(value) && !strings.ContainsAny(value, "\x00\r\n\t")
}

// matchesCategory 精确匹配分类名（大小写不敏感，不做前缀）；空值表示不按分类过滤。
// 「未分类」/none 命中源里没有给出分类的脚本，同时保留同名真实分类可被匹配。
func matchesCategory(have, want string) bool {
	if want == "" {
		return true
	}
	if have == "" && (want == uncategorizedFilter || want == "none") {
		return true
	}
	return strings.EqualFold(have, want)
}

func (s *Service) Submit(ctx context.Context, queue *jobs.Service, request operations.Request) (jobs.Submission, error) {
	if queue == nil {
		return jobs.Submission{}, ErrInvalid
	}
	options, _ := json.Marshal(map[string]string{"source_id": defaultSourceID})
	request.Intent = operations.Intent{Kind: RefreshKind, ResourceType: "online_source", Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		var sourceURL string
		if err := tx.QueryRowContext(ctx, "SELECT url FROM online_sources WHERE id=?", defaultSourceID).Scan(&sourceURL); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil, operations.ErrNotFound
			}
			return nil, nil, err
		}
		if validateSourceURL(sourceURL) != nil {
			return nil, nil, ErrCorrupt
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE kind=? AND resource_id=? AND status IN ('queued','running'))`, RefreshKind, defaultSourceID).Scan(&active); err != nil {
			return nil, nil, err
		}
		if active {
			return nil, nil, ErrBusy
		}
		sourceID := defaultSourceID
		return options, &sourceID, nil
	})
}

func (s *Service) ImportTasks(ctx context.Context, taskService *tasks.Service, request operations.Request, scriptID, version string, indexes []int, enabled bool) (operations.Receipt, error) {
	if taskService == nil || !sourceIDPattern.MatchString(scriptID) || !validDigest(version) || len(indexes) == 0 || len(indexes) > 100 {
		return operations.Receipt{}, ErrInvalid
	}
	var metadata, taskJSON string
	err := s.db.DB.QueryRowContext(ctx, "SELECT cache_json,tasks_json FROM online_scripts WHERE id=?", scriptID).Scan(&metadata, &taskJSON)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return operations.Receipt{}, err
	}
	return taskService.ImportOnline(ctx, request, scriptID, version, []byte(metadata), []byte(taskJSON), indexes, enabled)
}

func (s *Service) Handler(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	var input struct {
		SourceID string `json:"source_id"`
	}
	if job.Kind != RefreshKind || job.ResourceType != "online_source" || job.ResourceID == nil || *job.ResourceID != defaultSourceID || json.Unmarshal(job.Input, &input) != nil || input.SourceID != defaultSourceID {
		return operations.Change{State: "failed", Code: "invalid_source_refresh", Message: "在线脚本刷新任务无效"}, nil
	}
	var sourceURL string
	if err := s.db.DB.QueryRowContext(ctx, "SELECT url FROM online_sources WHERE id=?", input.SourceID).Scan(&sourceURL); err != nil {
		return operations.Change{}, err
	}
	if err := progressJSON(progress, map[string]any{"phase": "fetching", "completed": 0, "total": 1}); err != nil {
		return operations.Change{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, sourceURL, nil)
	if err != nil {
		return s.failedRefresh(ctx, input.SourceID, "Catalog source configuration is invalid")
	}
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "FLS-Go/online-scripts")
	response, warning, err := s.doRequest(s.client, request)
	if warning != "" {
		if err := progressJSON(progress, map[string]any{"phase": "fetching", "warning": warning}); err != nil {
			return operations.Change{}, err
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return s.recordRefreshState(ctx, input.SourceID, "cancelled", "Online script refresh cancelled", "cancelled")
		}
		return s.failedRefresh(ctx, input.SourceID, "Catalog could not be fetched")
	}
	defer response.Body.Close()
	if response.ContentLength > maxSourceBytes {
		return s.failedRefresh(ctx, input.SourceID, "Catalog response exceeds the size limit")
	}
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxSourceBytes+1))
	if err != nil || len(payload) > maxSourceBytes || response.StatusCode < 200 || response.StatusCode >= 300 {
		if ctx.Err() != nil {
			return s.recordRefreshState(ctx, input.SourceID, "cancelled", "Online script refresh cancelled", "cancelled")
		}
		return s.failedRefresh(ctx, input.SourceID, "Catalog could not be fetched")
	}
	items, err := decodeIndex(payload)
	if err != nil {
		return s.failedRefresh(ctx, input.SourceID, "Catalog response could not be validated")
	}
	if err := progressJSON(progress, map[string]any{"phase": "publishing", "completed": len(items), "total": len(items)}); err != nil {
		return operations.Change{}, err
	}
	if err := s.publish(ctx, input.SourceID, sourceURL, payload, items, warning); err != nil {
		return operations.Change{}, err
	}
	version := digest(payload)
	result, _ := json.Marshal(map[string]any{"source_id": input.SourceID, "version": version, "script_count": len(items), "warning": warning})
	return operations.Change{State: "succeeded", Result: result}, nil
}

func (s *Service) failedRefresh(ctx context.Context, sourceID, message string) (operations.Change, error) {
	return s.recordRefreshState(ctx, sourceID, "failed", message, "source_fetch_failed")
}

func (s *Service) recordRefreshState(ctx context.Context, sourceID, status, message, code string) (operations.Change, error) {
	state, err := json.Marshal(map[string]string{"status": status, "message": message})
	if err != nil {
		return operations.Change{}, err
	}
	if _, err := s.db.DB.ExecContext(ctx, "UPDATE online_sources SET sync_result_json=?,updated_at=? WHERE id=?", string(state), time.Now().UTC().Format(time.RFC3339Nano), sourceID); err != nil {
		return operations.Change{}, err
	}
	jobState := "failed"
	if status == "cancelled" {
		jobState = "cancelled"
	}
	return operations.Change{State: jobState, Code: code, Message: message}, nil
}

func (s *Service) publish(ctx context.Context, sourceID, sourceURL string, payload []byte, items []sourceItem, warning string) error {
	cache, err := json.Marshal(map[string]any{"items": items})
	if err != nil {
		return err
	}
	version := digest(payload)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	message := "Catalog refreshed"
	if warning != "" {
		message += "；" + warning
	}
	state, _ := json.Marshal(map[string]any{"status": "succeeded", "message": message, "script_count": len(items)})
	tx, err := s.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var currentURL string
	if err := tx.QueryRowContext(ctx, "SELECT url FROM online_sources WHERE id=?", sourceID).Scan(&currentURL); err != nil || currentURL != sourceURL {
		return ErrCorrupt
	}
	if _, err := tx.ExecContext(ctx, "UPDATE online_sources SET version=?,cache_json=?,sync_result_json=?,last_synced_at=?,updated_at=? WHERE id=?", version, string(cache), string(state), now, now, sourceID); err != nil {
		return err
	}
	keep := make(map[string]struct{}, len(items))
	for _, item := range items {
		keep[item.ID] = struct{}{}
		metadata, err := json.Marshal(struct {
			ID       string `json:"id"`
			Name     string `json:"name"`
			Type     string `json:"type"`
			Category string `json:"category,omitempty"`
			Link     string `json:"link"`
			LinkName string `json:"link_name"`
			Install  string `json:"install"`
			DocLink  string `json:"doc_link"`
			TaskLink string `json:"task_link"`
		}{item.ID, item.Name, item.Type, item.Category, item.Link, item.LinkName, item.Install, item.DocLink, item.TaskLink})
		if err != nil {
			return err
		}
		tasks, err := json.Marshal(item.Tasks)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO online_scripts(id,source_id,version,cache_json,tasks_json,sync_result_json,last_synced_at,created_at,updated_at)
VALUES(?,?,?,?,?,'{}',?,?,?) ON CONFLICT(id) DO UPDATE SET source_id=excluded.source_id,version=excluded.version,cache_json=excluded.cache_json,tasks_json=excluded.tasks_json,last_synced_at=excluded.last_synced_at,updated_at=excluded.updated_at`, item.ID, sourceID, digest(append(metadata, tasks...)), string(metadata), string(tasks), now, now, now); err != nil {
			return err
		}
	}
	rows, err := tx.QueryContext(ctx, "SELECT id FROM online_scripts WHERE source_id=?", sourceID)
	if err != nil {
		return err
	}
	var stale []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		if _, ok := keep[id]; !ok {
			stale = append(stale, id)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, id := range stale {
		if _, err := tx.ExecContext(ctx, "DELETE FROM online_scripts WHERE id=? AND NOT EXISTS(SELECT 1 FROM tasks WHERE online_script_id=?)", id, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func decodeIndex(payload []byte) ([]sourceItem, error) {
	if len(payload) == 0 || len(payload) > maxSourceBytes || !utf8.Valid(payload) {
		return nil, ErrInvalid
	}
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	var raw []json.RawMessage
	if err := decoder.Decode(&raw); err != nil || raw == nil || len(raw) > maxSourceItems {
		return nil, ErrInvalid
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return nil, ErrInvalid
	}
	items := make([]sourceItem, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, entry := range raw {
		var wire sourceItemWire
		if json.Unmarshal(entry, &wire) != nil {
			return nil, ErrInvalid
		}
		tasks, err := normalizeTaskCron(wire.TaskCron)
		if err != nil {
			return nil, ErrInvalid
		}
		item := sourceItem{ID: wire.ID, Name: wire.Name, Type: wire.Type, Category: wire.Category, Link: wire.Link, LinkName: wire.LinkName, Install: wire.Install, DocLink: wire.DocLink, TaskLink: wire.TaskLink, Tasks: tasks, CreatedAt: wire.CreatedAt, UpdatedAt: wire.UpdatedAt}
		if normalizeItem(&item) != nil {
			return nil, ErrInvalid
		}
		if _, exists := seen[item.ID]; exists {
			return nil, ErrInvalid
		}
		seen[item.ID] = struct{}{}
		items = append(items, item)
	}
	return items, nil
}

// cleanCategory 归一化脚本源给出的分类：去首尾空白，超长按空处理。
// 分类只是展示与筛选用的可空元数据，脏值不应让整个目录刷新失败。
func cleanCategory(value string) string {
	category := strings.TrimSpace(value)
	if category == "" || utf8.RuneCountInString(category) > maxCategoryRunes {
		return ""
	}
	for _, r := range category {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	return category
}

func normalizeItem(item *sourceItem) error {
	item.ID, item.Name, item.Type = strings.TrimSpace(item.ID), strings.TrimSpace(item.Name), strings.ToLower(strings.TrimSpace(item.Type))
	item.Category = cleanCategory(item.Category)
	item.Link, item.LinkName = strings.TrimSpace(item.Link), strings.Trim(strings.TrimSpace(item.LinkName), "/")
	item.Install, item.DocLink, item.TaskLink = strings.TrimSpace(item.Install), strings.TrimSpace(item.DocLink), strings.TrimSpace(item.TaskLink)
	if !sourceIDPattern.MatchString(item.ID) || !text(item.Name, 200, true) || item.Type != "raw" && item.Type != "repo" || validHTTPS(item.Link) != nil {
		return ErrInvalid
	}
	if item.LinkName == "" {
		parsed, _ := url.Parse(item.Link)
		item.LinkName = path.Base(strings.TrimSuffix(parsed.Path, ".git"))
	}
	if !files.ValidPath(item.LinkName) || len(item.Install) > 65536 || strings.ContainsRune(item.Install, 0) || !text(item.DocLink, 2048, false) || !text(item.TaskLink, 2048, false) {
		return ErrInvalid
	}
	if item.DocLink != "" && validHTTPS(item.DocLink) != nil || item.TaskLink != "" && validHTTPS(item.TaskLink) != nil {
		return ErrInvalid
	}
	for i := range item.Tasks {
		task := &item.Tasks[i]
		task.Name, task.Cron, task.Command = strings.TrimSpace(task.Name), strings.TrimSpace(task.Cron), strings.TrimSpace(task.Command)
		task.Remark, task.ConfigPath = strings.TrimSpace(task.Remark), strings.TrimSpace(task.ConfigPath)
		if !text(task.Name, 200, true) || !text(task.Command, 65536, true) || strings.ContainsRune(task.Command, 0) || !text(task.Cron, 100, false) || task.Cron != "" && scheduler.Validate(task.Cron, time.UTC) != nil || !text(task.Remark, 2000, false) || task.ConfigPath != "" && !files.ValidPath(task.ConfigPath) {
			return ErrInvalid
		}
		if len(task.Variables) > 0 && !json.Valid(task.Variables) {
			return ErrInvalid
		}
	}
	return nil
}

func validSourceItem(item sourceItem) bool {
	clone := item
	return normalizeItem(&clone) == nil
}

func normalizeTaskCron(raw json.RawMessage) ([]taskDefinition, error) {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return []taskDefinition{}, nil
	}
	var wrapped map[string]json.RawMessage
	if json.Unmarshal(raw, &wrapped) == nil && wrapped != nil {
		if tasks, ok := wrapped["tasks"]; ok {
			return normalizeTaskCron(tasks)
		}
		if tasks, ok := wrapped["task_cron"]; ok {
			return normalizeTaskCron(tasks)
		}
		if _, hasName := wrapped["name"]; hasName {
			raw, _ = json.Marshal([]json.RawMessage{raw})
		} else {
			return nil, ErrInvalid
		}
	}
	var rawTasks []json.RawMessage
	if err := json.Unmarshal(raw, &rawTasks); err != nil || len(rawTasks) > 100 {
		return nil, ErrInvalid
	}
	tasks := make([]taskDefinition, 0, len(rawTasks))
	for _, entry := range rawTasks {
		var fields map[string]json.RawMessage
		if json.Unmarshal(entry, &fields) != nil || fields == nil {
			return nil, ErrInvalid
		}
		var task taskDefinition
		for key, target := range map[string]*string{"name": &task.Name, "cron": &task.Cron, "command": &task.Command, "remark": &task.Remark, "config_path": &task.ConfigPath} {
			if value := fields[key]; len(value) != 0 {
				if json.Unmarshal(value, target) != nil {
					return nil, ErrInvalid
				}
			}
		}
		for _, key := range []string{"var", "vars", "env"} {
			if value := fields[key]; len(value) != 0 {
				variables, err := normalizeVariables(value)
				if err != nil {
					return nil, ErrInvalid
				}
				task.Variables = variables
				break
			}
		}
		if value := fields["enabled"]; len(value) > 0 {
			var enabled bool
			if json.Unmarshal(value, &enabled) != nil {
				return nil, ErrInvalid
			}
			task.Enabled = &enabled
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

func normalizeVariables(raw json.RawMessage) (json.RawMessage, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return json.RawMessage(`{}`), nil
	}
	values := make(map[string]string)
	add := func(key string, encoded json.RawMessage) error {
		key = strings.TrimSpace(key)
		if !envName.MatchString(key) || len(values) >= 200 {
			return ErrInvalid
		}
		if _, exists := values[key]; exists {
			return ErrInvalid
		}
		var value any
		if json.Unmarshal(encoded, &value) != nil {
			return ErrInvalid
		}
		var textValue string
		switch typed := value.(type) {
		case nil:
		case string:
			textValue = typed
		case bool, float64:
			textValue = fmt.Sprint(typed)
		default:
			return ErrInvalid
		}
		if !text(textValue, 16384, false) {
			return ErrInvalid
		}
		values[key] = textValue
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err == nil && object != nil {
		for key, value := range object {
			if err := add(key, value); err != nil {
				return nil, err
			}
		}
	} else {
		var entries []json.RawMessage
		if json.Unmarshal(raw, &entries) != nil || entries == nil {
			return nil, ErrInvalid
		}
		for _, entry := range entries {
			var fields map[string]json.RawMessage
			if json.Unmarshal(entry, &fields) == nil && fields != nil {
				for key, value := range fields {
					if err := add(key, value); err != nil {
						return nil, err
					}
				}
				continue
			}
			var line string
			if json.Unmarshal(entry, &line) != nil || strings.TrimSpace(line) == "" {
				return nil, ErrInvalid
			}
			separator := strings.IndexByte(line, ':')
			if separator < 0 {
				separator = strings.IndexByte(line, '=')
			}
			if separator < 1 {
				return nil, ErrInvalid
			}
			encoded, _ := json.Marshal(strings.TrimSpace(line[separator+1:]))
			if err := add(line[:separator], encoded); err != nil {
				return nil, err
			}
		}
	}
	return json.Marshal(values)
}

func validHTTPS(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil || parsed.Opaque != "" || parsed.Fragment != "" {
		return ErrInvalid
	}
	return nil
}

func validateSourceURL(raw string) error {
	if len(raw) > 4096 || strings.TrimSpace(raw) != raw || strings.ContainsAny(raw, "\x00\r\n\t") {
		return ErrInvalid
	}
	parsed, err := url.Parse(raw)
	if err != nil || validHTTPS(raw) != nil || parsed.RawQuery != "" || parsed.ForceQuery {
		return ErrInvalid
	}
	return nil
}

func text(value string, max int, required bool) bool {
	return utf8.ValidString(value) && len(value) <= max && (!required || value != "") && !strings.ContainsFunc(value, func(r rune) bool { return r < 32 && r != '\n' && r != '\t' || r == 127 })
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' && r < 'a' || r > 'f' {
			return false
		}
	}
	return true
}

func progressJSON(progress jobs.Progress, value any) error {
	if progress == nil {
		return nil
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return progress(encoded)
}

// PresetSources returns the built-in default sources and common CDN mirrors.
type PresetSource struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
}

func PresetSources() []PresetSource {
	return []PresetSource{
		{ID: "default", Name: "默认源（FLS 官方 fls-scripts）", URL: defaultSourceURL},
	}
}

type CustomScriptSource struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (s *Service) CustomSources(ctx context.Context) []CustomScriptSource {
	return s.customSourcesFrom(ctx, s.db.DB)
}

func (s *Service) customSourcesFrom(ctx context.Context, q queryRower) []CustomScriptSource {
	var raw string
	if err := q.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE singleton=1").Scan(&raw); err != nil {
		return []CustomScriptSource{}
	}
	var all map[string]json.RawMessage
	if json.Unmarshal([]byte(raw), &all) != nil {
		return []CustomScriptSource{}
	}
	out := []CustomScriptSource{}
	if b, ok := all["online_script_sources"]; ok {
		_ = json.Unmarshal(b, &out)
	}
	if out == nil {
		out = []CustomScriptSource{}
	}
	return out
}

func (s *Service) SaveCustomSource(ctx context.Context, name, sourceURL string) ([]CustomScriptSource, error) {
	name = strings.TrimSpace(name)
	sourceURL = strings.TrimSpace(sourceURL)
	if len(name) < 1 || len(name) > 40 || validateSourceURL(sourceURL) != nil {
		return nil, ErrInvalid
	}
	tx, err := s.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var raw string
	var rev int64
	if err := tx.QueryRowContext(ctx, "SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&rev, &raw); err != nil {
		return nil, err
	}
	var all map[string]any
	if json.Unmarshal([]byte(raw), &all) != nil || all == nil {
		all = map[string]any{}
	}
	list := s.customSourcesFrom(ctx, tx)
	next := []CustomScriptSource{}
	replaced := false
	for _, c := range list {
		if c.URL == sourceURL {
			next = append(next, CustomScriptSource{Name: name, URL: sourceURL})
			replaced = true
		} else {
			next = append(next, c)
		}
	}
	if !replaced {
		if len(next) >= 30 {
			return nil, errors.New("自定义源数量已达上限（30 个）")
		}
		next = append(next, CustomScriptSource{Name: name, URL: sourceURL})
	}
	all["online_script_sources"] = next
	data, _ := json.Marshal(all)
	if _, err := tx.ExecContext(ctx, "UPDATE settings SET value_json=?, revision=? WHERE singleton=1", string(data), rev+1); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return next, nil
}

func (s *Service) DeleteCustomSource(ctx context.Context, sourceURL string) ([]CustomScriptSource, error) {
	tx, err := s.db.DB.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var raw string
	var rev int64
	if err := tx.QueryRowContext(ctx, "SELECT revision,value_json FROM settings WHERE singleton=1").Scan(&rev, &raw); err != nil {
		return nil, err
	}
	var all map[string]any
	if json.Unmarshal([]byte(raw), &all) != nil || all == nil {
		all = map[string]any{}
	}
	next := []CustomScriptSource{}
	for _, c := range s.customSourcesFrom(ctx, tx) {
		if c.URL != sourceURL {
			next = append(next, c)
		}
	}
	if len(next) == 0 {
		delete(all, "online_script_sources")
	} else {
		all["online_script_sources"] = next
	}
	data, _ := json.Marshal(all)
	if _, err := tx.ExecContext(ctx, "UPDATE settings SET value_json=?, revision=? WHERE singleton=1", string(data), rev+1); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return next, nil
}

// SourceURL returns the currently configured catalog URL.
func (s *Service) SourceURL(ctx context.Context) (string, error) {
	var u string
	err := s.db.DB.QueryRowContext(ctx, "SELECT url FROM online_sources WHERE id=?", defaultSourceID).Scan(&u)
	return u, err
}

// SetSourceURL updates the catalog URL. If it changed, callers should submit a refresh.
func (s *Service) SetSourceURL(ctx context.Context, raw string) (changed bool, err error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		raw = defaultSourceURL
	}
	if validateSourceURL(raw) != nil {
		return false, ErrInvalid
	}
	cur, err := s.SourceURL(ctx)
	if err != nil {
		return false, err
	}
	if cur == raw {
		return false, nil
	}
	_, err = s.db.DB.ExecContext(ctx, "UPDATE online_sources SET url=?, updated_at=? WHERE id=?", raw, time.Now().UTC().Format(time.RFC3339Nano), defaultSourceID)
	return err == nil, err
}

// autoRefreshMu prevents duplicate concurrent auto-refreshes on page load.
func (s *Service) ShouldAutoRefresh(ctx context.Context) bool {
	var synced sql.NullString
	err := s.db.DB.QueryRowContext(ctx, "SELECT last_synced_at FROM online_sources WHERE id=?", defaultSourceID).Scan(&synced)
	return err == nil && !synced.Valid
}

func (s *Service) doRequest(client *http.Client, request *http.Request) (*http.Response, string, error) {
	if s.proxyMgr != nil {
		return s.proxyMgr.Do("online_scripts", client, request)
	}
	response, err := client.Do(request)
	return response, "", err
}
