package tasks

import (
	"context"
	"database/sql"

	"fls-go/internal/files"
	"fls-go/internal/operations"
)

// The existing coordinator blocks task rebinding and process admission while
// Writer claims its SQL-only original binding, then performs file IO outside SQL.
func (s *Service) UpdateConfigFile(ctx context.Context, writer *files.Writer, request operations.Request, id string, revision int64, content, version, confirmation string) (operations.Receipt, error) {
	if s.runner == nil || writer == nil {
		return operations.Receipt{}, ErrUnsupported
	}
	return s.runner.WithTaskChange(func(_ func(context.Context, *sql.Tx, string, string) error) (operations.Receipt, error) {
		return writer.Write(ctx, files.WriteRequest{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, TaskID: id, TaskRevision: revision, Content: content, ExpectedVersion: version, Confirmation: confirmation})
	})
}
