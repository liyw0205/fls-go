//go:build linux || android

package files

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

func prepareFileUpdate(t *testing.T, s *Service, root, name, content string) (*Update, Snapshot) {
	t.Helper()
	putFile(t, root, name, []byte("original"))
	original, err := s.Read(t.Context(), name, "")
	if err != nil {
		t.Fatal(err)
	}
	u, err := s.PrepareUpdate(t.Context(), name, content, original.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { u.Close() })
	return u, original
}

func TestFileUpdateAtomicExchangePreservesOldDownloadAndPermissions(t *testing.T) {
	s, root := fileTest(t)
	putFile(t, root, "nested/script.sh", []byte("original"))
	if err := os.Chmod(filepath.Join(root, "scripts/nested/script.sh"), 0755); err != nil {
		t.Fatal(err)
	}
	original, err := s.Read(t.Context(), "nested/script.sh", "")
	if err != nil {
		t.Fatal(err)
	}
	download, err := s.OpenDownload(t.Context(), original.Path, original.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { download.Close() })
	u, err := s.PrepareUpdate(t.Context(), original.Path, "replacement\n", original.Version)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { u.Close() })
	if record := u.Record(); !validUpdate(record) || record.BeforeVersion != original.Version || record.AfterVersion == original.Version {
		t.Fatal("update record drift", record)
	}
	if before, err := s.Read(t.Context(), original.Path, original.Version); err != nil || string(before.Data) != "original" {
		t.Fatal("preparation touched original", err)
	}
	tree, err := s.List(t.Context(), "nested", "", 1, 20)
	if err != nil || tree.Total != 1 || tree.Items[0].Path != original.Path {
		t.Fatal("staging exposed in normal listing", tree, err)
	}
	next, err := u.Publish(t.Context())
	if err != nil || next.Version != u.Record().AfterVersion || string(next.Data) != "replacement\n" || next.mode.Perm() != 0755 {
		t.Fatal("atomic publish or mode drift", next, err)
	}
	if _, err := u.Publish(t.Context()); !errors.Is(err, ErrInvalid) {
		t.Fatal("second publish could exchange backwards", err)
	}
	oldBytes, err := io.ReadAll(download)
	if err != nil || string(oldBytes) != "original" {
		t.Fatal("old download changed during publish", err)
	}
	state, actual, err := s.InspectUpdate(t.Context(), u.Record())
	if err != nil || state != UpdateApplied || actual.Version != next.Version {
		t.Fatal("published pair not provable", state, err)
	}
	if err := u.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := u.Cleanup(t.Context()); err != nil {
		t.Fatal("cleanup not idempotent", err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "scripts/nested", updateDirectory))
	if err != nil || len(entries) != 0 {
		t.Fatal("terminal cleanup leaked old file", err)
	}
	if _, err := s.Read(t.Context(), original.Path, original.Version); !errors.Is(err, ErrStale) {
		t.Fatal("old version still readable", err)
	}
}

func TestFileUpdateCapacityCancellationAndCloseOwnership(t *testing.T) {
	s, root := fileTest(t)
	var updates []*Update
	for _, name := range []string{"one", "two", "three", "four"} {
		u, _ := prepareFileUpdate(t, s, root, name, "replacement")
		updates = append(updates, u)
	}
	if u, err := s.PrepareUpdate(t.Context(), "one", "replacement", updates[0].Record().BeforeVersion); u != nil || !errors.Is(err, ErrBusy) {
		t.Fatal("same-path reservation bypassed", err)
	}
	putFile(t, root, "fifth", []byte("original"))
	fifth, err := s.Read(t.Context(), "fifth", "")
	if err != nil {
		t.Fatal("updates monopolized read slots", err)
	}
	if u, err := s.PrepareUpdate(t.Context(), "fifth", "replacement", fifth.Version); u != nil || !errors.Is(err, ErrBusy) {
		t.Fatal("update capacity bypassed", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := updates[0].Publish(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled publish changed original", err)
	}
	entered, done := make(chan struct{}), make(chan error, 1)
	go func() { close(entered); done <- s.Close() }()
	<-entered
	select {
	case err := <-done:
		t.Fatal("service released ownership of prepared update", err)
	case <-time.After(25 * time.Millisecond):
	}
	for _, u := range updates {
		if err := u.Cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := u.Close(); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("close did not release after updates ended")
	}
	if _, err := updates[0].Publish(t.Context()); !errors.Is(err, ErrClosed) {
		t.Fatal("closed update published", err)
	}
}

func TestFileUpdateStaleContentAndParentNeverOverwrites(t *testing.T) {
	for _, change := range []string{"same-size-time", "parent", "root"} {
		t.Run(change, func(t *testing.T) {
			s, root := fileTest(t)
			u, original := prepareFileUpdate(t, s, root, "nested/content", "replacement")
			switch change {
			case "same-size-time":
				putFile(t, root, original.Path, []byte("modified"))
				if err := os.Chtimes(filepath.Join(root, "scripts", original.Path), original.ModifiedAt, original.ModifiedAt); err != nil {
					t.Fatal(err)
				}
			case "parent":
				if err := os.Rename(filepath.Join(root, "scripts/nested"), filepath.Join(root, "scripts/moved")); err != nil {
					t.Fatal(err)
				}
				putFile(t, root, original.Path, []byte("modified"))
			case "root":
				if err := os.Rename(filepath.Join(root, "scripts"), filepath.Join(root, "moved-scripts")); err != nil {
					t.Fatal(err)
				}
				putFile(t, root, original.Path, []byte("modified"))
			}
			if _, err := u.Publish(t.Context()); !errors.Is(err, ErrStale) {
				t.Fatal("changed original was not rejected", err)
			}
			data, err := os.ReadFile(filepath.Join(root, "scripts", original.Path))
			if err != nil || string(data) != "modified" {
				t.Fatal("stale update overwrote replacement", err)
			}
			if err := u.Cleanup(t.Context()); !errors.Is(err, ErrUpdateUnknown) {
				t.Fatal("uncertain evidence was removed", err)
			}
		})
	}
}

func TestFileUpdatePrivateDirectoryAndStagingTamperRemainIsolated(t *testing.T) {
	for _, tamper := range []string{"directory-link", "stage-content", "stage-mode", "directory-permissions"} {
		t.Run(tamper, func(t *testing.T) {
			s, root := fileTest(t)
			putFile(t, root, "content", []byte("original"))
			original, err := s.Read(t.Context(), "content", "")
			if err != nil {
				t.Fatal(err)
			}
			outside := t.TempDir()
			if err := os.WriteFile(filepath.Join(outside, "marker"), []byte("outside"), 0600); err != nil {
				t.Fatal(err)
			}
			if tamper == "directory-link" {
				if err := os.Symlink(outside, filepath.Join(root, "scripts", updateDirectory)); err != nil {
					t.Fatal(err)
				}
				if u, err := s.PrepareUpdate(t.Context(), "content", "replacement", original.Version); u != nil || !errors.Is(err, ErrUnsafe) {
					t.Fatal("linked staging accepted", err)
				}
			} else {
				u, err := s.PrepareUpdate(t.Context(), "content", "replacement", original.Version)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { u.Close() })
				if tamper == "stage-content" {
					err = os.WriteFile(filepath.Join(root, "scripts", updateDirectory, u.Record().Temporary), []byte("tampered"), 0600)
				} else if tamper == "stage-mode" {
					err = os.Chmod(filepath.Join(root, "scripts", updateDirectory, u.Record().Temporary), 0777)
				} else {
					err = os.Chmod(filepath.Join(root, "scripts", updateDirectory), 0755)
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err := u.Publish(t.Context()); !errors.Is(err, ErrUpdateUnknown) {
					t.Fatal("tampered evidence published", err)
				}
				if err := u.Cleanup(t.Context()); !errors.Is(err, ErrUpdateUnknown) {
					t.Fatal("tampered evidence removed", err)
				}
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != "original" {
				t.Fatal("tamper modified original", err)
			}
			entries, err := os.ReadDir(outside)
			if err != nil || len(entries) != 1 || entries[0].Name() != "marker" {
				t.Fatal("staging touched outside", entries, err)
			}
		})
	}
}

func TestFileUpdateRestartProvesBothExchangeSidesWithoutReexecution(t *testing.T) {
	for _, publish := range []bool{false, true} {
		t.Run(map[bool]string{false: "before-exchange", true: "after-exchange"}[publish], func(t *testing.T) {
			s, root := fileTest(t)
			u, _ := prepareFileUpdate(t, s, root, "content", "replacement")
			record := u.Record()
			encoded, err := json.Marshal(record)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, "synthetic-record.json"), encoded, 0600); err != nil {
				t.Fatal(err)
			}
			if publish {
				// Simulate a crash immediately after the actual kernel exchange, before
				// the caller can save a terminal outcome or clean the old inode.
				if err := platform.ExchangeDirectories(u.parent, "content", filepath.Join(updateDirectory, record.Temporary)); err != nil {
					t.Fatal(err)
				}
			}
			if err := u.Close(); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			next, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer next.Close()
			encoded, err = os.ReadFile(filepath.Join(root, "synthetic-record.json"))
			if err != nil || json.Unmarshal(encoded, &record) != nil {
				t.Fatal("record restore failed", err)
			}
			state, snapshot, err := next.InspectUpdate(t.Context(), record)
			wantState, wantData := UpdateNotApplied, "original"
			if publish {
				wantState, wantData = UpdateApplied, "replacement"
			}
			if err != nil || state != wantState || string(snapshot.Data) != wantData {
				t.Fatal("restart evidence drift", state, err)
			}
			if err := next.CleanupUpdate(t.Context(), record, wantState); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != wantData {
				t.Fatal("restart inspection re-executed update", err)
			}
		})
	}
}

func TestFileUpdateRecoveryCannotInferPublicationFromIdenticalBytes(t *testing.T) {
	s, root := fileTest(t)
	u, _ := prepareFileUpdate(t, s, root, "content", "replacement")
	result, err := u.Publish(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	record := u.Record()
	if err := u.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "scripts/content"), filepath.Join(root, "scripts/published-inode")); err != nil {
		t.Fatal(err)
	}
	putFile(t, root, "content", result.Data)
	if err := os.Chtimes(filepath.Join(root, "scripts/content"), result.ModifiedAt, result.ModifiedAt); err != nil {
		t.Fatal(err)
	}
	current, err := s.Read(t.Context(), "content", "")
	if err != nil || current.Version != record.AfterVersion || current.identity == record.AfterIdentity {
		t.Fatal("identical replacement fixture drift", err)
	}
	if _, _, err := s.InspectUpdate(t.Context(), record); !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal("current bytes fabricated publication evidence", err)
	}
	if err := s.CleanupUpdate(t.Context(), record, UpdateApplied); !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal("unknown record cleaned", err)
	}
	if err := os.Rename(filepath.Join(root, "scripts/published-inode"), filepath.Join(root, "scripts/content")); err != nil {
		t.Fatal(err)
	}
	if state, _, err := s.InspectUpdate(t.Context(), record); err != nil || state != UpdateApplied {
		t.Fatal("exact evidence did not recover", state, err)
	}
	if err := s.CleanupUpdate(t.Context(), record, UpdateApplied); err != nil {
		t.Fatal(err)
	}
}

func TestFileUpdateRestartCleanupIsIdempotentWithoutInventingOutcome(t *testing.T) {
	for _, publish := range []bool{false, true} {
		t.Run(map[bool]string{false: "not-applied", true: "applied"}[publish], func(t *testing.T) {
			s, root := fileTest(t)
			u, _ := prepareFileUpdate(t, s, root, "content", "replacement")
			record := u.Record()
			outcome := UpdateNotApplied
			if publish {
				if _, err := u.Publish(t.Context()); err != nil {
					t.Fatal(err)
				}
				outcome = UpdateApplied
			}
			if err := errors.Join(u.Cleanup(t.Context()), u.Close(), s.Close()); err != nil {
				t.Fatal(err)
			}
			next, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer next.Close()
			if _, _, err := next.InspectUpdate(t.Context(), record); !errors.Is(err, ErrUpdateUnknown) {
				t.Fatal("missing exchange side invented outcome", err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := next.CleanupUpdate(ctx, record, outcome); !errors.Is(err, context.Canceled) {
				t.Fatal("cancelled cleanup succeeded", err)
			}
			for range 2 {
				if err := next.CleanupUpdate(t.Context(), record, outcome); err != nil {
					t.Fatal("restart cleanup not idempotent", err)
				}
			}
			wrong := UpdateApplied
			if publish {
				wrong = UpdateNotApplied
			}
			if err := next.CleanupUpdate(t.Context(), record, wrong); !errors.Is(err, ErrUpdateUnknown) {
				t.Fatal("wrong durable outcome accepted", err)
			}
			putFile(t, root, "content", []byte("external"))
			if err := next.CleanupUpdate(t.Context(), record, outcome); !errors.Is(err, ErrUpdateUnknown) {
				t.Fatal("changed target accepted with missing evidence", err)
			}
		})
	}
}

type cancelAfterExchange struct {
	context.Context
	file     string
	original os.FileInfo
}

func (ctx cancelAfterExchange) Err() error {
	current, err := os.Lstat(ctx.file)
	if err != nil || !os.SameFile(ctx.original, current) {
		return context.Canceled
	}
	return ctx.Context.Err()
}

func TestFileUpdateCancellationAfterExchangePreservesRecoveryEvidence(t *testing.T) {
	s, root := fileTest(t)
	u, _ := prepareFileUpdate(t, s, root, "content", "replacement")
	file := filepath.Join(root, "scripts/content")
	original, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx := cancelAfterExchange{t.Context(), file, original}
	if result, err := u.Publish(ctx); !errors.Is(err, ErrUpdateUnknown) || !errors.Is(err, context.Canceled) || len(result.Data) != 0 {
		t.Fatal("post-exchange cancellation returned success or a known failure", result, err)
	}
	if !u.published {
		t.Fatal("fixture did not reach actual exchange")
	}
	if _, err := os.Lstat(filepath.Join(root, "scripts", updateDirectory, u.Record().Temporary)); err != nil {
		t.Fatal("post-exchange failure lost evidence", err)
	}
	state, result, err := s.InspectUpdate(t.Context(), u.Record())
	if err != nil || state != UpdateApplied || string(result.Data) != "replacement" {
		t.Fatal("cancelled publication cannot be reconciled", state, err)
	}
	if err := u.Cleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestFileUpdateCoreWithDurableOriginalOperationAndRestart(t *testing.T) {
	for _, publish := range []bool{false, true} {
		t.Run(map[bool]string{false: "not-published", true: "published"}[publish], func(t *testing.T) {
			s, root := fileTest(t)
			putFile(t, root, "content", []byte("original"))
			original, err := s.Read(t.Context(), "content", "")
			if err != nil {
				t.Fatal(err)
			}
			db, err := store.Open(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			ops := operations.New(db)
			request := operations.Request{Principal: "admin", RequestID: strings.Repeat("a", 32), Key: strings.Repeat("a", 32), Intent: operations.Intent{Kind: "scripts.update", ResourceType: "file", ResourceID: "content", Versions: map[string]string{"content": original.Version}, Options: json.RawMessage(`{"content_sha256":"synthetic"}`)}}
			claim, err := ops.Claim(t.Context(), request)
			if err != nil || !claim.Owner {
				t.Fatal(claim.Owner, err)
			}
			receipt, err := ops.Advance(t.Context(), "admin", claim.Receipt.ID, claim.Receipt.Version, operations.Change{State: "running", Phase: "prepare"})
			if err != nil {
				t.Fatal(err)
			}
			u, err := s.PrepareUpdate(t.Context(), "content", "replacement", original.Version)
			if err != nil {
				t.Fatal(err)
			}
			recordJSON, err := json.Marshal(u.Record())
			if err != nil {
				t.Fatal(err)
			}
			receipt, err = ops.Advance(t.Context(), "admin", receipt.ID, receipt.Version, operations.Change{State: "running", Phase: "prepared", Result: recordJSON})
			if err != nil {
				t.Fatal(err)
			}
			if publish {
				if _, err := u.Publish(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			// No terminal operation write: model a lost database completion after IO.
			if err := errors.Join(u.Close(), s.Close(), db.Close()); err != nil {
				t.Fatal(err)
			}
			db, err = store.Open(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ops = operations.New(db)
			if err := ops.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			receipt, err = ops.ByRequest(t.Context(), "admin", request.RequestID)
			if err != nil || receipt.State != "unknown" || !bytes.Equal(receipt.Result, recordJSON) {
				t.Fatal("original record did not survive", receipt, err)
			}
			var record UpdateRecord
			if err := json.Unmarshal(receipt.Result, &record); err != nil {
				t.Fatal(err)
			}
			next, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer next.Close()
			state, _, err := next.InspectUpdate(t.Context(), record)
			if err != nil {
				t.Fatal(err)
			}
			terminal := "failed"
			if state == UpdateApplied {
				terminal = "succeeded"
			}
			tx, err := db.DB.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = ops.ReconcileTx(t.Context(), tx, "admin", receipt.ID, receipt.Version, operations.Change{State: terminal, Phase: "reconcile", Result: recordJSON})
			if err != nil {
				tx.Rollback()
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := next.CleanupUpdate(t.Context(), record, state); err != nil {
				t.Fatal(err)
			}
			replay, err := ops.Claim(t.Context(), request)
			if err != nil || replay.Owner || replay.Receipt.ID != receipt.ID || replay.Receipt.State != terminal {
				t.Fatal("original request re-executed", replay, err)
			}
			want := "original"
			if publish {
				want = "replacement"
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != want {
				t.Fatal("recovery changed file unexpectedly", err)
			}
		})
	}
}

func TestFileUpdateRejectsReplacedStageDirectoryEvenWithExactStagedInode(t *testing.T) {
	s, root := fileTest(t)
	u, _ := prepareFileUpdate(t, s, root, "content", "replacement")
	record := u.Record()
	oldStage := filepath.Join(root, "scripts", updateDirectory)
	detached := filepath.Join(root, "detached-stage")
	if err := os.Rename(oldStage, detached); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(oldStage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(detached, record.Temporary), filepath.Join(oldStage, record.Temporary)); err != nil {
		t.Fatal(err)
	}
	if _, err := u.Publish(t.Context()); !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal("replaced stage directory accepted", err)
	}
	if err := u.Cleanup(t.Context()); !errors.Is(err, ErrUpdateUnknown) {
		t.Fatal("replaced stage evidence removed", err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != "original" {
		t.Fatal("directory replacement touched original", err)
	}
}

func TestFileUpdateOriginalTextLimitAndPreparationFailures(t *testing.T) {
	for _, test := range []struct {
		name     string
		original []byte
		want     error
	}{
		{"binary", []byte{0, 1, 2}, ErrUnsafe},
		{"large", bytes.Repeat([]byte{'x'}, MaxContent+1), ErrTooLarge},
		{"stale", []byte("original"), ErrStale},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, root := fileTest(t)
			putFile(t, root, "content", test.original)
			version := strings.Repeat("a", 64)
			if test.name == "binary" {
				snapshot, err := s.Inspect(t.Context(), "content", "")
				if err != nil {
					t.Fatal(err)
				}
				version = snapshot.Version
			}
			if u, err := s.PrepareUpdate(t.Context(), "content", "replacement", version); u != nil || !errors.Is(err, test.want) {
				t.Fatal("invalid original accepted", err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || !bytes.Equal(data, test.original) {
				t.Fatal("preparation failure touched original", err)
			}
			if _, err := os.Lstat(filepath.Join(root, "scripts", updateDirectory)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("failed validation created staging", err)
			}
		})
	}
	for _, content := range []string{"", strings.Repeat("x", MaxContent)} {
		s, root := fileTest(t)
		u, _ := prepareFileUpdate(t, s, root, "content", content)
		if snapshot, err := u.Publish(t.Context()); err != nil || string(snapshot.Data) != content || !snapshot.Editable {
			t.Fatal("text boundary publish failed", err)
		}
		if err := u.Cleanup(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := u.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
