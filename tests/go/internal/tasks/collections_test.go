package tasks

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"fls-go/internal/operations"
)

func TestCollectionReadPaginationSearchAndActualMembers(t *testing.T) {
	s, db := fixture(t)
	empty, err := s.ListCollections(t.Context(), 1, 20, "")
	if err != nil || empty.Items == nil || len(empty.Items) != 0 || empty.Total != 0 || empty.Page != 1 || empty.PageSize != 20 {
		t.Fatal("empty collection page drift", empty, err)
	}
	at := "2026-12-12T00:00:00.123456789Z"
	for i := 3; i > 0; i-- {
		name, remark := fmt.Sprintf("collection-%d", i), ""
		if i == 2 {
			name, remark = strings.Repeat("合", 200), "literal_%' needle"
		}
		if _, err := db.DB.Exec(`INSERT INTO collections(id,name,remark,created_at,updated_at) VALUES(?,?,?,?,?)`, fmt.Sprintf("collection_%032x", i), name, remark, at, at); err != nil {
			t.Fatal(err)
		}
	}
	id := fmt.Sprintf("collection_%032x", 2)
	for i := 1; i <= 3; i++ {
		if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,collection_id,enabled,created_at,updated_at) VALUES(?,'task','echo',?,?,?,?)`, fmt.Sprintf("task_%032x", i), id, i == 1, at, at); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.ListCollections(t.Context(), 1, 2, "")
	if err != nil || first.Total != 3 || len(first.Items) != 2 || first.Items[0].ID != fmt.Sprintf("collection_%032x", 1) || first.Items[1].TaskCount != 3 || first.Items[1].Revision != 4 || first.Items[1].CreatedAt.Nanosecond() != 123456789 {
		t.Fatal("collection pagination/count drift", first, err)
	}
	last, err := s.ListCollections(t.Context(), 2, 2, "")
	if err != nil || last.Total != 3 || len(last.Items) != 1 || last.Items[0].ID != fmt.Sprintf("collection_%032x", 3) {
		t.Fatal(last, err)
	}
	beyond, err := s.ListCollections(t.Context(), 1000000, 100, "")
	if err != nil || beyond.Items == nil || len(beyond.Items) != 0 || beyond.Total != 3 {
		t.Fatal(beyond, err)
	}
	for _, query := range []string{"合", "_%'", "needle"} {
		page, err := s.ListCollections(t.Context(), 1, 20, query)
		if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].TaskCount != 3 {
			t.Fatal("literal search or membership count drift", query, page, err)
		}
	}
	if _, err := db.DB.Exec(`UPDATE tasks SET collection_id=NULL WHERE id=?`, fmt.Sprintf("task_%032x", 1)); err != nil {
		t.Fatal(err)
	}
	detail, err := s.GetCollection(t.Context(), id)
	if err != nil || detail.TaskCount != 2 || detail.ID != first.Items[1].ID || detail.Revision != 5 {
		t.Fatal("fresh collection detail drift", detail, err)
	}
	if _, err := db.DB.Exec(`DELETE FROM collections WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetCollection(t.Context(), id); !errors.Is(err, operations.ErrNotFound) {
		t.Fatal("missing collection became empty success", err)
	}
	var tasks, unassigned, changed int
	if err := db.DB.QueryRow(`SELECT count(*),sum(collection_id IS NULL),sum(revision=2) FROM tasks`).Scan(&tasks, &unassigned, &changed); err != nil || tasks != 3 || unassigned != 3 || changed != 3 {
		t.Fatal("collection removal lost tasks or revision changes", tasks, unassigned, changed, err)
	}
}

func TestCollectionReadRejectsInvalidAndCorruptEvidenceAndReleasesConnection(t *testing.T) {
	s, db := fixture(t)
	for _, id := range []string{"", "bad\n", strings.Repeat("x", 201), string([]byte{0xff})} {
		if _, err := s.GetCollection(t.Context(), id); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid collection ID accepted", err)
		}
	}
	for _, input := range []struct {
		page, size int
		q          string
	}{{0, 20, ""}, {1000001, 20, ""}, {1, 0, ""}, {1, 101, ""}, {1, 20, strings.Repeat("x", 201)}, {1, 20, "\x00"}, {1, 20, string([]byte{0xff})}} {
		if _, err := s.ListCollections(t.Context(), input.page, input.size, input.q); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid collection query accepted", input, err)
		}
	}
	at := "2026-12-12T00:00:00Z"
	if _, err := db.DB.Exec(`INSERT INTO collections(id,name,created_at,updated_at) VALUES('legacy-collection','name',?,?)`, at, at); err != nil {
		t.Fatal(err)
	}
	for _, mutation := range []string{"created_at='invalid'", "updated_at='invalid'", "name='bad'||char(0)"} {
		if _, err := db.DB.Exec(`UPDATE collections SET ` + mutation); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ListCollections(t.Context(), 1, 20, ""); !errors.Is(err, operations.ErrCorrupt) {
			t.Fatal("corrupt collection list accepted", mutation, err)
		}
		if _, err := s.GetCollection(t.Context(), "legacy-collection"); !errors.Is(err, operations.ErrCorrupt) {
			t.Fatal("corrupt collection detail accepted", mutation, err)
		}
		if _, err := db.DB.Exec(`UPDATE collections SET name='name',created_at=?,updated_at=?`, at, at); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		_, err := s.GetCollection(ctx, "legacy-collection")
		cancel()
		if err != nil {
			t.Fatal("failed read leaked the only connection", err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.GetCollection(ctx, "legacy-collection"); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled detail became success", err)
	}
	if _, err := s.ListCollections(ctx, 1, 20, ""); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled list became success", err)
	}
	for _, table := range []string{"tasks", "operations", "operation_events", "jobs"} {
		var count int
		if err := db.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatal("collection read mutated storage", table, count, err)
		}
	}
}

func TestCollectionReadMembershipCountsStayInOneSnapshot(t *testing.T) {
	s, db := fixture(t)
	at := "2026-12-12T00:00:00Z"
	for _, id := range []string{"first", "second"} {
		if _, err := db.DB.Exec(`INSERT INTO collections(id,name,created_at,updated_at) VALUES(?,?,?,?)`, id, id, at, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.DB.Exec(`INSERT INTO tasks(id,name,command,collection_id,created_at,updated_at) VALUES('member','member','echo','first',?,?)`, at, at); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; i < 50; i++ {
			if _, err := db.DB.Exec(`UPDATE tasks SET collection_id=CASE collection_id WHEN 'first' THEN 'second' ELSE 'first' END WHERE id='member'`); err != nil {
				t.Error(err)
				return
			}
		}
	})
	defer wg.Wait()
	for i := 0; i < 50; i++ {
		page, err := s.ListCollections(t.Context(), 1, 20, "")
		if err != nil || page.Total != 2 || len(page.Items) != 2 || page.Items[0].TaskCount+page.Items[1].TaskCount != 1 {
			t.Fatal("collection counts mixed membership snapshots", page, err)
		}
	}
}
