package httpapi

import (
	"encoding/json"
	"net/http"

	"github.com/go-chi/chi/v5"

	"fls-go/internal/serviceproxy"
)

func registerServiceProxies(router chi.Router, mgr *serviceproxy.Manager) {
	if mgr == nil {
		return
	}
	router.Get("/api/v1/service-proxies/sources", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "data": serviceproxy.BuiltinSourceList()})
	})
	router.Get("/api/v1/service-proxies", func(w http.ResponseWriter, r *http.Request) {
		b, err := mgr.Read(r.Context())
		if err != nil {
			apiError(w, 500, "read_failed", "读取服务代理绑定失败")
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{"bindings": b}})
	})
	router.Put("/api/v1/service-proxies", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Bindings map[string]string `json:"bindings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apiError(w, 400, "invalid_request", "无效的绑定数据")
			return
		}
		saved, err := mgr.Save(r.Context(), serviceproxy.Bindings(in.Bindings))
		if err != nil {
			apiError(w, 400, "invalid_proxy_binding", err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "data": map[string]any{"bindings": saved}})
	})
}
