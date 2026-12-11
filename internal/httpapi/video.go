package httpapi

import (
	"errors"
	"net/http"

	"fls-go/internal/auth"
	"fls-go/internal/operations"
	"fls-go/internal/video"
	"github.com/go-chi/chi/v5"
)

func videoError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, video.ErrInvalid):
		apiError(w, 400, "invalid_request", "Invalid video favorite fields")
	case errors.Is(err, video.ErrStale):
		apiError(w, 409, "stale_revision", "Favorite revision changed")
	case errors.Is(err, video.ErrExists):
		apiError(w, 409, "favorite_exists", "Page is already in panel favorites")
	default:
		operationError(w, err)
	}
}

func registerVideo(router chi.Router, service *video.Service) {
	if service == nil {
		return
	}
	principal := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		session, ok := r.Context().Value(sessionKey{}).(auth.Session)
		if !ok {
			authError(w, auth.ErrUnauthenticated)
		}
		return session.Subject, ok
	}
	router.Get("/api/v1/video/sources", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{"items": video.Sources()}})
	})
	router.Get("/api/v1/video/favorites", func(w http.ResponseWriter, r *http.Request) {
		subject, ok := principal(w, r)
		if !ok {
			return
		}
		page, size, ok := queryPage(w, r, "q")
		if !ok {
			return
		}
		result, err := service.List(r.Context(), subject, page, size, r.URL.Query().Get("q"))
		if err != nil {
			videoError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": result})
	})
	router.Get("/api/v1/video/favorites/{id}", func(w http.ResponseWriter, r *http.Request) {
		subject, ok := principal(w, r)
		if !ok {
			return
		}
		favorite, err := service.Get(r.Context(), subject, chi.URLParam(r, "id"))
		if err != nil {
			videoError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": favorite})
	})
	write := func(action string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			request, ok := businessRequest(w, r)
			if !ok {
				return
			}
			var receipt operations.Receipt
			var err error
			switch action {
			case "create":
				var input video.Input
				if !decodeBusiness(w, r, &input) {
					return
				}
				receipt, err = service.Create(r.Context(), request, input)
			case "update":
				var input struct {
					Title    string `json:"title"`
					Revision int64  `json:"revision"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				receipt, err = service.Update(r.Context(), request, chi.URLParam(r, "id"), input.Revision, input.Title)
			case "delete":
				var input struct {
					Revision int64 `json:"revision"`
				}
				if !decodeBusiness(w, r, &input) {
					return
				}
				receipt, err = service.Delete(r.Context(), request, chi.URLParam(r, "id"), input.Revision)
			}
			if err != nil {
				videoError(w, err)
				return
			}
			status := 200
			if action == "create" {
				status = 201
			}
			writeJSON(w, status, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
		}
	}
	router.Post("/api/v1/video/favorites", write("create"))
	router.Put("/api/v1/video/favorites/{id}", write("update"))
	router.Delete("/api/v1/video/favorites/{id}", write("delete"))
}
