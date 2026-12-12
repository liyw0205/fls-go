//go:build linux || android

package files

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/store"
)

func fileWriter(t *testing.T) (*Writer, *Service, *store.Store, string) {
	t.Helper()
	s, root := fileTest(t)
	db, err := store.Open(t.Context(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	w := NewWriter(db, operations.New(db), s)
	t.Cleanup(func() { w.Close() })
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	return w, s, db, root
}

func fileWriteRequest(t *testing.T, s *Service, root, key string) WriteRequest {
	t.Helper()
	putFile(t, root, "content", []byte("original"))
	original, err := s.Read(t.Context(), "content", "")
	if err != nil {
		t.Fatal(err)
	}
	return WriteRequest{Principal: "admin", RequestID: key, Key: key, Path: "content", Content: "replacement", ExpectedVersion: original.Version}
}

func TestFileWriterPersistsOriginalResultAndNeverReplaysContent(t *testing.T) {
	w, s, db, root := fileWriter(t)
	request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	receipt, err := w.Write(t.Context(), request)
	if err != nil || receipt.State != "succeeded" {
		t.Fatal(receipt, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != request.Content {
		t.Fatal("actual content not published", err)
	}
	var result WriteResult
	if err := json.Unmarshal(receipt.Result, &result); err != nil || result.Outcome != UpdateApplied || result.BeforeVersion != request.ExpectedVersion || !validVersion(result.AfterVersion) {
		t.Fatal(result, err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM file_updates").Scan(&count); err != nil || count != 0 {
		t.Fatal("cleaned update retained path occupancy", count, err)
	}
	if strings.Contains(string(receipt.Result), request.Content) || strings.Contains(string(receipt.Result), ".tmp") {
		t.Fatal("private content/evidence leaked into receipt")
	}
	if err := os.Remove(filepath.Join(root, "scripts/content")); err != nil {
		t.Fatal(err)
	}
	replay, err := w.Write(t.Context(), request)
	if err != nil || replay.ID != receipt.ID || string(replay.Result) != string(receipt.Result) || replay.Version != receipt.Version {
		t.Fatal("replay reads or writes current file", replay, err)
	}
	request.RequestID = strings.Repeat("b", 32)
	alias, err := w.Write(t.Context(), request)
	if err != nil || alias.ID != receipt.ID {
		t.Fatal("same-key alias re-executed", err)
	}
	request.Content = "different"
	if _, err := w.Write(t.Context(), request); !errors.Is(err, operations.ErrConflict) {
		t.Fatal("different content reused key", err)
	}
}

func TestFileWriterReservationAndExchangeRecoveryUseOriginalOperation(t *testing.T) {
	for _, phase := range []string{"reserved-empty", "reserved-file", "prepared", "exchanged", "terminal"} {
		t.Run(phase, func(t *testing.T) {
			w, s, db, root := fileWriter(t)
			request := fileWriteRequest(t, s, root, strings.Repeat("c", 32))
			claim, row, err := w.reserve(t.Context(), request)
			if err != nil || !claim.Owner {
				t.Fatal(err)
			}
			var u *Update
			if phase != "reserved-empty" {
				u, err = s.PrepareReservedUpdate(t.Context(), row.Path, request.Content, row.ExpectedVersion, row.Temporary)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { u.Close() })
			}
			if phase == "prepared" || phase == "exchanged" || phase == "terminal" {
				row.Record = u.Record()
				claim.Receipt, err = w.prepared(t.Context(), row, claim.Receipt)
				if err != nil {
					t.Fatal(err)
				}
				row.Phase = "prepared"
			}
			if phase == "exchanged" || phase == "terminal" {
				if err := platform.ExchangeDirectories(u.parent, "content", filepath.Join(updateDirectory, row.Temporary)); err != nil {
					t.Fatal(err)
				}
			}
			if phase == "terminal" {
				claim.Receipt, err = w.finish(t.Context(), row, claim.Receipt, UpdateApplied, "")
				if err != nil {
					t.Fatal(err)
				}
			}
			if u != nil {
				u.Close()
			}
			if err := errors.Join(w.Close(), s.Close(), db.Close()); err != nil {
				t.Fatal(err)
			}
			db, err = store.Open(t.Context(), root)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			s, err = Open(root)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			ops := operations.New(db)
			if err := ops.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			w = NewWriter(db, ops, s)
			defer w.Close()
			if err := w.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			receipt, err := ops.ByRequest(t.Context(), request.Principal, request.RequestID)
			wantState, wantContent := "failed", "original"
			if phase == "exchanged" || phase == "terminal" {
				wantState, wantContent = "succeeded", request.Content
			}
			if err != nil || receipt.State != wantState || receipt.ID != claim.Receipt.ID {
				t.Fatal("original restart result drift", receipt, err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != wantContent {
				t.Fatal("recovery republished or rolled back", err)
			}
			replay, err := w.Write(t.Context(), request)
			if err != nil || replay.ID != receipt.ID || replay.Version != receipt.Version {
				t.Fatal("recovery replay drift", err)
			}
			if err := w.Recover(t.Context()); err != nil {
				t.Fatal("repeated recovery failed", err)
			}
			request.Key, request.RequestID = strings.Repeat("d", 32), strings.Repeat("d", 32)
			if phase == "reserved-file" {
				if _, err := w.Write(t.Context(), request); !errors.Is(err, ErrBusy) {
					t.Fatal("unproven staging did not block new key", err)
				}
				if _, err := os.Lstat(filepath.Join(root, "scripts", updateDirectory, row.Temporary)); err != nil {
					t.Fatal("unproven reservation evidence removed", err)
				}
			}
		})
	}
}

func TestFileWriterOriginalVersionFailureAndCancelledRequestDoNotWrite(t *testing.T) {
	w, s, db, root := fileWriter(t)
	request := fileWriteRequest(t, s, root, strings.Repeat("e", 32))
	request.ExpectedVersion = strings.Repeat("a", 64)
	receipt, err := w.Write(t.Context(), request)
	if err != nil || receipt.State != "failed" || receipt.Code != "stale_file" {
		t.Fatal("stale version lacks original failure receipt", receipt, err)
	}
	if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != "original" {
		t.Fatal("stale update overwrote original", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	request.Key, request.RequestID = strings.Repeat("f", 32), strings.Repeat("f", 32)
	if _, err := w.Write(ctx, request); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled request claimed", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 1 {
		t.Fatal("cancelled request persisted operation", count, err)
	}
}

func TestFileWriterTransactionFailuresKeepEvidenceAndOriginalReceipts(t *testing.T) {
	for _, fault := range []string{"prepared", "terminal", "event", "cleanup"} {
		t.Run(fault, func(t *testing.T) {
			w, s, db, root := fileWriter(t)
			request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
			trigger := "CREATE TRIGGER synthetic_failure BEFORE UPDATE ON file_updates WHEN NEW.phase='" + fault + "' BEGIN SELECT RAISE(ABORT,'synthetic failure'); END"
			if fault == "event" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE INSERT ON operation_events WHEN NEW.state='succeeded' BEGIN SELECT RAISE(ABORT,'synthetic event failure'); END"
			} else if fault == "cleanup" {
				trigger = "CREATE TRIGGER synthetic_failure BEFORE DELETE ON file_updates BEGIN SELECT RAISE(ABORT,'synthetic cleanup failure'); END"
			}
			if _, err := db.DB.Exec(trigger); err != nil {
				t.Fatal(err)
			}
			receipt, err := w.Write(t.Context(), request)
			if !errors.Is(err, ErrUpdateUnknown) || receipt.ID == "" {
				t.Fatal("fault lost original operation", receipt, err)
			}
			wantState, wantContent, wantRows := "succeeded", "replacement", 0
			if fault == "prepared" {
				wantState, wantContent, wantRows = "failed", "original", 1
			}
			if fault == "cleanup" && receipt.State != "succeeded" || fault != "cleanup" && receipt.State != "unknown" {
				t.Fatal("fault fabricated known result", receipt.State)
			}
			if _, err := db.DB.Exec("DROP TRIGGER synthetic_failure"); err != nil {
				t.Fatal(err)
			}
			if err := w.Recover(t.Context()); err != nil {
				t.Fatal(err)
			}
			original, err := operations.New(db).ByRequest(t.Context(), request.Principal, request.RequestID)
			if err != nil || original.ID != receipt.ID || original.State != wantState {
				t.Fatal("fault recovery drift", original, err)
			}
			if fault == "cleanup" && (original.Version != receipt.Version || string(original.Result) != string(receipt.Result)) {
				t.Fatal("cleanup rewrote committed outcome")
			}
			var count int
			if err := db.DB.QueryRow("SELECT count(*) FROM file_updates").Scan(&count); err != nil || count != wantRows {
				t.Fatal("wrong retained occupancy", count, err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != wantContent {
				t.Fatal("recovery changed unexpected content", err)
			}
			replay, err := w.Write(t.Context(), request)
			if err != nil || replay.ID != receipt.ID || replay.Version != original.Version {
				t.Fatal("faulted request was re-executed", replay, err)
			}
		})
	}
}

func TestFileWriterPersistentCapacityAndUnknownPathsAreBounded(t *testing.T) {
	w, s, db, root := fileWriter(t)
	for i := range MaxUpdates {
		request := fileWriteRequest(t, s, root, fmt.Sprintf("%032x", i+1))
		request.Path = fmt.Sprintf("file-%d", i)
		putFile(t, root, request.Path, []byte("original"))
		original, err := s.Read(t.Context(), request.Path, "")
		if err != nil {
			t.Fatal(err)
		}
		request.ExpectedVersion = original.Version
		if claim, _, err := w.reserve(t.Context(), request); err != nil || !claim.Owner {
			t.Fatal("capacity fixture failed", err)
		}
	}
	request := fileWriteRequest(t, s, root, strings.Repeat("f", 32))
	if _, err := w.Write(t.Context(), request); !errors.Is(err, ErrBusy) {
		t.Fatal("persistent capacity bypassed", err)
	}
	if _, err := s.Read(t.Context(), "content", ""); err != nil {
		t.Fatal("pending writes monopolized readers", err)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != MaxUpdates {
		t.Fatal("capacity rejection committed extra receipt", count, err)
	}
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if receipt, err := w.Write(t.Context(), request); err != nil || receipt.State != "succeeded" {
		t.Fatal("empty reservations did not release capacity", receipt, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(t.Context(), request); !errors.Is(err, ErrClosed) {
		t.Fatal("closed writer accepted replay", err)
	}
}

func TestFileWriterRecoveryRejectsCorruptIntentAndRetainsUnknownEvidence(t *testing.T) {
	for _, tamper := range []string{"intent", "record", "file"} {
		t.Run(tamper, func(t *testing.T) {
			w, s, db, root := fileWriter(t)
			request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
			claim, row, err := w.reserve(t.Context(), request)
			if err != nil {
				t.Fatal(err)
			}
			u, err := s.PrepareReservedUpdate(t.Context(), row.Path, request.Content, row.ExpectedVersion, row.Temporary)
			if err != nil {
				t.Fatal(err)
			}
			row.Record = u.Record()
			if _, err := w.prepared(t.Context(), row, claim.Receipt); err != nil {
				t.Fatal(err)
			}
			u.Close()
			if tamper == "intent" {
				_, err = db.DB.Exec("UPDATE file_updates SET path='different'")
			} else if tamper == "record" {
				row.Record.ContentSHA256 = strings.Repeat("b", 64)
				encoded, _ := json.Marshal(row.Record)
				_, err = db.DB.Exec("UPDATE file_updates SET record_json=?", string(encoded))
			} else {
				err = os.WriteFile(filepath.Join(root, "scripts", updateDirectory, row.Temporary), []byte("tampered"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			err = w.Recover(t.Context())
			if tamper != "file" && !errors.Is(err, operations.ErrCorrupt) || tamper == "file" && err != nil {
				t.Fatal("corrupt/unknown evidence misclassified", err)
			}
			if data, err := os.ReadFile(filepath.Join(root, "scripts/content")); err != nil || string(data) != "original" {
				t.Fatal("corrupt recovery touched original", err)
			}
			if _, err := os.Lstat(filepath.Join(root, "scripts", updateDirectory, row.Temporary)); err != nil {
				t.Fatal("corrupt evidence deleted", err)
			}
			if tamper == "file" {
				receipt, err := operations.New(db).ByRequest(t.Context(), request.Principal, request.RequestID)
				if err != nil || receipt.State != "unknown" {
					t.Fatal("tamper did not retain original unknown", receipt, err)
				}
				request.Key, request.RequestID = strings.Repeat("b", 32), strings.Repeat("b", 32)
				if _, err := w.Write(t.Context(), request); !errors.Is(err, ErrBusy) {
					t.Fatal("tamper released unresolved path", err)
				}
			}
		})
	}
}

func TestFileWriterConcurrentSameKeyAndPostExchangeCancellation(t *testing.T) {
	w, s, db, root := fileWriter(t)
	request := fileWriteRequest(t, s, root, strings.Repeat("a", 32))
	start := make(chan struct{})
	var wait sync.WaitGroup
	var receipts [2]operations.Receipt
	var failures [2]error
	for i := range 2 {
		wait.Go(func() { <-start; receipts[i], failures[i] = w.Write(t.Context(), request) })
	}
	close(start)
	wait.Wait()
	if failures[0] != nil || failures[1] != nil || receipts[0].ID == "" || receipts[0].ID != receipts[1].ID {
		t.Fatal("concurrent original key diverged", receipts, failures)
	}
	var count int
	if err := db.DB.QueryRow("SELECT count(*) FROM operations").Scan(&count); err != nil || count != 1 {
		t.Fatal("same key claimed twice", count, err)
	}
	request = fileWriteRequest(t, s, root, strings.Repeat("b", 32))
	file := filepath.Join(root, "scripts/content")
	original, err := os.Lstat(file)
	if err != nil {
		t.Fatal(err)
	}
	ctx := cancelAfterExchange{t.Context(), file, original}
	receipt, err := w.Write(ctx, request)
	if !errors.Is(err, ErrUpdateUnknown) || !errors.Is(err, context.Canceled) || receipt.State != "unknown" {
		t.Fatal("lost publication response lacks durable unknown", receipt, err)
	}
	if err := w.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	replay, err := w.Write(t.Context(), request)
	if err != nil || replay.ID != receipt.ID || replay.State != "succeeded" {
		t.Fatal("cancelled publication was replayed or lost", replay, err)
	}
}

func TestFileWriterLongPortablePathIsBoundWithoutResourceIDTruncation(t *testing.T) {
	w, s, _, root := fileWriter(t)
	name := strings.Repeat("n/", 110) + "content"
	putFile(t, root, name, []byte("original"))
	original, err := s.Read(t.Context(), name, "")
	if err != nil {
		t.Fatal(err)
	}
	key := strings.Repeat("c", 32)
	receipt, err := w.Write(t.Context(), WriteRequest{Principal: "admin", RequestID: key, Key: key, Path: name, Content: "replacement", ExpectedVersion: original.Version})
	if err != nil || receipt.State != "succeeded" || receipt.ResourceID != nil {
		t.Fatal("long path violated operation resource limit", receipt, err)
	}
	var result WriteResult
	if err := json.Unmarshal(receipt.Result, &result); err != nil || result.Path != name {
		t.Fatal("receipt truncated path", result, err)
	}
}
