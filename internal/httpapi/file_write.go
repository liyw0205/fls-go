package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"

	"fls-go/internal/files"
	"fls-go/internal/operations"
	"fls-go/internal/runtimecap"
	"fls-go/internal/tasks"
	"github.com/go-chi/chi/v5"
)

const maxFileWriteJSON = 6*files.MaxContent + 8192

func fileWriteError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, runtimecap.ErrUnsupported):
		businessError(w, err)
	case errors.Is(err, files.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid script file or directory path, text or version")
	case errors.Is(err, files.ErrTooLarge):
		apiError(w, 413, "write_too_large", "Script text exceeds the write limit")
	case errors.Is(err, files.ErrTaskStale):
		apiError(w, 409, "stale_revision", "Task configuration binding changed")
	case errors.Is(err, files.ErrConfigUnset):
		apiError(w, 404, "config_file_not_set", "Task has no configuration file")
	case errors.Is(err, files.ErrUnsupported), errors.Is(err, tasks.ErrUnsupported):
		apiError(w, 409, "unsupported_operation", "File write coordination is not available")
	case errors.Is(err, files.ErrBusy):
		w.Header().Set("Retry-After", "5")
		apiError(w, 429, "write_capacity", "File update capacity or path is occupied")
	case errors.Is(err, files.ErrTargetExists):
		apiError(w, 409, "target_exists", "Script target already exists")
	case errors.Is(err, files.ErrReferenced):
		apiError(w, 409, "referenced_path", "Update task references before changing this path")
	case errors.Is(err, files.ErrReviewRequired):
		apiError(w, 409, "manual_review_required", "Review opaque task commands before changing this path")
	case errors.Is(err, files.ErrReferenceChanged):
		apiError(w, 409, "stale_references", "Task references changed after preview")
	case errors.Is(err, files.ErrClosed):
		w.Header().Set("Retry-After", "5")
		apiError(w, 503, "service_stopping", "File writer is not accepting work")
	default:
		operationError(w, err)
	}
}

func fileWriteResponse(w http.ResponseWriter, requestID string, receipt operations.Receipt, err error) {
	fileOperationResponse(w, requestID, receipt, err, "file_update_unknown", "Query the original request before any further update")
}

func fileOperationResponse(w http.ResponseWriter, requestID string, receipt operations.Receipt, err error, code, message string) {
	if receipt.ID == "" {
		fileWriteError(w, err)
		return
	}
	w.Header().Set("X-Request-ID", requestID)
	if receipt.State == "succeeded" || receipt.State == "failed" {
		writeJSON(w, 200, map[string]any{"ok": true, "request_id": requestID, "data": receipt, "cleanup_pending": err != nil})
		return
	}
	writeJSON(w, 202, map[string]any{"ok": false, "request_id": requestID, "data": receipt, "error": map[string]string{"code": code, "message": message}})
}

func registerFileWrites(router chi.Router, writer *files.Writer, taskService *tasks.Service) {
	if writer == nil {
		return
	}
	router.Post("/api/v1/scripts/change", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if _, ok := fileQuery(w, r); !ok {
			return
		}
		var fields map[string]json.RawMessage
		if !decodeBusinessLimit(w, r, &fields, 8192) {
			return
		}
		allowed := map[string]bool{"action": true, "path": true, "destination": true, "snapshot_version": true, "destination_version": true, "references_version": true, "manual_reviewed": true, "confirmation_token": true}
		for name, value := range fields {
			if !allowed[name] || string(value) == "null" {
				apiError(w, 400, "invalid_request", "Invalid request fields")
				return
			}
		}
		var input struct {
			Action             string `json:"action"`
			Path               string `json:"path"`
			Destination        string `json:"destination"`
			SnapshotVersion    string `json:"snapshot_version"`
			DestinationVersion string `json:"destination_version"`
			ReferencesVersion  string `json:"references_version"`
			ManualReviewed     *bool  `json:"manual_reviewed"`
			Confirmation       string `json:"confirmation_token"`
		}
		encoded, _ := json.Marshal(fields)
		if json.Unmarshal(encoded, &input) != nil || input.Action == "" || input.Path == "" || input.SnapshotVersion == "" || input.ReferencesVersion == "" || input.ManualReviewed == nil {
			apiError(w, 400, "invalid_request", "Change intent is incomplete")
			return
		}
		receipt, err := writer.Change(r.Context(), files.ChangeRequest{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, Confirmation: input.Confirmation,
			Action: input.Action, SourcePath: input.Path, DestinationPath: input.Destination, SnapshotVersion: input.SnapshotVersion, DestinationVersion: input.DestinationVersion,
			ReferencesVersion: input.ReferencesVersion, ManualReviewed: *input.ManualReviewed})
		fileOperationResponse(w, request.RequestID, receipt, err, "script_change_unknown", "Query the original request before retrying this change")
	})
	router.Post("/api/v1/scripts/copy", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if _, ok := fileQuery(w, r); !ok {
			return
		}
		var input map[string]*string
		if !decodeBusinessLimit(w, r, &input, 8192) {
			return
		}
		for name, value := range input {
			if value == nil || name != "path" && name != "destination" {
				apiError(w, 400, "invalid_request", "Invalid request fields")
				return
			}
		}
		source, sourceOK := input["path"]
		destination, destinationOK := input["destination"]
		if !sourceOK || !destinationOK || source == nil || destination == nil || *source == "" || *destination == "" || !files.ValidPath(*source) || !files.ValidPath(*destination) || files.PathsOverlap(*source, *destination) {
			apiError(w, 400, "invalid_request", "Invalid copy paths")
			return
		}
		receipt, err := writer.Copy(r.Context(), files.CopyRequest{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, SourcePath: *source, DestinationPath: *destination})
		fileOperationResponse(w, request.RequestID, receipt, err, "script_copy_unknown", "Query the original request before retrying this copy")
	})
	router.Post("/api/v1/scripts/directory", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if _, ok := fileQuery(w, r); !ok {
			return
		}
		var input map[string]*string
		if !decodeBusinessLimit(w, r, &input, 8192) {
			return
		}
		for name, value := range input {
			if value == nil || name != "path" && name != "confirmation_token" {
				apiError(w, 400, "invalid_request", "Invalid request fields")
				return
			}
		}
		if input["path"] == nil {
			apiError(w, 400, "invalid_request", "Path is required")
			return
		}
		confirmation := ""
		if input["confirmation_token"] != nil {
			confirmation = *input["confirmation_token"]
		}
		receipt, err := writer.CreateDirectory(r.Context(), files.DirectoryCreateRequest{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, Confirmation: confirmation, Path: *input["path"]})
		fileOperationResponse(w, request.RequestID, receipt, err, "directory_create_unknown", "Query the original request before retrying directory creation")
	})
	router.Post("/api/v1/scripts/file", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if _, ok := fileQuery(w, r); !ok {
			return
		}
		var input map[string]*string
		if !decodeBusinessLimit(w, r, &input, maxFileWriteJSON) {
			return
		}
		for name, value := range input {
			if value == nil || name != "path" && name != "content" && name != "confirmation_token" {
				apiError(w, 400, "invalid_request", "Invalid request fields")
				return
			}
		}
		if input["path"] == nil || input["content"] == nil {
			apiError(w, 400, "invalid_request", "Path and content are required")
			return
		}
		confirmation := ""
		if input["confirmation_token"] != nil {
			confirmation = *input["confirmation_token"]
		}
		receipt, err := writer.CreateFile(r.Context(), files.CreateFileRequest{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, Confirmation: confirmation, Path: *input["path"], Content: *input["content"]})
		fileOperationResponse(w, request.RequestID, receipt, err, "file_create_unknown", "Query the original request before retrying file creation")
	})
	router.Put("/api/v1/scripts/file", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if _, ok := fileQuery(w, r); !ok {
			return
		}
		// Exact names and nullable pointers reject casing aliases and null strings.
		var input map[string]*string
		if !decodeBusinessLimit(w, r, &input, maxFileWriteJSON) {
			return
		}
		for name, value := range input {
			if value == nil || name != "path" && name != "content" && name != "expected_version" && name != "confirmation_token" {
				apiError(w, 400, "invalid_request", "Invalid request fields")
				return
			}
		}
		if input["path"] == nil || input["content"] == nil || input["expected_version"] == nil {
			apiError(w, 400, "invalid_request", "Path, content and expected version are required")
			return
		}
		confirmation := ""
		if input["confirmation_token"] != nil {
			confirmation = *input["confirmation_token"]
		}
		receipt, err := writer.Write(r.Context(), files.WriteRequest{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, Path: *input["path"], Content: *input["content"], ExpectedVersion: *input["expected_version"], Confirmation: confirmation})
		if err == nil && (receipt.State == "succeeded" || receipt.State == "failed") {
			pending, statusErr := writer.CleanupPending(r.Context(), request.Principal, receipt.ID)
			if pending || statusErr != nil {
				err = errors.Join(files.ErrUpdateUnknown, statusErr)
			}
		}
		fileWriteResponse(w, request.RequestID, receipt, err)
	})
	if taskService == nil {
		return
	}
	router.Put("/api/v1/tasks/{id}/config-file", func(w http.ResponseWriter, r *http.Request) {
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if _, ok := fileQuery(w, r); !ok {
			return
		}
		var fields map[string]json.RawMessage
		if !decodeBusinessLimit(w, r, &fields, maxFileWriteJSON) {
			return
		}
		for name, value := range fields {
			if string(value) == "null" || name != "content" && name != "expected_version" && name != "task_revision" && name != "confirmation_token" {
				apiError(w, 400, "invalid_request", "Invalid request fields")
				return
			}
		}
		encoded, _ := json.Marshal(fields)
		var input struct {
			Content      *string `json:"content"`
			Version      *string `json:"expected_version"`
			Revision     *int64  `json:"task_revision"`
			Confirmation string  `json:"confirmation_token"`
		}
		if json.Unmarshal(encoded, &input) != nil || input.Content == nil || input.Version == nil || input.Revision == nil || *input.Revision < 1 {
			apiError(w, 400, "invalid_request", "Content, version and task revision are required")
			return
		}
		receipt, err := taskService.UpdateConfigFile(r.Context(), writer, request, chi.URLParam(r, "id"), *input.Revision, *input.Content, *input.Version, input.Confirmation)
		if err == nil && (receipt.State == "succeeded" || receipt.State == "failed") {
			pending, statusErr := writer.CleanupPending(r.Context(), request.Principal, receipt.ID)
			if pending || statusErr != nil {
				err = errors.Join(files.ErrUpdateUnknown, statusErr)
			}
		}
		fileWriteResponse(w, request.RequestID, receipt, err)
	})
}
