package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
)

// RunServer is the loopback-only endpoint the compatibility shims call during
// a Run. It is never exposed on the public listener and authenticates every
// request with the per-Run token, so scripts cannot reach other Runs or
// channel administration.
type RunServer struct {
	service  *Service
	queue    *jobs.Service
	listener net.Listener
	server   *http.Server
	url      string

	mu       sync.Mutex
	requests map[string]requestWindow
	serve    sync.WaitGroup
}

type requestWindow struct {
	start time.Time
	count int
}

const (
	runNotifyLimit   = 30
	runNotifyWindow  = time.Minute
	runNotifyBodyMax = 32 * 1024
)

// StartRunServer opens a loopback listener for script-initiated notifications.
// Callers must Close it during shutdown.
func (s *Service) StartRunServer(queue *jobs.Service) (*RunServer, error) {
	if queue == nil {
		return nil, ErrConfig
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	run := &RunServer{
		service: s, queue: queue, listener: listener,
		url: "http://" + listener.Addr().String() + "/run-notify", requests: map[string]requestWindow{},
	}
	run.server = &http.Server{
		Handler:           http.HandlerFunc(run.handle),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       30 * time.Second,
	}
	run.serve.Add(1)
	go func() {
		defer run.serve.Done()
		_ = run.server.Serve(listener)
	}()
	return run, nil
}

// URL is the endpoint injected as FLS_NOTIFY_URL.
func (r *RunServer) URL() string {
	if r == nil {
		return ""
	}
	return r.url
}

func (r *RunServer) Close() error {
	if r == nil || r.server == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := r.server.Shutdown(ctx)
	r.serve.Wait()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func tokenFingerprint(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:8])
}

// allow applies a modest per-Run rate limit so a looping script cannot fill
// the operation history it shares with the rest of the panel.
func (r *RunServer) allow(token string) bool {
	key := tokenFingerprint(token)
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.service.now()
	if len(r.requests) > 4096 {
		// Expired windows carry no value; dropping them keeps a long-lived
		// panel from accumulating one entry per Run forever.
		for entry, window := range r.requests {
			if now.Sub(window.start) >= runNotifyWindow {
				delete(r.requests, entry)
			}
		}
	}
	window, ok := r.requests[key]
	if !ok || now.Sub(window.start) >= runNotifyWindow {
		r.requests[key] = requestWindow{start: now, count: 1}
		return true
	}
	if window.count >= runNotifyLimit {
		return false
	}
	window.count++
	r.requests[key] = window
	return true
}

func runHTTPError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": map[string]string{"code": code, "message": message}})
}

func (r *RunServer) handle(w http.ResponseWriter, req *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if req.Method != http.MethodPost || req.URL.Path != "/run-notify" {
		runHTTPError(w, 404, "not_found", "not found")
		return
	}
	header := req.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") || len(req.Header.Values("Authorization")) != 1 {
		runHTTPError(w, 401, "token_invalid", "missing run notification token")
		return
	}
	token := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
	if len(token) < 80 || len(token) > 300 {
		runHTTPError(w, 401, "token_invalid", "invalid run notification token")
		return
	}
	if !r.allow(token) {
		w.Header().Set("Retry-After", "60")
		runHTTPError(w, 429, "run_notify_rate_limited", "too many notifications for this run")
		return
	}
	var input struct {
		Title   string `json:"title"`
		Content string `json:"content"`
	}
	body := http.MaxBytesReader(w, req.Body, runNotifyBodyMax)
	decoder := json.NewDecoder(body)
	if err := decoder.Decode(&input); err != nil {
		runHTTPError(w, 400, "invalid_request", "invalid notification JSON")
		return
	}
	var extra any
	if err := decoder.Decode(&extra); err == nil {
		runHTTPError(w, 400, "invalid_request", "invalid notification JSON")
		return
	} else if !errors.Is(err, io.EOF) {
		runHTTPError(w, 400, "invalid_request", "invalid notification JSON")
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), 10*time.Second)
	defer cancel()
	queued, err := r.service.SendScript(ctx, r.queue, token, input.Title, input.Content)
	switch {
	case errors.Is(err, ErrRunToken):
		runHTTPError(w, 401, "token_invalid", "invalid or expired run notification token")
		return
	case errors.Is(err, operations.ErrCapacity):
		runHTTPError(w, 429, "capacity_full", "notification queue is full")
		return
	case errors.Is(err, jobs.ErrQueue):
		runHTTPError(w, 429, "delivery_busy", "notification queue is full")
		return
	case errors.Is(err, ErrNoChannel):
		runHTTPError(w, 503, "no_channel", "no usable notification channel is configured")
		return
	case errors.Is(err, ErrConfig):
		runHTTPError(w, 400, "invalid_request", "invalid notification content")
		return
	case err != nil:
		runHTTPError(w, 503, "delivery_unavailable", "notification service is unavailable")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusAccepted)
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": map[string]int{"queued": queued}})
}
