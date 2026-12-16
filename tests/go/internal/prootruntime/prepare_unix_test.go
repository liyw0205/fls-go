//go:build linux || android

package prootruntime

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"fls-go/internal/manager"
	"fls-go/internal/platform"
	"fls-go/internal/releasearchive"
)

func TestPreparedProgramPublicationPreservesDataAndRefusesReplacement(t *testing.T) {
	path, err := os.MkdirTemp("", "pp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(path) })
	if err := privateDirectory(filepath.Join(path, "data-root")); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(path, "data-root", "retain")
	if err := os.WriteFile(sentinel, []byte("existing data"), 0600); err != nil {
		t.Fatal(err)
	}
	// Identity validation is covered by manager's real binary fixtures; here
	// a prevalidated package exercises the publication and ownership boundary.
	pkg := manager.Package{Manifest: manager.Manifest{Version: "0.1.0-dev.1"}, Archive: releasearchive.Archive{
		Root: "fls-go_0.1.0-dev.1_linux_" + runtime.GOARCH, Files: make(map[string]releasearchive.Entry),
	}}
	for _, name := range releasearchive.AllowedFiles(pkg.Archive.Root) {
		if name != "LICENSE" {
			pkg.Archive.Files[name] = releasearchive.Entry{Data: []byte("prevalidated fixture"), Mode: releasearchive.Mode(name)}
		}
	}
	prepared, err := preparePackage(path, pkg)
	if err != nil || prepared.State != "prepared" {
		t.Fatal(prepared, err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "existing data" {
		t.Fatal("preparation changed retained data", string(data), err)
	}
	if err := os.WriteFile(filepath.Join(prepared.ProgramDir, "fls-go"), []byte("unowned edit"), 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := preparePackage(path, pkg); err == nil {
		t.Fatal("preparation replaced an existing program")
	}
	if data, err := os.ReadFile(filepath.Join(prepared.ProgramDir, "fls-go")); err != nil || string(data) != "unowned edit" {
		t.Fatal("existing program was overwritten", string(data), err)
	}
	pkg.Archive.Root = "fls-go_0.1.0-dev.2_linux_" + runtime.GOARCH
	pkg.Manifest.Version = "0.1.0-dev.2"
	lock, err := platform.AcquireLock(filepath.Join(path, "control", "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	_, prepareErr := preparePackage(path, pkg)
	lock.Close()
	if !errors.Is(prepareErr, platform.ErrBusy) {
		t.Fatal("preparation ignored active supervisor ownership", prepareErr)
	}
	state, err := os.OpenRoot(filepath.Join(path, "control"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if err := saveState(state, Result{InstanceID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", State: "running"}); err != nil {
		t.Fatal(err)
	}
	if _, err := preparePackage(path, pkg); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("preparation ignored an unconfirmed original tree", err)
	}
	if _, err := os.Lstat(filepath.Join(path, "programs", pkg.Archive.Root)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("busy preparation published a new program", err)
	}
}
