package backupweb

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/notify"
	"fls-go/internal/operations"
	"fls-go/internal/scheduler"
	"fls-go/internal/store"
)

func TestWebDAVScheduleSettings(t *testing.T) {
	service, db, _ := storedFixture(t)
	w := service.AttachWebDAV(db, nil)
	ctx := context.Background()
	initial, err := w.GetSchedule(ctx)
	if err != nil || initial.Enabled || initial.KeepCount != 7 || initial.LastResult != nil {
		t.Fatalf("initial: %+v %v", initial, err)
	}
	input := WebDAVScheduleInput{Enabled: true, DailyAt: "09:15", KeepCount: 2}
	if _, err := w.SaveSchedule(ctx, input); !errors.Is(err, ErrWebDAVNotConfigured) {
		t.Fatalf("missing connection: %v", err)
	}
	if _, err := w.SaveConfig(ctx, WebDAVConfigInput{Enabled: true, Endpoint: "https://example.test/dav"}); err != nil {
		t.Fatal(err)
	}
	saved, err := w.SaveSchedule(ctx, input)
	if err != nil || !saved.Enabled || saved.DailyAt != "09:15" || saved.KeepCount != 2 || saved.Revision != 1 {
		t.Fatalf("saved: %+v %v", saved, err)
	}
	if _, err := w.SaveSchedule(ctx, input); !errors.Is(err, ErrWebDAVStale) {
		t.Fatalf("stale update: %v", err)
	}
	input.Revision = saved.Revision
	input.DailyAt = "25:00"
	if _, err := w.SaveSchedule(ctx, input); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad time: %v", err)
	}
	input.DailyAt = "09:15"
	input.KeepCount = 0
	if _, err := w.SaveSchedule(ctx, input); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unbounded deletion: %v", err)
	}
}

func scheduleQueue(t *testing.T, w *WebDAVService, db *store.Store) (*jobs.Service, *notify.Service) {
	t.Helper()
	ops := operations.New(db)
	q, err := jobs.New(db, ops, jobs.Options{})
	if err != nil {
		t.Fatal(err)
	}
	n := notify.New(db, ops)
	if err = q.Register(notify.EventKind, n.DeliveryHandler); err != nil {
		t.Fatal(err)
	}
	if err = w.RegisterSchedule(q, func(context.Context) (scheduler.Clock, error) {
		return scheduler.Clock{Location: time.FixedZone("UTC+8", 8*3600), Offset: time.Minute}, nil
	}, n); err != nil {
		t.Fatal(err)
	}
	if err = q.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err = q.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := q.Stop(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return q, n
}

func awaitSchedule(t *testing.T, w *WebDAVService) WebDAVScheduleResult {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		cfg, err := w.GetSchedule(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if cfg.LastResult != nil && cfg.LastResult.Code != "queued" {
			return *cfg.LastResult
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no automatic backup result")
	return WebDAVScheduleResult{}
}

func TestWebDAVScheduleOncePerPanelDay(t *testing.T) {
	ctx := context.Background()
	s, db, _ := storedFixture(t)
	remote := newFakeDAV(t, "", "")
	w := s.AttachWebDAV(db, nil)
	q, _ := scheduleQueue(t, w, db)
	if _, err := w.SaveConfig(ctx, WebDAVConfigInput{Endpoint: remote.server.URL + "/dav", Directory: "backups", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	input := WebDAVScheduleInput{Enabled: true, DailyAt: "00:00", KeepCount: 1}
	cfg, err := w.SaveSchedule(ctx, input)
	if err != nil || cfg.Timezone != "UTC+8" {
		t.Fatalf("save: %+v %v", cfg, err)
	}
	now := time.Date(2027, 1, 1, 15, 59, 0, 0, time.UTC)
	if err = w.ScheduleAt(ctx, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if cfg, _ := w.GetSchedule(ctx); cfg.LastResult != nil {
		t.Fatal("early upload")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := w.ScheduleAt(ctx, now); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	first := awaitSchedule(t, w)
	if !first.OK {
		t.Fatalf("upload failed: %+v", first)
	}
	if local, err := s.List(ctx); err != nil || len(local) != 0 {
		t.Fatalf("automatic snapshot entered local rotation: %v %v", local, err)
	}
	if err := q.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	reboot := NewWebDAV(s, db, nil)
	scheduleQueue(t, reboot, db)
	if err := reboot.ScheduleAt(ctx, now); err != nil {
		t.Fatal(err)
	}
	if files, err := reboot.ListRemote(ctx); err != nil || len(files) != 1 || files[0].Name != first.Name {
		t.Fatalf("duplicate after restart: %v %v", files, err)
	}
	if err := reboot.ScheduleAt(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	next := awaitSchedule(t, reboot)
	if !next.OK || first.Name == next.Name {
		t.Fatalf("next day: %+v", next)
	}
	if files, err := reboot.ListRemote(ctx); err != nil || len(files) != 1 || files[0].Name != next.Name {
		t.Fatalf("rotation: %v %v", files, err)
	}
}

func TestWebDAVScheduleFailedUploadKeepsCopyAndNotifies(t *testing.T) {
	ctx := context.Background()
	s, db, _ := storedFixture(t)
	remote := newFakeDAV(t, "", "")
	w := s.AttachWebDAV(db, nil)
	q, n := scheduleQueue(t, w, db)
	traffic := make(chan string, 4)
	webhook := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		traffic <- string(body)
		rw.Write([]byte(`{}`))
	}))
	defer webhook.Close()
	payload := `{"title":"$title","content":"$content"}`
	_, err := n.Write(ctx, operations.Request{Principal: "admin", RequestID: strings.Repeat("a", 32), Key: strings.Repeat("b", 32)}, "", 0, notify.Input{Name: "Local", Channel: "webhook", Enabled: true, Fields: map[string]notify.Patch{"WEBHOOK_URL": {Mode: "replace", Value: &webhook.URL}, "WEBHOOK_BODY": {Mode: "replace", Value: &payload}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.SaveConfig(ctx, WebDAVConfigInput{Endpoint: remote.server.URL + "/dav", Directory: "backups", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.SaveSchedule(ctx, WebDAVScheduleInput{Enabled: true, DailyAt: "00:00", KeepCount: 1}); err != nil {
		t.Fatal(err)
	}
	run := func(day int) WebDAVScheduleResult {
		t.Helper()
		if err := w.ScheduleAt(ctx, time.Date(2027, 1, day, 15, 59, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
		return awaitSchedule(t, w)
	}
	first := run(1)
	if !first.OK {
		t.Fatal(first)
	}
	remote.mu.Lock()
	remote.failPut = true
	remote.mu.Unlock()
	if result := run(2); result.OK || result.Code != "upload_failed" {
		t.Fatal(result)
	}
	if files, err := w.ListRemote(ctx); err != nil || len(files) != 1 || files[0].Name != first.Name {
		t.Fatal("original copy missing", files, err)
	}
	if err := n.Dispatch(ctx, q); err != nil {
		t.Fatal(err)
	}
	select {
	case sent := <-traffic:
		if !strings.Contains(sent, "WebDAV") || strings.Contains(sent, remote.server.URL) {
			t.Fatalf("bad notification: %s", sent)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing webhook")
	}
	remote.mu.Lock()
	remote.failPut = false
	remote.corruptPut = true
	remote.mu.Unlock()
	if result := run(3); result.OK || result.Code != "verification_failed" {
		t.Fatal(result)
	}
	remote.mu.Lock()
	_, ok := remote.files["/dav/backups/"+first.Name]
	remote.corruptPut = false
	remote.mu.Unlock()
	if !ok {
		t.Fatal("corrupt upload rotated the previous copy")
	}
	manual, _, err := w.PushNew(ctx, []string{"scripts"})
	if err != nil {
		t.Fatal(err)
	}
	remote.mu.Lock()
	remote.files["/dav/backups/"+first.Name] = []byte("replacement")
	remote.mu.Unlock()
	if result := run(4); !result.OK {
		t.Fatal(result)
	}
	remote.mu.Lock()
	defer remote.mu.Unlock()
	if string(remote.files["/dav/backups/"+first.Name]) != "replacement" || len(remote.files["/dav/backups/"+manual.Name]) == 0 {
		t.Fatal("deleted a manual or replaced archive")
	}
}

func TestWebDAVScheduleRestoreActivatesData(t *testing.T) {
	ctx := context.Background()
	s, db, root := storedFixture(t)
	remote := newFakeDAV(t, "", "")
	w := s.AttachWebDAV(db, nil)
	q, _ := scheduleQueue(t, w, db)
	if _, err := w.SaveConfig(ctx, WebDAVConfigInput{Endpoint: remote.server.URL + "/dav", Directory: "backups", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	input := WebDAVScheduleInput{Enabled: true, DailyAt: "00:00", KeepCount: 4}
	cfg, err := w.SaveSchedule(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if err = w.ScheduleAt(ctx, time.Date(2027, 1, 1, 15, 59, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	backup := awaitSchedule(t, w)
	if !backup.OK {
		t.Fatal(backup)
	}
	if err = q.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(root, "scripts", "x.py")
	if err = os.WriteFile(script, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	input.Enabled, input.Revision = false, cfg.Revision
	if _, err = w.SaveSchedule(ctx, input); err != nil {
		t.Fatal(err)
	}
	req := operations.Request{Principal: "admin", RequestID: strings.Repeat("a", 32), Key: strings.Repeat("b", 32)}
	receipt, err := w.RestoreFromWebDAV(ctx, req, backup.Name, store.BackupContentCategories)
	if err != nil || receipt.Code != "restore_restart" {
		t.Fatal(receipt, err)
	}
	s.Close()
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	applied, err := store.ApplyPendingBusinessRestore(ctx, root)
	if err != nil || applied == nil || applied.ApplyErr != "" {
		t.Fatal(applied, err)
	}
	restored, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	ops := operations.New(restored)
	if err := FinalizeRestore(ctx, root, ops, applied); err != nil {
		t.Fatal(err)
	}
	fresh, err := New(root, ops)
	if err != nil {
		t.Fatal(err)
	}
	defer fresh.Close()
	got, err := fresh.AttachWebDAV(restored, nil).GetSchedule(ctx)
	if err != nil || !got.Enabled || got.Revision != cfg.Revision {
		t.Fatalf("database not restored: %+v %v", got, err)
	}
	if data, err := os.ReadFile(script); err != nil || string(data) != "print('x')" {
		t.Fatalf("script not restored: %s %v", data, err)
	}
}
