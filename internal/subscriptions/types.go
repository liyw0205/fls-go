// Package subscriptions pulls script repositories on a schedule (or on demand),
// filters discovered tasks and reconciles the panel's task list.
package subscriptions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/panelsettings"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
	"fls-go/internal/tasks"
)

const (
	SyncKind         = "subscriptions.sync"
	OperationPrefix  = "subscriptions."
	maxSubscriptions = 100
	maxPullTimeout   = 10 * time.Minute
)

var (
	ErrInvalid  = errors.New("invalid subscription configuration")
	ErrStale    = errors.New("subscription revision changed")
	ErrTarget   = errors.New("subscription target directory is unavailable or owned by another subscription")
	ErrActive   = errors.New("subscription is already syncing")
	ErrNotFound = errors.New("subscription not found")
	ErrBusy     = errors.New("a sync for this subscription is already running")
)

type Input struct {
	Name          string  `json:"name"`
	RepositoryURL string  `json:"repository_url"`
	Ref           string  `json:"ref"`
	TargetDir     string  `json:"target_dir"`
	Cron          string  `json:"cron"`
	Whitelist     string  `json:"whitelist"`
	Blacklist     string  `json:"blacklist"`
	Dependence    string  `json:"dependence"`
	Extensions    string  `json:"extensions"`
	UseTaskJSON   bool    `json:"use_task_json"`
	AutoAdd       bool    `json:"auto_add"`
	AutoRemove    bool    `json:"auto_remove"`
	Enabled       bool    `json:"enabled"`
	TaskEnabled   bool    `json:"task_enabled"`
	CollectionID  *string `json:"collection_id"`
	ProxyID       *string `json:"proxy_id"`
	Remark        string  `json:"remark"`
}

type Subscription struct {
	ID string `json:"id"`
	Input
	Revision     int64   `json:"revision"`
	LastSyncedAt *string `json:"last_synced_at"`
	LastStatus   string  `json:"last_status"`
	LastMessage  string  `json:"last_message"`
	NextRunAt    *string `json:"next_run_at"`
	TaskCount    int     `json:"task_count"`
	CreatedAt    string  `json:"created_at"`
	UpdatedAt    string  `json:"updated_at"`
}

type Page struct {
	Items    []Subscription `json:"items"`
	Page     int            `json:"page"`
	PageSize int            `json:"page_size"`
	Total    int            `json:"total"`
}

// SyncResult is stored in the job result and echoed to the UI.
type SyncResult struct {
	SubscriptionID  string   `json:"subscription_id"`
	Path            string   `json:"path"`
	Head            string   `json:"head"`
	Source          string   `json:"source"` // tasks_json | scan
	Found           int      `json:"found"`
	Matched         int      `json:"matched"`
	Created         int      `json:"created"`
	Updated         int      `json:"updated"`
	Deleted         int      `json:"deleted"`
	Skipped         int      `json:"skipped"` // filtered out by whitelist/blacklist
	Dependence      int      `json:"dependence,omitempty"`
	Unchanged       int      `json:"unchanged"`
	BusySkipped     int      `json:"busy_skipped"` // removals skipped because task is running
	FilteredNames   []string `json:"filtered_names,omitempty"`
	DependenceFiles []string `json:"dependence_files,omitempty"`
	BusyNames       []string `json:"busy_names,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

type ManagedTask struct {
	TaskID     string `json:"task_id"`
	Name       string `json:"name"`
	RemoteName string `json:"remote_name"`
	SourceFile string `json:"source_file"`
	Enabled    bool   `json:"enabled"`
	Revision   int64  `json:"revision"`
	Cron       string `json:"cron"`
}

type Service struct {
	db        *store.Store
	ops       *operations.Service
	dataDir   string
	now       func() time.Time
	tasks     *tasks.Service
	queue     *jobs.Service
	manifests *manifestInstaller
	runtime   *scheduler.Runtime
}

func New(database *store.Store, receipts *operations.Service, dataDir string) (*Service, error) {
	if database == nil || receipts == nil || dataDir == "" {
		return nil, operations.ErrInvalid
	}
	return &Service{db: database, ops: receipts, dataDir: dataDir, now: time.Now}, nil
}

func validID(value string) bool {
	if value == "" || len(value) > 200 || !utf8.ValidString(value) || strings.ContainsAny(value, "\r\n\t\x00") {
		return false
	}
	return true
}

func text(value string, max int, empty bool) bool {
	return utf8.ValidString(value) && len(value) <= max && (empty || strings.TrimSpace(value) != "") && !strings.ContainsRune(value, 0)
}

func validRepoURL(raw string) bool {
	if len(raw) == 0 || len(raw) > 2048 || strings.ContainsAny(raw, "\x00\r\n\t") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Opaque != "" || u.Fragment != "" {
		return false
	}
	// file:// enables local offline repository mirrors; http(s) covers remotes.
	if u.Scheme == "file" {
		return u.Hostname() == "" && strings.HasPrefix(u.Path, "/")
	}
	return (u.Scheme == "https" || u.Scheme == "http") && u.Hostname() != ""
}

func validRef(ref string) bool {
	if ref == "" {
		return true
	}
	if len(ref) > 255 || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " ~^:?*[\\") {
		return false
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || part == "." || part == ".." || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

// NormalizeExtensions canonicalizes a comma-separated suffix list such as
// "py, sh, js" into "py,sh,js". An empty list falls back to py,sh,js.
func NormalizeExtensions(value string) (string, error) {
	seen := map[string]bool{}
	parts := make([]string, 0, 8)
	for _, item := range strings.Split(value, ",") {
		item = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(item), "."))
		if item == "" {
			continue
		}
		if len(item) > 12 || !regexp.MustCompile(`^[a-z0-9]+$`).MatchString(item) {
			return "", ErrInvalid
		}
		if !seen[item] {
			seen[item] = true
			parts = append(parts, item)
		}
	}
	if len(parts) == 0 {
		parts = []string{"py", "sh", "js"}
	}
	if len(parts) > 20 {
		return "", ErrInvalid
	}
	return strings.Join(parts, ","), nil
}

func normalizeInput(input Input) (Input, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.RepositoryURL = strings.TrimSpace(input.RepositoryURL)
	input.Ref = strings.TrimSpace(input.Ref)
	input.Cron = strings.TrimSpace(input.Cron)
	input.TargetDir = strings.Trim(path.Clean("/"+strings.ReplaceAll(strings.TrimSpace(input.TargetDir), "\\", "/")), "/")
	input.Whitelist = strings.TrimSpace(input.Whitelist)
	input.Blacklist = strings.TrimSpace(input.Blacklist)
	input.Dependence = strings.TrimSpace(input.Dependence)
	input.Remark = strings.TrimSpace(input.Remark)
	if !text(input.Name, 200, false) || !validRepoURL(input.RepositoryURL) || !validRef(input.Ref) || !files.ValidPath(input.TargetDir) || strings.HasPrefix(input.TargetDir, ".") {
		return input, ErrInvalid
	}
	// Never pull into the panel's own directory roots (. and notify-compat etc.).
	if input.TargetDir == "." || strings.HasPrefix(input.TargetDir, "notify-compat") {
		return input, ErrInvalid
	}
	// The subscription's own pull schedule keeps the panel's weekday convention;
	// only Qinglong syntax noise (Quartz year and "?") is removed here.
	input.Cron = sanitizePanelCron(input.Cron)
	if input.Cron != "" && scheduler.Validate(input.Cron, time.UTC) != nil {
		return input, ErrInvalid
	}
	for _, pattern := range []string{input.Whitelist, input.Blacklist, input.Dependence} {
		if len(pattern) > 2000 {
			return input, ErrInvalid
		}
		if pattern != "" {
			if _, err := regexp.Compile(pattern); err != nil {
				return input, ErrInvalid
			}
		}
	}
	extensions, err := NormalizeExtensions(input.Extensions)
	if err != nil {
		return input, err
	}
	input.Extensions = extensions
	if !text(input.Remark, 2000, true) {
		return input, ErrInvalid
	}
	for _, id := range []*string{input.CollectionID, input.ProxyID} {
		if id != nil && !validID(*id) {
			return input, ErrInvalid
		}
	}
	return input, nil
}

func (s *Service) loadTx(ctx context.Context, tx *sql.Tx, id string) (Subscription, error) {
	item, err := scanSub(tx.QueryRowContext(ctx, `SELECT id,name,repository_url,ref,target_dir,cron,whitelist,blacklist,dependence,extensions,use_task_json,auto_add,auto_remove,enabled,task_enabled,collection_id,proxy_id,remark,revision,last_synced_at,last_status,last_message,next_run_at,created_at,updated_at,(SELECT count(*) FROM subscription_tasks st WHERE st.subscription_id=s.id) FROM subscriptions s WHERE id=?`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return item, operations.ErrNotFound
		}
		return item, err
	}
	if item.TargetDir == "" || item.Revision < 1 {
		return item, operations.ErrCorrupt
	}
	return item, nil
}

type rowScanner interface{ Scan(...any) error }

func scanSub(row rowScanner) (Subscription, error) {
	var item Subscription
	var collection, proxy, synced, next sql.NullString
	err := row.Scan(&item.ID, &item.Name, &item.RepositoryURL, &item.Ref, &item.TargetDir, &item.Cron, &item.Whitelist, &item.Blacklist, &item.Dependence, &item.Extensions, &item.UseTaskJSON, &item.AutoAdd, &item.AutoRemove, &item.Enabled, &item.TaskEnabled, &collection, &proxy, &item.Remark, &item.Revision, &synced, &item.LastStatus, &item.LastMessage, &next, &item.CreatedAt, &item.UpdatedAt, &item.TaskCount)
	if err != nil {
		return item, err
	}
	if collection.Valid {
		item.CollectionID = &collection.String
	}
	if proxy.Valid {
		item.ProxyID = &proxy.String
	}
	if synced.Valid {
		item.LastSyncedAt = &synced.String
	}
	if next.Valid {
		item.NextRunAt = &next.String
	}
	return item, nil
}

func checkRefs(ctx context.Context, tx *sql.Tx, input Input) error {
	if input.CollectionID != nil {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM collections WHERE id=?)", *input.CollectionID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return ErrInvalid
		}
	}
	if input.ProxyID != nil {
		var enabled bool
		if err := tx.QueryRowContext(ctx, "SELECT enabled FROM proxies WHERE id=?", *input.ProxyID).Scan(&enabled); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrInvalid
			}
			return err
		}
		if !enabled {
			return ErrInvalid
		}
	}
	return nil
}

// nextRunLocked computes the next UTC trigger time from cron in the panel's timezone.
func (s *Service) nextRun(ctx context.Context, tx *sql.Tx, cronExpr string) (*string, error) {
	if cronExpr == "" {
		return nil, nil
	}
	clock, err := s.schedulerClock(ctx, tx)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC().In(clock.loc).Add(clock.offset)
	next, err := scheduler.Next(cronExpr, now, clock.loc)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	formatted := next.Add(-clock.offset).UTC().Format(time.RFC3339Nano)
	return &formatted, nil
}

type panelClock struct {
	loc    *time.Location
	offset time.Duration
}

func (s *Service) schedulerClock(ctx context.Context, tx *sql.Tx) (panelClock, error) {
	result := panelClock{loc: time.Local}
	var raw string
	if err := tx.QueryRowContext(ctx, "SELECT value_json FROM settings WHERE singleton=1").Scan(&raw); err == nil {
		if hours, offset, parseErr := panelsettings.ParseTimeOffsets(raw); parseErr == nil {
			result.loc = time.FixedZone(fmt.Sprintf("UTC%+d", hours), int(hours)*3600)
			result.offset = time.Duration(offset) * time.Second
		}
	}
	return result, nil
}
