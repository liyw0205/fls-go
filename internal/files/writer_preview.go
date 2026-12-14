package files

import (
	"context"
	"database/sql"
	"encoding/json"

	"fls-go/internal/operations"
)

func (w *Writer) RegisterPreview() error {
	if err := w.registerScriptPreview(); err != nil {
		return err
	}
	if err := w.ops.RegisterPreview("tasks.config.update", w.configPreview); err != nil {
		return err
	}
	if err := w.registerCreatePreview(); err != nil {
		return err
	}
	if err := w.registerDirectoryCreatePreview(); err != nil {
		return err
	}
	return w.registerChangePreview()
}

func (w *Writer) registerScriptPreview() error {
	return w.ops.RegisterPreview("scripts.update", func(_ context.Context, _ *sql.Tx, request operations.PreviewRequest) (operations.PreviewDetails, error) {
		if len(request.Targets) != 0 || len(request.Revisions) != 0 || len(request.Versions) != 1 || !validVersion(request.Versions["file"]) || operations.ValidateObject(request.Options) != nil {
			return operations.PreviewDetails{}, operations.ErrInvalid
		}
		var options map[string]string
		if json.Unmarshal(request.Options, &options) != nil || len(options) != 2 || !validPath(options["path"], false) || !validVersion(options["content_sha256"]) {
			return operations.PreviewDetails{}, operations.ErrInvalid
		}
		// This handler runs inside SQL: it binds a digest, not current file evidence.
		return operations.PreviewDetails{Intent: updateIntent(options["path"], request.Versions["file"], options["content_sha256"]), Items: []operations.PreviewItem{}, Effects: map[string]any{"path": options["path"], "content_sha256": options["content_sha256"], "expected_version": request.Versions["file"], "evidence_checked": false}}, nil
	})
}
