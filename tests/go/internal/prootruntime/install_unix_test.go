//go:build linux || android

package prootruntime

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"fls-go/internal/platform"
)

func runtimeSourceFixture(t *testing.T) string {
	return runtimeSourceFixtureWithEvidence(t, "locked-input")
}

func runtimeSourceFixtureWithEvidence(t *testing.T, evidence string) string {
	t.Helper()
	architecture, ok := runtimeArchitecture()
	if !ok {
		t.Skip("unsupported host architecture")
	}
	source := filepath.Join(t.TempDir(), "source")
	if err := os.Mkdir(source, 0700); err != nil {
		t.Fatal(err)
	}
	for _, directory := range []string{
		"bin", "libexec/proot", "lib", "rootfs/usr/bin", "rootfs/etc/ssl/certs", "rootfs/usr/lib/ssl",
	} {
		if err := os.MkdirAll(filepath.Join(source, directory), 0700); err != nil {
			t.Fatal(err)
		}
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(executable)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bin/proot", "libexec/proot/loader", "rootfs/usr/bin/env"} {
		if err := os.WriteFile(filepath.Join(source, name), binary, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"lib/libandroid-shmem.so", "lib/libtalloc.so.2.5.0"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte("fixture library"), 0644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"libtalloc.so", "libtalloc.so.2"} {
		if err := os.Symlink("libtalloc.so.2.5.0", filepath.Join(source, "lib", name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(source, "rootfs/etc/ssl/certs/ca-certificates.crt"), bytes.Repeat([]byte("certificate fixture\n"), 128), 0644); err != nil {
		t.Fatal(err)
	}
	for path, target := range map[string]string{
		"rootfs/etc/ssl/cert.pem":     "certs/ca-certificates.crt",
		"rootfs/usr/lib/ssl/cert.pem": "/etc/ssl/certs/ca-certificates.crt",
		"rootfs/usr/lib/ssl/certs":    "/etc/ssl/certs",
	} {
		if err := os.Symlink(target, filepath.Join(source, path)); err != nil {
			t.Fatal(err)
		}
	}
	manifest := runtimeManifest{FormatVersion: 2, Architecture: architecture, Sources: json.RawMessage(`{"fixture":{"sha256":"` + evidence + `"}}`)}
	manifest.Layout.Rootfs = "rootfs"
	manifest.Layout.Proot = "bin/proot"
	manifest.Layout.Loader = "libexec/proot/loader"
	manifest.Layout.Libraries = []string{"lib/libandroid-shmem.so", "lib/libtalloc.so", "lib/libtalloc.so.2", "lib/libtalloc.so.2.5.0"}
	manifest.Layout.CABundle = "rootfs/etc/ssl/certs/ca-certificates.crt"
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "manifest.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	return source
}

func runtimeFixtureEvidence(t *testing.T, directory string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(directory, "manifest.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Sources struct {
			Fixture struct {
				SHA256 string `json:"sha256"`
			} `json:"fixture"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		t.Fatal(err)
	}
	return manifest.Sources.Fixture.SHA256
}

func runtimeRootFixture(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "rt-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	return root
}

func TestInstallRuntimePreservesDataAndRefusesReplacement(t *testing.T) {
	root := runtimeRootFixture(t)
	dataDir := filepath.Join(root, "data-root")
	if err := privateDirectory(dataDir); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(dataDir, "retain")
	if err := os.WriteFile(sentinel, []byte("existing data"), 0600); err != nil {
		t.Fatal(err)
	}

	result, err := InstallRuntime(root, runtimeSourceFixture(t))
	if err != nil || result.State != "installed" || result.RuntimeDir != filepath.Join(root, "runtime") {
		t.Fatal(result, err)
	}
	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "existing data" {
		t.Fatal("runtime installation changed retained data", string(data), err)
	}
	program := filepath.Join(result.RuntimeDir, "bin", "proot")
	if err := os.WriteFile(program, []byte("existing edit"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallRuntime(root, runtimeSourceFixture(t)); err == nil {
		t.Fatal("runtime installation replaced an existing runtime")
	}
	if data, err := os.ReadFile(program); err != nil || string(data) != "existing edit" {
		t.Fatal("existing runtime was overwritten", string(data), err)
	}
}

func TestInstallRuntimeRejectsActiveSupervisor(t *testing.T) {
	root := runtimeRootFixture(t)
	control := filepath.Join(root, "control")
	if err := privateDirectory(control); err != nil {
		t.Fatal(err)
	}
	lock, err := platform.AcquireLock(filepath.Join(control, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := InstallRuntime(root, runtimeSourceFixture(t)); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("runtime installation ignored active supervisor ownership", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "runtime")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("busy installation published a runtime", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "programs")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("busy installation changed the program directory", err)
	}
}

func TestInstallRuntimeRejectsEscapingRootfsLinkAndCleansStage(t *testing.T) {
	root := runtimeRootFixture(t)
	source := runtimeSourceFixture(t)
	if err := os.Symlink("../../../../outside", filepath.Join(source, "rootfs", "usr", "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallRuntime(root, source); err == nil {
		t.Fatal("runtime installation accepted a rootfs symlink escape")
	}
	if stages, err := filepath.Glob(filepath.Join(root, ".runtime-*")); err != nil || len(stages) != 0 {
		t.Fatal("failed installation left a staging tree", stages, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "runtime")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed installation published a runtime", err)
	}
}

func TestUpgradeRuntimeRetainsPreviousAndRestoreTogglesVersions(t *testing.T) {
	root := runtimeRootFixture(t)
	first := runtimeSourceFixtureWithEvidence(t, "first")
	second := runtimeSourceFixtureWithEvidence(t, "second")
	third := runtimeSourceFixtureWithEvidence(t, "third")
	if _, err := InstallRuntime(root, first); err != nil {
		t.Fatal(err)
	}
	result, err := UpgradeRuntime(root, second)
	if err != nil || result.State != "upgraded" || result.PreviousRuntimeDir != filepath.Join(root, "runtime.previous") {
		t.Fatal(result, err)
	}
	if got := runtimeFixtureEvidence(t, result.RuntimeDir); got != "second" {
		t.Fatal("upgrade did not activate candidate", got)
	}
	if got := runtimeFixtureEvidence(t, result.PreviousRuntimeDir); got != "first" {
		t.Fatal("upgrade did not retain previous runtime", got)
	}
	if _, err := UpgradeRuntime(root, third); err == nil {
		t.Fatal("upgrade replaced the retained rollback runtime")
	}
	result, err = RestoreRuntime(root)
	if err != nil || result.State != "restored" {
		t.Fatal(result, err)
	}
	if got := runtimeFixtureEvidence(t, result.RuntimeDir); got != "first" {
		t.Fatal("restore did not reactivate the previous runtime", got)
	}
	if _, err := RestoreRuntime(root); err != nil {
		t.Fatal("restore did not allow switching back", err)
	}
	result, err = DiscardPreviousRuntime(root)
	if err != nil || result.State != "previous_discarded" {
		t.Fatal(result, err)
	}
	if _, err := os.Lstat(filepath.Join(root, "runtime.previous")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("discard retained the previous runtime", err)
	}
	result, err = UpgradeRuntime(root, third)
	if err != nil || result.State != "upgraded" {
		t.Fatal(result, err)
	}
}

func TestUpgradeRuntimeRecoversInterruptedExchange(t *testing.T) {
	root := runtimeRootFixture(t)
	first := runtimeSourceFixtureWithEvidence(t, "first")
	second := runtimeSourceFixtureWithEvidence(t, "second")
	if _, err := InstallRuntime(root, first); err != nil {
		t.Fatal(err)
	}
	stage := ".runtime-upgrade-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rootHandle, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := rootHandle.Mkdir(stage, 0700); err != nil {
		rootHandle.Close()
		t.Fatal(err)
	}
	if err := copyRuntimeTree(second, filepath.Join(root, stage)); err != nil {
		rootHandle.Close()
		t.Fatal(err)
	}
	architecture := runtimeArchitectureForTest(t)
	previousSHA, err := verifiedRuntimeDigest(root, "runtime", architecture)
	if err != nil {
		rootHandle.Close()
		t.Fatal(err)
	}
	candidateSHA, err := verifiedRuntimeDigest(root, stage, architecture)
	if err != nil {
		rootHandle.Close()
		t.Fatal(err)
	}
	if err := writeRuntimeUpdateJournal(rootHandle, runtimeUpdateJournal{
		FormatVersion: 1, Stage: stage, PreviousSHA: previousSHA, CandidateSHA: candidateSHA,
	}); err != nil {
		rootHandle.Close()
		t.Fatal(err)
	}
	if err := platform.ExchangeDirectories(rootHandle, "runtime", stage); err != nil {
		rootHandle.Close()
		t.Fatal(err)
	}
	if err := rootHandle.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := UpgradeRuntime(root, second); err == nil || err.Error() != "a previous runtime is retained; restore it or explicitly discard it before another upgrade" {
		t.Fatal("interrupted upgrade did not recover before refusing another upgrade", err)
	}
	if got := runtimeFixtureEvidence(t, filepath.Join(root, "runtime")); got != "second" {
		t.Fatal("interrupted upgrade did not leave candidate active", got)
	}
	if got := runtimeFixtureEvidence(t, filepath.Join(root, "runtime.previous")); got != "first" {
		t.Fatal("interrupted upgrade did not recover previous runtime", got)
	}
	if _, err := os.Lstat(filepath.Join(root, ".runtime-update.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("recovered update left its journal", err)
	}
}

func TestUpgradeRuntimeRejectsActiveSupervisor(t *testing.T) {
	root := runtimeRootFixture(t)
	first := runtimeSourceFixtureWithEvidence(t, "first")
	second := runtimeSourceFixtureWithEvidence(t, "second")
	if _, err := InstallRuntime(root, first); err != nil {
		t.Fatal(err)
	}
	control := filepath.Join(root, "control")
	if err := privateDirectory(control); err != nil {
		t.Fatal(err)
	}
	lock, err := platform.AcquireLock(filepath.Join(control, "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := UpgradeRuntime(root, second); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("runtime upgrade ignored the active supervisor lock", err)
	}
	if got := runtimeFixtureEvidence(t, filepath.Join(root, "runtime")); got != "first" {
		t.Fatal("busy upgrade changed the active runtime", got)
	}
	if _, err := os.Lstat(filepath.Join(root, "runtime.previous")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("busy upgrade published a rollback runtime", err)
	}
}

func runtimeArchitectureForTest(t *testing.T) string {
	t.Helper()
	architecture, ok := runtimeArchitecture()
	if !ok {
		t.Skip("unsupported host architecture")
	}
	return architecture
}
