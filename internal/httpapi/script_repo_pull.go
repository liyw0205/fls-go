package httpapi

import (
	"errors"
	"net/http"

	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"github.com/go-chi/chi/v5"
)

func registerScriptRepoPull(router chi.Router, service *files.RepoService, queue *jobs.Service) {
	if service == nil || queue == nil {
		return
	}
	router.Post("/api/v1/scripts/repo-pull", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "Query parameters are not supported")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			URL     string `json:"repository_url"`
			Path    string `json:"path"`
			Ref     string `json:"ref"`
			ProxyID string `json:"proxy_id"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		submission, err := service.Submit(r.Context(), queue, request, input.URL, input.Path, input.Ref, input.ProxyID)
		if err != nil {
			repoPullHTTPError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": true, "request_id": request.RequestID, "data": submission})
	})
}

func repoPullHTTPError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, files.ErrRepoInvalid), errors.Is(err, operations.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "Invalid repository pull request")
	case errors.Is(err, files.ErrRepoTarget):
		apiError(w, http.StatusConflict, "target_exists", "Repository target already exists")
	case errors.Is(err, files.ErrRepoStale):
		apiError(w, http.StatusConflict, "path_changed", "Repository target parent changed")
	case errors.Is(err, files.ErrBusy), errors.Is(err, operations.ErrCapacity):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusTooManyRequests, "repo_capacity", "Repository pull capacity is currently occupied")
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
