package subscriptions

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/tasks"
	"golang.org/x/sys/unix"
	"modernc.org/sqlite"
)

// Count actual QueryContext calls against a migrated SQLite database. Keep
// worker polling and setup queries out of the measured handler invocation.
type syncProbe struct {
	driver.Driver
	dsn     string
	queries int
}

type measuredDB struct{ probe *syncProbe }

func (m measuredDB) Driver() driver.Driver { return m.probe.Driver }
func (m measuredDB) Connect(context.Context) (driver.Conn, error) {
	c, err := m.Driver().Open(m.probe.dsn)
	if err != nil {
		return nil, err
	}
	return measuredConn{c, m.probe}, nil
}

type measuredConn struct {
	driver.Conn
	probe *syncProbe
}

func (c measuredConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, opts)
}

func (c measuredConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.probe.queries++
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func (c measuredConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}

// Include close events so repeated opens of the same file don't coalesce.
func scriptOpens(t *testing.T, fd int) int {
	t.Helper()
	buf := make([]byte, 65536)
	count := 0
	for {
		n, err := unix.Read(fd, buf)
		if err == unix.EAGAIN {
			return count
		}
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; {
			mask := binary.NativeEndian.Uint32(buf[i+4:])
			size := int(binary.NativeEndian.Uint32(buf[i+12:]))
			i += unix.SizeofInotifyEvent
			if mask&unix.IN_Q_OVERFLOW != 0 {
				t.Fatal("inotify queue overflow")
			}
			if mask&unix.IN_OPEN != 0 && strings.HasSuffix(strings.TrimRight(string(buf[i:i+size]), "\x00"), ".py") {
				count++
			}
			i += size
		}
	}
}

// FLS_SYNC_PROFILE=1 node scripts/go-tests.mjs test -p 1 -count=1 -v -run TestSyncProfile ./internal/subscriptions
func TestSyncProfile(t *testing.T) {
	if os.Getenv("FLS_SYNC_PROFILE") != "1" {
		t.Skip("opt-in sync measurements")
	}
	for _, n := range []int{1, 100, 300} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			f := newFixture(t)
			repo := newRepo(t)
			files := map[string]string{}
			for i := 0; i < n; i++ {
				files[fmt.Sprintf("scripts/daily%03d.py", i)] = "# cron: 0 6 * * *\nprint(1)\n"
			}
			commitRepo(t, repo, "daily", files)
			input := f.input(fileURL(repo))
			input.Whitelist, input.Blacklist, input.Dependence = `^daily\d+\.py$`, `^skip`, `^notify\.py$`
			item := f.create(input)
			probe := &syncProbe{Driver: &sqlite.Driver{}, dsn: filepath.Join(f.dataDir, "data", "panel.sqlite") + "?_pragma=foreign_keys(ON)&_pragma=synchronous(FULL)"}
			db := sql.OpenDB(measuredDB{probe})
			db.SetMaxOpenConns(1)
			t.Cleanup(func() { _ = db.Close() })
			measured := *f.database
			measured.DB = db
			ops := operations.New(&measured)
			svc, err := New(&measured, ops, f.dataDir)
			if err != nil {
				t.Fatal(err)
			}
			svc.SetTaskService(tasks.New(&measured, ops))
			fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
			if err != nil {
				t.Fatal(err)
			}
			defer unix.Close(fd)
			var samples []time.Duration
			for trial := 0; trial <= 5; trial++ {
				job := jobs.Job{ID: fmt.Sprintf("job_%032x", trial), Input: syncInput(item.ID)}
				probe.queries = 0
				start := time.Now()
				var opens int
				var scanStart time.Time
				var scanTime time.Duration
				change, err := svc.Handler(f.ctx, job, func(data json.RawMessage) error {
					var p struct {
						Phase string `json:"phase"`
					}
					if err := json.Unmarshal(data, &p); err != nil {
						t.Fatal(err)
					}
					switch p.Phase {
					case "discover":
						scriptOpens(t, fd) // Discard Git's reads of the working tree.
						scanStart = time.Now()
					case "reconcile":
						scanTime = time.Since(scanStart)
						opens = scriptOpens(t, fd)
					}
					return nil
				})
				elapsed := time.Since(start)
				var result SyncResult
				if err != nil || change.State != "succeeded" || json.Unmarshal(change.Result, &result) != nil || result.Matched != n {
					t.Fatalf("sync: %+v, %v", change, err)
				}
				if trial == 0 {
					if _, err := unix.InotifyAddWatch(fd, filepath.Join(f.dataDir, "scripts", item.TargetDir, "scripts"), unix.IN_OPEN|unix.IN_CLOSE_NOWRITE); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if result.Unchanged != n {
					t.Fatalf("repeat sync: %+v", result)
				}
				samples = append(samples, elapsed)
				t.Logf("queries=%d script_opens=%d scan=%v elapsed=%v", probe.queries, opens, scanTime, elapsed)
				if probe.queries > 15 {
					t.Fatalf("query count grows with the number of tasks: %d", probe.queries)
				}
				if opens != n {
					t.Fatalf("expected a single read per script, got %d opens for %d files", opens, n)
				}
			}
			slices.Sort(samples)
			t.Logf("n=%d median=%v", n, samples[len(samples)/2])
		})
	}
}
