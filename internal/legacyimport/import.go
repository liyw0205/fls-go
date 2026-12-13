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
	SourceSHA256 string         `json:"source_sha256"`
	AlreadyRun   bool           `json:"already_run"`
	Applied      bool           `json:"applied"`
	Collections  int            `json:"collections"`
	Tasks        int            `json:"tasks"`
	GlobalEnv    int            `json:"global_env"`
	Skipped      map[string]int `json:"skipped"`
	Warnings     []string       `json:"warnings"`
}

type source struct {
	hash        string
	collections []collection
	tasks       []task
	globalEnv   map[string]string
	warnings    []string
	skipped     map[string]int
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
	delayMode                                   string
	delaySeconds, retryAttempts, retryInterval  int
	env                                         map[string]string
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
	for _, item := range plan.tasks {
		if err := insertTask(ctx, tx, target, item); err != nil {
			return Report{}, fmt.Errorf("import task %q: %w", item.id, err)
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
	collections   []collection
	tasks         []task
	globalEnvKeys []string
	skipped       map[string]int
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
		Collections int            `json:"collections"`
		Tasks       int            `json:"tasks"`
		GlobalEnv   int            `json:"global_env"`
		Skipped     map[string]int `json:"skipped"`
	}
	var warnings []string
	if err := json.Unmarshal([]byte(statsJSON), &stats); err != nil {
		return Report{}, false, err
	}
	if err := json.Unmarshal([]byte(warningsJSON), &warnings); err != nil {
		return Report{}, false, err
	}
	return Report{SourceSHA256: hash, AlreadyRun: true, Collections: stats.Collections, Tasks: stats.Tasks,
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
	plan.tasks, err = planTasks(ctx, db, input.tasks, ids, plan.skipped)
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
	return Report{SourceSHA256: input.hash, Collections: len(plan.collections), Tasks: len(plan.tasks),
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

func planTasks(ctx context.Context, db queryer, items []task, collectionIDs map[string]bool, skipped map[string]int) ([]task, error) {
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
		if item.proxyID != "" {
			skipped["unsupported_proxy_reference"]++
			continue
		}
		if item.notifyMode == "custom" {
			skipped["unsupported_notification_reference"]++
			continue
		}
		accepted = append(accepted, item)
	}
	return accepted, nil
}

func insertTask(ctx context.Context, tx *sql.Tx, target *store.Store, item task) error {
	notify, _ := json.Marshal(map[string]any{"mode": item.notifyMode, "ids": []string{}})
	delay, _ := json.Marshal(map[string]any{"mode": item.delayMode, "seconds": item.delaySeconds})
	retry, _ := json.Marshal(map[string]any{"attempts": item.retryAttempts, "interval_seconds": item.retryInterval})
	var collectionID any
	if item.collectionID != "" {
		collectionID = item.collectionID
	}
	var configPath any
	if item.configPath != "" {
		configPath = item.configPath
	}
	var lastRun any
	if item.lastRunAt != nil {
		lastRun = *item.lastRunAt
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tasks(id,name,remark,command,cron,config_path,collection_id,enabled,notify_json,delay_json,retry_json,pinned,run_count,created_at,updated_at,last_run_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, item.id, item.name, item.remark, item.command, item.cron, configPath, collectionID, item.enabled, string(notify), string(delay), string(retry), item.pinned, item.runCount, item.createdAt, item.updatedAt, lastRun); err != nil {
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

func recordImport(ctx context.Context, tx *sql.Tx, input source, report Report) error {
	var current int
	if err := tx.QueryRowContext(ctx, "SELECT max(version) FROM schema_migrations").Scan(&current); err != nil {
		return err
	}
	id := fmt.Sprintf("legacy_%d_%s", current, input.hash[:32])
	stats, err := json.Marshal(map[string]any{"collections": report.Collections, "tasks": report.Tasks, "global_env": report.GlobalEnv, "skipped": report.Skipped})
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
		"This import phase covers collections, tasks, and global environment only; run history, proxies, notification channels, scripts, and application settings are not imported.",
	}}
	filesToRead := []string{"collections.json", "tasks.json", "global_env.json"}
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
		case "global_env.json":
			input.globalEnv, err = parseEnv(data)
		}
		if err != nil {
			return source{}, errors.Join(ErrSource, err)
		}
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
		item.notifyMode, notifyValid = notificationMode(row)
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
	if !filepath.IsAbs(value) {
		return filepath.ToSlash(filepath.Clean(filepath.FromSlash(value)))
	}
	root, err := filepath.Abs(legacyScriptsRoot)
	if err != nil {
		return ""
	}
	candidate, err := filepath.Abs(filepath.FromSlash(value))
	if err != nil {
		return ""
	}
	relative, err := filepath.Rel(root, candidate)
	if err != nil || relative == "." || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return ""
	}
	return filepath.ToSlash(relative)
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
		if !ok || len(words) < 2 || words[0] != "task" || !filepath.IsAbs(words[1]) {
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

func notificationMode(row map[string]any) (string, bool) {
	if notify, ok := row["notify"].(map[string]any); ok {
		mode := cleanText(notify["mode"])
		if mode == "" {
			mode = "none"
		}
		if mode == "none" || mode == "default" {
			return mode, true
		}
		if mode == "custom" {
			ids, ok := notify["ids"].([]any)
			return "custom", ok && len(ids) > 0
		}
		return "", false
	}
	if old, ok := row["notify_ids"].([]any); ok {
		hasNone, hasDefault := false, false
		custom := false
		for _, value := range old {
			switch cleanText(value) {
			case "__none__":
				hasNone = true
			case "__default__":
				hasDefault = true
			case "":
			default:
				custom = true
			}
		}
		if hasNone {
			return "none", true
		}
		if hasDefault {
			return "default", true
		}
		if custom {
			return "custom", true
		}
	}
	return "none", true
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
	text := cleanText(value)
	if text == "" {
		return time.Now().UTC().Format(time.RFC3339Nano), false
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if parsed, err := time.Parse(layout, text); err == nil {
			return parsed.UTC().Format(time.RFC3339Nano), true
		}
		if parsed, err := time.ParseInLocation(layout, text, time.Local); err == nil {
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
