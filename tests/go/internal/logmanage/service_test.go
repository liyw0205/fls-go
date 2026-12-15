package logmanage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
)

func TestRetentionCleanupDeletesOnlyExpiredTerminalJobLogs(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	service, err := New(database, operations.New(database), root)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	created := now.AddDate(0, 0, -31).Format(time.RFC3339Nano)
	if _, err := database.DB.ExecContext(ctx, `INSERT INTO log_retention(principal,retention_days,revision,updated_at) VALUES('admin',30,1,?)`, now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		status           string
		keep             bool
		staleWhenMissing bool
	}{
		{status: "succeeded"},
		{status: "failed", staleWhenMissing: true},
		{status: "running", keep: true},
		{status: "unknown", keep: true},
	}
	for index, test := range cases {
		logID := "log_" + fmt.Sprintf("%032x", index+1)
		jobID := "job_" + fmt.Sprintf("%032x", index+1)
		filename := logID + ".log"
		logPath := filepath.Join(root, "log", filename)
		if err := os.WriteFile(logPath, []byte("retained log data\n"), 0600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(logPath)
		if err != nil {
			t.Fatal(err)
		}
		identity, identityErr := runner.LogIdentity(file)
		closeErr := file.Close()
		if err := errors.Join(identityErr, closeErr); err != nil {
			t.Fatal(err)
		}
		if _, err := database.DB.ExecContext(ctx, `INSERT INTO logs(id,relative_path,source,resource_type,resource_id,file_identity_json,created_at,updated_at) VALUES(?,?, 'dependency-install','job',?,?,?,?)`, logID, filename, jobID, identity, created, created); err != nil {
			t.Fatal(err)
		}
		if _, err := database.DB.ExecContext(ctx, `INSERT INTO jobs(id,kind,resource_type,resource_id,status,log_id,version,created_at,updated_at,principal) VALUES(?,'dependency.install','job',?,?,?,? ,?,?, 'admin')`, jobID, jobID, test.status, logID, strings.Repeat("0", 64), created, created); err != nil {
			t.Fatal(err)
		}
	}
	versionPage, err := service.List(ctx, "admin", "", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	for index, test := range cases {
		if !test.staleWhenMissing {
			continue
		}
		logID := "log_" + fmt.Sprintf("%032x", index+1)
		logPath := filepath.Join(root, "log", logID+".log")
		if err := os.Remove(logPath); err != nil {
			t.Fatal(err)
		}
		var version string
		for _, item := range versionPage.Items {
			if item.ID == logID {
				version = item.Version
				break
			}
		}
		if version == "" {
			t.Fatalf("missing listed version for %s", logID)
		}
		request := operations.Request{Principal: "admin", RequestID: strings.Repeat("a", 32), Key: strings.Repeat("b", 32)}
		if _, err := service.Delete(ctx, request, logID, version); !errors.Is(err, ErrStale) {
			t.Fatalf("missing file did not invalidate the listed version: %v", err)
		}
		var count int
		if err := database.DB.QueryRowContext(ctx, `SELECT count(*) FROM logs WHERE id=?`, logID).Scan(&count); err != nil || count != 1 {
			t.Fatalf("stale delete changed log metadata: count=%d err=%v", count, err)
		}
	}

	if err := service.cleanupPolicies(ctx, now); err != nil {
		t.Fatal(err)
	}
	for index, test := range cases {
		logID := "log_" + fmt.Sprintf("%032x", index+1)
		jobID := "job_" + fmt.Sprintf("%032x", index+1)
		logPath := filepath.Join(root, "log", logID+".log")
		var count int
		if err := database.DB.QueryRowContext(ctx, `SELECT count(*) FROM logs WHERE id=?`, logID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		_, statErr := os.Stat(logPath)
		if test.keep {
			if count != 1 || statErr != nil {
				t.Fatalf("%s job log was removed: row=%d file_error=%v", test.status, count, statErr)
			}
			var linked string
			if err := database.DB.QueryRowContext(ctx, `SELECT log_id FROM jobs WHERE id=?`, jobID).Scan(&linked); err != nil || linked != logID {
				t.Fatalf("%s job history lost its log link: %q %v", test.status, linked, err)
			}
			continue
		}
		if count != 0 || !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expired terminal job log was not removed: row=%d file_error=%v", count, statErr)
		}
		var linked *string
		if err := database.DB.QueryRowContext(ctx, `SELECT log_id FROM jobs WHERE id=?`, jobID).Scan(&linked); err != nil || linked != nil {
			t.Fatalf("job history was not preserved with a detached log link: %v %v", linked, err)
		}
	}
}
