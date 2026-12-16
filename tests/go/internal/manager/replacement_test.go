package manager

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDelegatedUpdateWaitsBindsInstallationAndPreservesReceipt(t *testing.T) {
	f := buildFixtures(t)
	m := testManager(t, f)
	apply(t, m, Options{Action: "install", PackageDir: f.firstDir, NoStart: true}, 0)
	state, err := readInstallation(m.Paths.Root, m.Host, m.Paths.Bin)
	if err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 32)
	plan := replacementPlan{Format: 1, OperationID: id, ParentPID: 123, Installation: *state,
		Options: Options{Action: "update", PackageDir: f.secondDir, NoStart: true, Yes: true}}
	scheduled := Result{Action: "update", State: "scheduled", Platform: m.Host, OperationID: id, ExitCode: 6,
		ProgramDir: filepath.Join(m.Paths.Root, "current"), DataDir: m.Paths.Data, Service: "none", RetainedData: true}
	if err := writeUpdateStatus(state, "scheduled", scheduled); err != nil {
		t.Fatal(err)
	}
	if pending, code := m.UpdateStatus(id); code != 6 || pending.State != "scheduled" || pending.Error == "" {
		t.Fatalf("pending helper claimed completion: %+v, %d", pending, code)
	}
	result, code := m.performReplacement(plan, func() error { return errors.New("parent still running") })
	if code != 6 || result.State != "unknown" {
		t.Fatalf("unconfirmed parent exit allowed replacement: %+v, %d", result, code)
	}
	root, err := os.OpenRoot(m.Paths.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := verifySnapshot(root, "current", state.Current); err != nil {
		t.Fatal("wait failure modified the installed files:", err)
	}
	result, code = m.performReplacement(plan, func() error {
		changed := *state
		snapshot := *state.Current
		snapshot.Commit = strings.Repeat("b", 40)
		changed.Current = &snapshot
		return writeInstallationJSON(root, &changed, false)
	})
	if code != 3 || !strings.Contains(result.Error, "installation changed") {
		t.Fatalf("helper accepted an installation changed while waiting: %+v, %d", result, code)
	}
	if err := verifySnapshot(root, "current", state.Current); err != nil {
		t.Fatal(err)
	}
	if err := writeInstallationJSON(root, state, false); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(m.Paths.Data, "retained-value")
	writeTestFile(t, sentinel, []byte("retained"), 0600)
	result, code = m.performReplacement(plan, func() error { return nil })
	if code != 0 || result.State != "success" || result.PreviousVersion != f.first.Manifest.Version || result.Version != f.second.Manifest.Version {
		t.Fatalf("delegated update did not switch the package: %+v, %d", result, code)
	}
	if content, err := os.ReadFile(sentinel); err != nil || string(content) != "retained" {
		t.Fatal("delegated update changed retained data", err)
	}
	const writers = 8
	start := make(chan struct{})
	outcomes := make(chan error, writers)
	for range writers {
		go func() {
			<-start
			outcomes <- writeUpdateStatus(state, "result", result)
		}()
	}
	close(start)
	published := 0
	for range writers {
		if <-outcomes == nil {
			published++
		}
	}
	if published != 1 {
		t.Fatalf("concurrent terminal receipt publication succeeded %d times", published)
	}
	if final, code := m.UpdateStatus(id); code != 0 || final.Version != result.Version || final.OperationID != id {
		t.Fatalf("query did not return the original final receipt: %+v, %d", final, code)
	}
	if err := writeUpdateStatus(state, "result", scheduled); err == nil {
		t.Fatal("original result could be overwritten")
	}
	path, err := updateStatusPath(state.Data, id, "result")
	if err != nil {
		t.Fatal(err)
	}
	statusRoot, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer statusRoot.Close()
	if err := writeJSON(statusRoot, filepath.Base(path), updateStatusRecord{Format: 1, InstanceID: strings.Repeat("c", 32), Result: result}); err != nil {
		t.Fatal(err)
	}
	if invalid, code := m.UpdateStatus(id); code != 3 || invalid.State != "failed" {
		t.Fatalf("foreign or damaged terminal receipt fell back to scheduled: %+v, %d", invalid, code)
	}
}
