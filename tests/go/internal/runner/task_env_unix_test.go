//go:build linux || android

package runner

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

func TestDebugRunDoesNotInheritTaskIdentity(t *testing.T) {
	for _, key := range []string{"FLS_TASK_ID", "FLS_TASK_NAME", "FLS_TASK_PROCESS_NAME", "FLS_SCRIPT_DEBUG_ID", "FLS_SCRIPT_DEBUG_FILE", "PYTHONUNBUFFERED"} {
		t.Setenv(key, "parent-value")
	}
	s, db, _, root := serviceFixture(t, 1)
	for _, key := range []string{"FLS_TASK_ID", "FLS_TASK_NAME", "FLS_TASK_PROCESS_NAME", "FLS_SCRIPT_DEBUG_ID", "FLS_SCRIPT_DEBUG_FILE", "PYTHONUNBUFFERED"} {
		cipher, err := db.SealSecret("environment", key, "value", []byte("global-value"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.DB.Exec("INSERT INTO environment(key,value_cipher,updated_at) VALUES(?,?,'2026-12-19T00:00:00Z')", key, cipher); err != nil {
			t.Fatal(err)
		}
	}
	writeScript(t, root, "debug-env.sh", `#!/bin/sh
[ "${FLS_TASK_ID+x}" != x ] || exit 11
[ "${FLS_TASK_NAME+x}" != x ] || exit 12
[ "${FLS_TASK_PROCESS_NAME+x}" != x ] || exit 13
printf 'debug-id=%s\ndebug-file=%s\nunbuffered=%s\n' "$FLS_SCRIPT_DEBUG_ID" "$FLS_SCRIPT_DEBUG_FILE" "$PYTHONUNBUFFERED"
`)
	request := runRequest(9300)
	submission, err := s.SubmitDebug(context.Background(), request, "debug-env.sh")
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitRun(t, s, submission.Run.ID)
	if finished.Status != "success" || finished.ReturnCode == nil || *finished.ReturnCode != 0 {
		t.Fatal("debug inherited task identity", finished)
	}
	log := taskEnvironmentLog(t, s, finished)
	for _, want := range []string{"debug-id=" + request.RequestID, "debug-file=" + filepath.Join(root, "scripts", "debug-env.sh"), "unbuffered=1"} {
		if !strings.Contains(log, want) {
			t.Fatalf("missing %q in debug output: %s", want, log)
		}
	}
	if strings.Contains(log, "parent-value") || strings.Contains(log, "global-value") {
		t.Fatal("reserved debug environment was not overridden", log)
	}
}

func taskEnvironmentLog(t *testing.T, s *Service, run Run) string {
	t.Helper()
	file, err := s.OpenLog(context.Background(), "admin", *run.LogID)
	if err != nil {
		t.Fatal(err)
	}
	contents, err := io.ReadAll(file)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}
