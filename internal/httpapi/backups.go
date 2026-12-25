package httpapi

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/backupweb"
	"fls-go/internal/store"
	"github.com/go-chi/chi/v5"
)

const maxBackupUploadBytes = backupweb.MaxUploadBytes
const storedBackupTimeout = 10 * time.Minute

func longBackupRequest(r *http.Request) bool {
	const base = "/api/v1/backups"
	if r.Method == http.MethodPost && (r.URL.Path == base || r.URL.Path == base+"/preview" || r.URL.Path == base+"/restore") {
		return true
	}
	path, ok := strings.CutPrefix(r.URL.Path, base+"/")
	name, action, found := strings.Cut(path, "/")
	return ok && found && name != "" && (r.Method == http.MethodPost && action == "restore" || r.Method == http.MethodGet && action == "download")
}

// Only authenticated, admitted backup operations replace the server's 15s
// deadlines. Leave time to send the receipt after the work itself times out.
func storedBackupContext(w http.ResponseWriter, r *http.Request) (context.Context, context.CancelFunc) {
	deadline := time.Now().Add(storedBackupTimeout)
	controller := http.NewResponseController(w)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline)
	return context.WithDeadline(r.Context(), deadline.Add(-5*time.Second))
}

func backupStorageError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, backupweb.ErrRestorePending):
		apiError(w, http.StatusConflict, "restore_in_progress", "Another restore is already pending restart")
	case errors.Is(err, os.ErrNotExist):
		apiError(w, http.StatusNotFound, "not_found", "Backup does not exist")
	case errors.Is(err, store.ErrBusinessBackupContents), errors.Is(err, store.ErrUnsafePath), errors.Is(err, backupweb.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "Invalid backup request")
	case errors.Is(err, store.ErrBusinessBackup):
		apiError(w, http.StatusUnprocessableEntity, "invalid_backup", "Backup archive failed validation")
	default:
		businessError(w, err)
	}
}

func backupSession(w http.ResponseWriter, r *http.Request) (auth.Session, bool) {
	session, ok := r.Context().Value(sessionKey{}).(auth.Session)
	if !ok {
		authError(w, auth.ErrUnauthenticated)
		return auth.Session{}, false
	}
	return session, true
}

func backupDownload(w http.ResponseWriter, r *http.Request, service *backupweb.Service) {
	if _, ok := backupSession(w, r); !ok {
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
		return
	}
	name := chi.URLParam(r, "name")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(storedBackupTimeout))
	file, info, err := service.OpenDownload(name)
	if err != nil {
		backupStorageError(w, err)
		return
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Cache-Control", "no-store")
	http.ServeContent(w, r, name, info.ModTime(), file)
}

func registerBackup(router chi.Router, service *backupweb.Service) {
	if service == nil {
		return
	}
	router.Get("/api/v1/backups", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := backupSession(w, r); !ok {
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		items, err := service.List(r.Context())
		if err != nil {
			backupStorageError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items, "limit": store.MaxStoredBusinessBackups}})
	})
	router.Post("/api/v1/backups", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		var input struct {
			Contents []string `json:"contents"`
		}
		if !decodeBusinessLimit(w, r, &input, 8192) {
			return
		}
		release, err := service.Acquire()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			apiError(w, http.StatusTooManyRequests, "backup_preview_busy", "A backup operation is active")
			return
		}
		defer release()
		ctx, cancel := storedBackupContext(w, r)
		defer cancel()
		if _, err := service.Create(ctx, input.Contents); err != nil {
			backupStorageError(w, err)
			return
		}
		items, err := service.List(ctx)
		if err != nil {
			backupStorageError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "request_id": request.RequestID, "data": map[string]any{"items": items, "limit": store.MaxStoredBusinessBackups}})
	})
	router.Get("/api/v1/backups/{name}/download", func(w http.ResponseWriter, r *http.Request) {
		backupDownload(w, r, service)
	})
	router.Delete("/api/v1/backups/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		var input struct{}
		if !decodeBusinessLimit(w, r, &input, 1024) {
			return
		}
		if err := service.Delete(r.Context(), chi.URLParam(r, "name")); err != nil {
			backupStorageError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": map[string]any{"deleted": true}})
	})
	router.Post("/api/v1/backups/{name}/restore", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		var input struct {
			Contents []string `json:"contents"`
		}
		if !decodeBusinessLimit(w, r, &input, 8192) {
			return
		}
		release, err := service.Acquire()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			apiError(w, http.StatusTooManyRequests, "backup_preview_busy", "A backup operation is active")
			return
		}
		defer release()
		ctx, cancel := storedBackupContext(w, r)
		defer cancel()
		receipt, err := service.RestoreStored(ctx, request, chi.URLParam(r, "name"), input.Contents)
		if err != nil {
			backupStorageError(w, err)
			return
		}
		status := http.StatusOK
		if receipt.State == "prepared" || receipt.State == "running" || receipt.State == "accepted" || receipt.State == "unknown" {
			status = http.StatusAccepted
		}
		writeJSON(w, status, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Post("/api/v1/backups/restore", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, 400, "invalid_request", "Query parameters are not supported")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		if len(r.Header.Values("X-Confirm-Restore")) != 1 || r.Header.Get("X-Confirm-Restore") != "new-isolated-root" || len(r.Header.Values("X-Backup-SHA256")) != 1 {
			apiError(w, 400, "invalid_request", "Archive identity and isolated-root confirmation are required")
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/zip" || len(r.Header.Values("Content-Type")) != 1 {
			apiError(w, 400, "invalid_request", "ZIP content type required")
			return
		}
		release, err := service.Acquire()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			apiError(w, 429, "backup_preview_busy", "A backup operation is active")
			return
		}
		defer release()
		deadline := time.Now().Add(120 * time.Second)
		control := http.NewResponseController(w)
		_ = control.SetReadDeadline(deadline)
		_ = control.SetWriteDeadline(deadline)
		ctx, cancel := context.WithDeadline(r.Context(), deadline.Add(-5*time.Second))
		defer cancel()
		contents := []string(nil)
		if values := r.Header.Values("X-Backup-Contents"); len(values) > 1 {
			apiError(w, http.StatusBadRequest, "invalid_request", "Invalid backup contents selection")
			return
		} else if len(values) == 1 {
			for _, value := range strings.Split(values[0], ",") {
				contents = append(contents, strings.TrimSpace(value))
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBackupUploadBytes+1)
		receipt, err := service.Restore(ctx, request, r.Header.Get("X-Backup-SHA256"), r.Body, contents...)
		if err != nil {
			backupStorageError(w, err)
			return
		}
		status := http.StatusOK
		if receipt.State == "prepared" || receipt.State == "running" || receipt.State == "accepted" || receipt.State == "unknown" {
			status = http.StatusAccepted
		}
		writeJSON(w, status, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Post("/api/v1/backups/preview", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		if _, ok := r.Context().Value(sessionKey{}).(auth.Session); !ok {
			authError(w, auth.ErrUnauthenticated)
			return
		}
		release, err := service.Acquire()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			apiError(w, http.StatusTooManyRequests, "backup_preview_busy", "Another backup preview is active")
			return
		}
		defer release()
		// The server's ordinary 15s deadlines are deliberately shorter. Only
		// this bounded upload/validation request receives a two-minute window.
		deadline := time.Now().Add(120 * time.Second)
		controller := http.NewResponseController(w)
		_ = controller.SetReadDeadline(deadline)
		_ = controller.SetWriteDeadline(deadline)
		ctx, cancel := context.WithDeadline(r.Context(), deadline.Add(-5*time.Second))
		defer cancel()
		if r.ContentLength > maxBackupUploadBytes+(1<<20) {
			apiError(w, http.StatusRequestEntityTooLarge, "body_too_large", "Online preview accepts at most 64 MiB")
			return
		}
		media, parameters, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || len(r.Header.Values("Content-Type")) != 1 || media != "multipart/form-data" || parameters["boundary"] == "" {
			apiError(w, http.StatusBadRequest, "invalid_request", "A multipart backup archive is required")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxBackupUploadBytes+(1<<20))
		reader, err := r.MultipartReader()
		if err != nil {
			apiError(w, http.StatusBadRequest, "invalid_request", "Invalid backup upload")
			return
		}
		part, err := reader.NextPart()
		if err != nil || part.FormName() != "archive" || part.FileName() == "" {
			apiError(w, http.StatusBadRequest, "invalid_request", "One backup archive file is required")
			return
		}
		result, previewErr := service.PreviewUpload(ctx, part, maxBackupUploadBytes)
		if previewErr != nil {
			var tooLarge *http.MaxBytesError
			if errors.Is(previewErr, store.ErrBusinessBackupTooLarge) || errors.As(previewErr, &tooLarge) {
				apiError(w, http.StatusRequestEntityTooLarge, "body_too_large", "Online preview archive or payload exceeds 64 MiB")
			} else if errors.Is(previewErr, store.ErrBusinessBackup) {
				apiError(w, http.StatusUnprocessableEntity, "invalid_backup", "Backup archive failed validation")
			} else {
				apiError(w, http.StatusServiceUnavailable, "backup_preview_unavailable", "Backup preview is unavailable")
			}
			return
		}
		if extra, err := reader.NextPart(); err != io.EOF || extra != nil {
			apiError(w, http.StatusBadRequest, "invalid_request", "Only one backup file is accepted")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": result})
	})
}
