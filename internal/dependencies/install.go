package dependencies

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/runner"
)

const (
	PackageKind     = "dependencies.install"
	RuntimeKind     = "runners.install"
	maxInstallLog   = 4 << 20
	maxInstallTail  = 256 << 10
	maxInstallLines = 1200
)

var (
	packageNamePattern        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	packageRequirementPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}(\[[A-Za-z0-9._-]+(,[A-Za-z0-9._-]+)*\])?((===|==|!=|~=|<=|>=|<|>)[A-Za-z0-9.*+!_-]+(,(===|==|!=|~=|<=|>=|<|>)[A-Za-z0-9.*+!_-]+)*)?$`)
	packageSeparatorPattern   = regexp.MustCompile(`[-_.]+`)
)

type installInput struct {
	Action  string `json:"action"`
	Name    string `json:"name"`
	Runtime string `json:"runtime"`
}

type commandOutcome struct {
	returnCode   *int
	treeReleased bool
	startErr     error
	waitErr      error
	logErr       error
}

func (s *Service) SubmitPackage(ctx context.Context, queue *jobs.Service, request operations.Request, action, name string) (jobs.Submission, error) {
	name = strings.TrimSpace(name)
	if queue == nil || (action != "install" && action != "uninstall") ||
		action == "install" && !validRequirement(name) || action == "uninstall" && !validPackageName(name) {
		return jobs.Submission{}, ErrInvalid
	}
	input := installInput{Action: action, Name: name}
	options, err := json.Marshal(input)
	if err != nil {
		return jobs.Submission{}, err
	}
	key := packageKey(name)
	request.Intent = operations.Intent{Kind: PackageKind, ResourceType: "python_package", Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		if err := rejectActive(ctx, tx, "python_package", key); err != nil {
			return nil, nil, err
		}
		resourceID := key
		return options, &resourceID, nil
	})
}

func (s *Service) SubmitRuntime(ctx context.Context, queue *jobs.Service, request operations.Request, name string) (jobs.Submission, error) {
	name = strings.ToLower(strings.TrimSpace(name))
	if queue == nil || !validRuntime(name) {
		return jobs.Submission{}, ErrInvalid
	}
	input := installInput{Runtime: name}
	options, err := json.Marshal(input)
	if err != nil {
		return jobs.Submission{}, err
	}
	request.Intent = operations.Intent{Kind: RuntimeKind, ResourceType: "script_runtime", Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		if !runtimeInstallerAvailable(name) {
			return nil, nil, ErrInvalid
		}
		if err := rejectActive(ctx, tx, "script_runtime", name); err != nil {
			return nil, nil, err
		}
		resourceID := name
		return options, &resourceID, nil
	})
}

func rejectActive(ctx context.Context, tx *sql.Tx, resourceType, resourceID string) error {
	var active bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs
WHERE kind IN (?,?) AND resource_type=? AND resource_id=? AND status IN ('queued','running','unknown'))`,
		PackageKind, RuntimeKind, resourceType, resourceID).Scan(&active); err != nil {
		return err
	}
	if active {
		return ErrInstallActive
	}
	return nil
}

func (s *Service) PackageHandler(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	input, err := decodeInstallInput(job, PackageKind)
	if err != nil || (input.Action != "install" && input.Action != "uninstall") || input.Action == "install" && !validRequirement(input.Name) ||
		input.Action == "uninstall" && !validPackageName(input.Name) ||
		job.ResourceType != "python_package" || job.ResourceID == nil || *job.ResourceID != packageKey(input.Name) {
		return operations.Change{State: "failed", Code: "invalid_install_input", Message: "Invalid dependency installation request"}, nil
	}
	return s.install(ctx, job, input, false, progress)
}

func (s *Service) RuntimeHandler(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	input, err := decodeInstallInput(job, RuntimeKind)
	if err != nil || input.Runtime != strings.ToLower(input.Runtime) || !validRuntime(input.Runtime) ||
		job.ResourceType != "script_runtime" || job.ResourceID == nil || *job.ResourceID != input.Runtime {
		return operations.Change{State: "failed", Code: "invalid_install_input", Message: "Invalid runtime installation request"}, nil
	}
	return s.install(ctx, job, input, true, progress)
}

func decodeInstallInput(job jobs.Job, kind string) (installInput, error) {
	var input installInput
	if job.Kind != kind || json.Unmarshal(job.Input, &input) != nil || !json.Valid(job.Input) {
		return installInput{}, ErrInvalid
	}
	return input, nil
}

func (s *Service) install(ctx context.Context, job jobs.Job, input installInput, isRuntime bool, progress jobs.Progress) (operations.Change, error) {
	logFile, err := s.createInstallLog(job, input, isRuntime)
	if err != nil {
		return operations.Change{State: "failed", Code: "install_log_unavailable", Message: "Install log could not be created"}, nil
	}
	fail := func(code, message string) (operations.Change, error) {
		_, writeErr := fmt.Fprintf(logFile, "\n[fls-go] %s\n", message)
		if logErr := errors.Join(writeErr, logFile.Sync(), logFile.Close()); logErr != nil {
			return operations.Change{State: "unknown", Code: "install_log_sync_failed", Message: "The installer did not start, but its log could not be confirmed"}, nil
		}
		return operations.Change{State: "failed", Code: code, Message: message}, nil
	}
	if err := progressJSON(progress, map[string]any{"phase": "preparing", "completed": 0, "total": 1}); err != nil {
		return fail("install_progress_unavailable", "Could not save installation progress")
	}
	if err := ctx.Err(); err != nil {
		_, _ = fmt.Fprintln(logFile, "\n[fls-go] Installation was cancelled before it started")
		_ = logFile.Sync()
		_ = logFile.Close()
		return operations.Change{State: "cancelled", Code: "install_cancelled_before_start", Message: "Installation was cancelled before it started"}, nil
	}
	args, display, err := installCommand(input, isRuntime)
	if err != nil {
		return fail("install_command_unavailable", err.Error())
	}
	if _, err = fmt.Fprintf(logFile, "Command: %s\n", display); err != nil {
		return fail("install_log_write_failed", "Could not write the installation command to its log")
	}
	if err = progressJSON(progress, map[string]any{"phase": "installing", "completed": 0, "total": 1}); err != nil {
		return fail("install_progress_unavailable", "Could not save installation progress")
	}
	installCtx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	outcome := s.runInstallCommand(installCtx, job.ID, args, logFile)
	if !outcome.treeReleased {
		return operations.Change{State: "unknown", Code: "install_process_pending", Message: "Installer process did not release; inspect its log before retrying"}, nil
	}
	if outcome.logErr != nil {
		return operations.Change{State: "unknown", Code: "install_log_sync_failed", Message: "Installer stopped but its log could not be confirmed"}, nil
	}
	if outcome.startErr != nil {
		return operations.Change{State: "failed", Code: "process_start_failed", Message: "Installer process could not be started; inspect its log"}, nil
	}
	if outcome.waitErr != nil || outcome.returnCode == nil {
		return operations.Change{State: "unknown", Code: "install_exit_unknown", Message: "Installer stopped without a confirmed exit result; inspect its log"}, nil
	}
	result, _ := json.Marshal(map[string]any{"action": input.Action, "name": input.Name, "runtime": input.Runtime, "return_code": *outcome.returnCode})
	if ctx.Err() != nil {
		return operations.Change{State: "partial", Code: "install_cancelled", Message: "Installer was stopped after starting; package state may have changed", Result: result}, nil
	}
	if installCtx.Err() != nil {
		return operations.Change{State: "partial", Code: "install_timeout", Message: "Installer exceeded the 30 minute limit; package state may have changed", Result: result}, nil
	}
	if err = progressJSON(progress, map[string]any{"phase": "complete", "completed": 1, "total": 1}); err != nil {
		return operations.Change{State: "unknown", Code: "install_progress_unknown", Message: "Installer exited but completion progress could not be saved", Result: result}, nil
	}
	if *outcome.returnCode != 0 {
		return operations.Change{State: "failed", Code: "install_nonzero_exit", Message: "Installer exited with a nonzero status; inspect its log", Result: result}, nil
	}
	return operations.Change{State: "succeeded", Result: result}, nil
}

func (s *Service) createInstallLog(job jobs.Job, input installInput, isRuntime bool) (*os.File, error) {
	if s.logRoot == nil || !jobIDPattern.MatchString(job.ID) {
		return nil, ErrInvalid
	}
	prefix := "dependency-install-"
	source := "dependency-install"
	name := input.Name
	if isRuntime {
		prefix, source, name = "runtime-install-", "runtime-install", input.Runtime
	}
	filename := prefix + job.ID + ".log"
	file, err := s.logRoot.OpenFile(filename, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	identity, err := runner.LogIdentity(file)
	if err != nil {
		file.Close()
		_ = s.logRoot.Remove(filename)
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var random [16]byte
	if _, err = rand.Read(random[:]); err != nil {
		file.Close()
		_ = s.logRoot.Remove(filename)
		return nil, err
	}
	logID := "log_" + hex.EncodeToString(random[:])
	if _, err = fmt.Fprintf(file, "FLS Go %s: %s\nStarted: %s\n", source, name, now); err != nil {
		file.Close()
		_ = s.logRoot.Remove(filename)
		return nil, err
	}
	dbCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.DB.BeginTx(dbCtx, nil)
	if err == nil {
		_, err = tx.ExecContext(dbCtx, `INSERT INTO logs(id,relative_path,source,resource_type,resource_id,file_identity_json,created_at,updated_at)
VALUES(?,?,?,'job',?,?,?,?)`, logID, filename, source, job.ID, identity, now, now)
	}
	if err == nil {
		var result sql.Result
		result, err = tx.ExecContext(dbCtx, `UPDATE jobs SET log_id=? WHERE id=? AND principal=? AND kind=?`, logID, job.ID, job.Principal, job.Kind)
		if err == nil {
			var affected int64
			affected, err = result.RowsAffected()
			if err == nil && affected != 1 {
				err = operations.ErrNotFound
			}
		}
	}
	if err == nil {
		err = tx.Commit()
	} else if tx != nil {
		_ = tx.Rollback()
	}
	if err != nil {
		file.Close()
		_ = s.logRoot.Remove(filename)
		return nil, err
	}
	return file, nil
}

func (s *Service) runInstallCommand(ctx context.Context, jobID string, args []string, logFile *os.File) commandOutcome {
	reader, writer, err := os.Pipe()
	if err != nil {
		_, writeErr := fmt.Fprintf(logFile, "\n[fls-go] Could not create installer output pipe: %v\n", err)
		return commandOutcome{startErr: err, treeReleased: true, logErr: errors.Join(writeErr, logFile.Sync(), logFile.Close())}
	}
	process, err := platform.StartManagedProcess(platform.ProcessSpec{Args: args, WorkingDir: s.dataDir, Env: os.Environ(), Output: writer})
	_ = writer.Close()
	if err != nil {
		_ = reader.Close()
		_, writeErr := fmt.Fprintf(logFile, "\n[fls-go] Could not start installer: %v\n", err)
		logErr := errors.Join(writeErr, logFile.Sync(), logFile.Close())
		return commandOutcome{startErr: err, treeReleased: true, logErr: logErr}
	}
	outputDone := make(chan error, 1)
	go func() { outputDone <- copyInstallOutput(reader, logFile) }()
	exit, waitErr := process.Wait(ctx)
	if errors.Is(waitErr, context.Canceled) || errors.Is(waitErr, context.DeadlineExceeded) {
		_ = process.Interrupt(time.Second)
		waitCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		exit, waitErr = process.Wait(waitCtx)
		cancel()
		if waitErr != nil {
			_ = process.Terminate()
			waitCtx, cancel = context.WithTimeout(context.Background(), 3*time.Second)
			exit, waitErr = process.Wait(waitCtx)
			cancel()
		}
	}
	if !exit.TreeReleased {
		s.mu.Lock()
		s.pending[jobID] = process
		s.mu.Unlock()
		_ = reader.Close()
		logErr := <-outputDone
		_, writeErr := fmt.Fprintln(logFile, "\n[fls-go] Installer process release is unconfirmed; the original handle is retained")
		logErr = errors.Join(logErr, writeErr, logFile.Sync(), logFile.Close())
		return commandOutcome{returnCode: exit.ReturnCode, waitErr: waitErr, logErr: logErr}
	}
	logErr := <-outputDone
	_, writeErr := fmt.Fprintf(logFile, "\n[fls-go] Installer exited: %v\n", returnCodeText(exit.ReturnCode))
	logErr = errors.Join(logErr, writeErr, logFile.Sync(), logFile.Close())
	return commandOutcome{returnCode: exit.ReturnCode, treeReleased: true, waitErr: waitErr, logErr: logErr}
}

func copyInstallOutput(reader *os.File, destination *os.File) error {
	defer reader.Close()
	limited := io.LimitReader(reader, maxInstallLog)
	written, copyErr := io.Copy(destination, limited)
	var drainErr error
	if written >= maxInstallLog {
		var extra [1]byte
		if count, err := reader.Read(extra[:]); count > 0 {
			_, drainErr = destination.Write([]byte("\n[fls-go] installer output truncated at the log limit\n"))
			_, discardErr := io.Copy(io.Discard, reader)
			if err != nil && !errors.Is(err, io.EOF) {
				drainErr = errors.Join(drainErr, err)
			}
			drainErr = errors.Join(drainErr, discardErr)
		} else if err != nil && !errors.Is(err, io.EOF) {
			drainErr = err
		}
	}
	if copyErr != nil {
		// A broken log must not leave the installer blocked on a full pipe.
		_, discardErr := io.Copy(io.Discard, reader)
		drainErr = errors.Join(drainErr, discardErr)
	}
	return errors.Join(copyErr, drainErr)
}

func (s *Service) releasePending(ctx context.Context, jobID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	process := s.pending[jobID]
	if process == nil {
		return nil
	}
	_ = process.Terminate()
	exit, err := process.Wait(ctx)
	if !exit.TreeReleased && ctx.Err() == nil {
		exit, err = process.RetryRelease(ctx)
	}
	if !exit.TreeReleased {
		return errors.Join(operations.ErrTransition, err)
	}
	delete(s.pending, jobID)
	return nil
}

func installCommand(input installInput, isRuntime bool) ([]string, string, error) {
	if !isRuntime {
		python, err := findPython()
		if err != nil {
			return nil, "", err
		}
		args := []string{python, "-m", "pip", input.Action}
		if input.Action == "uninstall" {
			args = append(args, "-y")
		}
		args = append(args, input.Name)
		return args, strings.Join(args, " "), nil
	}
	command, err := runtimeInstallScript(input.Runtime)
	if err != nil {
		return nil, "", err
	}
	shell, err := exec.LookPath("sh")
	if err != nil {
		return nil, "", errors.New("POSIX shell is unavailable")
	}
	return []string{shell, "-lc", command}, "sh -lc " + command, nil
}

func runtimeInstallerAvailable(name string) bool {
	if runtime.GOOS == "windows" {
		return false
	}
	if name == "powershell" {
		return false
	}
	if name == "python" && strings.TrimSpace(os.Getenv("FLS_PYTHON")) != "" ||
		name == "bash" && strings.TrimSpace(os.Getenv("FLS_BASH")) != "" ||
		name == "node" && strings.TrimSpace(os.Getenv("FLS_NODE")) != "" {
		return false
	}
	if name == "typescript" {
		_, err := exec.LookPath("npm")
		return err == nil
	}
	manager, err := detectPackageManager()
	return err == nil && packageForRuntime(name, manager) != ""
}

func runtimeInstallScript(name string) (string, error) {
	if !runtimeInstallerAvailable(name) {
		return "", errors.New("automatic installation is unavailable on this platform")
	}
	if name == "typescript" {
		if _, err := exec.LookPath("npm"); err != nil {
			return "", errors.New("npm is unavailable; install Node.js first")
		}
		return "npm install -g tsx ts-node typescript", nil
	}
	manager, err := detectPackageManager()
	if err != nil {
		return "", err
	}
	packages := packageForRuntime(name, manager)
	if packages == "" {
		return "", ErrInvalid
	}
	switch manager {
	case "pkg":
		return "pkg update -y || true; pkg install -y " + packages, nil
	case "apt":
		return "apt update || true; apt install -y " + packages, nil
	case "apt-get":
		return "apt-get update || true; apt-get install -y " + packages, nil
	case "dnf", "yum":
		return manager + " install -y " + packages, nil
	case "apk":
		return "apk add --no-cache " + packages, nil
	case "pacman":
		return "pacman -Sy --noconfirm " + packages, nil
	default:
		return "", ErrInvalid
	}
}

func detectPackageManager() (string, error) {
	for _, manager := range []string{"pkg", "apt", "apt-get", "dnf", "yum", "apk", "pacman"} {
		if _, err := exec.LookPath(manager); err == nil {
			return manager, nil
		}
	}
	return "", errors.New("no supported package manager was found")
}

func packageForRuntime(name, manager string) string {
	packages := map[string]map[string]string{
		"python": {"pkg": "python", "apt": "python3 python3-pip python3-venv", "apt-get": "python3 python3-pip python3-venv", "dnf": "python3 python3-pip", "yum": "python3 python3-pip", "apk": "python3 py3-pip py3-virtualenv", "pacman": "python python-pip"},
		"bash":   {"pkg": "bash", "apt": "bash", "apt-get": "bash", "dnf": "bash", "yum": "bash", "apk": "bash", "pacman": "bash"},
		"node":   {"pkg": "nodejs", "apt": "nodejs npm", "apt-get": "nodejs npm", "dnf": "nodejs npm", "yum": "nodejs npm", "apk": "nodejs npm", "pacman": "nodejs npm"},
		"php":    {"pkg": "php", "apt": "php-cli", "apt-get": "php-cli", "dnf": "php-cli", "yum": "php-cli", "apk": "php-cli", "pacman": "php"},
		"ruby":   {"pkg": "ruby", "apt": "ruby", "apt-get": "ruby", "dnf": "ruby", "yum": "ruby", "apk": "ruby", "pacman": "ruby"},
		"perl":   {"pkg": "perl", "apt": "perl", "apt-get": "perl", "dnf": "perl", "yum": "perl", "apk": "perl", "pacman": "perl"},
		"lua":    {"pkg": "lua", "apt": "lua5.4", "apt-get": "lua5.4", "dnf": "lua", "yum": "lua", "apk": "lua5.4", "pacman": "lua"},
		"java":   {"pkg": "openjdk-17", "apt": "openjdk-17-jre-headless", "apt-get": "openjdk-17-jre-headless", "dnf": "java-17-openjdk-headless", "yum": "java-17-openjdk-headless", "apk": "openjdk17-jre", "pacman": "jre-openjdk"},
	}
	return packages[name][manager]
}

func validRuntime(name string) bool {
	switch name {
	case "python", "bash", "node", "typescript", "php", "ruby", "perl", "lua", "java", "powershell":
		return true
	default:
		return false
	}
}

func validPackageName(name string) bool { return packageNamePattern.MatchString(name) }

func validRequirement(value string) bool {
	return len(value) <= 200 && packageRequirementPattern.MatchString(value)
}

func packageKey(name string) string {
	if index := strings.IndexAny(name, "[<>=!~"); index >= 0 {
		name = name[:index]
	}
	return packageSeparatorPattern.ReplaceAllString(strings.ToLower(name), "-")
}

func returnCodeText(code *int) string {
	if code == nil {
		return "unknown"
	}
	return fmt.Sprint(*code)
}

var jobIDPattern = regexp.MustCompile(`^job_[0-9a-f]{32}$`)

func (s *Service) TailInstallLog(ctx context.Context, principal, jobID string, lines int) (InstallLog, error) {
	if !jobIDPattern.MatchString(jobID) || lines < 1 || lines > maxInstallLines {
		return InstallLog{}, ErrInvalid
	}
	var result InstallLog
	var logID, rowLogID, filename, identity string
	err := s.db.DB.QueryRowContext(ctx, `SELECT j.status,COALESCE(j.log_id,''),COALESCE(l.id,''),COALESCE(l.relative_path,''),COALESCE(l.file_identity_json,'')
FROM jobs j LEFT JOIN logs l ON l.id=j.log_id AND l.source IN ('dependency-install','runtime-install')
AND l.resource_type='job' AND l.resource_id=j.id
WHERE j.id=? AND j.principal=? AND j.kind IN (?,?)`, jobID, principal, PackageKind, RuntimeKind).
		Scan(&result.Status, &logID, &rowLogID, &filename, &identity)
	if errors.Is(err, sql.ErrNoRows) {
		return InstallLog{}, operations.ErrNotFound
	}
	if err != nil {
		return InstallLog{}, err
	}
	result.JobID = jobID
	if logID == "" && rowLogID == "" && filename == "" && identity == "" {
		return result, nil
	}
	if logID == "" || rowLogID != logID || filename == "" || identity == "" || !json.Valid([]byte(identity)) || s.logRoot == nil || !strings.HasSuffix(filename, ".log") || strings.Contains(filename, "/") || strings.Contains(filename, "\\") {
		return InstallLog{}, operations.ErrCorrupt
	}
	file, err := s.logRoot.OpenFile(filename, os.O_RDONLY, 0)
	if err != nil {
		return InstallLog{}, operations.ErrNotFound
	}
	defer file.Close()
	actual, err := runner.LogIdentity(file)
	if err != nil || actual != identity {
		return InstallLog{}, operations.ErrCorrupt
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return InstallLog{}, operations.ErrCorrupt
	}
	start := info.Size() - maxInstallTail
	if start < 0 {
		start = 0
	}
	result.Truncated = start > 0
	content, err := io.ReadAll(io.NewSectionReader(file, start, info.Size()-start))
	if err != nil || len(content) > maxInstallTail {
		return InstallLog{}, operations.ErrCorrupt
	}
	if result.Truncated {
		if newline := bytes.IndexByte(content, '\n'); newline >= 0 {
			content = content[newline+1:]
		}
	}
	end := len(content)
	if end > 0 && content[end-1] == '\n' {
		end--
	}
	for index := end - 1; index >= 0; index-- {
		if content[index] == '\n' {
			lines--
			if lines == 0 {
				content, result.Truncated = content[index+1:], true
				break
			}
		}
	}
	result.JobID = jobID
	result.Text = strings.ToValidUTF8(string(content), "?")
	return result, nil
}

func (s *Service) Reconcile(ctx context.Context, _ *sql.Tx, job jobs.Job, action string) (operations.Change, error) {
	if action != "confirm_applied" && action != "confirm_not_applied" {
		return operations.Change{}, operations.ErrInvalid
	}
	var input installInput
	if json.Unmarshal(job.Input, &input) != nil {
		return operations.Change{}, operations.ErrCorrupt
	}
	switch job.Kind {
	case PackageKind:
		if input.Action != "install" && input.Action != "uninstall" || input.Action == "install" && !validRequirement(input.Name) || input.Action == "uninstall" && !validPackageName(input.Name) ||
			job.ResourceType != "python_package" || job.ResourceID == nil || *job.ResourceID != packageKey(input.Name) {
			return operations.Change{}, operations.ErrCorrupt
		}
	case RuntimeKind:
		if !validRuntime(input.Runtime) || input.Runtime != strings.ToLower(input.Runtime) || job.ResourceType != "script_runtime" || job.ResourceID == nil || *job.ResourceID != input.Runtime {
			return operations.Change{}, operations.ErrCorrupt
		}
	default:
		return operations.Change{}, operations.ErrCorrupt
	}
	if err := s.releasePending(ctx, job.ID); err != nil {
		return operations.Change{}, err
	}
	state, code, message := "failed", "install_confirmed_not_applied", "The installer outcome was manually confirmed as not applied"
	if action == "confirm_applied" {
		state, code, message = "succeeded", "install_confirmed_applied", "The installer outcome was manually confirmed as applied"
	}
	result, _ := json.Marshal(map[string]string{"confirmation": action, "name": input.Name, "runtime": input.Runtime, "action": input.Action})
	return operations.Change{State: state, Code: code, Message: message, Result: result}, nil
}

func progressJSON(progress jobs.Progress, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return progress(encoded)
}
