//go:build linux || android

package prootruntime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/manager"
	"fls-go/internal/platform"
)

func deploymentFixture(program, runtimeSHA string) Deployment {
	value := Deployment{Program: program, ProgramSHA256: strings.Repeat("a", 64), RuntimeSHA256: runtimeSHA, Listen: "127.0.0.1:5700"}
	value.SHA256 = deploymentSHA(value)
	return value
}

func TestDeploymentSelectionCASRetriesAndPrivateState(t *testing.T) {
	path := t.TempDir()
	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	a := deploymentFixture("fls-go_0.1.0-dev.1_linux_arm64", strings.Repeat("b", 64))
	b := deploymentFixture("fls-go_0.1.0-dev.2_linux_arm64", strings.Repeat("c", 64))
	selection, readErr := readDeployment(root)
	if !errors.Is(readErr, os.ErrNotExist) {
		t.Fatal(readErr)
	}
	if _, err := selectDeployment(root, selection, readErr, a, strings.Repeat("0", 64)); err == nil {
		t.Fatal("first selection ignored the expected original deployment")
	}
	first, err := selectDeployment(root, selection, readErr, a, "none")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := selectDeployment(root, *first.Selection, nil, b, "none"); err == nil {
		t.Fatal("stale first-install request replaced an existing deployment")
	}
	stored, err := readDeployment(root)
	if err != nil || stored.Current != a || stored.Previous != nil {
		t.Fatal("rejected request changed selection", stored, err)
	}
	second, err := selectDeployment(root, stored, nil, b, a.SHA256)
	if err != nil || second.Selection.Previous == nil || *second.Selection.Previous != a {
		t.Fatal(second, err)
	}
	repeated, err := selectDeployment(root, *second.Selection, nil, b, a.SHA256)
	if err != nil || repeated.Selection.Current != b || repeated.Selection.Previous == nil || *repeated.Selection.Previous != a {
		t.Fatal("retry changed the rollback target", repeated, err)
	}
	if err := os.Chmod(filepath.Join(path, deploymentFile), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readDeployment(root); err == nil {
		t.Fatal("nonprivate deployment state was accepted")
	}
	if err := os.Remove(filepath.Join(path, deploymentFile)); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("elsewhere", filepath.Join(path, deploymentFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := readDeployment(root); err == nil {
		t.Fatal("linked deployment state was accepted")
	}
	invalid := a
	invalid.Program = "../fls-go_escape"
	invalid.SHA256 = deploymentSHA(invalid)
	if err := validateDeployment(invalid); err == nil {
		t.Fatal("deployment program escaped the prepared directory")
	}
	invalid = a
	invalid.RuntimeSHA256 = b.RuntimeSHA256
	if err := validateDeployment(invalid); err == nil {
		t.Fatal("changed runtime did not invalidate the deployment identity")
	}
	root.Close()
	if result, err := selectDeployment(root, *second.Selection, nil, b, a.SHA256); err == nil || result.State != "unknown" || result.Error == "" {
		t.Fatal("failed durability check claimed a confirmed selection", result, err)
	}
}

func TestDeploymentStartRejectsInterruptedPairAndSharesSupervisorLock(t *testing.T) {
	path := runtimeRootFixture(t)
	source := runtimeSourceFixtureWithEvidence(t, "deployment-a")
	if _, err := InstallRuntime(path, source); err != nil {
		t.Fatal(err)
	}
	architecture, _ := runtimeArchitecture()
	digest, err := verifiedRuntimeDigest(path, "runtime", architecture)
	if err != nil {
		t.Fatal(err)
	}
	state, err := openDeploymentState(path)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	selection := DeploymentSelection{FormatVersion: 1, Current: deploymentFixture("fls-go_0.1.0-dev.1_linux_arm64", digest)}
	if err := writeDeployment(state, selection); err != nil {
		t.Fatal(err)
	}
	if _, err := UpgradeRuntime(path, runtimeSourceFixtureWithEvidence(t, "deployment-b")); err != nil {
		t.Fatal(err)
	}
	if _, err := SuperviseDeployment(context.Background(), path, nil); err == nil || !strings.Contains(err.Error(), "selected runtime differs") {
		t.Fatal("interrupted pair reached program preparation", err)
	}
	if _, err := state.Lstat("state.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("rejected start spawned a supervisor", err)
	}
	stored, err := readDeployment(state)
	if err != nil || stored.Current != selection.Current {
		t.Fatal("rejected start changed the selected deployment", stored, err)
	}
	lock, err := platform.AcquireLock(filepath.Join(path, "control", "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if _, err := SelectDeployment(path, filepath.Join(path, "programs", selection.Current.Program), digest, selection.Current.SHA256, selection.Current.Listen); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("selection ignored supervisor ownership", err)
	}
	if _, err := RestoreDeployment(path, selection.Current.SHA256); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("restore ignored supervisor ownership", err)
	}
}

func TestInstallDeploymentRechecksSelectionAndStoppedInstance(t *testing.T) {
	path := runtimeRootFixture(t)
	source := runtimeSourceFixtureWithEvidence(t, "installer-original")
	if _, err := InstallRuntime(path, source); err != nil {
		t.Fatal(err)
	}
	architecture, _ := runtimeArchitecture()
	digest, err := verifiedRuntimeDigest(path, "runtime", architecture)
	if err != nil {
		t.Fatal(err)
	}
	state, err := openDeploymentState(path)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	a := deploymentFixture("fls-go_0.1.0-dev.1_linux_arm64", digest)
	b := deploymentFixture("fls-go_0.1.0-dev.2_linux_arm64", strings.Repeat("b", 64))
	selection := DeploymentSelection{FormatVersion: 1, Current: a}
	if err := writeDeployment(state, selection); err != nil {
		t.Fatal(err)
	}
	code := 0
	instance := strings.Repeat("a", 32)
	if err := saveState(state, Result{InstanceID: instance, State: "stopped", TreeReleased: true, ReturnCode: &code}); err != nil {
		t.Fatal(err)
	}
	if root, closeRoot, err := waitInactiveRuntimeRoot(t.Context(), path, strings.Repeat("b", 32)); err == nil {
		closeRoot()
		t.Fatal("installer adopted a replacement instance", root)
	}
	root, closeRoot, err := waitInactiveRuntimeRoot(t.Context(), path, instance)
	if err != nil {
		t.Fatal(err)
	}
	defer closeRoot()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if _, _, err := waitInactiveRuntimeRoot(ctx, path, instance); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("ownership wait ignored its deadline", err)
	}
	result, err := installDeploymentLocked(t.Context(), DeploymentOptions{Root: path, SourceDir: source}, architecture, manager.Package{}, b, strings.Repeat("c", 64), root)
	if err == nil || result.Stage != "selection_check" {
		t.Fatal("stale install passed the locked selection check", result, err)
	}
	stored, err := readDeployment(state)
	if err != nil || stored.Current != a || stored.Previous != nil {
		t.Fatal("stale install changed the deployment selection", stored, err)
	}
	if current, err := verifiedRuntimeDigest(path, "runtime", architecture); err != nil || current != digest {
		t.Fatal("stale install changed the runtime", current, err)
	}
	if _, err := root.Lstat("runtime.previous"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale install created a rollback slot", err)
	}
}
