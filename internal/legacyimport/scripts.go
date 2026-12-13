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

type ScriptItem struct {
	files.ImportFile
	State string `json:"state"`
}

type ScriptReport struct {
	SourceSHA256 string       `json:"source_sha256"`
	AlreadyRun   bool         `json:"already_run"`
	Applied      bool         `json:"applied"`
	Copied       int          `json:"copied"`
	Identical    int          `json:"identical"`
	Conflicts    int          `json:"conflicts"`
	Pending      int          `json:"pending"`
	Files        []ScriptItem `json:"files"`
	Skipped      []string     `json:"skipped"`
}

type scriptDiagnostic struct {
	Record files.ImportRecord `json:"record"`
	State  string             `json:"state"`
}

// CheckScriptsReady prevents execution or file edits while copy evidence is unresolved.
func CheckScriptsReady(ctx context.Context, target *store.Store) error {
	var pending int
	if err := target.DB.QueryRowContext(ctx, "SELECT count(*) FROM migration_runs WHERE phase='scripts_pending'").Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		return ErrScriptsPending
	}
	return nil
}

func scriptRoots(sourceRoot, targetRoot string) (*files.Service, *files.Service, error) {
	sourcePath, err := filepath.Abs(sourceRoot)
	if err != nil {
		return nil, nil, err
	}
	targetPath, err := filepath.Abs(targetRoot)
	if err != nil {
		return nil, nil, err
	}
	for _, pair := range [][2]string{{sourcePath, targetPath}, {targetPath, sourcePath}} {
		relative, err := filepath.Rel(pair[0], pair[1])
		if err == nil && (relative == "." || filepath.IsLocal(relative)) {
			return nil, nil, ErrSource
		}
	}
	info, err := os.Lstat(sourcePath)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, nil, errors.Join(ErrSource, err)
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
	report := ScriptReport{Files: []ScriptItem{}, Skipped: []string{}}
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
			report.Files = append(report.Files, ScriptItem{item, state})
		}
		for _, name := range skipped {
			fmt.Fprintf(manifest, "skipped:%s\x00", name)
		}
	}
	report.SourceSHA256 = hex.EncodeToString(manifest.Sum(nil))
	countScripts(&report)
	return report, nil
}

func countScripts(report *ScriptReport) {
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
	var id, phase, encoded, hash string
	err := target.DB.QueryRowContext(ctx, `SELECT id,phase,statistics_json,source_manifest_sha256 FROM migration_runs
WHERE phase='scripts_pending' OR (source_manifest_sha256=? AND phase='scripts_complete') ORDER BY CASE WHEN phase='scripts_pending' THEN 0 ELSE 1 END LIMIT 1`, report.SourceSHA256).Scan(&id, &phase, &encoded, &hash)
	if errors.Is(err, sql.ErrNoRows) {
		return report, "", false, nil
	}
	if err != nil {
		return report, "", false, err
	}
	if err := json.Unmarshal([]byte(encoded), &report); err != nil || report.SourceSHA256 != hash {
		return report, "", false, errors.Join(ErrScriptsPending, err)
	}
	if phase == "scripts_complete" {
		report.AlreadyRun = true
		report.Applied = false
		return report, id, true, nil
	}
	rows, err := target.DB.QueryContext(ctx, "SELECT source_id,diagnostic_json FROM legacy_records WHERE migration_id=? AND source_type='script'", id)
	if err != nil {
		return report, "", false, err
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var name, encoded string
		var diagnostic scriptDiagnostic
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
	countScripts(&report)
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
	hash := report.SourceSHA256
	report, id, complete, err := savedScriptPlan(ctx, target, report)
	if err != nil || complete {
		return report, err
	}
	if report.SourceSHA256 != hash {
		return report, ErrScriptsPending
	}
	if id == "" {
		id = "legacy_scripts_" + hash[:32]
		if err := recordScriptPlan(ctx, target, id, report); err != nil {
			return report, err
		}
	}
	for i := range report.Files {
		item := &report.Files[i]
		if item.State == "copied" || item.State == "identical" || item.State == "conflict" || item.State == "unsafe" {
			continue
		}
		var encoded string
		if err := target.DB.QueryRowContext(ctx, "SELECT diagnostic_json FROM legacy_records WHERE migration_id=? AND source_type='script' AND source_id=?", id, item.Path).Scan(&encoded); err != nil {
			return report, err
		}
		var diagnostic scriptDiagnostic
		if err := json.Unmarshal([]byte(encoded), &diagnostic); err != nil {
			return report, err
		}
		if diagnostic.State != "new" && diagnostic.Record.ImportFile != item.ImportFile {
			return report, ErrScriptsPending
		}
		save := func(record files.ImportRecord, state string) error {
			diagnostic = scriptDiagnostic{record, state}
			encoded, err := json.Marshal(diagnostic)
			if err != nil {
				return err
			}
			result, err := target.DB.ExecContext(ctx, "UPDATE legacy_records SET diagnostic_json=? WHERE migration_id=? AND source_type='script' AND source_id=?", string(encoded), id, item.Path)
			if err == nil {
				var changed int64
				changed, err = result.RowsAffected()
				if changed != 1 {
					err = errors.Join(ErrScriptsPending, err)
				}
			}
			if err == nil {
				item.State = state
				countScripts(&report)
			}
			return err
		}
		if diagnostic.State != "new" {
			outcome, err := destination.ResolveImport(ctx, diagnostic.Record)
			if err != nil {
				return report, errors.Join(ErrScriptsPending, err)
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
		record, err = destination.PrepareImport(ctx, source, record, func(record files.ImportRecord) error { return save(record, "copying") })
		if err != nil {
			return report, errors.Join(ErrScriptsPending, err)
		}
		if err := save(record, "prepared"); err != nil {
			return report, err
		}
		outcome, err := destination.ResolveImport(ctx, record)
		if err != nil {
			return report, errors.Join(ErrScriptsPending, err)
		}
		if outcome != files.UpdateApplied && outcome != "conflict" {
			return report, ErrScriptsPending
		}
		state = "copied"
		if outcome == "conflict" {
			state = outcome
		}
		if err := save(record, state); err != nil {
			return report, err
		}
	}
	report.Applied = true
	countScripts(&report)
	encoded, err := json.Marshal(report)
	if err != nil {
		return report, err
	}
	result, err := target.DB.ExecContext(ctx, "UPDATE migration_runs SET phase='scripts_complete',statistics_json=?,updated_at=? WHERE id=? AND phase='scripts_pending'", string(encoded), time.Now().UTC().Format(time.RFC3339Nano), id)
	if err == nil {
		var changed int64
		changed, err = result.RowsAffected()
		if changed != 1 {
			err = errors.Join(ErrScriptsPending, err)
		}
	}
	if err != nil {
		report.Applied = false
	}
	return report, err
}

func recordScriptPlan(ctx context.Context, target *store.Store, id string, report ScriptReport) error {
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
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM migration_runs WHERE phase='scripts_pending'").Scan(&pending); err != nil {
		return err
	}
	if pending != 0 {
		return ErrScriptsPending
	}
	encoded, err := json.Marshal(report)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := tx.ExecContext(ctx, `INSERT INTO migration_runs(id,source_manifest_sha256,target_schema,statistics_json,phase,version,created_at,updated_at)
VALUES(?,?,(SELECT max(version) FROM schema_migrations),?,'scripts_pending',?,?,?)`, id, report.SourceSHA256, string(encoded), report.SourceSHA256, now, now); err != nil {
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
		if _, err := tx.ExecContext(ctx, "INSERT INTO legacy_records(migration_id,source_type,source_id,source_json,diagnostic_json) VALUES(?,'script',?,?,?)", id, item.Path, string(encoded), `{"state":"new","record":{}}`); err != nil {
			return err
		}
	}
	return tx.Commit()
}
