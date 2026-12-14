package tasks

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"fls-go/internal/files"
	"fls-go/internal/operations"
)

// FileReferenceUpdateItem is an explicit, revision-bound config_path change.
// Commands are intentionally excluded: arbitrary shell text is not rewritten.
type FileReferenceUpdateItem struct {
	TaskID      string  `json:"task_id"`
	Revision    int64   `json:"revision"`
	CurrentPath string  `json:"current_path"`
	ConfigPath  *string `json:"config_path"`
}

type FileReferenceUpdateRequest struct {
	ChangeOperationID      string                    `json:"change_operation_id"`
	ChangeOperationVersion string                    `json:"change_operation_version"`
	SourcePath             string                    `json:"source_path"`
	DestinationPath        string                    `json:"destination_path"`
	ReferencesVersion      string                    `json:"references_version"`
	Items                  []FileReferenceUpdateItem `json:"items"`
}

var fileReferenceVersion = regexp.MustCompile(`^[0-9a-f]{64}$`)
var fileChangeOperationID = regexp.MustCompile(`^op_[0-9a-f]{32}$`)

func fileReferenceUpdateIntent(request FileReferenceUpdateRequest) (operations.Intent, error) {
	if !files.ValidPath(request.SourcePath) || request.DestinationPath != "" && (!files.ValidPath(request.DestinationPath) || files.PathsOverlap(request.SourcePath, request.DestinationPath)) || !fileReferenceVersion.MatchString(request.ChangeOperationVersion) || !fileReferenceVersion.MatchString(request.ReferencesVersion) || !fileChangeOperationID.MatchString(request.ChangeOperationID) || len(request.Items) == 0 || len(request.Items) > MaxFileReferences {
		return operations.Intent{}, ErrInvalid
	}
	items := append([]FileReferenceUpdateItem(nil), request.Items...)
	sort.Slice(items, func(i, j int) bool { return items[i].TaskID < items[j].TaskID })
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if !validID(item.TaskID) || item.Revision < 1 || !files.ValidPath(item.CurrentPath) || seen[item.TaskID] {
			return operations.Intent{}, ErrInvalid
		}
		seen[item.TaskID] = true
		if item.ConfigPath != nil && !files.ValidPath(*item.ConfigPath) {
			return operations.Intent{}, ErrInvalid
		}
	}
	options, err := json.Marshal(struct {
		ChangeOperationID      string                    `json:"change_operation_id"`
		ChangeOperationVersion string                    `json:"change_operation_version"`
		SourcePath             string                    `json:"source_path"`
		DestinationPath        string                    `json:"destination_path"`
		ReferencesVersion      string                    `json:"references_version"`
		Items                  []FileReferenceUpdateItem `json:"items"`
	}{request.ChangeOperationID, request.ChangeOperationVersion, request.SourcePath, request.DestinationPath, request.ReferencesVersion, items})
	if err != nil {
		return operations.Intent{}, err
	}
	return operations.Intent{Kind: "tasks.file-references.update", ResourceType: "task_set", Options: options}, nil
}

func mappedReferencePath(source, destination, current string) (string, bool) {
	if !files.PathContains(source, current) {
		return "", false
	}
	if destination == "" {
		return "", true
	}
	suffix := strings.TrimPrefix(current, source)
	suffix = strings.TrimPrefix(suffix, "/")
	if suffix == "" {
		return destination, true
	}
	return path.Join(destination, suffix), true
}

func validateReferenceUpdateItem(item FileReferenceUpdateItem, source, destination string, task Task) error {
	if task.ID != item.TaskID || task.Revision != item.Revision || task.ConfigPath == nil || *task.ConfigPath != item.CurrentPath {
		return ErrStale
	}
	expected, matched := mappedReferencePath(source, destination, item.CurrentPath)
	if !matched {
		return ErrInvalid
	}
	if destination == "" {
		if item.ConfigPath != nil {
			return ErrInvalid
		}
		return nil
	}
	if item.ConfigPath == nil || *item.ConfigPath != expected {
		return ErrInvalid
	}
	return nil
}

func (s *Service) validateFileReferenceOperation(ctx context.Context, tx *sql.Tx, principal string, request FileReferenceUpdateRequest) error {
	original, err := s.ops.GetTx(ctx, tx, principal, request.ChangeOperationID)
	if err != nil {
		return err
	}
	if original.Kind != "scripts.change" || original.ResourceType != "file_tree" || original.ResourceID != nil || original.State != "succeeded" || original.Version != request.ChangeOperationVersion {
		return ErrStale
	}
	var result files.ChangeResult
	if json.Unmarshal(original.Result, &result) != nil || result.Action != "rename" || result.Outcome != files.UpdateApplied || result.Path != request.SourcePath || result.Destination != request.DestinationPath {
		return ErrInvalid
	}
	var action, source, destination, referencesVersion, phase, outcome string
	if err := tx.QueryRowContext(ctx, `SELECT action,source_path,destination_path,references_version,phase,outcome FROM script_changes WHERE operation_id=? AND principal=?`, request.ChangeOperationID, principal).Scan(&action, &source, &destination, &referencesVersion, &phase, &outcome); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrStale
		}
		return err
	}
	if action != "rename" || source != request.SourcePath || destination != request.DestinationPath || referencesVersion != request.ReferencesVersion || phase != "terminal" || outcome != files.UpdateApplied {
		return ErrStale
	}
	return nil
}

func (s *Service) validateFileReferenceItems(ctx context.Context, tx *sql.Tx, request FileReferenceUpdateRequest) error {
	for _, item := range request.Items {
		task, err := s.loadVersion(ctx, tx, item.TaskID, item.Revision)
		if err != nil {
			return err
		}
		if err := validateReferenceUpdateItem(item, request.SourcePath, request.DestinationPath, task); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) updateFileReferenceItems(ctx context.Context, tx *sql.Tx, principal string, request FileReferenceUpdateRequest) (int, error) {
	if err := s.validateFileReferenceOperation(ctx, tx, principal, request); err != nil {
		return 0, err
	}
	if err := s.validateFileReferenceItems(ctx, tx, request); err != nil {
		return 0, err
	}
	for _, item := range request.Items {
		var value any
		if item.ConfigPath != nil {
			value = *item.ConfigPath
		}
		result, err := tx.ExecContext(ctx, `UPDATE tasks SET config_path=?,revision=revision+1,updated_at=? WHERE id=? AND revision=? AND config_path=?`, value, time.Now().UTC().Format(time.RFC3339Nano), item.TaskID, item.Revision, item.CurrentPath)
		if err != nil {
			return 0, err
		}
		count, err := result.RowsAffected()
		if err != nil || count != 1 {
			return 0, errors.Join(ErrStale, err)
		}
	}
	return len(request.Items), nil
}

// UpdateFileReferences changes only explicitly selected task config_path
// fields after a successful rename. It never rewrites command text.
func (s *Service) UpdateFileReferences(ctx context.Context, request operations.Request, input FileReferenceUpdateRequest) (operations.Receipt, error) {
	if len(input.Items) == 0 {
		return operations.Receipt{}, ErrInvalid
	}
	intent, err := fileReferenceUpdateIntent(input)
	if err != nil {
		return operations.Receipt{}, err
	}
	request.Intent = intent
	return s.withTaskChange(func(_ func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error) {
		return s.ops.Execute(ctx, request, func(ctx context.Context, tx *sql.Tx) (operations.Change, error) {
			count, err := s.updateFileReferenceItems(ctx, tx, request.Principal, input)
			if err != nil {
				return operations.Change{}, err
			}
			result, _ := json.Marshal(map[string]any{"source_path": input.SourcePath, "destination_path": input.DestinationPath, "updated": count, "change_operation_id": input.ChangeOperationID})
			return operations.Change{Result: result}, nil
		})
	})
}

func (s *Service) previewFileReferenceUpdate(ctx context.Context, tx *sql.Tx, request operations.PreviewRequest) (operations.PreviewDetails, error) {
	var input FileReferenceUpdateRequest
	decoder := json.NewDecoder(strings.NewReader(string(request.Options)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		return operations.PreviewDetails{}, ErrInvalid
	}
	intent, err := fileReferenceUpdateIntent(input)
	if err != nil {
		return operations.PreviewDetails{}, err
	}
	if err := s.validateFileReferenceOperation(ctx, tx, request.Principal, input); err != nil {
		return operations.PreviewDetails{}, err
	}
	if err := s.validateFileReferenceItems(ctx, tx, input); err != nil {
		return operations.PreviewDetails{}, err
	}
	items := make([]operations.PreviewItem, 0, len(input.Items))
	for _, item := range input.Items {
		task, err := s.loadVersion(ctx, tx, item.TaskID, item.Revision)
		if err != nil {
			return operations.PreviewDetails{}, err
		}
		items = append(items, operations.PreviewItem{ID: task.ID, Name: task.Name, Revision: task.Revision, CanApply: true})
	}
	return operations.PreviewDetails{Intent: intent, Items: items, Effects: map[string]any{"source_path": input.SourcePath, "destination_path": input.DestinationPath, "updated": len(input.Items), "commands_rewritten": false}}, nil
}
