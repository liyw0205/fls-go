package runner

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/store"
)

func historyFixture(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	root := t.TempDir()
	database, err := store.Open(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	s, err := NewService(database, operations.New(database), Options{RuntimeRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close(context.Background()); s.Wait() })
	return s, database
}

func historyRow(t *testing.T, tx *sql.Tx, n int, principal, taskID, name, command, status, source, at string, released bool) string {
	t.Helper()
	id, op, key := fmt.Sprintf("run_%032x", n), fmt.Sprintf("op_%032x", n), fmt.Sprintf("%032x", n)
	kind := "tasks.run"
	if source != "manual" {
		kind = "tasks." + source
	}
	_, err := tx.Exec(`INSERT INTO operations(id,principal,idempotency_key,kind,resource_type,resource_id,intent_hash,state,version,created_at,updated_at) VALUES(?,?,?,?,'run',?,?,'succeeded',?,?,?)`, op, principal, key, kind, id, strings.Repeat("a", 64), strings.Repeat("a", 64), at, at)
	if err != nil {
		t.Fatal(err)
	}
	var task any
	if taskID != "" {
		task = taskID
	}
	if _, err := tx.Exec(`INSERT INTO runs(id,task_id,task_name,command,source,status,slot_released,created_at) VALUES(?,?,?,?,?,?,?,?)`, id, task, name, command, source, status, released, at); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO run_submissions VALUES(?,?,?)", principal, op, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestRunHistoryPreservesNanosecondOrderTimezoneAndPrincipal(t *testing.T) {
	s, database := historyFixture(t)
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var ids []string
	for i, at := range []string{"2026-12-12T00:00:00Z", "2026-12-12T00:00:00.1Z", "2026-12-12T00:00:00.11Z", "2026-12-12T00:00:00.110000001Z", "2026-12-12T08:00:00.110000001+08:00"} {
		ids = append(ids, historyRow(t, tx, i+1, "admin", "", "History", "echo fixture", "success", "manual", at, true))
	}
	historyRow(t, tx, 20, "other", "", "History", "echo secret-other", "success", "manual", "2026-12-12T01:00:00Z", true)
	if _, err := tx.Exec(`INSERT INTO runs(id,task_name,command,source,status,slot_released,created_at) VALUES('legacy','History','unbound','manual','success',1,'2026-12-12T02:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for page := 1; page <= 3; page++ {
		got, err := s.List(context.Background(), "admin", Query{}, page, 2)
		if err != nil || got.Total != 5 || got.Page != page || got.PageSize != 2 {
			t.Fatal("history pagination drift", got, err)
		}
		for i, run := range got.Items {
			if run.ID != ids[4-((page-1)*2+i)] || run.TaskID != nil || run.ReturnCode != nil {
				t.Fatal("history order/owner/null evidence drift", run, ids)
			}
		}
	}
	got, err := s.List(context.Background(), "admin", Query{}, 4, 2)
	if err != nil || got.Items == nil || len(got.Items) != 0 || got.Total != 5 {
		t.Fatal("empty page shape drift", got, err)
	}
	got, err = s.List(context.Background(), "other", Query{}, 1, 20)
	if err != nil || got.Total != 1 || got.Items[0].Command != "echo secret-other" {
		t.Fatal("history crossed principals", got, err)
	}
}

func TestRunHistoryFiltersAndCSVHaveSameSnapshots(t *testing.T) {
	s, database := historyFixture(t)
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	at, task := "2026-12-12T00:00:00Z", "task_fixture"
	if _, err := tx.Exec("INSERT INTO tasks(id,name,command,created_at,updated_at) VALUES(?, 'current','echo',?,?)", task, at, at); err != nil {
		t.Fatal(err)
	}
	want := historyRow(t, tx, 1, "admin", "", " =danger,\"name\"", "echo A_%\nnext", "failed", "cron", at, true)
	active := historyRow(t, tx, 2, "admin", task, "Queue", "echo A_%", "unknown", "manual", at, false)
	historyRow(t, tx, 3, "admin", "", "Retry", "echo other", "stopped", "retry", at, true)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for query, total := range map[Query]int{{Text: "A_%"}: 2, {Text: " =danger", Status: "failed", Source: "cron"}: 1, {TaskID: task}: 1, {TaskID: "missing"}: 0, {Status: "stopped", Source: "retry"}: 1} {
		got, err := s.List(context.Background(), "admin", query, 1, 100)
		if err != nil || got.Total != total || len(got.Items) != total {
			t.Fatal("history filters drift", query, got, err)
		}
	}
	flag := false
	got, err := s.List(context.Background(), "admin", Query{SlotReleased: &flag}, 1, 20)
	if err != nil || got.Total != 1 || got.Items[0].ID != active || got.Items[0].Status != "unknown" {
		t.Fatal("unknown occupied run disappeared", got, err)
	}
	query := Query{Text: "A_%", Status: "failed", Source: "cron"}
	export, err := s.OpenExport(context.Background(), "admin", query)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	writeErr, closeErr := export.WriteCSV(&output), export.Close()
	if writeErr != nil || closeErr != nil {
		t.Fatal(writeErr, closeErr)
	}
	rows, err := csv.NewReader(&output).ReadAll()
	if err != nil || len(rows) != 2 || len(rows[0]) != 25 || rows[1][0] != want || rows[1][1] != "" || rows[1][2] != "' =danger,\"name\"" || rows[1][3] != "echo A_%\nnext" || rows[1][18] != "" {
		t.Fatal("CSV lost filtering/quoting/null snapshot", rows, err)
	}
}

func TestRunHistoryRejectsInvalidInputAndCorruptRecords(t *testing.T) {
	s, database := historyFixture(t)
	for _, query := range []Query{{Text: strings.Repeat("x", 201)}, {Text: "x\x00"}, {Text: string([]byte{0xff})}, {TaskID: "bad\n"}, {Status: "stopping"}, {Source: "invented"}} {
		if _, err := s.List(context.Background(), "admin", query, 1, 20); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid filter accepted", query, err)
		}
		if _, err := s.OpenExport(context.Background(), "admin", query); !errors.Is(err, ErrInvalid) {
			t.Fatal("export accepted invalid filter", query, err)
		}
	}
	for _, paging := range [][2]int{{0, 20}, {1000001, 20}, {1, 0}, {1, 101}} {
		if _, err := s.List(context.Background(), "admin", Query{}, paging[0], paging[1]); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid pagination accepted", paging, err)
		}
	}
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	historyRow(t, tx, 1, "admin", "", "corrupt", "echo", "success", "manual", "invalid", true)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(context.Background(), "admin", Query{}, 1, 20); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("corrupt history silently skipped", err)
	}
	if _, err := s.OpenExport(context.Background(), "admin", Query{}); !errors.Is(err, operations.ErrCorrupt) {
		t.Fatal("first export fault must precede HTTP headers", err)
	}
	var count int
	if err := database.DB.QueryRow("SELECT count(*) FROM runs").Scan(&count); err != nil || count != 1 {
		t.Fatal("failed export retained transaction or changed data", err, count)
	}
}

func TestRunCSVFormulaEscapingAndWriterCancellation(t *testing.T) {
	for _, value := range []string{"=1+1", "+cmd", "-cmd", "@cmd", " \t=cmd", "\nplain", "\rplain", "\tplain", "\ufeff=cmd", "\u2003=cmd"} {
		if got := csvText(value); got != "'"+value {
			t.Fatal("formula escaped incorrectly", value, got)
		}
	}
	for _, value := range []string{"echo normal", "", "hello\nworld", "name,quoted\""} {
		if got := csvText(value); got != value {
			t.Fatal("safe CSV text changed", value, got)
		}
	}
	s, database := historyFixture(t)
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	historyRow(t, tx, 1, "admin", "", "export", "echo", "success", "manual", "2026-12-12T00:00:00Z", true)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	export, err := s.OpenExport(context.Background(), "admin", Query{})
	if err != nil {
		t.Fatal(err)
	}
	if err := export.WriteCSV(rejectedCSVWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal("failed transfer reported success", err)
	}
	export.Close()
	ctx, cancel := context.WithCancel(context.Background())
	export, err = s.OpenExport(ctx, "admin", Query{})
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := export.WriteCSV(io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled export reported success", err)
	}
	export.Close()
	ctx, cancel = context.WithCancel(context.Background())
	export, err = s.OpenExport(ctx, "admin", Query{})
	if err != nil {
		t.Fatal(err)
	}
	if err := export.WriteCSV(cancelledCSVWriter{cancel}); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation during the final flush reported success", err)
	}
	if err := export.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.List(ctx, "admin", Query{}, 1, 20); err != nil {
		t.Fatal("cancelled export retained the database connection", err)
	}
}

type rejectedCSVWriter struct{}

func (rejectedCSVWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type cancelledCSVWriter struct{ cancel context.CancelFunc }

func (w cancelledCSVWriter) Write(data []byte) (int, error) {
	w.cancel()
	return len(data), nil
}

func TestRunHistoryExportSnapshotAndCloseReleaseConnection(t *testing.T) {
	s, database := historyFixture(t)
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 1; i <= 2; i++ {
		historyRow(t, tx, i, "admin", "", "snapshot", "echo", "running", "manual", "2026-12-12T00:00:00Z", false)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	export, err := s.OpenExport(t.Context(), "admin", Query{})
	if err != nil {
		t.Fatal(err)
	}
	defer export.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	waits := database.DB.Stats().WaitCount
	done := make(chan error, 1)
	go func() {
		_, err := database.DB.ExecContext(ctx, "UPDATE runs SET status='success',slot_released=1")
		done <- err
	}()
	for database.DB.Stats().WaitCount == waits {
		if ctx.Err() != nil {
			t.Fatal("concurrent write never waited for export", ctx.Err())
		}
		time.Sleep(time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatal("write escaped the export's read transaction", err)
	default:
	}
	var output bytes.Buffer
	if err := export.WriteCSV(&output); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&output).ReadAll()
	if err != nil || len(rows) != 3 || rows[1][5] != "running" || rows[2][5] != "running" || rows[1][23] != "false" || rows[2][23] != "false" {
		t.Fatal("export mixed snapshots", rows, err)
	}
	if err := export.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal("export Close did not release the connection", err)
	}
	page, err := s.List(ctx, "admin", Query{}, 1, 20)
	if err != nil || page.Total != 2 || len(page.Items) != 2 || page.Items[0].Status != "success" || page.Items[1].Status != "success" || !page.Items[0].SlotReleased || !page.Items[1].SlotReleased {
		t.Fatal("later query did not see the committed write", page, err)
	}
}

func TestRunHistoryStreamsTenThousandRecords(t *testing.T) {
	s, database := historyFixture(t)
	tx, err := database.DB.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for i := 1; i <= 10000; i++ {
		at := time.Date(2026, 12, 12, 0, 0, 0, i, time.UTC).Format(time.RFC3339Nano)
		historyRow(t, tx, i, "admin", "", fmt.Sprintf("Synthetic %d", i), "echo fixture", "success", "manual", at, true)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	page, err := s.List(context.Background(), "admin", Query{}, 100, 100)
	if err != nil || page.Total != 10000 || len(page.Items) != 100 || page.Items[99].ID != fmt.Sprintf("run_%032x", 1) {
		t.Fatal("10k pagination/order drift", page.Total, len(page.Items), err)
	}
	export, err := s.OpenExport(context.Background(), "admin", Query{})
	if err != nil {
		t.Fatal(err)
	}
	defer export.Close()
	reader, writer := io.Pipe()
	defer reader.Close()
	type result struct {
		count int
		err   error
	}
	done := make(chan result, 1)
	go func() {
		decoder := csv.NewReader(reader)
		count := 0
		for {
			row, err := decoder.Read()
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = nil
				}
				done <- result{count, err}
				return
			}
			if len(row) != 25 {
				reader.CloseWithError(fmt.Errorf("invalid column count: %d", len(row)))
			}
			count++
		}
	}()
	err = export.WriteCSV(writer)
	writer.CloseWithError(err)
	got := <-done
	if err != nil || got.err != nil || got.count != 10001 {
		t.Fatal("10k stream incomplete", got, err)
	}
}
