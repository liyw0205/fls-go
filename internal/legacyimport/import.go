package legacyimport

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
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"fls-go/internal/files"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
)

const (
	maxSourceFile = 32 << 20
	maxSourceRows = 100000
)

var (
	ErrSource  = errors.New("legacy source is missing, unsafe, or malformed")
	ErrAccount = errors.New("initialize the target administrator before importing legacy data")
	envPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

type Report struct {
	SourceSHA256         string         `json:"source_sha256"`
	AlreadyRun           bool           `json:"already_run"`
	Applied              bool           `json:"applied"`
	Collections          int            `json:"collections"`
	Tasks                int            `json:"tasks"`
	RunHistory           int            `json:"run_history"`
	Proxies              int            `json:"proxies"`
	NotificationChannels int            `json:"notification_channels"`
	NotificationDefaults int            `json:"notification_defaults"`
	GlobalEnv            int            `json:"global_env"`
	Skipped              map[string]int `json:"skipped"`
	Warnings             []string       `json:"warnings"`
	Scripts              *ScriptReport  `json:"scripts,omitempty"`
	Logs                 *FileReport    `json:"logs,omitempty"`
}

type source struct {
	hash           string
	collections    []collection
	tasks          []task
	runHistory     []runHistory
	proxies        []proxy
	notifications  []notificationChannel
	notifyDefaults []string
	globalEnv      map[string]string
	warnings       []string
	skipped        map[string]int
}

type proxy struct {
	id, name, kind, host, username, password, url string
	port                                          int
	enabled                                       bool
	createdAt, updatedAt                          string
}

type notificationChannel struct {
	id, name, channel, logMode string
	config                     map[string]string
	enabled                    bool
	createdAt, updatedAt       string
}

type collection struct {
	id, name, remark, createdAt, updatedAt string
}

type task struct {
	id, name, remark, command, cron, configPath string
	collectionID, proxyID                       string
	enabled, pinned                             bool
	runCount                                    int64
	lastRunAt                                   *string
	createdAt, updatedAt                        string
	notifyMode                                  string
	notifyIDs                                   []string
	delayMode                                   string
	delaySeconds, retryAttempts, retryInterval  int
	env                                         map[string]string
}

type runHistory struct {
	sourceID, taskID, taskName, command string
	source, status, message             string
	retryAttempt, maxRetries            int
	startAt, endAt                      *string
	duration                            *float64
	returnCode                          *int64
	logFile                             any
}

// Preview parses only the data files this importer understands and reports
// conflicts against the target without changing either installation.
func Preview(ctx context.Context, target *store.Store, sourceRoot string) (Report, error) {
	input, err := readSource(sourceRoot)
	if err != nil {
		return Report{}, err
	}
	return assess(ctx, target, input)
}

// Apply re-reads and hashes the source, then imports supported records in one
// SQLite transaction. The legacy installation is read-only throughout.
func Apply(ctx context.Context, target *store.Store, sourceRoot string) (Report, error) {
	input, err := readSource(sourceRoot)
	if err != nil {
		return Report{}, err
	}
	tx, err := target.DB.BeginTx(ctx, nil)
	if err != nil {
		return Report{}, err
	}
	defer tx.Rollback()
	if previous, found, err := previousImport(ctx, tx, input.hash); err != nil {
		return Report{}, err
	} else if found {
		return previous, nil
	}
	var admins int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM auth_admin").Scan(&admins); err != nil {
		return Report{}, err
	}
	if admins != 1 {
		return Report{}, ErrAccount
	}
	plan, err := buildPlan(ctx, tx, input)
	if err != nil {
		return Report{}, err
	}
	report := reportFor(input, plan)
	for _, item := range plan.collections {
		if _, err := tx.ExecContext(ctx, `INSERT INTO collections(id,name,remark,created_at,updated_at) VALUES(?,?,?,?,?)`, item.id, item.name, item.remark, item.createdAt, item.updatedAt); err != nil {
			return Report{}, err
		}
	}
	for _, item := range plan.proxies {
		if err := insertProxy(ctx, tx, target, item); err != nil {
			return Report{}, fmt.Errorf("import proxy %q: %w", item.id, err)
		}
	}
	for _, item := range plan.notifications {
		if err := insertNotificationChannel(ctx, tx, target, item); err != nil {
			return Report{}, fmt.Errorf("import notification channel %q: %w", item.id, err)
		}
	}
	for _, id := range plan.notifyDefaults {
		if _, err := tx.ExecContext(ctx, "INSERT INTO notification_defaults(channel_id) VALUES(?)", id); err != nil {
			return Report{}, err
		}
	}
	for _, item := range plan.tasks {
		if err := insertTask(ctx, tx, target, item); err != nil {
			return Report{}, fmt.Errorf("import task %q: %w", item.id, err)
		}
	}
	for _, item := range plan.runHistory {
		if err := insertRunHistory(ctx, tx, input.hash, item); err != nil {
			return Report{}, fmt.Errorf("import run history %q: %w", item.sourceID, err)
		}
	}
	for _, key := range plan.globalEnvKeys {
		value := input.globalEnv[key]
		ciphertext, err := target.SealSecret("environment", "global", key, []byte(value))
		if err != nil {
			return Report{}, err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO environment(key,value_cipher,updated_at) VALUES(?,?,?)", key, ciphertext, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
			return Report{}, err
		}
	}
	if err := recordImport(ctx, tx, input, report); err != nil {
		return Report{}, err
	}
	if err := tx.Commit(); err != nil {
		return Report{}, err
	}
	report.Applied = true
	return report, nil
}

func assess(ctx context.Context, target *store.Store, input source) (Report, error) {
	if previous, found, err := previousImport(ctx, target.DB, input.hash); err != nil {
		return Report{}, err
	} else if found {
		return previous, nil
	}
	plan, err := buildPlan(ctx, target.DB, input)
	if err != nil {
		return Report{}, err
	}
	return reportFor(input, plan), nil
}

type importPlan struct {
	collections    []collection
	tasks          []task
	runHistory     []runHistory
	proxies        []proxy
	notifications  []notificationChannel
	notifyDefaults []string
	globalEnvKeys  []string
	skipped        map[string]int
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func previousImport(ctx context.Context, db queryer, hash string) (Report, bool, error) {
	var statsJSON, warningsJSON string
	var id string
	err := db.QueryRowContext(ctx, `SELECT id,statistics_json,warnings_json FROM migration_runs
		WHERE source_manifest_sha256=? AND target_schema=(SELECT max(version) FROM schema_migrations) AND phase='complete'`, hash).Scan(&id, &statsJSON, &warningsJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return Report{}, false, nil
	}
	if err != nil {
		return Report{}, false, err
	}
	var stats struct {
		Collections          int            `json:"collections"`
		Tasks                int            `json:"tasks"`
		RunHistory           int            `json:"run_history"`
		Proxies              int            `json:"proxies"`
		NotificationChannels int            `json:"notification_channels"`
		NotificationDefaults int            `json:"notification_defaults"`
		GlobalEnv            int            `json:"global_env"`
		Skipped              map[string]int `json:"skipped"`
	}
	var warnings []string
	if err := json.Unmarshal([]byte(statsJSON), &stats); err != nil {
		return Report{}, false, err
	}
	if err := json.Unmarshal([]byte(warningsJSON), &warnings); err != nil {
		return Report{}, false, err
	}
	return Report{SourceSHA256: hash, AlreadyRun: true, Collections: stats.Collections, Tasks: stats.Tasks, RunHistory: stats.RunHistory,
		Proxies: stats.Proxies, NotificationChannels: stats.NotificationChannels, NotificationDefaults: stats.NotificationDefaults,
		GlobalEnv: stats.GlobalEnv, Skipped: stats.Skipped, Warnings: warnings}, true, nil
}

func buildPlan(ctx context.Context, db queryer, input source) (importPlan, error) {
	plan := importPlan{skipped: cloneCounts(input.skipped)}
	var ids map[string]bool
	var err error
	plan.collections, ids, err = planCollections(ctx, db, input.collections, plan.skipped)
	if err != nil {
		return importPlan{}, err
	}
	proxies, proxyIDs, err := planProxies(ctx, db, input.proxies, plan.skipped)
	if err != nil {
		return importPlan{}, err
	}
	plan.proxies = proxies
	notifications, notifyIDs, err := planNotifications(ctx, db, input.notifications, plan.skipped)
	if err != nil {
		return importPlan{}, err
	}
	plan.notifications = notifications
	plan.notifyDefaults, err = planNotificationDefaults(ctx, db, input.notifyDefaults, notifyIDs, plan.skipped)
	if err != nil {
		return importPlan{}, err
	}
	plan.tasks, err = planTasks(ctx, db, input.tasks, ids, proxyIDs, notifyIDs, plan.skipped)
	if err != nil {
		return importPlan{}, err
	}
	taskIDs := make(map[string]bool, len(input.tasks))
	for _, item := range plan.tasks {
		taskIDs[item.id] = true
	}
	for _, item := range input.tasks {
		var exists int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE id=? AND name=? AND command=?", item.id, item.name, item.command).Scan(&exists); err != nil {
			return importPlan{}, err
		}
		if exists != 0 {
			taskIDs[item.id] = true
		}
	}
	plan.runHistory, err = planRunHistory(ctx, db, input.runHistory, taskIDs, plan.skipped)
	if err != nil {
		return importPlan{}, err
	}
	keys := make([]string, 0, len(input.globalEnv))
	for key := range input.globalEnv {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		var exists int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM environment WHERE key=?", key).Scan(&exists); err != nil {
			return importPlan{}, err
		}
		if exists != 0 {
			plan.skipped["global_env_conflict"]++
			continue
		}
		plan.globalEnvKeys = append(plan.globalEnvKeys, key)
	}
	return plan, nil
}

func reportFor(input source, plan importPlan) Report {
	return Report{SourceSHA256: input.hash, Collections: len(plan.collections), Tasks: len(plan.tasks), RunHistory: len(plan.runHistory),
		Proxies: len(plan.proxies), NotificationChannels: len(plan.notifications), NotificationDefaults: len(plan.notifyDefaults),
		GlobalEnv: len(plan.globalEnvKeys), Skipped: plan.skipped, Warnings: append([]string(nil), input.warnings...)}
}

func planCollections(ctx context.Context, db queryer, items []collection, skipped map[string]int) ([]collection, map[string]bool, error) {
	accepted := make([]collection, 0, len(items))
	ids := make(map[string]bool, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item.id] {
			skipped["duplicate_collection_id"]++
			continue
		}
		seen[item.id] = true
		ids[item.id] = true
		var name, remark string
		err := db.QueryRowContext(ctx, "SELECT name,remark FROM collections WHERE id=?", item.id).Scan(&name, &remark)
		if err == nil {
			if name == item.name && remark == item.remark {
				continue
			}
			skipped["collection_id_conflict"]++
			ids[item.id] = false
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, nil, err
		}
		accepted = append(accepted, item)
	}
	return accepted, ids, nil
}

func planProxies(ctx context.Context, db queryer, items []proxy, skipped map[string]int) ([]proxy, map[string]bool, error) {
	accepted := make([]proxy, 0, len(items))
	ids := make(map[string]bool, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item.id] {
			skipped["duplicate_proxy_id"]++
			continue
		}
		seen[item.id] = true
		var exists int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM proxies WHERE id=?", item.id).Scan(&exists); err != nil {
			return nil, nil, err
		}
		if exists != 0 {
			skipped["proxy_id_conflict"]++
			continue
		}
		accepted = append(accepted, item)
		ids[item.id] = true
	}
	return accepted, ids, nil
}

func planNotifications(ctx context.Context, db queryer, items []notificationChannel, skipped map[string]int) ([]notificationChannel, map[string]bool, error) {
	accepted := make([]notificationChannel, 0, len(items))
	ids := make(map[string]bool, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item.id] {
			skipped["duplicate_notification_channel_id"]++
			continue
		}
		seen[item.id] = true
		var exists int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM notification_channels WHERE id=?", item.id).Scan(&exists); err != nil {
			return nil, nil, err
		}
		if exists != 0 {
			skipped["notification_channel_id_conflict"]++
			continue
		}
		accepted = append(accepted, item)
		ids[item.id] = true
	}
	return accepted, ids, nil
}

func planNotificationDefaults(ctx context.Context, db queryer, defaults []string, notificationIDs map[string]bool, skipped map[string]int) ([]string, error) {
	var existing int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM notification_defaults").Scan(&existing); err != nil {
		return nil, err
	}
	if existing != 0 {
		skipped["notification_defaults_conflict"] += len(defaults)
		return nil, nil
	}
	result := make([]string, 0, len(defaults))
	for _, id := range defaults {
		if !notificationIDs[id] {
			skipped["unmapped_notification_default"]++
			continue
		}
		result = append(result, id)
	}
	return result, nil
}

func planTasks(ctx context.Context, db queryer, items []task, collectionIDs, proxyIDs, notificationIDs map[string]bool, skipped map[string]int) ([]task, error) {
	accepted := make([]task, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item.id] {
			skipped["duplicate_task_id"]++
			continue
		}
		seen[item.id] = true
		var exists int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE id=?", item.id).Scan(&exists); err != nil {
			return nil, err
		}
		if exists != 0 {
			skipped["task_id_conflict"]++
			continue
		}
		if item.collectionID != "" && !collectionIDs[item.collectionID] {
			skipped["unmapped_collection"]++
			continue
		}
		if item.proxyID != "" && !proxyIDs[item.proxyID] {
			skipped["unmapped_proxy"]++
			continue
		}
		if item.notifyMode == "custom" {
			valid := true
			for _, id := range item.notifyIDs {
				if !notificationIDs[id] {
					valid = false
					break
				}
			}
			if !valid {
				skipped["unmapped_notification_reference"]++
				continue
			}
		}
		accepted = append(accepted, item)
	}
	return accepted, nil
}

func planRunHistory(ctx context.Context, db queryer, items []runHistory, taskIDs map[string]bool, skipped map[string]int) ([]runHistory, error) {
	accepted := make([]runHistory, 0, len(items))
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if seen[item.sourceID] {
			skipped["duplicate_run_history_id"]++
			continue
		}
		seen[item.sourceID] = true
		if item.taskID != "" && !taskIDs[item.taskID] {
			item.taskID = ""
			skipped["unmapped_run_history_task"]++
		}
		var exists int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM runs WHERE id=?", importedRunID(item.sourceID)).Scan(&exists); err != nil {
			return nil, err
		}
		if exists != 0 {
			skipped["run_history_id_conflict"]++
			continue
		}
		accepted = append(accepted, item)
	}
	return accepted, nil
}

func importedRunID(sourceID string) string {
	idHash := sha256.Sum256([]byte(sourceID))
	return "run_" + hex.EncodeToString(idHash[:16])
}

func insertRunHistory(ctx context.Context, tx *sql.Tx, sourceHash string, item runHistory) error {
	createdAt := time.Now().UTC().Format(time.RFC3339Nano)
	if item.startAt != nil {
		createdAt = *item.startAt
	} else {
		item.message = appendMessage(item.message, "旧记录缺少有效开始时间，导入时间仅用于排序。")
	}
	var taskID any
	if item.taskID != "" {
		taskID = item.taskID
	}
	id := importedRunID(item.sourceID)
	_, err := tx.ExecContext(ctx, `INSERT INTO runs(id,task_id,task_name,command,source,status,retry_attempt,max_retries,start_at,end_at,duration_seconds,return_code,log_id,message,stop_requested,slot_released,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,NULL,?,0,1,?)`,
		id, taskID, item.taskName, item.command, item.source, item.status,
		item.retryAttempt, item.maxRetries, item.startAt, item.endAt, item.duration, item.returnCode, item.message, createdAt)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO legacy_run_owners(run_id,principal,source_id,source_manifest_sha256) VALUES(?,'admin',?,?)", id, item.sourceID, sourceHash)
	return err
}

func appendMessage(current, addition string) string {
	if current != "" {
		current += "；"
	}
	message := current + addition
	if len(message) <= 12000 {
		return message
	}
	limit := 12000
	for limit > 0 && !utf8.ValidString(message[:limit]) {
		limit--
	}
	return message[:limit]
}

func insertTask(ctx context.Context, tx *sql.Tx, target *store.Store, item task) error {
	notifyIDs := item.notifyIDs
	if item.notifyMode != "custom" {
		notifyIDs = []string{}
	}
	notify, _ := json.Marshal(map[string]any{"mode": item.notifyMode, "ids": notifyIDs})
	delay, _ := json.Marshal(map[string]any{"mode": item.delayMode, "seconds": item.delaySeconds})
	retry, _ := json.Marshal(map[string]any{"attempts": item.retryAttempts, "interval_seconds": item.retryInterval})
	var collectionID any
	if item.collectionID != "" {
		collectionID = item.collectionID
	}
	var proxyID any
	if item.proxyID != "" {
		proxyID = item.proxyID
	}
	var configPath any
	if item.configPath != "" {
		configPath = item.configPath
	}
	var lastRun any
	if item.lastRunAt != nil {
		lastRun = *item.lastRunAt
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tasks(id,name,remark,command,cron,config_path,collection_id,enabled,proxy_id,notify_json,delay_json,retry_json,pinned,run_count,created_at,updated_at,last_run_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, item.id, item.name, item.remark, item.command, item.cron, configPath, collectionID, item.enabled, proxyID, string(notify), string(delay), string(retry), item.pinned, item.runCount, item.createdAt, item.updatedAt, lastRun); err != nil {
		return err
	}
	keys := make([]string, 0, len(item.env))
	for key := range item.env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		ciphertext, err := target.SealSecret("task_env", item.id, key, []byte(item.env[key]))
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO task_env(task_id,key,value_cipher) VALUES(?,?,?)", item.id, key, ciphertext); err != nil {
			return err
		}
	}
	return nil
}

func insertProxy(ctx context.Context, tx *sql.Tx, target *store.Store, item proxy) error {
	var port, password any
	if item.kind != "github" {
		port = item.port
	}
	if item.password != "" {
		ciphertext, err := target.SealSecret("proxies", item.id, "password", []byte(item.password))
		if err != nil {
			return err
		}
		password = ciphertext
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO proxies(id,name,type,host,port,username,password_cipher,url,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		item.id, item.name, item.kind, item.host, port, item.username, password, item.url, item.enabled, item.createdAt, item.updatedAt)
	return err
}

func insertNotificationChannel(ctx context.Context, tx *sql.Tx, target *store.Store, item notificationChannel) error {
	secret, err := json.Marshal(item.config)
	if err != nil {
		return err
	}
	ciphertext, err := target.SealSecret("notification_channels", item.id, "secrets", secret)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO notification_channels(id,name,channel,fields_json,secrets_cipher,enabled,log_mode,created_at,updated_at) VALUES(?,?,?,'{}',?,?,?,?,?)`,
		item.id, item.name, item.channel, ciphertext, item.enabled, item.logMode, item.createdAt, item.updatedAt)
	return err
}

func recordImport(ctx context.Context, tx *sql.Tx, input source, report Report) error {
	var current int
	if err := tx.QueryRowContext(ctx, "SELECT max(version) FROM schema_migrations").Scan(&current); err != nil {
		return err
	}
	id := fmt.Sprintf("legacy_%d_%s", current, input.hash[:32])
	stats, err := json.Marshal(map[string]any{
		"collections": report.Collections, "tasks": report.Tasks, "run_history": report.RunHistory, "proxies": report.Proxies,
		"notification_channels": report.NotificationChannels, "notification_defaults": report.NotificationDefaults,
		"global_env": report.GlobalEnv, "skipped": report.Skipped,
	})
	if err != nil {
		return err
	}
	warnings, err := json.Marshal(report.Warnings)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = tx.ExecContext(ctx, `INSERT INTO migration_runs(id,source_manifest_sha256,target_schema,statistics_json,warnings_json,errors_json,phase,version,created_at,updated_at) VALUES(?,?,?,?,?,'[]','complete',?,?,?)`, id, input.hash, current, string(stats), string(warnings), input.hash, now, now)
	return err
}

func readSource(sourceRoot string) (source, error) {
	absolute, err := filepath.Abs(sourceRoot)
	if err != nil {
		return source{}, err
	}
	rootInfo, err := os.Lstat(absolute)
	if err != nil || !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return source{}, errors.Join(ErrSource, err)
	}
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return source{}, errors.Join(ErrSource, err)
	}
	defer root.Close()
	openedRootInfo, err := root.Stat(".")
	if err != nil || !os.SameFile(rootInfo, openedRootInfo) {
		return source{}, errors.Join(ErrSource, err)
	}
	dataInfo, err := root.Lstat("data")
	if err != nil || !dataInfo.IsDir() || dataInfo.Mode()&os.ModeSymlink != 0 {
		return source{}, errors.Join(ErrSource, err)
	}
	dataRoot, err := root.OpenRoot("data")
	if err != nil {
		return source{}, errors.Join(ErrSource, err)
	}
	defer dataRoot.Close()
	openedDataInfo, err := dataRoot.Stat(".")
	if err != nil || !os.SameFile(dataInfo, openedDataInfo) {
		return source{}, errors.Join(ErrSource, err)
	}
	input := source{globalEnv: map[string]string{}, skipped: map[string]int{}, warnings: []string{
		"Run history is imported as a snapshot. Script files require --include-scripts; referenced run logs require --include-logs. Diagnostics and unrelated application settings are not migrated.",
	}}
	filesToRead := []string{"collections.json", "tasks.json", "task_history.json", "global_env.json", "proxies.json", "config.json"}
	var historyData []byte
	historyTimezone := time.FixedZone("legacy", 8*3600)
	manifest := sha256.New()
	for _, name := range filesToRead {
		info, err := dataRoot.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(manifest, "%s\x00missing\x00", name)
			continue
		}
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || info.Size() > maxSourceFile {
			return source{}, errors.Join(ErrSource, err)
		}
		file, err := dataRoot.Open(name)
		if err != nil {
			return source{}, errors.Join(ErrSource, err)
		}
		openedInfo, statErr := file.Stat()
		if statErr != nil || !os.SameFile(info, openedInfo) || !openedInfo.Mode().IsRegular() {
			file.Close()
			return source{}, errors.Join(ErrSource, statErr)
		}
		data, readErr := io.ReadAll(io.LimitReader(file, maxSourceFile+1))
		afterInfo, afterStatErr := file.Stat()
		closeErr := file.Close()
		currentInfo, currentErr := dataRoot.Lstat(name)
		if readErr != nil || afterStatErr != nil || closeErr != nil || currentErr != nil || !os.SameFile(info, afterInfo) || !os.SameFile(info, currentInfo) || info.Size() != afterInfo.Size() || !info.ModTime().Equal(afterInfo.ModTime()) || int64(len(data)) != info.Size() || len(data) > maxSourceFile {
			return source{}, errors.Join(ErrSource, readErr, afterStatErr, closeErr, currentErr)
		}
		digest := sha256.Sum256(data)
		fmt.Fprintf(manifest, "%s\x00%x\x00", name, digest)
		switch name {
		case "collections.json":
			input.collections, input.warnings, input.skipped, err = parseCollections(data, input.warnings, input.skipped)
		case "tasks.json":
			input.tasks, input.warnings, input.skipped, err = parseTasks(data, input.warnings, input.skipped, filepath.Join(absolute, "scripts"))
		case "task_history.json":
			historyData = data
		case "global_env.json":
			input.globalEnv, err = parseEnv(data)
		case "proxies.json":
			input.proxies, input.warnings, input.skipped, err = parseProxies(data, input.warnings, input.skipped)
		case "config.json":
			var config map[string]any
			config, err = decodeObject(data)
			if err == nil {
				historyTimezone = time.FixedZone("legacy", int(intValue(config["timezone_offset_hours"], 8, -23, 23))*3600)
				input.notifications, input.notifyDefaults, input.warnings, input.skipped, err = parseLegacyConfig(config, input.warnings, input.skipped)
			}
		}
		if err != nil {
			return source{}, errors.Join(ErrSource, err)
		}
	}
	if historyData != nil {
		input.runHistory, input.skipped, err = parseRunHistory(historyData, historyTimezone, input.skipped)
		if err != nil {
			return source{}, errors.Join(ErrSource, err)
		}
		input.warnings = append(input.warnings, "Unzoned history timestamps use the source timezone_offset_hours (default UTC+8); historical panel clock calibration is not reconstructed.")
	}
	input.hash = hex.EncodeToString(manifest.Sum(nil))
	return input, nil
}

func decodeList(data []byte) ([]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var rows []any
	if err := decoder.Decode(&rows); err != nil || rows == nil && string(bytes.TrimSpace(data)) != "null" {
		return nil, errors.Join(ErrSource, err)
	}
	if len(rows) > maxSourceRows {
		return nil, ErrSource
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, ErrSource
	}
	return rows, nil
}

func decodeObject(data []byte) (map[string]any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil || value == nil {
		return nil, errors.Join(ErrSource, err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, ErrSource
	}
	return value, nil
}

func parseProxies(data []byte, warnings []string, skipped map[string]int) ([]proxy, []string, map[string]int, error) {
	rows, err := decodeList(data)
	if err != nil {
		return nil, warnings, skipped, err
	}
	result := make([]proxy, 0, len(rows))
	for index, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			skipped["invalid_proxy"]++
			warnings = append(warnings, fmt.Sprintf("proxies[%d] is not an object", index))
			continue
		}
		item := proxy{
			id: cleanText(row["id"]), name: cleanText(row["name"]), kind: strings.ToLower(cleanText(row["type"])),
			host: cleanText(row["host"]), username: cleanText(row["username"]), password: cleanText(row["password"]),
			url: cleanText(row["url"]), enabled: boolValue(row["enabled"], true),
		}
		if item.name == "" {
			item.name = "未命名代理"
		}
		if item.kind == "" {
			item.kind = "http"
		}
		if item.kind != "http" && item.kind != "https" && item.kind != "socks4" && item.kind != "socks5" && item.kind != "socks5h" && item.kind != "github" {
			item.kind = "http"
		}
		if item.kind == "github" {
			parsed, parseErr := url.Parse(item.url)
			sensitiveQuery := false
			if parseErr == nil {
				for key := range parsed.Query() {
					key = strings.ToLower(key)
					if strings.Contains(key, "token") || strings.Contains(key, "secret") || strings.Contains(key, "password") || strings.Contains(key, "credential") || strings.Contains(key, "api_key") {
						sensitiveQuery = true
						break
					}
				}
			}
			if parseErr != nil || item.url == "" || parsed.User != nil || sensitiveQuery || strings.ContainsAny(item.url, "\r\n\x00") {
				skipped["invalid_proxy"]++
				warnings = append(warnings, fmt.Sprintf("proxies[%d] has an invalid GitHub proxy URL", index))
				continue
			}
		} else {
			port, portErr := strconv.Atoi(cleanText(row["port"]))
			if portErr != nil || port < 1 || port > 65535 || item.host == "" || strings.ContainsAny(item.host, "\r\n\x00") {
				skipped["invalid_proxy"]++
				warnings = append(warnings, fmt.Sprintf("proxies[%d] has an invalid host or port", index))
				continue
			}
			item.port = port
		}
		if !validText(item.id, 200, false) || !validText(item.name, 200, false) || !validText(item.username, 200, true) || !validText(item.password, store.MaxSecretSize, true) || !validText(item.url, 4096, item.kind != "github") {
			skipped["invalid_proxy"]++
			warnings = append(warnings, fmt.Sprintf("proxies[%d] has invalid text fields", index))
			continue
		}
		var createdOK, updatedOK bool
		item.createdAt, createdOK = importedTime(row["created_at"])
		item.updatedAt, updatedOK = importedTime(row["updated_at"])
		if !createdOK || !updatedOK {
			warnings = append(warnings, fmt.Sprintf("proxies[%d] had a missing or unrecognized timestamp; import time was used", index))
		}
		result = append(result, item)
	}
	return result, warnings, skipped, nil
}

func parseLegacyConfig(config map[string]any, warnings []string, skipped map[string]int) ([]notificationChannel, []string, []string, map[string]int, error) {
	var channels []notificationChannel
	if value, exists := config["notify_items"]; exists {
		rows, ok := value.([]any)
		if value == nil {
			rows, ok = []any{}, true
		}
		if !ok || len(rows) > maxSourceRows {
			return nil, nil, warnings, skipped, ErrSource
		}
		channels = make([]notificationChannel, 0, len(rows))
		for index, value := range rows {
			row, ok := value.(map[string]any)
			if !ok {
				skipped["invalid_notification_channel"]++
				warnings = append(warnings, fmt.Sprintf("config.notify_items[%d] is not an object", index))
				continue
			}
			channel := strings.ToLower(cleanText(row["channel"]))
			if !supportedChannel(channel) {
				skipped["unsupported_notification_channel"]++
				continue
			}
			item := notificationChannel{
				id: cleanText(row["id"]), name: cleanText(row["name"]), channel: channel,
				logMode: cleanText(row["log_mode"]), enabled: boolValue(row["enabled"], true), config: parseEnvMap(row["config"]),
			}
			if item.name == "" {
				item.name = channel
			}
			if item.logMode != "trimmed" && item.logMode != "full" {
				item.logMode = "full"
			}
			if !validText(item.id, 200, false) || !validText(item.name, 200, false) {
				skipped["invalid_notification_channel"]++
				continue
			}
			validConfig := true
			for key, val := range item.config {
				if !validText(key, 200, false) || !validText(val, store.MaxSecretSize, true) {
					validConfig = false
					break
				}
			}
			if !validConfig {
				skipped["invalid_notification_channel"]++
				continue
			}
			secretJSON, err := json.Marshal(item.config)
			if err != nil || len(secretJSON) > store.MaxSecretSize {
				skipped["invalid_notification_channel"]++
				warnings = append(warnings, fmt.Sprintf("config.notify_items[%d] exceeds the target encrypted channel limit", index))
				continue
			}
			item.createdAt, _ = importedTime(row["created_at"])
			item.updatedAt, _ = importedTime(row["updated_at"])
			channels = append(channels, item)
		}
	}
	defaults := []string{}
	if value, exists := config["notify_default_ids"]; exists {
		rows, ok := value.([]any)
		if value == nil {
			rows, ok = []any{}, true
		}
		if !ok {
			return nil, nil, warnings, skipped, ErrSource
		}
		seen := make(map[string]bool, len(rows))
		for _, value := range rows {
			id := cleanText(value)
			if id != "" && !seen[id] {
				defaults = append(defaults, id)
				seen[id] = true
			}
		}
	}
	return channels, defaults, warnings, skipped, nil
}

func supportedChannel(channel string) bool {
	switch channel {
	case "bark", "serverj", "pushplus", "telegram", "qywxbot", "dingding", "feishu", "smtp", "ntfy", "wxpusher", "gotify", "pushdeer", "webhook":
		return true
	default:
		return false
	}
}

func parseRunHistory(data []byte, timezone *time.Location, skipped map[string]int) ([]runHistory, map[string]int, error) {
	rows, err := decodeList(data)
	if err != nil {
		return nil, skipped, err
	}
	result := make([]runHistory, 0, len(rows))
	for _, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			skipped["invalid_run_history"]++
			continue
		}
		item := runHistory{
			sourceID: cleanText(row["id"]), taskID: cleanText(row["task_id"]),
			taskName: cleanText(row["task_name"]), command: cleanText(row["command"]),
			message: cleanText(row["message"]),
			logFile: row["log_file"],
		}
		if !validText(item.sourceID, 200, false) || !validText(item.taskID, 200, true) ||
			!validText(item.taskName, 200, true) || !validText(item.command, 65536, true) || !validText(item.message, 12000, true) {
			skipped["invalid_run_history"]++
			continue
		}
		if item.taskName == "" {
			item.taskName = item.taskID
			if item.taskName == "" {
				item.taskName = "旧版任务"
			}
		}
		item.source = cleanText(row["source"])
		if item.source != "manual" && item.source != "cron" && item.source != "retry" {
			skipped["unsupported_run_history_source"]++
			continue
		}
		var valid bool
		item.status, valid = legacyRunStatus(cleanText(row["status"]), &item.message)
		if !valid {
			skipped["invalid_run_history"]++
			continue
		}
		item.retryAttempt = int(intValue(row["retry_attempt"], 0, 0, 5))
		item.maxRetries = int(intValue(row["max_retries"], 0, 0, 5))
		if item.maxRetries < item.retryAttempt {
			item.maxRetries = item.retryAttempt
		}
		if start, ok := importedTimeIn(row["start_at"], timezone); ok {
			item.startAt = &start
		} else if cleanText(row["start_at"]) != "" {
			skipped["invalid_run_history_start_time"]++
		}
		if end, ok := importedTimeIn(row["end_at"], timezone); ok {
			item.endAt = &end
		} else if cleanText(row["end_at"]) != "" {
			skipped["invalid_run_history_end_time"]++
		}
		item.duration, ok = historyDuration(row["duration_seconds"])
		if !ok {
			skipped["invalid_run_history_duration"]++
		}
		item.returnCode, ok = historyReturnCode(row["return_code"])
		if !ok {
			skipped["invalid_run_history_return_code"]++
		}
		if item.duration == nil && item.startAt != nil && item.endAt != nil {
			start, startErr := time.Parse(time.RFC3339Nano, *item.startAt)
			end, endErr := time.Parse(time.RFC3339Nano, *item.endAt)
			if startErr == nil && endErr == nil && !end.Before(start) {
				duration := end.Sub(start).Seconds()
				item.duration = &duration
			}
		}
		result = append(result, item)
	}
	return result, skipped, nil
}

func legacyRunStatus(value string, message *string) (string, bool) {
	switch value {
	case "success", "failed", "timeout", "stopped", "start_failed", "unknown":
		return value, true
	case "starting", "delaying", "queued", "running", "retry_wait", "stopping":
		note := "旧实例未终止的运行状态无法确认，导入后按结果未知处理。"
		*message = appendMessage(*message, note)
		return "unknown", true
	default:
		return "", false
	}
}

func historyDuration(value any) (*float64, bool) {
	if value == nil {
		return nil, true
	}
	var text string
	switch value := value.(type) {
	case json.Number:
		text = value.String()
	case string:
		text = strings.TrimSpace(value)
	default:
		return nil, false
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil || number < 0 || math.IsNaN(number) || math.IsInf(number, 0) {
		return nil, false
	}
	return &number, true
}

func historyReturnCode(value any) (*int64, bool) {
	if value == nil {
		return nil, true
	}
	var number int64
	switch value := value.(type) {
	case json.Number:
		parsed, err := value.Int64()
		if err != nil {
			return nil, false
		}
		number = parsed
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return nil, false
		}
		number = parsed
	default:
		return nil, false
	}
	if number < -(1<<53-1) || number > 1<<53-1 {
		return nil, false
	}
	return &number, true
}

func parseCollections(data []byte, warnings []string, skipped map[string]int) ([]collection, []string, map[string]int, error) {
	rows, err := decodeList(data)
	if err != nil {
		return nil, warnings, skipped, err
	}
	result := make([]collection, 0, len(rows))
	for index, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			skipped["invalid_collection"]++
			warnings = append(warnings, fmt.Sprintf("collections[%d] is not an object", index))
			continue
		}
		id := cleanText(row["id"])
		name := cleanText(row["name"])
		if name == "" {
			name = "未命名合集"
		}
		remark := cleanText(row["remark"])
		if !validText(id, 200, false) || !validText(name, 200, false) || !validText(remark, 2000, true) {
			skipped["invalid_collection"]++
			warnings = append(warnings, fmt.Sprintf("collections[%d] has invalid ID or text fields", index))
			continue
		}
		created, createdOK := importedTime(row["created_at"])
		updated, updatedOK := importedTime(row["updated_at"])
		if !createdOK || !updatedOK {
			warnings = append(warnings, fmt.Sprintf("collections[%d] had a missing or unrecognized timestamp; import time was used", index))
		}
		result = append(result, collection{id: id, name: name, remark: remark, createdAt: created, updatedAt: updated})
	}
	return result, warnings, skipped, nil
}

func parseTasks(data []byte, warnings []string, skipped map[string]int, legacyScriptsRoot string) ([]task, []string, map[string]int, error) {
	rows, err := decodeList(data)
	if err != nil {
		return nil, warnings, skipped, err
	}
	result := make([]task, 0, len(rows))
	for index, value := range rows {
		row, ok := value.(map[string]any)
		if !ok {
			skipped["invalid_task"]++
			warnings = append(warnings, fmt.Sprintf("tasks[%d] is not an object", index))
			continue
		}
		item := task{
			id: cleanText(row["id"]), name: cleanText(row["name"]), remark: cleanText(row["remark"]),
			command: cleanText(row["command"]), cron: cleanText(row["cron"]), configPath: cleanText(row["config_path"]),
			collectionID: cleanText(row["collection_id"]), proxyID: cleanText(row["proxy_id"]),
			enabled: boolValue(row["enabled"], true), pinned: boolValue(row["pinned"], false),
			runCount: intValue(row["run_count"], 0, 0, math.MaxInt64), env: parseEnvMap(row["env"]),
			notifyMode: "none", delayMode: "none", retryInterval: 60,
		}
		if item.name == "" {
			item.name = item.command
		}
		if item.name == "" {
			item.name = "未命名任务"
		}
		var notifyValid bool
		item.notifyMode, item.notifyIDs, notifyValid = taskNotification(row)
		if !notifyValid {
			skipped["invalid_task"]++
			warnings = append(warnings, fmt.Sprintf("tasks[%d] has an invalid notification policy", index))
			continue
		}
		item.configPath = rebaseLegacyPath(item.configPath, legacyScriptsRoot)
		var unresolvedPath bool
		item.command, unresolvedPath = rebaseLegacyTaskCommands(item.command, legacyScriptsRoot)
		if unresolvedPath {
			warnings = append(warnings, fmt.Sprintf("tasks[%d] contains an absolute script path outside the legacy scripts directory; it may need manual repair", index))
		}
		if item.configPath == "" && cleanText(row["config_path"]) != "" {
			skipped["invalid_task"]++
			warnings = append(warnings, fmt.Sprintf("tasks[%d] has a configuration path outside the legacy scripts directory", index))
			continue
		}
		item.delayMode, item.delaySeconds = delayValues(row["random_delay"])
		item.retryAttempts, item.retryInterval = retryValues(row)
		if last := cleanText(row["last_run_at"]); last != "" {
			if normalized, ok := importedTime(last); ok {
				item.lastRunAt = &normalized
			} else {
				warnings = append(warnings, fmt.Sprintf("tasks[%d] had an invalid last-run timestamp; it was cleared", index))
			}
		}
		var createdOK, updatedOK bool
		item.createdAt, createdOK = importedTime(row["created_at"])
		item.updatedAt, updatedOK = importedTime(row["updated_at"])
		if !createdOK || !updatedOK {
			warnings = append(warnings, fmt.Sprintf("tasks[%d] had a missing or unrecognized timestamp; import time was used", index))
		}
		if !validTask(item) {
			skipped["invalid_task"]++
			warnings = append(warnings, fmt.Sprintf("tasks[%d] has fields not supported by fls-go", index))
			continue
		}
		result = append(result, item)
	}
	return result, warnings, skipped, nil
}

func rebaseLegacyPath(value, legacyScriptsRoot string) string {
	if value == "" {
		return ""
	}
	value = strings.ReplaceAll(value, "\\", "/")
	if !isLegacyAbsolute(value) {
		return filepath.ToSlash(filepath.Clean(filepath.FromSlash(value)))
	}
	root, err := filepath.Abs(legacyScriptsRoot)
	if err == nil && filepath.IsAbs(filepath.FromSlash(value)) {
		candidate, candidateErr := filepath.Abs(filepath.FromSlash(value))
		if candidateErr == nil {
			relative, relErr := filepath.Rel(root, candidate)
			if relErr == nil && relative != "." && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative) {
				return filepath.ToSlash(relative)
			}
		}
	}
	// Legacy commands can retain an absolute path from before the installation
	// was moved, including a Windows path imported on a different OS.
	parts := strings.Split(strings.Trim(value, "/"), "/")
	for index := len(parts) - 2; index >= 0; index-- {
		if strings.EqualFold(parts[index], "scripts") {
			relative := strings.Join(parts[index+1:], "/")
			if files.ValidPath(relative) {
				return relative
			}
			return ""
		}
	}
	return ""
}

func isLegacyAbsolute(value string) bool {
	if filepath.IsAbs(filepath.FromSlash(value)) || strings.HasPrefix(value, "//") {
		return true
	}
	return len(value) >= 3 && ((value[0] >= 'a' && value[0] <= 'z') || (value[0] >= 'A' && value[0] <= 'Z')) && value[1] == ':' && value[2] == '/'
}

func rebaseLegacyTaskCommands(command, legacyScriptsRoot string) (string, bool) {
	normalized := strings.ReplaceAll(strings.ReplaceAll(command, "\r\n", "\n"), "\r", "\n")
	lines := strings.Split(normalized, "\n")
	changed := false
	unresolved := false
	for index, line := range lines {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "task ") && !strings.HasPrefix(trimmed, "task\t") {
			continue
		}
		words, ok := splitLegacyWords(trimmed)
		if !ok || len(words) < 2 || words[0] != "task" || !isLegacyAbsolute(strings.ReplaceAll(words[1], "\\", "/")) {
			continue
		}
		relative := rebaseLegacyPath(words[1], legacyScriptsRoot)
		if relative == "" {
			unresolved = true
			continue
		}
		words[1] = filepath.FromSlash(relative)
		leading := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		lines[index] = leading + joinLegacyWords(words)
		changed = true
	}
	if !changed {
		return command, unresolved
	}
	return strings.Join(lines, "\n"), unresolved
}

func splitLegacyWords(value string) ([]string, bool) {
	words := make([]string, 0)
	var word strings.Builder
	var quote rune
	started, escaped := false, false
	for _, character := range value {
		if escaped {
			if quote == '"' && character != '"' && character != '\\' {
				word.WriteRune('\\')
			}
			word.WriteRune(character)
			started, escaped = true, false
			continue
		}
		if quote == '\'' {
			if character == '\'' {
				quote = 0
			} else {
				word.WriteRune(character)
			}
			started = true
			continue
		}
		if quote == '"' {
			switch character {
			case '"':
				quote = 0
			case '\\':
				escaped = true
			default:
				word.WriteRune(character)
			}
			started = true
			continue
		}
		switch {
		case character == '\'' || character == '"':
			quote, started = character, true
		case character == '\\':
			escaped, started = true, true
		case character == ' ' || character == '\t':
			if started {
				words = append(words, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteRune(character)
			started = true
		}
	}
	if escaped || quote != 0 {
		return nil, false
	}
	if started {
		words = append(words, word.String())
	}
	return words, true
}

func joinLegacyWords(words []string) string {
	quoted := make([]string, len(words))
	for index, word := range words {
		if word != "" && strings.IndexFunc(word, func(character rune) bool {
			return !(character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character >= '0' && character <= '9' || strings.ContainsRune("_@%+=:,./-", character))
		}) == -1 {
			quoted[index] = word
			continue
		}
		quoted[index] = "'" + strings.ReplaceAll(word, "'", "'\\''") + "'"
	}
	return strings.Join(quoted, " ")
}

func taskNotification(row map[string]any) (string, []string, bool) {
	if notify, ok := row["notify"].(map[string]any); ok {
		mode := cleanText(notify["mode"])
		if mode == "" {
			mode = "none"
		}
		if mode == "none" || mode == "default" {
			return mode, nil, true
		}
		if mode == "custom" {
			values, ok := notify["ids"].([]any)
			if !ok {
				return "", nil, false
			}
			ids := uniqueIDs(values)
			return "custom", ids, len(ids) > 0
		}
		return "", nil, false
	}
	if old, ok := row["notify_ids"].([]any); ok {
		hasNone, hasDefault := false, false
		custom := make([]string, 0, len(old))
		for _, value := range old {
			id := cleanText(value)
			switch id {
			case "__none__":
				hasNone = true
			case "__default__":
				hasDefault = true
			case "":
			default:
				custom = append(custom, id)
			}
		}
		if hasNone {
			return "none", nil, true
		}
		if hasDefault {
			return "default", nil, true
		}
		custom = uniqueStrings(custom)
		if len(custom) > 0 {
			return "custom", custom, true
		}
	}
	return "none", nil, true
}

func uniqueIDs(values []any) []string {
	ids := make([]string, 0, len(values))
	for _, value := range values {
		if id := cleanText(value); id != "" {
			ids = append(ids, id)
		}
	}
	return uniqueStrings(ids)
}

func uniqueStrings(values []string) []string {
	result := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		if value != "" && !seen[value] {
			result = append(result, value)
			seen[value] = true
		}
	}
	return result
}

func validTask(item task) bool {
	if !validText(item.id, 200, false) || strings.ContainsAny(item.id, "\r\n\t") || !validText(item.name, 200, false) || !validText(item.remark, 2000, true) || !validText(item.command, 65536, false) || !validText(item.cron, 300, true) {
		return false
	}
	if item.cron != "" && scheduler.Validate(item.cron, time.UTC) != nil {
		return false
	}
	if item.notifyMode != "none" && item.notifyMode != "default" && item.notifyMode != "custom" {
		return false
	}
	if item.configPath != "" && !files.ValidPath(item.configPath) {
		return false
	}
	if item.collectionID != "" && (!validText(item.collectionID, 200, false) || strings.ContainsAny(item.collectionID, "\r\n\t")) {
		return false
	}
	if item.proxyID != "" && (!validText(item.proxyID, 200, false) || strings.ContainsAny(item.proxyID, "\r\n\t")) {
		return false
	}
	if item.runCount < 0 || item.retryAttempts < 0 || item.retryAttempts > 5 || item.retryInterval < 5 || item.retryInterval > 3600 || item.delaySeconds < 0 || item.delaySeconds > 120 {
		return false
	}
	for key, value := range item.env {
		if !envPattern.MatchString(key) || len(value) > store.MaxSecretSize || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return false
		}
	}
	return true
}

func parseEnv(data []byte) (map[string]string, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var raw map[string]any
	if err := decoder.Decode(&raw); err != nil || raw == nil {
		return nil, errors.Join(ErrSource, err)
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, ErrSource
	}
	env := parseEnvMap(raw)
	if len(env) > 2000 {
		return nil, ErrSource
	}
	for key, value := range env {
		if !envPattern.MatchString(key) || len(value) > store.MaxSecretSize || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
			return nil, ErrSource
		}
	}
	return env, nil
}

func parseEnvMap(value any) map[string]string {
	values, ok := value.(map[string]any)
	if !ok {
		return map[string]string{}
	}
	result := make(map[string]string)
	for key, value := range values {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if value == nil {
			result[key] = ""
		} else if text, ok := value.(string); ok {
			result[key] = text
		} else if number, ok := value.(json.Number); ok {
			result[key] = number.String()
		} else {
			result[key] = fmt.Sprint(value)
		}
	}
	return result
}

func delayValues(value any) (string, int) {
	input, ok := value.(map[string]any)
	if !ok {
		return "none", 0
	}
	mode := cleanText(input["mode"])
	seconds := int(intValue(input["seconds"], 0, 0, 120))
	if mode != "none" && mode != "default" && mode != "custom" {
		return "none", 0
	}
	if mode != "custom" {
		seconds = 0
	}
	return mode, seconds
}

func retryValues(row map[string]any) (int, int) {
	value, ok := row["retry"].(map[string]any)
	if !ok {
		return int(intValue(row["retry_count"], 0, 0, 5)), 60
	}
	return int(intValue(value["attempts"], 0, 0, 5)), int(intValue(value["interval_seconds"], 60, 5, 3600))
}

func cleanText(value any) string {
	if value == nil {
		return ""
	}
	switch value := value.(type) {
	case string:
		return strings.TrimSpace(value)
	case json.Number:
		return value.String()
	default:
		return strings.TrimSpace(fmt.Sprint(value))
	}
}

func validText(value string, max int, empty bool) bool {
	return utf8.ValidString(value) && len([]byte(value)) <= max && (empty || value != "") && !strings.ContainsRune(value, 0)
}

func boolValue(value any, fallback bool) bool {
	switch value := value.(type) {
	case bool:
		return value
	case json.Number:
		number, err := value.Float64()
		return err == nil && number != 0
	case string:
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "1", "true", "yes", "on", "enabled", "enable":
			return true
		case "0", "false", "no", "off", "disabled", "disable", "":
			return false
		}
	}
	return fallback
}

func intValue(value any, fallback, min, max int64) int64 {
	var number int64
	switch value := value.(type) {
	case json.Number:
		parsed, err := value.Int64()
		if err != nil {
			return fallback
		}
		number = parsed
	case string:
		parsed, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return fallback
		}
		number = parsed
	default:
		return fallback
	}
	if number < min {
		return min
	}
	if number > max {
		return max
	}
	return number
}

func importedTime(value any) (string, bool) {
	return importedTimeIn(value, time.UTC)
}

func importedTimeIn(value any, location *time.Location) (string, bool) {
	text := cleanText(value)
	if text == "" {
		return time.Now().UTC().Format(time.RFC3339Nano), false
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if parsed, err := time.ParseInLocation(layout, text, location); err == nil {
			return parsed.UTC().Format(time.RFC3339Nano), true
		}
	}
	return time.Now().UTC().Format(time.RFC3339Nano), false
}

func cloneCounts(source map[string]int) map[string]int {
	result := make(map[string]int, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}
