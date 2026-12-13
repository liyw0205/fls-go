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
	"path/filepath"
	"time"

	"fls-go/internal/files"
	"fls-go/internal/store"
)

var ErrScriptsPending = errors.New("legacy script import is unresolved; stop the service and resume import-legacy with the original source and --include-scripts --apply")

type FileItem struct {
	files.ImportFile
	State      string   `json:"state"`
	SourcePath string   `json:"source_path,omitempty"`
	RunIDs     []string `json:"run_ids,omitempty"`
}

type FileReport struct {
	SourceSHA256 string         `json:"source_sha256"`
	AlreadyRun   bool           `json:"already_run"`
	Applied      bool           `json:"applied"`
	Copied       int            `json:"copied"`
	Identical    int            `json:"identical"`
	Conflicts    int            `json:"conflicts"`
	Pending      int            `json:"pending"`
	Files        []FileItem     `json:"files"`
	Skipped      []string       `json:"skipped"`
	References   []LogReference `json:"references,omitempty"`
}

type ScriptReport = FileReport

type filePhase struct {
	kind, recordType string
	pending          error
}

var scriptsPhase = filePhase{"scripts", "script", ErrScriptsPending}

type fileDiagnostic struct {
	Record files.ImportRecord `json:"record"`
	State  string             `json:"state"`
}

// CheckFilesReady prevents startup while script or log copy evidence is unresolved.
func CheckFilesReady(ctx context.Context, target *store.Store) error {
	var pending int
	if err := target.DB.QueryRowContext(ctx, "SELECT count(*) FROM migration_runs WHERE phase='scripts_pending'").Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		return ErrScriptsPending
	}
	if err := target.DB.QueryRowContext(ctx, "SELECT count(*) FROM migration_runs WHERE phase='logs_pending'").Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		return ErrLogsPending
	}
	return nil
}

func importPaths(sourceRoot, targetRoot string) (string, string, error) {
	sourcePath, err := filepath.Abs(sourceRoot)
	if err != nil {
		return "", "", err
	}
	targetPath, err := filepath.Abs(targetRoot)
	if err != nil {
		return "", "", err
	}
	paths := [2]string{sourcePath, targetPath}
	// Resolve parent directory aliases before checking or opening either root.
	for i, root := range paths {
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return "", "", errors.Join(ErrSource, err)
		}
		paths[i], err = filepath.EvalSymlinks(root)
		if err != nil {
			return "", "", errors.Join(ErrSource, err)
		}
	}
	sourcePath, targetPath = paths[0], paths[1]
	for _, pair := range [][2]string{{sourcePath, targetPath}, {targetPath, sourcePath}} {
		relative, err := filepath.Rel(pair[0], pair[1])
		if err == nil && (relative == "." || filepath.IsLocal(relative)) {
			return "", "", ErrSource
		}
	}
	return sourcePath, targetPath, nil
}

func scriptRoots(sourceRoot, targetRoot string) (*files.Service, *files.Service, error) {
	sourcePath, targetPath, err := importPaths(sourceRoot, targetRoot)
	if err != nil {
		return nil, nil, err
	}
	target, err := files.Open(targetPath)
	if err != nil {
		return nil, nil, err
	}
	source, err := files.Open(sourcePath)
	if errors.Is(err, os.ErrNotExist) {
		return nil, target, nil
	}
	if err != nil {
		target.Close()
		return nil, nil, errors.Join(ErrSource, err)
	}
	return source, target, nil
}

func scriptPlan(ctx context.Context, source, target *files.Service) (ScriptReport, error) {
	report := ScriptReport{Files: []FileItem{}, Skipped: []string{}}
	manifest := sha256.New()
	fmt.Fprint(manifest, "fls-go-script-import-v1\x00")
	if source == nil {
		fmt.Fprint(manifest, "missing\x00")
	} else {
		items, skipped, err := source.ImportManifest(ctx)
		if err != nil {
			return report, errors.Join(ErrSource, err)
		}
		report.Skipped = append(report.Skipped, skipped...)
		for _, item := range items {
			encoded, err := json.Marshal(item)
			if err != nil {
				return report, err
			}
			manifest.Write(encoded)
			manifest.Write([]byte{0})
			state, err := target.ImportDisposition(ctx, item)
			if err != nil {
				return report, err
			}
			report.Files = append(report.Files, FileItem{ImportFile: item, State: state})
		}
		for _, name := range skipped {
			fmt.Fprintf(manifest, "skipped:%s\x00", name)
		}
	}
	report.SourceSHA256 = hex.EncodeToString(manifest.Sum(nil))
	countFiles(&report)
	return report, nil
}

func countFiles(report *FileReport) {
	report.Copied, report.Identical, report.Conflicts, report.Pending = 0, 0, 0, 0
	for _, item := range report.Files {
		switch item.State {
		case "copied":
			report.Copied++
		case "identical":
			report.Identical++
		case "conflict", "unsafe":
			report.Conflicts++
		default:
			report.Pending++
		}
	}
}

func savedScriptPlan(ctx context.Context, target *store.Store, report ScriptReport) (ScriptReport, string, bool, error) {
	return savedFilePlan(ctx, target, report, scriptsPhase)
}

func savedFilePlan(ctx context.Context, target *store.Store, report FileReport, phase filePhase) (FileReport, string, bool, error) {
	var id, savedPhase, encoded, hash string
	err := target.DB.QueryRowContext(ctx, `SELECT id,phase,statistics_json,source_manifest_sha256 FROM migration_runs
WHERE phase=? OR (source_manifest_sha256=? AND phase=?) ORDER BY CASE WHEN phase=? THEN 0 ELSE 1 END LIMIT 1`, phase.kind+"_pending", report.SourceSHA256, phase.kind+"_complete", phase.kind+"_pending").Scan(&id, &savedPhase, &encoded, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return report, "", false, nil
	}
	if err != nil {
		return report, "", false, err
	}
	if err := json.Unmarshal([]byte(encoded), &report); err != nil || report.SourceSHA256 != hash {
		return report, "", false, errors.Join(phase.pending, err)
	}
	if savedPhase == phase.kind+"_complete" {
		report.AlreadyRun = true
		report.Applied = false
		return report, id, true, nil
	}
	rows, err := target.DB.QueryContext(ctx, "SELECT source_id,diagnostic_json FROM legacy_records WHERE migration_id=? AND source_type=?", id, phase.recordType)
	if err != nil {
		return report, "", false, err
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var name, encoded string
		var diagnostic fileDiagnostic
		if err := rows.Scan(&name, &encoded); err != nil {
			return report, "", false, err
		}
		if err := json.Unmarshal([]byte(encoded), &diagnostic); err != nil {
			return report, "", false, err
		}
		states[name] = diagnostic.State
	}
	if err := rows.Err(); err != nil {
		return report, "", false, err
	}
	for i := range report.Files {
		if state, ok := states[report.Files[i].Path]; ok {
			report.Files[i].State = state
		}
	}
	countFiles(&report)
	return report, id, false, nil
}

func PreviewScripts(ctx context.Context, target *store.Store, sourceRoot, targetRoot string) (ScriptReport, error) {
	source, destination, err := scriptRoots(sourceRoot, targetRoot)
	if err != nil {
		return ScriptReport{}, err
	}
	if source != nil {
		defer source.Close()
	}
	defer destination.Close()
	report, err := scriptPlan(ctx, source, destination)
	if err != nil {
		return report, err
	}
	hash := report.SourceSHA256
	report, _, _, err = savedScriptPlan(ctx, target, report)
	if err == nil && !report.AlreadyRun && report.SourceSHA256 != hash {
		err = ErrScriptsPending
	}
	return report, err
}

// ApplyScripts is an explicitly resumed, per-file phase, separate from the
// all-or-nothing JSON data transaction. Existing destination files are never replaced.
func ApplyScripts(ctx context.Context, target *store.Store, sourceRoot, targetRoot string) (ScriptReport, error) {
	source, destination, err := scriptRoots(sourceRoot, targetRoot)
	if err != nil {
		return ScriptReport{}, err
	}
	if source != nil {
		defer source.Close()
	}
	defer destination.Close()
	report, err := scriptPlan(ctx, source, destination)
	if err != nil {
		return report, err
	}
	return applyFilePlan(ctx, target, source, destination, report, scriptsPhase, nil)
}

// File publication is shared by script and log imports. Binding preparation does
// file IO before the final transaction commits metadata and phase completion.
func applyFilePlan(ctx context.Context, target *store.Store, source, destination *files.Service, report FileReport, phase filePhase, prepareBindings func(string, *FileReport) (func(*sql.Tx) error, error)) (FileReport, error) {
	hash := report.SourceSHA256
	report, id, complete, err := savedFilePlan(ctx, target, report, phase)
	if err != nil || complete {
		return report, err
	}
	if report.SourceSHA256 != hash {
		return report, phase.pending
	}
	if id == "" {
		id = "legacy_" + phase.kind + "_" + hash[:32]
		if err := recordFilePlan(ctx, target, id, report, phase); err != nil {
			return report, err
		}
	}
	for i := range report.Files {
		item := &report.Files[i]
		if item.State == "copied" || item.State == "identical" || item.State == "conflict" || item.State == "unsafe" {
			continue
		}
		var encoded string
		if err := target.DB.QueryRowContext(ctx, "SELECT diagnostic_json FROM legacy_records WHERE migration_id=? AND source_type=? AND source_id=?", id, phase.recordType, item.Path).Scan(&encoded); err != nil {
			return report, err
		}
		var diagnostic fileDiagnostic
		if err := json.Unmarshal([]byte(encoded), &diagnostic); err != nil {
			return report, err
		}
		if diagnostic.State != "new" && diagnostic.Record.ImportFile != item.ImportFile {
			return report, phase.pending
		}
		save := func(record files.ImportRecord, state string) error {
			diagnostic = fileDiagnostic{record, state}
			encoded, err := json.Marshal(diagnostic)
			if err != nil {
				return err
			}
			result, err := target.DB.ExecContext(ctx, "UPDATE legacy_records SET diagnostic_json=? WHERE migration_id=? AND source_type=? AND source_id=?", string(encoded), id, phase.recordType, item.Path)
			if err == nil {
				var changed int64
				changed, err = result.RowsAffected()
				if changed != 1 {
					err = errors.Join(phase.pending, err)
				}
			}
			if err == nil {
				item.State = state
				countFiles(&report)
			}
			return err
		}
		if diagnostic.State != "new" {
			outcome, err := destination.ResolveImport(ctx, diagnostic.Record)
			if err != nil {
				return report, errors.Join(phase.pending, err)
			}
			if outcome != files.UpdateNotApplied {
				state := outcome
				if state == files.UpdateApplied {
					state = "copied"
				}
				if err := save(diagnostic.Record, state); err != nil {
					return report, err
				}
				continue
			}
		}
		state, err := destination.ImportDisposition(ctx, item.ImportFile)
		if err != nil {
			return report, err
		}
		if state != "new" {
			if err := save(diagnostic.Record, state); err != nil {
				return report, err
			}
			continue
		}
		record, err := destination.ReserveImport(item.ImportFile)
		if err != nil {
			return report, err
		}
		if err := save(record, "reserved"); err != nil {
			return report, err
		}
		sourcePath := item.SourcePath
		if sourcePath == "" {
			sourcePath = item.Path
		}
		record, err = destination.PrepareImportFrom(ctx, source, sourcePath, record, func(record files.ImportRecord) error { return save(record, "copying") })
		if err != nil {
			return report, errors.Join(phase.pending, err)
		}
		if err := save(record, "prepared"); err != nil {
			return report, err
		}
		outcome, err := destination.ResolveImport(ctx, record)
		if err != nil {
			return report, errors.Join(phase.pending, err)
		}
		if outcome != files.UpdateApplied && outcome != "conflict" {
			return report, phase.pending
		}
		state = "copied"
		if outcome == "conflict" {
			state = outcome
		}
		if err := save(record, state); err != nil {
			return report, err
		}
	}
	var bind func(*sql.Tx) error
	if prepareBindings != nil {
		bind, err = prepareBindings(id, &report)
		if err != nil {
			return report, errors.Join(phase.pending, err)
		}
	}
	tx, err := target.DB.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	if bind != nil {
		if err := bind(tx); err != nil {
			return report, errors.Join(phase.pending, err)
		}
	}
	report.Applied = true
	countFiles(&report)
	encoded, err := json.Marshal(report)
	if err != nil {
		return report, err
	}
	result, err := tx.ExecContext(ctx, "UPDATE migration_runs SET phase=?,statistics_json=?,updated_at=? WHERE id=? AND phase=?", phase.kind+"_complete", string(encoded), time.Now().UTC().Format(time.RFC3339Nano), id, phase.kind+"_pending")
	if err == nil {
		var changed int64
		changed, err = result.RowsAffected()
		if changed != 1 {
			err = errors.Join(phase.pending, err)
		}
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		report.Applied = false
	}
	return report, err
}

func recordScriptPlan(ctx context.Context, target *store.Store, id string, report ScriptReport) error {
	return recordFilePlan(ctx, target, id, report, scriptsPhase)
}

func recordFilePlan(ctx context.Context, target *store.Store, id string, report FileReport, phase filePhase) error {
	tx, err := target.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var admins, pending int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM auth_admin").Scan(&admins); err != nil {
		return err
	}
	if admins != 1 {
		return ErrAccount
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM migration_runs WHERE phase=?", phase.kind+"_pending").Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		return phase.pending
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO migration_runs(id,source_manifest_sha256,target_schema,statistics_json,phase,version,created_at,updated_at)
VALUES(?,?,(SELECT max(version) FROM schema_migrations),?,?,?,?,?)`, id, report.SourceSHA256, string(encoded), phase.kind+"_pending", report.SourceSHA256, now, now); err != nil {
		return err
	}
	for _, item := range report.Files {
		if item.State != "new" {
			continue
		}
		encoded, err := json.Marshal(item.ImportFile)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO legacy_records(migration_id,source_type,source_id,source_json,diagnostic_json) VALUES(?,?,?,?,?)", id, phase.recordType, item.Path, string(encoded), `{"state":"new","record":{}}`); err != nil {
			return err
		}
	}
	return tx.Commit()
}
