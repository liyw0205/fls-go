package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"github.com/go-chi/chi/v5"
)

func registerScriptImport(router chi.Router, service *files.ImportService, queue *jobs.Service) {
	if service == nil || queue == nil {
		return
	}
	router.Post("/api/v1/scripts/import", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "multipart/form-data" || len(r.Header.Values("Content-Type")) != 1 {
			apiError(w, http.StatusBadRequest, "invalid_request", "Multipart form data is required")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, files.MaxImportBytes+1<<20)
		reader, err := r.MultipartReader()
		if err != nil {
			apiError(w, http.StatusBadRequest, "invalid_request", "Invalid multipart request")
			return
		}
		var target, filename string
		var input files.ImportInput
		seenFile := false
		keepUpload := false
		defer func() {
			if input.Token != "" && !keepUpload {
				_ = service.CleanupToken(input)
			}
		}()
		for {
			part, nextErr := reader.NextPart()
			if errors.Is(nextErr, io.EOF) {
				break
			}
			if nextErr != nil {
				apiError(w, http.StatusBadRequest, "invalid_request", "Invalid multipart request")
				return
			}
			name := part.FormName()
			switch name {
			case "path":
				if part.FileName() != "" || target != "" {
					apiError(w, http.StatusBadRequest, "invalid_request", "Invalid import target")
					return
				}
				value, readErr := readLimitedPart(part, 1001)
				if readErr != nil {
					apiError(w, http.StatusBadRequest, "invalid_request", "Invalid import target")
					return
				}
				target = value
			case "file":
				if seenFile || part.FileName() == "" {
					apiError(w, http.StatusBadRequest, "invalid_request", "Exactly one import file is required")
					return
				}
				seenFile = true
				filename = part.FileName()
				stored, saveErr := service.SaveUpload(r.Context(), filename, part)
				if saveErr != nil {
					importHTTPError(w, saveErr)
					return
				}
				input = files.ImportInput{Token: stored.Token, Path: target, Filename: stored.Filename, Size: stored.Size, SHA256: stored.SHA256}
			default:
				apiError(w, http.StatusBadRequest, "invalid_request", "Unknown multipart field")
				return
			}
		}
		if !seenFile {
			apiError(w, http.StatusBadRequest, "invalid_request", "Exactly one import file is required")
			return
		}
		input.Path = target
		if !isArchiveFilename(filename) && target == "" {
			_ = service.CleanupToken(input)
			apiError(w, http.StatusBadRequest, "invalid_request", "A target path is required for a single file")
			return
		}
		submission, submitErr := service.Submit(r.Context(), queue, request, input)
		if submitErr != nil {
			_ = service.CleanupToken(input)
			importHTTPError(w, submitErr)
			return
		}
		// A replay returns the original job input. Do not retain a newly uploaded
		// private artifact when the idempotency key already owns another upload.
		var original files.ImportInput
		if json.Unmarshal(submission.Job.Input, &original) == nil && original.Token == input.Token {
			keepUpload = true
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
	})
}

func isArchiveFilename(name string) bool {
	lower := strings.ToLower(name)
	return strings.HasSuffix(lower, ".zip") || strings.HasSuffix(lower, ".tar") || strings.HasSuffix(lower, ".tar.gz") || strings.HasSuffix(lower, ".tgz")
}

func importHTTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, files.ErrImportInvalid), errors.Is(err, operations.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "Invalid import request")
	case errors.Is(err, files.ErrTooLarge):
		apiError(w, http.StatusRequestEntityTooLarge, "upload_too_large", "Upload exceeds the import limit")
	case errors.Is(err, files.ErrBusy), errors.Is(err, operations.ErrCapacity):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusTooManyRequests, "import_capacity", "Import capacity is currently occupied")
	case errors.Is(err, jobs.ErrQueue):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusTooManyRequests, "queue_full", "Job queue is full")
	case errors.Is(err, jobs.ErrClosed):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusServiceUnavailable, "service_stopping", "Job service is stopping")
	default:
		businessError(w, err)
	}
}

func readLimitedPart(part *multipart.Part, limit int64) (string, error) {
	data, err := io.ReadAll(io.LimitReader(part, limit+1))
	if err != nil || int64(len(data)) > limit {
		return "", errors.New("multipart field exceeds limit")
	}
	return string(data), nil
}
