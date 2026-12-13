package tasks

import (
	"context"

	"fls-go/internal/files"
	"fls-go/internal/operations"
)

type FileReferences struct {
	ConfigTasks int64 `json:"config_tasks"`
}

// Configuration references are exact stored paths, not inferred Shell arguments.
func (s *Service) FileReferences(ctx context.Context, name string) (FileReferences, error) {
	if !files.ValidPath(name) {
		return FileReferences{}, ErrInvalid
	}
	var result FileReferences
	if err := s.database.DB.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE config_path=?", name).Scan(&result.ConfigTasks); err != nil {
		return FileReferences{}, err
	}
	if result.ConfigTasks < 0 {
		return FileReferences{}, operations.ErrCorrupt
	}
	return result, nil
}
