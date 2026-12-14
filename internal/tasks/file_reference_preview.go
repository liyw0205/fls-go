package tasks

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"path"
	"regexp"
	"strings"

	"fls-go/internal/files"
	"fls-go/internal/operations"
	"fls-go/internal/taskcommand"
)

const (
	MaxFileReferences = 200
	maxReferenceTasks = 10000
)

type FileReferenceImpact struct {
	TaskID              string   `json:"task_id"`
	TaskName            string   `json:"task_name"`
	Revision            int64    `json:"revision"`
	Fields              []string `json:"fields"`
	SuggestedConfigPath *string  `json:"suggested_config_path"`
	Manual              bool     `json:"manual"`
	Matched             bool     `json:"matched"`
	Active              bool     `json:"active"`
}

type FileRunImpact struct {
	RunID   string  `json:"run_id"`
	TaskID  *string `json:"task_id"`
	Source  string  `json:"source"`
	Status  string  `json:"status"`
	Matched bool    `json:"matched"`
	Opaque  bool    `json:"opaque"`
}

type FileReferencePreview struct {
	Items       []FileReferenceImpact `json:"items"`
	ActiveRuns  []FileRunImpact       `json:"active_runs"`
	OpaqueTasks int                   `json:"opaque_tasks"`
	Scope       string                `json:"scope"`
	Version     string                `json:"version"`
}

type referenceTask struct {
	ID, Name, Command string
	Config            *string
	Revision          int64
	Active            bool
}

func commandFileReference(service *files.Service, command, source string, mention *regexp.Regexp) (bool, bool, bool) {
	parsed := taskcommand.InspectTaskPaths(command)
	matched, opaque := false, parsed.Opaque
	for _, value := range parsed.Paths {
		name, ok := service.ReferencePath(value)
		if !ok {
			opaque = true
			continue
		}
		matched = matched || files.PathContains(source, name)
	}
	// This is only a conservative review hint, never an inferred rewrite or
	// proof that arbitrary Shell commands have no remaining references.
	return matched, opaque, mention.MatchString(command)
}

// PreviewFileReferences observes all tasks and unreleased Run snapshots in one
// read transaction. Raw commands, environment and file contents never leave it.
func (s *Service) PreviewFileReferences(ctx context.Context, service *files.Service, source, destination string) (FileReferencePreview, error) {
	if service == nil || !files.ValidPath(source) || destination != "" && (!files.ValidPath(destination) || files.PathsOverlap(source, destination)) {
		return FileReferencePreview{}, ErrInvalid
	}
	mention := regexp.MustCompile(`(?:^|[^[:alnum:]_.-])(?:` + regexp.QuoteMeta(source) + `|` + regexp.QuoteMeta(path.Base(source)) + `)(?:$|[/[:space:]'";&|()])`)
	tx, err := s.database.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return FileReferencePreview{}, err
	}
	defer tx.Rollback()
	result := FileReferencePreview{Items: []FileReferenceImpact{}, ActiveRuns: []FileRunImpact{}, Scope: "config_path_and_literal_task_lines"}
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	if err := encoder.Encode([]string{source, destination}); err != nil {
		return FileReferencePreview{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT t.id,t.name,t.command,t.config_path,t.revision,
EXISTS(SELECT 1 FROM runs r WHERE r.task_id=t.id AND r.slot_released=0)
FROM tasks t ORDER BY t.id LIMIT ?`, maxReferenceTasks+1)
	if err != nil {
		return FileReferencePreview{}, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		count++
		if count > maxReferenceTasks {
			return FileReferencePreview{}, operations.ErrCapacity
		}
		var task referenceTask
		if err := rows.Scan(&task.ID, &task.Name, &task.Command, &task.Config, &task.Revision, &task.Active); err != nil {
			return FileReferencePreview{}, err
		}
		if !validID(task.ID) || !text(task.Name, 200, false) || !text(task.Command, 65536, false) || task.Revision < 1 || task.Config != nil && !files.ValidPath(*task.Config) {
			return FileReferencePreview{}, operations.ErrCorrupt
		}
		if err := encoder.Encode(task); err != nil {
			return FileReferencePreview{}, err
		}
		matched, opaque, hinted := commandFileReference(service, task.Command, source, mention)
		if opaque {
			result.OpaqueTasks++
		}
		impact := FileReferenceImpact{TaskID: task.ID, TaskName: task.Name, Revision: task.Revision, Fields: []string{}, Manual: opaque || hinted && !matched, Matched: matched, Active: task.Active}
		if task.Config != nil && files.PathContains(source, *task.Config) {
			impact.Fields = append(impact.Fields, "config_path")
			if destination != "" {
				parts := strings.Split(*task.Config, "/")
				mapped := path.Join(destination, strings.Join(parts[len(strings.Split(source, "/")):], "/"))
				if !files.ValidPath(mapped) {
					return FileReferencePreview{}, ErrInvalid
				}
				impact.SuggestedConfigPath = &mapped
			}
		}
		if matched || hinted {
			impact.Fields = append(impact.Fields, "command")
		}
		if len(impact.Fields) != 0 {
			result.Items = append(result.Items, impact)
			if len(result.Items) > MaxFileReferences {
				return FileReferencePreview{}, operations.ErrCapacity
			}
		}
	}
	if err := rows.Err(); err != nil {
		return FileReferencePreview{}, err
	}
	if err := rows.Close(); err != nil {
		return FileReferencePreview{}, err
	}
	runs, err := tx.QueryContext(ctx, `SELECT id,task_id,source,status,
CASE WHEN length(CAST(command AS BLOB))<=65536 THEN command ELSE '' END,
CASE WHEN length(CAST(command AS BLOB))<=65536 THEN 0 ELSE 1 END
FROM runs WHERE slot_released=0 ORDER BY id LIMIT ?`, MaxFileReferences+1)
	if err != nil {
		return FileReferencePreview{}, err
	}
	defer runs.Close()
	count = 0
	for runs.Next() {
		count++
		if count > MaxFileReferences {
			return FileReferencePreview{}, operations.ErrCapacity
		}
		var run FileRunImpact
		var command string
		var oversized bool
		if err := runs.Scan(&run.RunID, &run.TaskID, &run.Source, &run.Status, &command, &oversized); err != nil {
			return FileReferencePreview{}, err
		}
		if !validID(run.RunID) || run.TaskID != nil && !validID(*run.TaskID) || !text(command, 65536, false) {
			return FileReferencePreview{}, operations.ErrCorrupt
		}
		matched, opaque, hinted := false, oversized, false
		if !oversized {
			matched, opaque, hinted = commandFileReference(service, command, source, mention)
		}
		run.Matched, run.Opaque = matched || hinted, opaque
		if err := encoder.Encode(struct {
			Run     FileRunImpact
			Command string
		}{run, command}); err != nil {
			return FileReferencePreview{}, err
		}
		if run.Matched || run.Opaque {
			result.ActiveRuns = append(result.ActiveRuns, run)
		}
	}
	if err := runs.Err(); err != nil {
		return FileReferencePreview{}, err
	}
	if err := runs.Close(); err != nil {
		return FileReferencePreview{}, err
	}
	result.Version = hex.EncodeToString(hash.Sum(nil))
	if err := tx.Commit(); err != nil {
		return FileReferencePreview{}, err
	}
	return result, nil
}

// InspectFileChangeReferences produces the same stable reference snapshot used
// by the preview endpoint and blocks references that cannot be safely rewritten.
func (s *Service) InspectFileChangeReferences(ctx context.Context, service *files.Service, source, destination string) (string, bool, bool, error) {
	preview, err := s.PreviewFileReferences(ctx, service, source, destination)
	if err != nil {
		return "", false, false, err
	}
	// Any opaque or command-text reference is a hard stop. Only a pure,
	// structured config_path reference may proceed to explicit mapping after a
	// successful rename.
	referenced, review := preview.OpaqueTasks > 0, preview.OpaqueTasks > 0
	for _, item := range preview.Items {
		for _, field := range item.Fields {
			if field == "command" || field == "config_path" && destination == "" {
				referenced = true
			}
		}
		review = review || item.Manual
	}
	for _, run := range preview.ActiveRuns {
		referenced = referenced || run.Matched || run.Opaque
		review = review || run.Opaque
	}
	return preview.Version, referenced, review, nil
}
