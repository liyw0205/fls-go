package files

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"fls-go/internal/operations"
)

var (
	ErrTaskStale   = errors.New("task configuration binding changed")
	ErrConfigUnset = errors.New("task has no configuration file")
)

func validConfigTaskID(id string) bool {
	return id != "" && len(id) <= 200 && utf8.ValidString(id) && !strings.ContainsFunc(id, unicode.IsControl)
}

func validateWriteRequest(r WriteRequest) error {
	if r.TaskID == "" {
		if r.TaskRevision != 0 {
			return ErrInvalid
		}
		return validateUpdateInput(r.Path, r.Content, r.ExpectedVersion)
	}
	if !validConfigTaskID(r.TaskID) || r.TaskRevision < 1 || r.Path != "" {
		return ErrInvalid
	}
	return validateUpdateInput("config", r.Content, r.ExpectedVersion)
}

func (row updateRow) intent() operations.Intent {
	intent := updateIntent(row.Path, row.ExpectedVersion, row.ContentSHA256)
	if row.TaskID != "" {
		intent.Kind, intent.ResourceType, intent.ResourceID = "tasks.config.update", "task", row.TaskID
		intent.Revisions = map[string]int64{row.TaskID: row.TaskRevision}
	}
	return intent
}

func configPathTx(ctx context.Context, tx *sql.Tx, id string, revision int64) (string, error) {
	var path sql.NullString
	var current int64
	err := tx.QueryRowContext(ctx, "SELECT config_path,revision FROM tasks WHERE id=?", id).Scan(&path, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return "", operations.ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if current != revision {
		return "", ErrTaskStale
	}
	if !path.Valid {
		return "", ErrConfigUnset
	}
	if !validPath(path.String, false) {
		return "", ErrInvalid
	}
	return path.String, nil
}

func (w *Writer) resolveConfigTx(ctx context.Context, tx *sql.Tx, r WriteRequest, row *updateRow) error {
	if r.TaskID == "" {
		return nil
	}
	var saved updateRow
	err := tx.QueryRowContext(ctx, `SELECT operation_id,principal,task_id,task_revision,path,expected_version,content_sha256 FROM file_update_bindings
WHERE principal=? AND (idempotency_key=? OR operation_id=(SELECT operation_id FROM operation_requests WHERE principal=? AND request_id=?))
ORDER BY CASE WHEN idempotency_key=? THEN 0 ELSE 1 END LIMIT 1`, r.Principal, r.Key, r.Principal, r.RequestID, r.Key).Scan(&saved.OperationID, &saved.Principal, &saved.TaskID, &saved.TaskRevision, &saved.Path, &saved.ExpectedVersion, &saved.ContentSHA256)
	if err == nil {
		original, err := w.ops.GetTx(ctx, tx, r.Principal, saved.OperationID)
		if err != nil {
			return err
		}
		if !saved.matches(original) {
			return operations.ErrCorrupt
		}
		row.Path = saved.Path
	} else if errors.Is(err, sql.ErrNoRows) {
		row.Path, err = configPathTx(ctx, tx, r.TaskID, r.TaskRevision)
		if err != nil {
			return err
		}
	} else {
		return err
	}
	row.TaskID, row.TaskRevision = r.TaskID, r.TaskRevision
	return nil
}

func (w *Writer) configPreview(ctx context.Context, tx *sql.Tx, r operations.PreviewRequest) (operations.PreviewDetails, error) {
	if len(r.Targets) != 1 || !validConfigTaskID(r.Targets[0]) || len(r.Revisions) != 1 || r.Revisions[r.Targets[0]] < 1 || len(r.Versions) != 1 || !validVersion(r.Versions["file"]) || operations.ValidateObject(r.Options) != nil {
		return operations.PreviewDetails{}, operations.ErrInvalid
	}
	var options map[string]string
	if json.Unmarshal(r.Options, &options) != nil || len(options) != 1 || !validVersion(options["content_sha256"]) {
		return operations.PreviewDetails{}, operations.ErrInvalid
	}
	name, err := configPathTx(ctx, tx, r.Targets[0], r.Revisions[r.Targets[0]])
	if err != nil {
		return operations.PreviewDetails{}, err
	}
	row := updateRow{Path: name, TaskID: r.Targets[0], TaskRevision: r.Revisions[r.Targets[0]], ExpectedVersion: r.Versions["file"], ContentSHA256: options["content_sha256"]}
	return operations.PreviewDetails{Intent: row.intent(), Items: []operations.PreviewItem{}, Effects: map[string]any{"task_id": row.TaskID, "task_revision": row.TaskRevision, "path": name, "expected_version": row.ExpectedVersion, "content_sha256": row.ContentSHA256, "evidence_checked": false}}, nil
}
