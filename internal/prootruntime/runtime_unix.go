//go:build linux || android

package prootruntime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"

	"fls-go/internal/buildinfo"
	"fls-go/internal/platform"
)

type request struct {
	Action     string `json:"action"`
	InstanceID string `json:"instance_id,omitempty"`
}

type response struct {
	Result
	RequestError string `json:"request_error,omitempty"`
}

func decodeJSON(data []byte, value any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing runtime JSON")
	}
	return nil
}

func errorMessage(err error) string {
	message := err.Error()
	if len(message) > 2000 {
		message = message[:2000]
	}
	return message
}

type processWait struct {
	exit platform.ProcessExit
	err  error
}

func exitedBeforeReady(result processWait) error {
	code := "unknown"
	if result.exit.ReturnCode != nil {
		code = strconv.Itoa(*result.exit.ReturnCode)
	}
	if result.err != nil {
		return fmt.Errorf("runtime exited before health readiness (code %s): %w", code, result.err)
	}
	return fmt.Errorf("runtime exited before health readiness (code %s)", code)
}

func waitReady(ctx context.Context, address, expectedVersion string, processDone <-chan processWait) (*processWait, error) {
	client := &http.Client{
		Timeout: 500 * time.Millisecond,
		Transport: &http.Transport{
			Proxy: nil, DialContext: (&net.Dialer{Timeout: 300 * time.Millisecond}).DialContext,
		},
	}
	defer client.CloseIdleConnections()
	deadline := time.Now().Add(30 * time.Second)
	url := "http://" + address + "/healthz"
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		select {
		case result := <-processDone:
			return &result, exitedBeforeReady(result)
		default:
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err == nil {
			response, requestErr := client.Do(request)
			if requestErr == nil {
				body, readErr := io.ReadAll(io.LimitReader(response.Body, 4097))
				response.Body.Close()
				var health struct {
					OK   bool `json:"ok"`
					Data struct {
						buildinfo.Info
						InstanceID string `json:"instance_id"`
						StartedAt  string `json:"started_at"`
						Status     string `json:"status"`
					} `json:"data"`
				}
				if readErr == nil && len(body) <= 4096 && response.StatusCode == http.StatusOK && decodeJSON(body, &health) == nil && health.OK && validID(health.Data.InstanceID) && health.Data.Status == "ok" && health.Data.Version == expectedVersion {
					if _, err := time.Parse(time.RFC3339Nano, health.Data.StartedAt); err == nil {
						return nil, nil
					}
				}
			}
		}
		timer := time.NewTimer(200 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case result := <-processDone:
			timer.Stop()
			return &result, exitedBeforeReady(result)
		case <-timer.C:
		}
	}
	return nil, errors.New("runtime health endpoint did not become ready within 30 seconds")
}

func privateDirectory(path string) error {
	if err := checkedPath(path); err != nil {
		return err
	}
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	return verifyPrivateDirectory(path)
}

func verifyPrivateDirectory(path string) error {
	if err := checkedPath(path); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&0077 != 0 || stat.Uid != uint32(os.Geteuid()) {
		return errors.New("runtime control and data directories must be private and owned by the caller")
	}
	return nil
}

func readState(root *os.Root) (Result, error) {
	info, err := root.Lstat("state.json")
	if err != nil {
		return Result{}, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 || stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 {
		return Result{}, errors.New("invalid runtime state file")
	}
	file, err := root.Open("state.json")
	if err != nil {
		return Result{}, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(info, actual) {
		return Result{}, errors.New("runtime state changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 4097))
	if err != nil || int64(len(data)) != info.Size() {
		return Result{}, errors.New("runtime state changed while reading")
	}
	var result Result
	if err := decodeJSON(data, &result); err != nil {
		return Result{}, err
	}
	if err := validateResult(result); err != nil {
		return Result{}, err
	}
	return result, nil
}

func saveState(root *os.Root, result Result) error {
	if err := validateResult(result); err != nil {
		return err
	}
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	name := ".state-" + result.InstanceID
	file, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(name)
	_, writeErr := file.Write(data)
	err = errors.Join(writeErr, file.Sync(), file.Close())
	if err != nil {
		return err
	}
	if err := root.Rename(name, "state.json"); err != nil {
		return err
	}
	return platform.SyncDirectory(root)
}

// Supervise keeps the original process handle and control lock until its tree
// and output are released. An interrupted supervisor is never adopted by PID.
func Supervise(ctx context.Context, path, listen, expectedVersion string, spec platform.ProcessSpec) (Result, error) {
	return supervise(ctx, path, listen, func() (platform.ProcessSpec, string, error) {
		return spec, expectedVersion, nil
	})
}

// SuperviseConfig validates and binds the selected runtime while holding the
// same ownership lock used by runtime maintenance.
func SuperviseConfig(ctx context.Context, config Config, output *os.File) (Result, error) {
	return supervise(ctx, config.Root, config.Listen, func() (platform.ProcessSpec, string, error) {
		return config.Process(output)
	})
}

func supervise(ctx context.Context, path, listen string, prepare func() (platform.ProcessSpec, string, error)) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := runtimeRoot(path); err != nil {
		return Result{}, err
	}
	if err := privateDirectory(path); err != nil {
		return Result{}, err
	}
	directory := filepath.Join(path, "control")
	if err := privateDirectory(directory); err != nil {
		return Result{}, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return Result{}, err
	}
	defer root.Close()
	lock, err := platform.AcquireLock(filepath.Join(directory, "supervisor.lock"))
	if err != nil {
		return Result{}, err
	}
	defer lock.Close()
	if err := lock.Verify(root, "supervisor.lock"); err != nil {
		return Result{}, err
	}
	if _, err := os.Lstat(filepath.Join(path, ".runtime-update.json")); err == nil {
		return Result{}, errors.New("runtime update is incomplete; run proot recover-runtime before starting")
	} else if !errors.Is(err, os.ErrNotExist) {
		return Result{}, err
	}
	spec, expectedVersion, err := prepare()
	if err != nil {
		return Result{}, err
	}
	host, port, listenErr := net.SplitHostPort(listen)
	number, portErr := strconv.Atoi(port)
	if listenErr != nil || portErr != nil || number < 1 || number > 65535 || net.ParseIP(host) == nil || !net.ParseIP(host).IsLoopback() {
		return Result{}, errors.New("runtime readiness requires a numeric loopback address")
	}
	if expectedVersion == "" {
		return Result{}, errors.New("runtime readiness requires the verified program version")
	}
	previous, err := readState(root)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Result{}, err
	}
	if err == nil && !previous.TreeReleased {
		previous.State, previous.Error = "unknown", "previous runtime tree has not been confirmed released; automatic restart is refused"
		return previous, platform.ErrBusy
	}
	for _, name := range []string{"data-root", "home", "tmp"} {
		if err := privateDirectory(filepath.Join(path, name)); err != nil {
			return Result{}, err
		}
	}
	if info, err := root.Lstat("control.sock"); err == nil {
		if info.Mode()&os.ModeSocket == 0 || !previous.TreeReleased {
			return Result{}, errors.New("unowned runtime control socket")
		}
		if err := root.Remove("control.sock"); err != nil {
			return Result{}, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Result{}, err
	}
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		return Result{}, err
	}
	current := Result{InstanceID: hex.EncodeToString(id), State: "starting"}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(directory, "control.sock"), Net: "unix"})
	if err != nil {
		return Result{}, err
	}
	defer listener.Close()
	if err := os.Chmod(filepath.Join(directory, "control.sock"), 0600); err != nil {
		return Result{}, err
	}
	if err := saveState(root, current); err != nil {
		return Result{}, err
	}
	if err := ctx.Err(); err != nil {
		current.State, current.TreeReleased, current.Error = "failed", true, errorMessage(err)
		return current, errors.Join(err, saveState(root, current))
	}
	process, err := platform.StartManagedProcess(spec)
	if err != nil {
		current.State, current.TreeReleased, current.Error = "failed", true, errorMessage(err)
		return current, errors.Join(err, saveState(root, current))
	}
	processDone := make(chan processWait, 1)
	go func() {
		exit, err := process.Wait(context.Background())
		processDone <- processWait{exit: exit, err: err}
	}()
	var mu sync.Mutex
	var stateErr error
	stopRequested := false
	var startupErr error
	stop := func(requested bool) error {
		mu.Lock()
		defer mu.Unlock()
		if current.TreeReleased {
			return nil
		}
		if err := process.Interrupt(5 * time.Second); err != nil {
			return err
		}
		if requested {
			stopRequested = true
		}
		current.State = "stopping"
		if err := saveState(root, current); err != nil {
			stateErr = errors.Join(stateErr, err)
			current.Error = errorMessage(err)
			return err
		}
		return nil
	}
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		for {
			connection, err := listener.AcceptUnix()
			if err != nil {
				return
			}
			_ = connection.SetDeadline(time.Now().Add(2 * time.Second))
			var input request
			line, decodeErr := bufio.NewReaderSize(connection, 1024).ReadSlice('\n')
			if decodeErr == nil {
				decodeErr = decodeJSON(line, &input)
			}
			mu.Lock()
			valid := decodeErr == nil && (input.Action == "status" && input.InstanceID == "" || input.Action == "stop" && input.InstanceID == current.InstanceID)
			mu.Unlock()
			var requestErr error
			if !valid {
				requestErr = errors.New("invalid action or runtime instance identity")
			} else if input.Action == "stop" {
				requestErr = stop(true)
			}
			mu.Lock()
			result := response{Result: current}
			mu.Unlock()
			if requestErr != nil {
				result.RequestError = errorMessage(requestErr)
			}
			_ = json.NewEncoder(connection).Encode(result)
			connection.Close()
		}
	}()
	done := make(chan struct{})
	watchDone := make(chan struct{})
	defer func() { close(done); <-watchDone }()
	go func() {
		defer close(watchDone)
		select {
		case <-ctx.Done():
			_ = stop(true)
		case <-done:
		}
	}()
	startupExit, err := waitReady(ctx, listen, expectedVersion, processDone)
	if err != nil {
		startupErr = err
		if startupExit == nil {
			_ = stop(false)
		}
	} else {
		mu.Lock()
		current.State = "running"
		stateErr = saveState(root, current)
		mu.Unlock()
		if stateErr != nil {
			startupErr = stateErr
			_ = stop(false)
		}
	}
	var outcome processWait
	if startupExit != nil {
		outcome = *startupExit
	} else {
		outcome = <-processDone
	}
	exit, waitErr := outcome.exit, outcome.err
	for !exit.TreeReleased {
		mu.Lock()
		current.State, current.Error = "unknown", "runtime tree release is unconfirmed; retaining the original handle"
		if err := saveState(root, current); err != nil {
			current.Error = errorMessage(err)
		}
		mu.Unlock()
		time.Sleep(time.Second)
		exit, waitErr = process.RetryRelease(context.Background())
	}
	mu.Lock()
	current.TreeReleased, current.ReturnCode = true, exit.ReturnCode
	if startupErr != nil && !stopRequested {
		current.State, current.Error = "failed", errorMessage(startupErr)
	} else if waitErr == nil && (stopRequested || exit.ReturnCode != nil && *exit.ReturnCode == 0) {
		current.State, current.Error = "stopped", ""
	} else {
		current.State, current.Error = "failed", "runtime exited unexpectedly"
	}
	if stopRequested {
		startupErr = nil
	}
	finishErr := errors.Join(startupErr, waitErr, stateErr, syncOutput(spec.Output))
	if spec.ErrorOutput != nil && spec.ErrorOutput != spec.Output {
		finishErr = errors.Join(finishErr, syncOutput(spec.ErrorOutput))
	}
	if current.State == "failed" && finishErr == nil {
		finishErr = errors.New(current.Error)
	}
	if finishErr != nil {
		current.State, current.Error = "failed", errorMessage(finishErr)
	}
	if err := saveState(root, current); err != nil {
		finishErr = errors.Join(finishErr, err)
		current.State, current.Error = "failed", errorMessage(finishErr)
	}
	result := current
	mu.Unlock()
	if listener != nil {
		listener.Close()
	}
	<-serverDone
	return result, finishErr
}

func syncOutput(file *os.File) error {
	if file == nil {
		return nil
	}
	info, err := file.Stat()
	if err != nil {
		return err
	}
	// Borrowed terminals and pipes do not support fsync.
	if !info.Mode().IsRegular() {
		return nil
	}
	return file.Sync()
}

// StopCurrent captures one instance, then waits only for that instance's tree.
// A replacement is never signalled or mistaken for the original stop result.
func StopCurrent(ctx context.Context, path string) (Result, error) {
	result, err := Control(ctx, path, "status", "")
	if err != nil {
		return result, err
	}
	return stopObservedInstance(ctx, path, result)
}

func stopObservedInstance(ctx context.Context, path string, result Result) (Result, error) {
	if result.TreeReleased {
		return result, nil
	}
	instance := result.InstanceID
	result, err := Control(ctx, path, "stop", instance)
	if err != nil {
		return result, err
	}
	for {
		if result.InstanceID != instance {
			return result, errors.New("runtime instance changed while waiting for stop; replacement was not signalled")
		}
		if result.TreeReleased {
			return result, nil
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return result, ctx.Err()
		case <-timer.C:
		}
		next, err := Control(ctx, path, "status", "")
		if errors.Is(err, platform.ErrBusy) {
			// The final socket close can precede supervisor lock release.
			continue
		}
		if err != nil {
			return result, err
		}
		result = next
	}
}

func Control(ctx context.Context, path, action, instanceID string) (Result, error) {
	if action != "status" && action != "stop" || action == "stop" && !validID(instanceID) || action == "status" && instanceID != "" {
		return Result{}, ErrArguments
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	if err := runtimeRoot(path); err != nil {
		return Result{}, err
	}
	directory := filepath.Join(path, "control")
	if _, err := os.Lstat(directory); errors.Is(err, os.ErrNotExist) && action == "status" {
		return Result{State: "stopped", TreeReleased: true}, nil
	}
	if err := verifyPrivateDirectory(directory); err != nil {
		return Result{}, err
	}
	dialer := net.Dialer{}
	connection, err := dialer.DialContext(ctx, "unix", filepath.Join(directory, "control.sock"))
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, ctx.Err()
		}
		root, openErr := os.OpenRoot(directory)
		if openErr != nil {
			return Result{}, openErr
		}
		defer root.Close()
		// A terminal snapshot is trustworthy only while no new supervisor can
		// replace it. A failed socket dial alone cannot prove the tree stopped.
		lock, lockErr := platform.AcquireLock(filepath.Join(directory, "supervisor.lock"))
		if lockErr != nil {
			if errors.Is(lockErr, platform.ErrBusy) {
				return Result{State: "unknown", Error: "runtime controller is unavailable while its ownership lock is held"}, platform.ErrBusy
			}
			return Result{}, lockErr
		}
		defer lock.Close()
		if err := lock.Verify(root, "supervisor.lock"); err != nil {
			return Result{}, err
		}
		result, stateErr := readState(root)
		if errors.Is(stateErr, os.ErrNotExist) && action == "status" {
			if _, socketErr := root.Lstat("control.sock"); errors.Is(socketErr, os.ErrNotExist) {
				return Result{State: "stopped", TreeReleased: true}, nil
			}
			return Result{State: "unknown", Error: "runtime control socket exists without terminal state evidence"}, platform.ErrBusy
		}
		if stateErr != nil {
			return Result{}, errors.Join(err, stateErr)
		}
		if action == "stop" && instanceID != result.InstanceID {
			return result, ErrArguments
		}
		if result.TreeReleased {
			return result, nil
		}
		result.State, result.Error = "unknown", "runtime controller is unavailable; no PID is adopted or signalled"
		return result, platform.ErrBusy
	}
	defer connection.Close()
	deadline := time.Now().Add(3 * time.Second)
	if limit, ok := ctx.Deadline(); ok && limit.Before(deadline) {
		deadline = limit
	}
	_ = connection.SetDeadline(deadline)
	if err := json.NewEncoder(connection).Encode(request{Action: action, InstanceID: instanceID}); err != nil {
		return Result{}, err
	}
	line, err := bufio.NewReaderSize(connection, 4096).ReadSlice('\n')
	if err != nil {
		return Result{}, err
	}
	var reply response
	if err := decodeJSON(line, &reply); err != nil {
		return Result{}, err
	}
	if err := validateResult(reply.Result); err != nil {
		return Result{}, err
	}
	if reply.RequestError != "" {
		return reply.Result, errors.New(reply.RequestError)
	}
	if action == "stop" && reply.InstanceID != instanceID {
		return reply.Result, errors.New("runtime response belongs to another instance")
	}
	return reply.Result, nil
}
