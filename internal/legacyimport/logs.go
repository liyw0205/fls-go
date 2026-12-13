package legacyimport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"fls-go/internal/files"
	"fls-go/internal/platform"
	"fls-go/internal/runner"
	"fls-go/internal/store"
)

var ErrLogsPending = errors.New("legacy log import is unresolved; stop the service and resume import-legacy with the original source and --include-logs --apply")
var logsPhase = filePhase{"logs", "log", ErrLogsPending}

type LogReference struct {
	SourceID   string `json:"source_id"`
	RunID      string `json:"run_id"`
	SourcePath string `json:"source_path,omitempty"`
	LogID      string `json:"log_id,omitempty"`
	State      string `json:"state"`
}

// Recorded absolute paths are rebased, never opened. Only the old log directory
// and portable leaf names are accepted; a moved installation keeps its references.
func legacyLogName(value any) (string, string) {
	if value == nil {
		return "", "no_reference"
	}
	text, ok := value.(string)
	if ok && text == "" {
		return "", "no_reference"
	}
	if !ok || len(text) > 4096 || strings.TrimSpace(text) != text {
		return "", "invalid_reference"
	}
	normalized := strings.ReplaceAll(text, "\\", "/")
	for _, part := range strings.Split(normalized, "/") {
		if part == "." || part == ".." {
			return "", "invalid_reference"
		}
	}
	name := path.Base(normalized)
	if len(name) > 255 || !files.ValidPath(name) || !strings.HasSuffix(name, ".log") {
		return "", "invalid_reference"
	}
	if normalized != name {
		absolute := path.IsAbs(normalized) || len(normalized) >= 3 && normalized[1] == ':' && normalized[2] == '/'
		if strings.HasPrefix(normalized, "//") || path.Clean(normalized) != normalized || path.Base(path.Dir(normalized)) != "log" || !absolute && normalized != "log/"+name {
			return "", "invalid_reference"
		}
	}
	return name, "mapped"
}

func importedLogID(sourceHash, name string) string {
	sum := sha256.Sum256([]byte("legacy-log-v1\x00" + sourceHash + "\x00" + name))
	return "log_" + hex.EncodeToString(sum[:16])
}

func logRoots(sourceRoot, targetRoot string, create bool) (*files.Service, *files.Service, error) {
	sourcePath, targetPath, err := importPaths(sourceRoot, targetRoot)
	if err != nil {
		return nil, nil, err
	}
	if create {
		root, err := os.OpenRoot(targetPath)
		if err != nil {
			return nil, nil, err
		}
		err = root.Mkdir("log", 0700)
		if errors.Is(err, os.ErrExist) {
			err = nil
		}
		if err == nil {
			err = platform.SyncDirectory(root)
		}
		root.Close()
		if err != nil {
			return nil, nil, err
		}
	}
	destination, err := files.OpenDirectory(targetPath, "log")
	if errors.Is(err, os.ErrNotExist) && !create {
		err = nil
	}
	if err != nil {
		return nil, nil, err
	}
	if destination != nil {
		info, err := os.Lstat(filepath.Join(targetPath, "log"))
		if err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
			destination.Close()
			return nil, nil, errors.Join(store.ErrUnsafePath, err)
		}
	}
	source, err := files.OpenDirectory(sourcePath, "log")
	if errors.Is(err, os.ErrNotExist) {
		return nil, destination, nil
	}
	if err != nil {
		if destination != nil {
			destination.Close()
		}
		return nil, nil, errors.Join(ErrSource, err)
	}
	return source, destination, nil
}

func logPlan(ctx context.Context, target *store.Store, source, destination *files.Service, input source, prospective bool) (FileReport, error) {
	report := FileReport{Files: []FileItem{}, Skipped: []string{}, References: []LogReference{}}
	seen := map[string]bool{}
	groups := map[string][]int{}
	for _, item := range input.runHistory {
		reference := LogReference{SourceID: item.sourceID, RunID: importedRunID(item.sourceID)}
		reference.SourcePath, reference.State = legacyLogName(item.logFile)
		if seen[item.sourceID] {
			reference.State = "duplicate_history"
		}
		seen[item.sourceID] = true
		if reference.State == "mapped" {
			var ownerID, ownerHash, principal sql.NullString
			err := target.DB.QueryRowContext(ctx, `SELECT o.source_id,o.source_manifest_sha256,o.principal FROM runs r
LEFT JOIN legacy_run_owners o ON o.run_id=r.id WHERE r.id=?`, reference.RunID).Scan(&ownerID, &ownerHash, &principal)
			if errors.Is(err, sql.ErrNoRows) {
				if !prospective {
					reference.State = "unmapped_history"
				}
			} else if err != nil {
				return report, err
			} else if !ownerID.Valid || ownerID.String != item.sourceID || !ownerHash.Valid || ownerHash.String != input.hash || principal.String != "admin" {
				reference.State = "ownership_conflict"
			}
			if reference.State == "mapped" {
				reference.LogID = importedLogID(input.hash, reference.SourcePath)
				var bound string
				err := target.DB.QueryRowContext(ctx, "SELECT log_id FROM legacy_run_logs WHERE run_id=?", reference.RunID).Scan(&bound)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return report, err
				}
				if err == nil && bound != reference.LogID {
					reference.State = "binding_conflict"
				} else {
					groups[reference.SourcePath] = append(groups[reference.SourcePath], len(report.References))
				}
			}
		}
		report.References = append(report.References, reference)
	}
	if len(groups) > files.MaxEntries {
		return report, files.ErrTooLarge
	}
	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)
	manifest := sha256.New()
	fmt.Fprintf(manifest, "fls-go-log-import-v1\x00%s\x00", input.hash)
	var total int64
	for _, name := range names {
		var item files.ImportFile
		err := os.ErrNotExist
		if source != nil {
			item, err = source.ImportSnapshot(ctx, name)
		}
		if err != nil {
			state := "missing"
			if errors.Is(err, files.ErrUnsafe) || errors.Is(err, files.ErrInvalid) {
				state = "unsafe"
			} else if !errors.Is(err, os.ErrNotExist) {
				return report, errors.Join(ErrSource, err)
			}
			for _, index := range groups[name] {
				report.References[index].State = state
				report.References[index].LogID = ""
			}
			report.Skipped = append(report.Skipped, name+":"+state)
			continue
		}
		total += item.Size
		if total > files.MaxSnapshot {
			return report, files.ErrTooLarge
		}
		item.Path, item.Mode = importedLogID(input.hash, name)+".log", 0600
		encoded, _ := json.Marshal(item)
		manifest.Write(encoded)
		manifest.Write([]byte{0})
		state := "new"
		if destination != nil {
			state, err = destination.ImportDisposition(ctx, item)
			if err != nil {
				return report, err
			}
			if state == "identical" {
				file, openErr := destination.OpenImported(ctx, item, "")
				if openErr == nil {
					_, openErr = runner.LogIdentity(file)
					openErr = errors.Join(openErr, file.Close())
				}
				if errors.Is(openErr, files.ErrUnsafe) || errors.Is(openErr, files.ErrUpdateUnknown) || errors.Is(openErr, runner.ErrLog) {
					state = "unsafe"
				} else if openErr != nil {
					return report, openErr
				}
			}
		}
		var storedPath, storedHash sql.NullString
		var storedSize sql.NullInt64
		err = target.DB.QueryRowContext(ctx, `SELECT f.source_path,f.content_sha256,f.size FROM logs l
LEFT JOIN legacy_log_files f ON f.log_id=l.id WHERE l.id=?`, strings.TrimSuffix(item.Path, ".log")).Scan(&storedPath, &storedHash, &storedSize)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return report, err
		}
		if err == nil && (!storedPath.Valid || storedPath.String != name || storedHash.String != item.ContentSHA256 || storedSize.Int64 != item.Size) {
			state = "conflict"
		}
		runIDs := make([]string, 0, len(groups[name]))
		for _, index := range groups[name] {
			runIDs = append(runIDs, report.References[index].RunID)
		}
		sort.Strings(runIDs)
		report.Files = append(report.Files, FileItem{ImportFile: item, State: state, SourcePath: name, RunIDs: runIDs})
	}
	encoded, _ := json.Marshal(report.References)
	manifest.Write(encoded)
	report.SourceSHA256 = hex.EncodeToString(manifest.Sum(nil))
	countFiles(&report)
	return report, nil
}

func PreviewLogs(ctx context.Context, target *store.Store, sourceRoot, targetRoot string) (FileReport, error) {
	return importLogs(ctx, target, sourceRoot, targetRoot, false)
}

func ApplyLogs(ctx context.Context, target *store.Store, sourceRoot, targetRoot string) (FileReport, error) {
	return importLogs(ctx, target, sourceRoot, targetRoot, true)
}

func importLogs(ctx context.Context, target *store.Store, sourceRoot, targetRoot string, apply bool) (FileReport, error) {
	input, err := readSource(sourceRoot)
	if err != nil {
		return FileReport{}, err
	}
	source, destination, err := logRoots(sourceRoot, targetRoot, apply)
	if err != nil {
		return FileReport{}, err
	}
	if source != nil {
		defer source.Close()
	}
	if destination != nil {
		defer destination.Close()
	}
	report, err := logPlan(ctx, target, source, destination, input, !apply)
	if err != nil {
		return report, err
	}
	if !apply {
		hash := report.SourceSHA256
		report, _, _, err = savedFilePlan(ctx, target, report, logsPhase)
		if err == nil && !report.AlreadyRun && report.SourceSHA256 != hash {
			err = ErrLogsPending
		}
		return report, err
	}
	return applyFilePlan(ctx, target, source, destination, report, logsPhase, func(id string, report *FileReport) (func(*sql.Tx) error, error) {
		return prepareLogBindings(ctx, target, destination, input.hash, id, *report)
	})
}

func prepareLogBindings(ctx context.Context, target *store.Store, destination *files.Service, sourceHash, migrationID string, report FileReport) (func(*sql.Tx) error, error) {
	type binding struct {
		item     FileItem
		identity string
	}
	var bindings []binding
	for _, item := range report.Files {
		if item.State != "copied" && item.State != "identical" {
			continue
		}
		var expected string
		if item.State == "copied" {
			var encoded string
			if err := target.DB.QueryRowContext(ctx, "SELECT diagnostic_json FROM legacy_records WHERE migration_id=? AND source_type='log' AND source_id=?", migrationID, item.Path).Scan(&encoded); err != nil {
				return nil, err
			}
			var diagnostic fileDiagnostic
			if err := json.Unmarshal([]byte(encoded), &diagnostic); err != nil {
				return nil, err
			}
			expected = diagnostic.Record.Identity
			if expected == "" {
				return nil, ErrLogsPending
			}
		}
		file, err := destination.OpenImported(ctx, item.ImportFile, expected)
		if err != nil {
			return nil, err
		}
		identity, err := runner.LogIdentity(file)
		err = errors.Join(err, file.Close())
		if err != nil {
			return nil, err
		}
		bindings = append(bindings, binding{item, identity})
	}
	return func(tx *sql.Tx) error {
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for _, entry := range bindings {
			item := entry.item
			id := strings.TrimSuffix(item.Path, ".log")
			if _, err := tx.ExecContext(ctx, `INSERT INTO logs(id,relative_path,source,resource_type,resource_id,file_identity_json,created_at,updated_at)
VALUES(?,?,'legacy','legacy_run',NULL,?,?,?) ON CONFLICT(id) DO NOTHING`, id, item.Path, entry.identity, now, now); err != nil {
				return err
			}
			var matching int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM logs WHERE id=? AND relative_path=? AND source='legacy'
AND resource_type='legacy_run' AND resource_id IS NULL AND file_identity_json=?`, id, item.Path, entry.identity).Scan(&matching); err != nil || matching != 1 {
				return errors.Join(ErrLogsPending, err)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO legacy_log_files(log_id,migration_id,source_path,content_sha256,size)
VALUES(?,?,?,?,?) ON CONFLICT(log_id) DO NOTHING`, id, migrationID, item.SourcePath, item.ContentSHA256, item.Size); err != nil {
				return err
			}
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM legacy_log_files WHERE log_id=? AND source_path=? AND content_sha256=? AND size=?", id, item.SourcePath, item.ContentSHA256, item.Size).Scan(&matching); err != nil || matching != 1 {
				return errors.Join(ErrLogsPending, err)
			}
			for _, runID := range item.RunIDs {
				if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM legacy_run_owners WHERE run_id=? AND source_manifest_sha256=? AND principal='admin'", runID, sourceHash).Scan(&matching); err != nil || matching != 1 {
					return errors.Join(ErrLogsPending, err)
				}
				if _, err := tx.ExecContext(ctx, "INSERT INTO legacy_run_logs(run_id,log_id) VALUES(?,?) ON CONFLICT(run_id) DO NOTHING", runID, id); err != nil {
					return err
				}
				var bound string
				if err := tx.QueryRowContext(ctx, "SELECT log_id FROM legacy_run_logs WHERE run_id=?", runID).Scan(&bound); err != nil || bound != id {
					return errors.Join(ErrLogsPending, err)
				}
			}
		}
		return nil
	}, nil
}
