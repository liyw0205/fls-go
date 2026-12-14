package httpapi

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"net/url"
	"os"

	"fls-go/internal/auth"
	"fls-go/internal/files"
	"fls-go/internal/tasks"
	"github.com/go-chi/chi/v5"
)

type scriptFile struct {
	files.Entry
	Version        string               `json:"version"`
	Editable       bool                 `json:"editable"`
	Content        *string              `json:"content"`
	References     tasks.FileReferences `json:"references"`
	ReferenceScope string               `json:"reference_scope"`
}

type fileReferenceError struct{ error }

// ServeContent drops cache headers on range errors; restore the policy at commit.
type fileDownloadResponse struct{ http.ResponseWriter }

func (w fileDownloadResponse) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-store")
	w.ResponseWriter.WriteHeader(status)
}

func fileDataError(w http.ResponseWriter, err error) {
	var referenceError *fileReferenceError
	if errors.As(err, &referenceError) {
		businessError(w, referenceError.error)
	} else {
		fileError(w, err)
	}
}

func fileReadSession(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := r.Context().Value(sessionKey{}).(auth.Session); !ok {
		authError(w, auth.ErrUnauthenticated)
		return false
	}
	return true
}

func fileQuery(w http.ResponseWriter, r *http.Request, keys ...string) (url.Values, bool) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || r.URL.ForceQuery && r.URL.RawQuery == "" {
		apiError(w, 400, "invalid_request", "Invalid query parameters")
		return nil, false
	}
	allowed := make(map[string]bool, len(keys))
	for _, key := range keys {
		allowed[key] = true
	}
	for key, items := range values {
		if !allowed[key] || len(items) != 1 {
			apiError(w, 400, "invalid_request", "Invalid query parameters")
			return nil, false
		}
	}
	return values, true
}

func fileError(w http.ResponseWriter, err error) {
	status, code, message := 503, "file_unavailable", "File read is unavailable"
	switch {
	case errors.Is(err, files.ErrInvalid):
		status, code, message = 400, "invalid_request", "Invalid script path or query"
	case errors.Is(err, files.ErrUnsafe):
		status, code, message = 403, "unsafe_path", "Script path is not safely readable"
	case errors.Is(err, files.ErrStale):
		status, code, message = 409, "stale_file", "File or directory snapshot changed"
	case errors.Is(err, files.ErrTooLarge):
		status, code, message = 413, "read_too_large", "File or directory exceeds the read limit"
	case errors.Is(err, files.ErrBusy):
		status, code, message = 429, "read_capacity", "File read capacity reached"
	case errors.Is(err, files.ErrClosed):
		code, message = "service_stopping", "File service is stopping"
	case errors.Is(err, os.ErrNotExist):
		status, code, message = 404, "not_found", "File or directory does not exist"
	case errors.Is(err, os.ErrPermission):
		status, code, message = 403, "file_access_denied", "File access denied"
	}
	if status == 429 || status == 503 {
		w.Header().Set("Retry-After", "5")
	}
	apiError(w, status, code, message)
}

func readScriptFile(ctx context.Context, service *files.Service, taskService *tasks.Service, name string) (scriptFile, error) {
	snapshot, err := service.Inspect(ctx, name, "")
	if err != nil {
		return scriptFile{}, err
	}
	references, err := taskService.FileReferences(ctx, name)
	if err != nil {
		return scriptFile{}, &fileReferenceError{err}
	}
	result := scriptFile{Entry: snapshot.Entry, Version: snapshot.Version, Editable: snapshot.Editable, References: references, ReferenceScope: "config_path"}
	if snapshot.Editable {
		content := string(snapshot.Data)
		result.Content = &content
	}
	return result, nil
}

func registerFiles(router chi.Router, service *files.Service, taskService *tasks.Service) {
	if service == nil || taskService == nil {
		return
	}
	registerFileChangePreview(router, service, taskService)
	router.Get("/api/v1/scripts/tree", func(w http.ResponseWriter, r *http.Request) {
		if !fileReadSession(w, r) {
			return
		}
		values, ok := fileQuery(w, r, "path", "q", "page", "page_size")
		if !ok {
			return
		}
		page, size, ok := queryPage(w, r, "path", "q")
		if !ok {
			return
		}
		result, err := service.List(r.Context(), values.Get("path"), values.Get("q"), page, size)
		if err != nil {
			fileError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/scripts/file", func(w http.ResponseWriter, r *http.Request) {
		if !fileReadSession(w, r) {
			return
		}
		values, ok := fileQuery(w, r, "path")
		if !ok {
			return
		}
		result, err := readScriptFile(r.Context(), service, taskService, values.Get("path"))
		if err != nil {
			fileDataError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/scripts/file/download", func(w http.ResponseWriter, r *http.Request) {
		if !fileReadSession(w, r) {
			return
		}
		values, ok := fileQuery(w, r, "path", "expected_version")
		if !ok {
			return
		}
		file, err := service.OpenDownload(r.Context(), values.Get("path"), values.Get("expected_version"))
		if err != nil {
			fileError(w, err)
			return
		}
		defer file.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": file.Snapshot.Name}))
		w.Header().Set("ETag", `"`+file.Snapshot.Version+`"`)
		http.ServeContent(fileDownloadResponse{w}, r, file.Snapshot.Name, file.Snapshot.ModifiedAt, file)
	})
	router.Get("/api/v1/tasks/{id}/config-file", func(w http.ResponseWriter, r *http.Request) {
		if !fileReadSession(w, r) {
			return
		}
		if _, ok := fileQuery(w, r); !ok {
			return
		}
		task, err := taskService.Get(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			businessError(w, err)
			return
		}
		if task.ConfigPath == nil {
			apiError(w, 404, "config_file_not_set", "Task has no configuration file")
			return
		}
		result, err := readScriptFile(r.Context(), service, taskService, *task.ConfigPath)
		if err != nil {
			fileDataError(w, err)
			return
		}
		current, err := taskService.Get(r.Context(), task.ID)
		if err != nil {
			businessError(w, err)
			return
		}
		if current.Revision != task.Revision || current.ConfigPath == nil || *current.ConfigPath != *task.ConfigPath {
			apiError(w, 409, "stale_revision", "Task configuration reference changed")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": struct {
			scriptFile
			TaskID       string `json:"task_id"`
			TaskRevision int64  `json:"task_revision"`
		}{result, task.ID, task.Revision}})
	})
}
