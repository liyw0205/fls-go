package dependencies

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/runner"
	"fls-go/internal/store"
)

func TestDefaultPythonInstallerAvailabilityUsesEnvironmentValue(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		t.Skip("system package-manager fixture requires Linux with installation privileges")
	}
	t.Setenv("FLS_GO_RUNTIME", "proot")
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(shell, filepath.Join(bin, "sh")); err != nil {
		t.Fatal(err)
	}
	apt := filepath.Join(bin, "apt")
	if err := os.WriteFile(apt, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("FLS_PYTHON", "")
	got := (&Service{}).detectRuntime(context.Background(), runtimeSpecs()[0])
	if got.Status != "missing" || !got.InstallSupported {
		t.Fatalf("default Python installer capability was hidden: %#v", got)
	}
}

func TestPackageInstallReplayRetainsExitCodeAndOwnerLog(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable fixture is unavailable on Windows")
	}
	ctx := context.Background()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	database, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	receipts := operations.New(database)
	service, err := New(database, receipts, root)
	if err != nil {
		database.Close()
		t.Fatal(err)
	}
	queue, err := jobs.New(database, receipts, jobs.Options{Workers: 1, Queue: 2})
	if err != nil {
		service.Close()
		database.Close()
		t.Fatal(err)
	}
	if err = queue.Register(PackageKind, service.PackageHandler); err == nil {
		err = queue.RegisterReconciler(PackageKind, service.Reconcile)
	}
	if err == nil {
		err = queue.Recover(ctx)
	}
	if err == nil {
		err = queue.Start()
	}
	if err != nil {
		service.Close()
		database.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = queue.Stop(stop)
		queue.Wait()
		if err := service.Close(); err != nil {
			t.Error(err)
		}
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})

	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("POSIX shell is unavailable")
	}
	marker := filepath.Join(root, "invocations.log")
	helper := filepath.Join(root, "python-helper")
	script := "#!" + shell + "\nprintf '%s\\n' \"$*\" >> " + shellQuote(marker) + "\ncase \"$*\" in *cancel_me*) printf 'cancel fixture ready\\n' > " + shellQuote(filepath.Join(root, "cancel.ready")) + "; trap 'exit 0' TERM; while :; do sleep 1; done;; esac\nprintf 'stdout evidence\\n'\nprintf 'stderr evidence\\n' >&2\nprintf 'index https://demo:fake-pass@example.invalid/?token=query-fixture; env=%s\\n' \"$FLS_TEST_TOKEN\"\ncase \"$*\" in *failme*) exit 7;; esac\n"
	if err := os.WriteFile(helper, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FLS_PYTHON", helper)
	t.Setenv("FLS_TEST_TOKEN", "token-fixture-value")

	request := operations.Request{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("2", 32)}
	first, err := service.SubmitPackage(ctx, queue, request, "install", "requests[socks]>=2,<3")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := service.SubmitPackage(ctx, queue, request, "install", "requests[socks]>=2,<3")
	if err != nil || replay.Job.ID != first.Job.ID {
		t.Fatalf("request replay created another job: %#v, %v", replay, err)
	}
	completed := awaitInstallJob(t, queue, first.Job.ID)
	if completed.Status != "succeeded" {
		t.Fatalf("installer did not succeed: %#v", completed)
	}
	completedReplay, err := service.SubmitPackage(ctx, queue, request, "install", "requests[socks]>=2,<3")
	if err != nil || completedReplay.Job.ID != completed.ID {
		t.Fatalf("completed install replay changed its original job: %#v / %v", completedReplay, err)
	}

	failedRequest := operations.Request{Principal: "admin", RequestID: strings.Repeat("3", 32), Key: strings.Repeat("4", 32)}
	failed, err := service.SubmitPackage(ctx, queue, failedRequest, "uninstall", "failme")
	if err != nil {
		t.Fatal(err)
	}
	failedJob := awaitInstallJob(t, queue, failed.Job.ID)
	var result struct {
		ReturnCode int `json:"return_code"`
	}
	if failedJob.Status != "failed" || failedJob.Code != "install_nonzero_exit" || json.Unmarshal(failedJob.Result, &result) != nil || result.ReturnCode != 7 {
		t.Fatalf("nonzero process evidence was lost: %#v / %#v", failedJob, result)
	}
	failedReplay, err := service.SubmitPackage(ctx, queue, failedRequest, "uninstall", "failme")
	if err != nil || failedReplay.Job.ID != failedJob.ID {
		t.Fatalf("uninstall replay depended on the current inventory: %#v / %v", failedReplay, err)
	}
	log, err := service.TailInstallLog(ctx, "admin", failedJob.ID, 20)
	if err != nil || !strings.Contains(log.Text, "stdout evidence") || !strings.Contains(log.Text, "stderr evidence") || !strings.Contains(log.Text, "Installer exited: 7") {
		t.Fatalf("owner log missed process evidence: %#v / %v", log, err)
	}
	for _, secret := range []string{"fake-pass", "query-fixture", "token-fixture-value"} {
		if strings.Contains(log.Text, secret) {
			t.Fatal("installer log exposed a synthetic credential")
		}
	}

	cancelRequest := operations.Request{Principal: "admin", RequestID: strings.Repeat("5", 32), Key: strings.Repeat("6", 32)}
	cancelled, err := service.SubmitPackage(ctx, queue, cancelRequest, "install", "cancel_me")
	if err != nil {
		t.Fatal(err)
	}
	waitForInstallMarker(t, filepath.Join(root, "cancel.ready"))
	running, err := queue.Get(ctx, "admin", cancelled.Job.ID)
	if err != nil || running.Status != "running" {
		t.Fatalf("cancellable installer was not running: %#v / %v", running, err)
	}
	conflictRequest := operations.Request{Principal: "admin", RequestID: strings.Repeat("9", 32), Key: strings.Repeat("a", 32)}
	if _, err = service.SubmitPackage(ctx, queue, conflictRequest, "install", "cancel.me"); !errors.Is(err, ErrInstallActive) {
		t.Fatalf("normalized duplicate package target was not blocked: %v", err)
	}
	stopRequest := operations.Request{Principal: "admin", RequestID: strings.Repeat("7", 32), Key: strings.Repeat("8", 32)}
	if _, err = queue.Cancel(ctx, stopRequest, running.ID, running.Version); err != nil {
		t.Fatal(err)
	}
	stopped := awaitInstallJob(t, queue, running.ID)
	if stopped.Status != "partial" || stopped.Code != "install_cancelled" {
		t.Fatalf("cancelled install hid possible package changes: %#v", stopped)
	}
	invocations, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(invocations)), "\n")
	if len(lines) != 3 || lines[0] != "-m pip install requests[socks]>=2,<3" || lines[1] != "-m pip uninstall -y failme" || lines[2] != "-m pip install cancel_me" {
		t.Fatalf("unexpected installer invocations: %q", invocations)
	}
	ownerLog, err := service.TailInstallLog(ctx, "other", failedJob.ID, 20)
	if !errors.Is(err, operations.ErrNotFound) || ownerLog.JobID != "" {
		t.Fatalf("another principal read the install log: %#v / %v", ownerLog, err)
	}
}

func TestRuntimeInstallMustProduceUsableTaskInterpreter(t *testing.T) {
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		t.Skip("Linux system installer capability requires installation privileges")
	}
	ctx, root, bin := t.Context(), t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "log"), 0700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ops := operations.New(db)
	svc, err := New(db, ops, root)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	queue, err := jobs.New(db, ops, jobs.Options{Workers: 2, Queue: 2})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.Register(RuntimeKind, svc.RuntimeHandler); err != nil {
		t.Fatal(err)
	}
	if err := queue.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	if err := queue.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = queue.Stop(context.Background()); queue.Wait() }()
	// This isolated PATH contains no system package managers. The stand-in apk
	// publishes a real interpreter only for Bash; the Node job exits 0 without
	// installing anything. Both outcomes must be verified, not guessed by exit.
	shell, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash fixture unavailable")
	}
	link, err := exec.LookPath("ln")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("FLS_GO_RUNTIME", "docker")
	t.Setenv("FLS_BASH", "")
	t.Setenv("FLS_NODE", "")
	fixture := "#!/bin/sh\ncase \"$*\" in\n'add --no-cache bash') exec " + shellQuote(link) + " -s " + shellQuote(shell) + " " + shellQuote(filepath.Join(bin, "bash")) + ";;\n'add --no-cache nodejs npm') exit 0;;\n*) exit 9;;\nesac\n"
	if err := os.WriteFile(filepath.Join(bin, "apk"), []byte(fixture), 0700); err != nil {
		t.Fatal(err)
	}
	get := func(name string) Runtime {
		items, err := svc.Runtimes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.Name == name {
				return item
			}
		}
		t.Fatal("missing runtime", name)
		return Runtime{}
	}
	if item := get("bash"); !item.InstallSupported || item.Status != "missing" {
		t.Fatal(item)
	}
	r := operations.Request{Principal: "admin", RequestID: strings.Repeat("1", 32), Key: strings.Repeat("2", 32)}
	sub, err := svc.SubmitRuntime(ctx, queue, r, "bash")
	if err != nil {
		t.Fatal(err)
	}
	if job := awaitInstallJob(t, queue, sub.Job.ID); job.Status != "succeeded" {
		t.Fatal(job)
	}
	item := get("bash")
	if item.Status != "available" || item.InstallSupported {
		t.Fatal(item)
	}
	if err := os.WriteFile(filepath.Join(root, "hello.sh"), []byte("printf 'task-ok'"), 0600); err != nil {
		t.Fatal(err)
	}
	builder, err := runner.New(runner.Config{ScriptRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := builder.Build("task hello.sh")
	if err != nil || cmd.Args[0] != item.Command {
		t.Fatal(cmd, err)
	}
	output, err := exec.CommandContext(ctx, cmd.Args[0], cmd.Args[1:]...).Output()
	if err != nil || string(output) != "task-ok" {
		t.Fatalf("runtime execution: %q %v", output, err)
	}
	r.RequestID, r.Key = strings.Repeat("3", 32), strings.Repeat("4", 32)
	sub, err = svc.SubmitRuntime(ctx, queue, r, "node")
	if err != nil {
		t.Fatal(err)
	}
	if job := awaitInstallJob(t, queue, sub.Job.ID); job.Status != "failed" || job.Code != "runtime_probe_failed" {
		t.Fatal(job)
	}
}

func awaitInstallJob(t *testing.T, queue *jobs.Service, id string) jobs.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err := queue.Get(context.Background(), "admin", id)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status != "queued" && job.Status != "running" {
			return job
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("installer job did not finish")
	return jobs.Job{}
}

func shellQuote(value string) string { return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'" }

func waitForInstallMarker(t *testing.T, filename string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filename); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("installer did not reach its running marker")
}
