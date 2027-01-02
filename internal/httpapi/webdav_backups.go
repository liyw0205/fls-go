package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"fls-go/internal/backupweb"
	"fls-go/internal/operations"
	"fls-go/internal/store"
	"fls-go/internal/webdav"
	"github.com/go-chi/chi/v5"
)

// RegisterWebDAVBackups registers the WebDAV configuration, browse, push and
// restore endpoints. Routes are static children of /api/v1/backups/webdav so
// chi matches them ahead of /api/v1/backups/{name}/....
func RegisterWebDAVBackups(router chi.Router, service *backupweb.WebDAVService) {
	if service == nil {
		return
	}
	const base = "/api/v1/backups/webdav"
	router.Get(base+"/schedule", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := backupSession(w, r); !ok {
			return
		}
		settings, err := service.GetSchedule(r.Context())
		if err != nil {
			webdavBackupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": settings})
	})
	router.Put(base+"/schedule", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input backupweb.WebDAVScheduleInput
		if !decodeBusinessLimit(w, r, &input, 8192) {
			return
		}
		settings, receipt, err := service.SaveScheduleRequest(r.Context(), request, input)
		if err != nil {
			webdavBackupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": map[string]any{
			"enabled": settings.Enabled, "daily_at": settings.DailyAt, "keep_count": settings.KeepCount,
			"revision": settings.Revision, "timezone": settings.Timezone, "last_result": settings.LastResult, "receipt": receipt,
		}})
	})

	router.Get(base, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := backupSession(w, r); !ok {
			return
		}
		cfg, err := service.GetConfig(r.Context())
		if err != nil {
			webdavBackupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": cfg})
	})

	router.Put(base, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input backupweb.WebDAVConfigInput
		if !decodeBusinessLimit(w, r, &input, 65536) {
			return
		}
		cfg, err := service.SaveConfig(r.Context(), input)
		if err != nil {
			webdavBackupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": cfg})
	})

	router.Post(base+"/test", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := businessRequest(w, r); !ok {
			return
		}
		// Body is either {} (test persisted config) or a WebDAVConfigInput.
		var raw map[string]json.RawMessage
		if !decodeBusinessLimit(w, r, &raw, 65536) {
			return
		}
		var input *backupweb.WebDAVConfigInput
		if len(raw) > 0 {
			encoded, err := json.Marshal(raw)
			var parsed backupweb.WebDAVConfigInput
			if err != nil || !decodeWebDAVStrict(encoded, &parsed) {
				apiError(w, http.StatusBadRequest, "invalid_request", "请求字段无效")
				return
			}
			input = &parsed
		}
		release, err := service.Acquire()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			apiError(w, http.StatusTooManyRequests, "backup_preview_busy", "已有一个备份操作未结束")
			return
		}
		defer release()
		ctx, cancel := storedBackupContext(w, r)
		defer cancel()
		result, err := service.Test(ctx, input)
		if err != nil {
			webdavBackupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": result})
	})

	router.Get(base+"/files", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if _, ok := backupSession(w, r); !ok {
			return
		}
		release, err := service.Acquire()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			apiError(w, http.StatusTooManyRequests, "backup_preview_busy", "已有一个备份操作未结束")
			return
		}
		defer release()
		ctx, cancel := storedBackupContext(w, r)
		defer cancel()
		items, err := service.ListRemote(ctx)
		if err != nil {
			webdavBackupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "data": map[string]any{"items": items}})
	})

	router.Post(base+"/push", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Name     string   `json:"name"`
			Create   bool     `json:"create"`
			Contents []string `json:"contents"`
		}
		if !decodeBusinessLimit(w, r, &input, 65536) {
			return
		}
		if input.Name == "" && !input.Create {
			apiError(w, http.StatusBadRequest, "invalid_request", "请指定本地归档名称或设置 create=true 新建备份")
			return
		}
		if input.Create {
			if _, err := store.BackupSelection(input.Contents); err != nil {
				webdavBackupError(w, err)
				return
			}
		}
		release, err := service.Acquire()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			apiError(w, http.StatusTooManyRequests, "backup_preview_busy", "已有一个备份操作未结束")
			return
		}
		defer release()
		ctx, cancel := storedBackupContext(w, r)
		defer cancel()
		var local *store.BusinessBackupFile
		if input.Create {
			created, remote, err := service.PushNew(ctx, input.Contents)
			if err != nil {
				webdavBackupError(w, err)
				return
			}
			local = &created
			writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "request_id": request.RequestID, "data": map[string]any{"file": remote, "local": local}})
			return
		}
		remote, err := service.Push(ctx, input.Name)
		if err != nil {
			webdavBackupError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]any{"ok": true, "request_id": request.RequestID, "data": map[string]any{"file": remote, "local": local}})
	})

	router.Post(base+"/restore", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Name     string   `json:"name"`
			Contents []string `json:"contents"`
		}
		if !decodeBusinessLimit(w, r, &input, 65536) {
			return
		}
		release, err := service.Acquire()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			apiError(w, http.StatusTooManyRequests, "backup_preview_busy", "已有一个备份操作未结束")
			return
		}
		defer release()
		ctx, cancel := storedBackupContext(w, r)
		defer cancel()
		receipt, err := service.RestoreFromWebDAV(ctx, request, input.Name, input.Contents)
		if err != nil {
			webdavBackupError(w, err)
			return
		}
		status := http.StatusOK
		if receipt.State == "prepared" || receipt.State == "running" || receipt.State == "accepted" || receipt.State == "unknown" {
			status = http.StatusAccepted
		}
		writeJSON(w, status, map[string]any{"ok": true, "request_id": request.RequestID, "data": receipt})
	})

	router.Post(base+"/delete", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		request, ok := businessRequest(w, r)
		if !ok {
			return
		}
		var input struct {
			Name string `json:"name"`
		}
		if !decodeBusinessLimit(w, r, &input, 65536) {
			return
		}
		release, err := service.Acquire()
		if err != nil {
			w.Header().Set("Retry-After", "5")
			apiError(w, http.StatusTooManyRequests, "backup_preview_busy", "已有一个备份操作未结束")
			return
		}
		defer release()
		ctx, cancel := storedBackupContext(w, r)
		defer cancel()
		if err := service.DeleteRemote(ctx, input.Name); err != nil {
			webdavBackupError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "request_id": request.RequestID, "data": map[string]any{"deleted": true}})
	})
}

func webdavBackupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, backupweb.ErrWebDAVStale):
		apiError(w, http.StatusConflict, "stale_revision", "配置已被修改，请刷新后重试")
	case errors.Is(err, backupweb.ErrWebDAVNotConfigured):
		apiError(w, http.StatusBadRequest, "invalid_request", "请先配置并保存 WebDAV 服务器地址")
	case errors.Is(err, webdav.ErrInvalid), errors.Is(err, store.ErrBusinessBackupContents), errors.Is(err, backupweb.ErrInvalid), errors.Is(err, store.ErrUnsafePath):
		apiError(w, http.StatusBadRequest, "invalid_request", "WebDAV 配置或备份参数无效")
	case errors.Is(err, webdav.ErrNotFound):
		apiError(w, http.StatusNotFound, "not_found", "远端备份文件不存在")
	case errors.Is(err, webdav.ErrUnauthorized):
		apiError(w, http.StatusBadGateway, "webdav_auth_failed", "WebDAV 用户名或密码错误，或无访问权限")
	case errors.Is(err, webdav.ErrUnsupported):
		apiError(w, http.StatusBadGateway, "webdav_unsupported", "服务器不支持 WebDAV 操作，请检查地址是否为 WebDAV 目录")
	case errors.Is(err, webdav.ErrTooLarge):
		apiError(w, http.StatusRequestEntityTooLarge, "body_too_large", "WebDAV 文件超过允许的 64 MiB 大小上限")
	case errors.Is(err, backupweb.ErrCapacity):
		w.Header().Set("Retry-After", "5")
		apiError(w, http.StatusTooManyRequests, "backup_preview_busy", "已有一个备份操作未结束")
	case errors.Is(err, store.ErrBusinessBackup):
		apiError(w, http.StatusUnprocessableEntity, "invalid_backup", "WebDAV 上的归档校验未通过，未执行恢复")
	case errors.Is(err, backupweb.ErrRestorePending):
		apiError(w, http.StatusConflict, "restore_in_progress", "已有一次恢复在等待重启生效")
	case errors.Is(err, operations.ErrConflict):
		apiError(w, http.StatusConflict, "idempotency_conflict", "该请求标识已用于不同的计划设置")
	case errors.Is(err, operations.ErrCapacity):
		apiError(w, http.StatusTooManyRequests, "receipt_capacity", "操作回执容量已满，请检查回执保留设置")
	case errors.Is(err, operations.ErrInvalid):
		apiError(w, http.StatusBadRequest, "invalid_request", "计划请求身份或设置无效")
	default:
		// Do not echo server response snippets verbatim into client messages when
		// they may be arbitrarily large; provide a concise classified reason.
		message := "无法连接 WebDAV 服务器，请检查网络与地址"
		if text := strings.TrimSpace(err.Error()); text != "" && !strings.Contains(text, "password") {
			runes := []rune(text)
			if len(runes) > 160 {
				runes = runes[:160]
			}
			message = "WebDAV 请求失败：" + string(runes)
		}
		apiError(w, http.StatusBadGateway, "webdav_unreachable", message)
	}
}

func decodeWebDAVStrict(data []byte, value *backupweb.WebDAVConfigInput) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode(value) == nil
}
