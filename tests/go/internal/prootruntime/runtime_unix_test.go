//go:build linux || android

package prootruntime

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"fls-go/internal/buildinfo"
	"fls-go/internal/httpapi"
	"fls-go/internal/platform"
)

func TestSupervisorRefusesPendingRuntimeUpdateBeforeStarting(t *testing.T) {
	root := runtimeRootFixture(t)
	if err := os.WriteFile(filepath.Join(root, ".runtime-update.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := Supervise(t.Context(), root, "127.0.0.1:5700", "0.1.0", platform.ProcessSpec{})
	if err == nil || !strings.Contains(err.Error(), "recover-runtime") {
		t.Fatal("supervisor did not require explicit runtime recovery", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "control", "state.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("pending runtime update reached process startup", err)
	}
	if _, err := InstallRuntime(root, runtimeSourceFixture(t)); err == nil || !strings.Contains(err.Error(), "recover-runtime") {
		t.Fatal("pending runtime update did not block installation", err)
	}
	if err := os.Remove(filepath.Join(root, ".runtime-update.json")); err != nil {
		t.Fatal(err)
	}
	state, lock, err := acquireInactiveRuntime(root)
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	defer lock.Close()
	if _, err := SuperviseConfig(t.Context(), Config{Root: root, Listen: "127.0.0.1:5700"}, nil); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("configuration was inspected outside supervisor ownership", err)
	}
}

func TestSupervisorOwnsProcessAndRefusesUnknownRestart(t *testing.T) {
	root, err := os.MkdirTemp("", "pr-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	input, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	defer input.Close()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	spec := platform.ProcessSpec{Args: []string{shell, "-c", "trap 'exit 0' TERM; while :; do sleep 0.1; done"}, WorkingDir: root, Output: output}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	startedAt := time.Now().UTC().Format(time.RFC3339Nano)
	health := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		json.NewEncoder(writer).Encode(map[string]any{"ok": true, "data": httpapi.Health{
			Info: buildinfo.Info{Version: "0.1.0"}, InstanceID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", StartedAt: startedAt, Status: "ok",
		}})
	})
	server := httptest.NewUnstartedServer(health)
	server.Listener, err = net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	server.Start()
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	finished := make(chan Result, 1)
	go func() {
		result, err := Supervise(ctx, root, address, "0.1.0", spec)
		if err != nil {
			result.Error = err.Error()
		}
		finished <- result
	}()
	defer func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(15 * time.Second):
			t.Error("supervisor failed to drain its owned process")
		}
	}()
	var running Result
	deadline := time.Now().Add(5 * time.Second)
	for {
		running, err = Control(t.Context(), root, "status", "")
		if err == nil && running.State == "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runtime did not become observable", running, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if result, err := InstallDeployment(t.Context(), DeploymentOptions{Root: root, SourceDir: runtimeSourceFixture(t), PackageDir: filepath.Join(root, "missing-package"), Listen: address, ExpectedSHA256: "current"}); err == nil || result.Stage != "preflight" {
		t.Fatal("invalid package reached the stop phase", result, err)
	}
	if current, err := Control(t.Context(), root, "status", ""); err != nil || current.InstanceID != running.InstanceID || current.State != "running" {
		t.Fatal("preflight failure stopped the original runtime", current, err)
	}
	if _, err := stopObservedInstance(t.Context(), root, Result{InstanceID: strings.Repeat("f", 32), State: "running"}); err == nil {
		t.Fatal("installer recaptured and stopped a replacement instance")
	}
	if current, err := Control(t.Context(), root, "status", ""); err != nil || current.InstanceID != running.InstanceID || current.State != "running" {
		t.Fatal("stale observed instance changed the original runtime", current, err)
	}
	if _, err := Supervise(t.Context(), root, address, "0.1.0", spec); !errors.Is(err, platform.ErrBusy) {
		t.Fatal("second supervisor was allowed to start another process", err)
	}
	if _, err := Control(t.Context(), root, "stop", "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err == nil {
		t.Fatal("foreign instance ID could stop the runtime")
	}
	if current, err := Control(t.Context(), root, "status", ""); err != nil || current.InstanceID != running.InstanceID || current.State != "running" {
		t.Fatal("foreign stop changed the original runtime", current, err)
	}
	stopContext, stopCancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer stopCancel()
	if stopped, err := StopCurrent(stopContext, root); err != nil || !stopped.TreeReleased || stopped.InstanceID != running.InstanceID {
		t.Fatal("bound stop did not wait for the captured instance", stopped, err)
	}
	select {
	case result := <-finished:
		finished <- result
		if !result.TreeReleased || result.State != "stopped" || result.Error != "" || result.ReturnCode == nil {
			t.Fatal("stop did not confirm original process release", result)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("stop did not release the runtime")
	}
	if stopped, err := Control(t.Context(), root, "status", ""); err != nil || !stopped.TreeReleased || stopped.InstanceID != running.InstanceID {
		t.Fatal("offline status lost original terminal evidence", stopped, err)
	}
	if stopped, err := Control(t.Context(), root, "stop", running.InstanceID); err != nil || !stopped.TreeReleased {
		t.Fatal("repeating stop lost the original terminal result", stopped, err)
	}
	lock, err := platform.AcquireLock(filepath.Join(root, "control", "supervisor.lock"))
	if err != nil {
		t.Fatal(err)
	}
	unknown, controlErr := Control(t.Context(), root, "status", "")
	lock.Close()
	if !errors.Is(controlErr, platform.ErrBusy) || unknown.State != "unknown" || unknown.TreeReleased {
		t.Fatal("offline fallback trusted a prior terminal snapshot while a new supervisor held the lock", unknown, controlErr)
	}
	state, err := os.OpenRoot(filepath.Join(root, "control"))
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	if err := saveState(state, Result{InstanceID: running.InstanceID, State: "running"}); err != nil {
		t.Fatal(err)
	}
	if unknown, err := Control(t.Context(), root, "status", ""); !errors.Is(err, platform.ErrBusy) || unknown.State != "unknown" {
		t.Fatal("missing controller claimed a saved PID was running", unknown, err)
	}
	if unknown, err := StopCurrent(t.Context(), root); !errors.Is(err, platform.ErrBusy) || unknown.State != "unknown" {
		t.Fatal("bound stop adopted an unconfirmed runtime", unknown, err)
	}
	if unknown, err := Supervise(t.Context(), root, address, "0.1.0", spec); !errors.Is(err, platform.ErrBusy) || unknown.State != "unknown" {
		t.Fatal("unconfirmed prior tree was automatically restarted", unknown, err)
	}
}

func TestStopCurrentDoesNotFollowReplacement(t *testing.T) {
	root, err := os.MkdirTemp("", "pc-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	control := filepath.Join(root, "control")
	if err := privateDirectory(control); err != nil {
		t.Fatal(err)
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(control, "control.sock"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	deadline, _ := ctx.Deadline()
	listener.SetDeadline(deadline)
	a, b := strings.Repeat("a", 32), strings.Repeat("b", 32)
	requests := make(chan request, 3)
	serverErr := make(chan error, 1)
	go func() {
		for _, result := range []Result{{InstanceID: a, State: "running"}, {InstanceID: a, State: "stopping"}, {InstanceID: b, State: "running"}} {
			connection, err := listener.AcceptUnix()
			if err != nil {
				serverErr <- err
				return
			}
			connection.SetDeadline(deadline)
			var input request
			err = json.NewDecoder(connection).Decode(&input)
			if err == nil {
				requests <- input
				err = json.NewEncoder(connection).Encode(response{Result: result})
			}
			connection.Close()
			if err != nil {
				serverErr <- err
				return
			}
		}
		serverErr <- nil
	}()
	result, stopErr := StopCurrent(ctx, root)
	if err := <-serverErr; err != nil {
		t.Fatal(err)
	}
	if stopErr == nil || !strings.Contains(stopErr.Error(), "instance changed") || result.InstanceID != b || result.TreeReleased {
		t.Fatal("replacement was accepted as the captured stop result", result, stopErr)
	}
	for _, want := range []request{{Action: "status"}, {Action: "stop", InstanceID: a}, {Action: "status"}} {
		if got := <-requests; got != want {
			t.Fatal("stop followed or signalled the replacement", got, want)
		}
	}
}

func TestRuntimeStateRejectsFalseTerminalEvidence(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, data := range []string{
		`{"instance_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","state":"running","tree_released":true}`,
		`{"instance_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","state":"stopped","tree_released":true}`,
		`{"instance_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","state":"failed","tree_released":false,"error":"exit"}`,
		`{"instance_id":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA","state":"running","tree_released":false}`,
		`{"instance_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","state":"running","pid":42}`,
		`{"instance_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","state":"running"} {}`,
	} {
		if err := os.WriteFile(filepath.Join(root.Name(), "state.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := readState(root); err == nil {
			t.Fatal("accepted invalid runtime evidence", data)
		}
	}
	code := 9
	failed := Result{InstanceID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", State: "failed", TreeReleased: true, ReturnCode: &code, Error: "runtime exited unexpectedly"}
	if err := saveState(root, failed); err != nil {
		t.Fatal(err)
	}
	if actual, err := readState(root); err != nil || actual.State != "failed" || *actual.ReturnCode != code {
		t.Fatal("lost a real failed terminal result", actual, err)
	}
	data, _ := json.Marshal(failed)
	if err := decodeJSON(append(data, []byte(" {}")...), &failed); err == nil {
		t.Fatal("accepted multiple JSON control values")
	}
}

func TestStopDuringStartupIsSuccessfulShutdown(t *testing.T) {
	root, err := os.MkdirTemp("", "ps-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(root) })
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	_, output, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	health := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		http.Error(writer, "starting", http.StatusServiceUnavailable)
	}))
	defer health.Close()
	address := health.Listener.Addr().String()
	spec := platform.ProcessSpec{Args: []string{shell, "-c", "trap 'exit 0' TERM; while :; do sleep 0.1; done"}, WorkingDir: root, Output: output}
	finished := make(chan Result, 1)
	go func() {
		result, err := Supervise(t.Context(), root, address, "0.1.0", spec)
		if err != nil {
			result.Error = err.Error()
		}
		finished <- result
	}()
	var starting Result
	deadline := time.Now().Add(5 * time.Second)
	for {
		starting, err = Control(t.Context(), root, "status", "")
		if err == nil && starting.State == "starting" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runtime did not expose its startup state", starting, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if stopped, err := Control(t.Context(), root, "stop", starting.InstanceID); err != nil || stopped.State != "stopping" {
		t.Fatal("explicit startup stop was not accepted", stopped, err)
	}
	select {
	case result := <-finished:
		if !result.TreeReleased || result.State != "stopped" || result.Error != "" {
			t.Fatal("explicit stop during readiness was reported as startup failure", result)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("startup stop did not release the process tree")
	}
}
