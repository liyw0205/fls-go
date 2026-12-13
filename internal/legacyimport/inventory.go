package legacyimport

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"fls-go/internal/store"
)

type InventoryItem struct {
	Path         string `json:"path"`
	Policy       string `json:"policy"`
	Reason       string `json:"reason"`
	State        string `json:"state"`
	Unit         string `json:"unit"`
	SourceCount  *int   `json:"source_count"`
	SourceSHA256 string `json:"source_sha256,omitempty"`
}

type TargetCounts struct {
	Collections          int `json:"collections"`
	Tasks                int `json:"tasks"`
	RunHistory           int `json:"run_history"`
	Proxies              int `json:"proxies"`
	NotificationChannels int `json:"notification_channels"`
	NotificationDefaults int `json:"notification_defaults"`
	GlobalEnv            int `json:"global_env"`
	Settings             int `json:"settings_fields"`
	LogFiles             int `json:"log_files"`
	LogBindings          int `json:"log_bindings"`
}

type InventoryReport struct {
	SourceSHA256 string          `json:"source_sha256"`
	Items        []InventoryItem `json:"items"`
	TargetBefore TargetCounts    `json:"target_before"`
	TargetAfter  *TargetCounts   `json:"target_after"`
}

type inventorySpec struct {
	path, shape, policy, reason string
}

// These paths come from the old storage owners, not a recursive filesystem scan.
var inventorySpecs = []inventorySpec{
	{"data/collections.json", "list", "json_import", "collections"},
	{"data/tasks.json", "list", "json_import", "tasks"},
	{"data/task_history.json", "list", "json_import", "run_snapshots_only"},
	{"data/global_env.json", "object", "json_import", "reencrypt_secrets"},
	{"data/proxies.json", "list", "json_import", "configuration_only"},
	{"data/config.json", "object", "partial", "notification_configuration_and_explicit_runtime_settings_only"},
	{"data/notify_history.json", "list", "not_migrated", "legacy_delivery_evidence_not_native_receipts"},
	{"data/proxy_diagnostics.json", "list", "not_migrated", "legacy_diagnostic_evidence_not_native_receipts"},
	{"data/script_debug_runs.json", "list", "not_migrated", "legacy_processes_not_adopted"},
	{"data/script_pull_jobs.json", "list", "not_migrated", "legacy_file_jobs_not_resumed"},
	{"data/script_repo_pull_jobs.json", "list", "not_migrated", "legacy_file_jobs_not_resumed"},
	{"data/script_import_jobs.json", "list", "not_migrated", "legacy_file_jobs_not_resumed"},
	{"data/script_renames.json", "list", "not_migrated", "legacy_file_jobs_not_resumed"},
	{"data/dependency_install_jobs.json", "object", "not_migrated", "legacy_installations_not_resumed"},
	{"data/online_install_jobs.json", "object", "not_migrated", "legacy_installations_not_resumed"},
	{"data/online_script_refresh_requests.json", "object", "not_migrated", "legacy_refreshes_not_resumed"},
	{"data/online_task_link_requests.json", "object", "not_migrated", "legacy_task_link_receipts_not_replayed"},
	{"data/online_task_import_requests.json", "object", "not_migrated", "legacy_task_import_receipts_not_replayed"},
	{"data/online_scripts_cache.json", "list", "not_migrated", "cache_requires_new_source_refresh"},
	{"data/online_script_refresh.json", "snapshot", "not_migrated", "legacy_refreshes_not_resumed"},
	{"data/scheduler_state.json", "snapshot", "not_migrated", "native_scheduler_rebuilds_state"},
	{"data/config_apply_state.json", "snapshot", "not_migrated", "legacy_reload_evidence_not_native_receipts"},
	{"data/proxy_checks_index.json", "object", "not_migrated", "legacy_diagnostic_index_not_native_receipts"},
	{"data/backup_jobs.json", "object", "not_migrated", "legacy_backup_jobs_not_resumed"},
}

var inventoryDirectories = []string{
	"data/config_requests", "data/task_bulk_requests", "data/task_save_requests",
	"data/collection_save_requests", "data/collection_delete_requests", "data/global_env_requests",
	"data/proxy_requests", "data/proxy_checks", "data/notify_requests", "data/native_notify_deliveries",
	"data/notify_test_requests", "data/notify_retry_requests", "data/script_file_requests",
	"data/script_rename_requests", "data/online_script_refresh_failures", "data/backup_requests",
	".backup_restore_requests", ".backup_native_commits", ".panel-control",
}

var inventoryMetadata = []string{
	"data/native_sessions.sqlite3", "data/secret_key.txt", "data/fls_code.json",
	"data/task_history_index.sqlite3", "data/fls-manager.pid", "data/fls-manager.lock", "data/backups",
	".fls-instance.json", ".fls-manager.lock", ".source-maintenance-active.lock",
	".source-maintenance-gates", ".backup_native_restore.lock",
}

// ReadTargetCounts takes one database snapshot, including actual imported log bindings.
func ReadTargetCounts(ctx context.Context, target *store.Store) (TargetCounts, error) {
	var counts TargetCounts
	err := target.DB.QueryRowContext(ctx, `SELECT
(SELECT count(*) FROM collections),(SELECT count(*) FROM tasks),(SELECT count(*) FROM runs),
(SELECT count(*) FROM proxies),(SELECT count(*) FROM notification_channels),(SELECT count(*) FROM notification_defaults),
(SELECT count(*) FROM environment),(SELECT count(*) FROM settings,json_each(settings.value_json)),
(SELECT count(*) FROM legacy_log_files),(SELECT count(*) FROM legacy_run_logs)`).Scan(
		&counts.Collections, &counts.Tasks, &counts.RunHistory, &counts.Proxies, &counts.NotificationChannels,
		&counts.NotificationDefaults, &counts.GlobalEnv, &counts.Settings, &counts.LogFiles, &counts.LogBindings)
	return counts, err
}

func inventoryError(err error) string {
	switch {
	case errors.Is(err, errSourceChanged):
		return "changed"
	case errors.Is(err, os.ErrNotExist):
		return "missing"
	case errors.Is(err, errSourceTooLarge):
		return "too_large"
	default:
		return "unsafe_or_unreadable"
	}
}

func countSourceRecords(data []byte, shape string) (int, error) {
	if shape == "list" {
		rows, err := decodeList(data)
		return len(rows), err
	}
	rows, err := decodeObject(data)
	if err != nil || len(rows) > maxSourceRows {
		return 0, errors.Join(ErrSource, err)
	}
	if shape == "snapshot" && len(rows) != 0 {
		return 1, nil
	}
	return len(rows), nil
}

func countReceiptFiles(root *os.Root, name string) (int, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return 0, err
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return 0, ErrSource
	}
	directory, err := root.OpenRoot(name)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, errors.Join(errSourceChanged, err)
		}
		return 0, err
	}
	defer directory.Close()
	opened, err := directory.Stat(".")
	if err != nil || !os.SameFile(before, opened) {
		return 0, errors.Join(errSourceChanged, err)
	}
	file, err := directory.Open(".")
	if err != nil {
		return 0, err
	}
	entries, readErr := file.ReadDir(maxSourceRows + 1)
	closeErr := file.Close()
	if readErr != nil && !errors.Is(readErr, io.EOF) || closeErr != nil {
		return 0, errors.Join(readErr, closeErr)
	}
	if len(entries) > maxSourceRows {
		return 0, errSourceTooLarge
	}
	count := 0
	for _, entry := range entries {
		if entry.Type()&os.ModeSymlink != 0 {
			return 0, ErrSource
		}
		if strings.HasSuffix(entry.Name(), ".json") {
			info, err := entry.Info()
			if err != nil || !info.Mode().IsRegular() {
				return 0, errors.Join(ErrSource, err)
			}
			count++
		}
	}
	after, err := root.Lstat(name)
	if err != nil || !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		return 0, errors.Join(errSourceChanged, err)
	}
	return count, nil
}

// Inspect reports source quantities and non-migration decisions without opening
// separate secret/session files, backup archives or signed action receipt contents.
func Inspect(ctx context.Context, target *store.Store, sourceRoot string) (InventoryReport, error) {
	data, absolute, err := openSourceData(sourceRoot)
	if err != nil {
		return InventoryReport{}, err
	}
	defer data.Close()
	root, err := os.OpenRoot(absolute)
	if err != nil {
		return InventoryReport{}, errors.Join(ErrSource, err)
	}
	defer root.Close()
	info, err := root.Lstat("data")
	opened, statErr := data.Stat(".")
	if err != nil || statErr != nil || !os.SameFile(info, opened) {
		return InventoryReport{}, errors.Join(ErrSource, err, statErr)
	}
	report := InventoryReport{Items: []InventoryItem{}}
	report.TargetBefore, err = ReadTargetCounts(ctx, target)
	if err != nil {
		return report, err
	}
	manifest := sha256.New()
	for index, spec := range inventorySpecs {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		name := strings.TrimPrefix(spec.path, "data/")
		item := InventoryItem{Path: spec.path, Policy: spec.policy, Reason: spec.reason, Unit: "records"}
		if spec.path == "data/config.json" || spec.path == "data/global_env.json" {
			item.Unit = "fields"
		} else if spec.shape == "snapshot" {
			item.Unit = "snapshots"
		}
		content, err := readSourceFile(data, name)
		if err != nil {
			item.State = inventoryError(err)
			if index < 6 && !errors.Is(err, errSourceMissing) {
				return report, errors.Join(ErrSource, err)
			}
			if errors.Is(err, errSourceMissing) {
				zero := 0
				item.SourceCount = &zero
				if index < 6 {
					fmt.Fprintf(manifest, "%s\x00missing\x00", name)
				}
			}
		} else {
			digest := sha256.Sum256(content)
			item.SourceSHA256 = hex.EncodeToString(digest[:])
			if index < 6 {
				fmt.Fprintf(manifest, "%s\x00%x\x00", name, digest)
			}
			count, err := countSourceRecords(content, spec.shape)
			if err != nil {
				item.State = "malformed"
			} else {
				item.State, item.SourceCount = "counted", &count
			}
		}
		report.Items = append(report.Items, item)
	}
	for _, path := range inventoryDirectories {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		owner, name := root, path
		if strings.HasPrefix(path, "data/") {
			owner, name = data, strings.TrimPrefix(path, "data/")
		}
		item := InventoryItem{Path: path, Policy: "not_migrated", Reason: "legacy_receipts_not_replayed_or_resigned", Unit: "json_files"}
		count, err := countReceiptFiles(owner, name)
		if err == nil {
			item.State, item.SourceCount = "counted", &count
		} else {
			item.State = inventoryError(err)
			if item.State == "missing" {
				item.SourceCount = &count
			}
		}
		report.Items = append(report.Items, item)
	}
	for _, path := range inventoryMetadata {
		item := InventoryItem{Path: path, Policy: "not_migrated", Reason: "instance_identity_or_archive_not_read", Unit: "paths"}
		owner, name := root, path
		if strings.HasPrefix(path, "data/") {
			owner, name = data, strings.TrimPrefix(path, "data/")
		}
		info, err := owner.Lstat(name)
		count := 0
		if err == nil && info.Mode()&os.ModeSymlink == 0 && (info.Mode().IsRegular() || info.IsDir()) {
			count, item.State, item.SourceCount = 1, "metadata_only", &count
		} else {
			item.State = inventoryError(err)
			if errors.Is(err, os.ErrNotExist) {
				item.SourceCount = &count
			}
		}
		report.Items = append(report.Items, item)
	}
	report.SourceSHA256 = hex.EncodeToString(manifest.Sum(nil))
	return report, nil
}
