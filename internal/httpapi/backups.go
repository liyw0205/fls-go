package httpapi

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"time"

	"fls-go/internal/auth"
	"fls-go/internal/backupweb"
	"fls-go/internal/store"
	"github.com/go-chi/chi/v5"
)

const maxBackupUploadBytes = backupweb.MaxUploadBytes

func registerBackup(router chi.Router, service *backupweb.Service) {
	if service == nil {
		return
	}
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
		r.Body = http.MaxBytesReader(w, r.Body, maxBackupUploadBytes+1)
		receipt, err := service.Restore(ctx, request, r.Header.Get("X-Backup-SHA256"), r.Body)
		if err != nil {
			if errors.Is(err, backupweb.ErrInvalid) {
				apiError(w, 400, "invalid_request", "Invalid archive identity")
			} else {
				businessError(w, err)
			}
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
