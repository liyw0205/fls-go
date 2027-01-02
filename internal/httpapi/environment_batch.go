package httpapi

import (
	"net/http"
	"net/url"
	"strconv"

	"fls-go/internal/envmanage"
	"github.com/go-chi/chi/v5"
)

func registerEnvironmentBatch(router chi.Router, service *envmanage.Service) {
	router.Get("/api/v1/environment-groups", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		items, err := service.ListGroups(r.Context())
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items}})
	})
	router.Post("/api/v1/environment-groups", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input envmanage.GroupInput
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.CreateGroup(r.Context(), request, input)
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Put("/api/v1/environment-groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input envmanage.GroupInput
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.UpdateGroup(r.Context(), request, chi.URLParam(r, "id"), input)
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Delete("/api/v1/environment-groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Revision *int64 `json:"revision"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		if input.Revision == nil {
			apiError(w, http.StatusBadRequest, "invalid_request", "revision is required")
			return
		}
		receipt, err := service.DeleteGroup(r.Context(), request, chi.URLParam(r, "id"), *input.Revision)
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Post("/api/v1/environment-import/preview", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		var input envmanage.ImportInput
		if !decodeBusiness(w, r, &input) {
			return
		}
		result, err := service.PreviewImport(r.Context(), input)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": result})
	})
	router.Post("/api/v1/environment-batch", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input envmanage.BatchInput
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.Batch(r.Context(), request, input)
		if err != nil {
			businessError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Post("/api/v1/environment-import", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input envmanage.ImportInput
		if !decodeBusiness(w, r, &input) {
			return
		}
		receipt, err := service.Import(r.Context(), request, input)
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	router.Post("/api/v1/environment-export", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			apiError(w, http.StatusBadRequest, "invalid_request", "不支持查询参数")
			return
		}
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			GroupID       *string `json:"group_id"`
			IncludeValues *bool   `json:"include_values"`
			Accounts      bool    `json:"accounts"`
		}
		if !decodeBusiness(w, r, &input) {
			return
		}
		groupID := ""
		if input.GroupID != nil {
			groupID = *input.GroupID
		}
		include := true
		if input.IncludeValues != nil {
			include = *input.IncludeValues
		}
		record := service.RecordExport
		if input.Accounts {
			record = service.RecordAccountsExport
		}
		receipt, err := record(r.Context(), request, groupID, include)
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("X-Request-ID", request.RequestID)
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})
	exportHandler := func(w http.ResponseWriter, r *http.Request) {
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil {
			apiError(w, http.StatusBadRequest, "invalid_request", "Invalid query parameters")
			return
		}
		for name, values := range query {
			if (name != "group_id" && name != "include_values" && name != "scope_hash" && name != "accounts") || len(values) != 1 {
				apiError(w, http.StatusBadRequest, "invalid_request", "Invalid query parameters")
				return
			}
		}
		groupID := query.Get("group_id")
		include := true
		if raw := query.Get("include_values"); raw != "" {
			parsed, err := strconv.ParseBool(raw)
			if err != nil {
				apiError(w, http.StatusBadRequest, "invalid_request", "Invalid include_values")
				return
			}
			include = parsed
		}
		if query.Has("accounts") {
			accounts, err := strconv.ParseBool(query.Get("accounts"))
			if err != nil {
				apiError(w, http.StatusBadRequest, "invalid_request", "Invalid accounts")
				return
			}
			if accounts {
				items, err := service.ExportAccounts(r.Context(), groupID, include, query.Get("scope_hash"))
				if err != nil {
					businessError(w, err)
					return
				}
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("Content-Disposition", `attachment; filename="environment-accounts.json"`)
				if !include {
					w.Header().Set("Content-Disposition", `attachment; filename="environment-accounts.example.json"`)
				}
				_, _ = w.Write([]byte(envmanage.FormatAccounts(items, include)))
				return
			}
		}
		items, err := service.ExportRecorded(r.Context(), groupID, include, query.Get("scope_hash"))
		if err != nil {
			businessError(w, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Disposition", `attachment; filename="environment.env"`)
		if !include {
			w.Header().Set("Content-Disposition", `attachment; filename="environment.env.example"`)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(envmanage.FormatEnv(items, include)))
	}
	router.Get("/api/v1/environment-export", exportHandler)
}
