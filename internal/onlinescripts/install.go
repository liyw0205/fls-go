package onlinescripts

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"fls-go/internal/files"
	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/runner"
	"fls-go/internal/serviceproxy"
)

const (
	maxInstallDownload = 32 << 20
	maxInstallLogBytes = 256 << 10
	maxInstallLogLines = 1200
)

var (
	ErrInstallStale     = errors.New("online script catalog changed")
	ErrInstallActive    = errors.New("online script install is already active")
	ErrInstallTarget    = errors.New("online script target already exists")
	ErrInstallTimeout   = errors.New("online script install timed out")
	ErrInstallPublished = errors.New("online script was published but cleanup failed")
)

type installInput struct {
	CatalogVersion string `json:"catalog_version"`
	ScriptID       string `json:"script_id"`
	Type           string `json:"type"`
	Link           string `json:"link"`
	LinkName       string `json:"link_name"`
	Name           string `json:"name"`
	Command        string `json:"install"`
}

type InstallLog struct {
	JobID     string `json:"job_id"`
	Status    string `json:"status"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated"`
}

type repoInstallTarget struct {
	parent     *os.Root
	stage      *os.Root
	stageName  string
	targetName string
	workingDir string
}

func (target *repoInstallTarget) close() {
	if target != nil {
		_ = target.stage.Close()
		_ = target.parent.Close()
	}
}

func (s *Service) SetRuntimeRoot(root string) error {
	absolute, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	for current := absolute; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.Join(os.ErrInvalid, err)
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	runtimeRoot, err := os.OpenRoot(absolute)
	if err != nil {
		return err
	}
	open := func(name string) (*os.Root, error) {
		before, err := runtimeRoot.Lstat(name)
		if errors.Is(err, os.ErrNotExist) {
			err = runtimeRoot.Mkdir(name, 0700)
			if err == nil {
				before, err = runtimeRoot.Lstat(name)
			}
		}
		if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
			return nil, errors.Join(os.ErrInvalid, err)
		}
		directory, err := runtimeRoot.OpenRoot(name)
		if err != nil {
			return nil, err
		}
		after, err := directory.Stat(".")
		if err != nil || !os.SameFile(before, after) {
			directory.Close()
			return nil, errors.Join(os.ErrInvalid, err)
		}
		return directory, nil
	}
	scripts, err := open("scripts")
	if err != nil {
		runtimeRoot.Close()
		return err
	}
	logs, err := open("log")
	if err != nil {
		scripts.Close()
		runtimeRoot.Close()
		return err
	}
	if s.scriptsRoot != nil {
		s.scriptsRoot.Close()
	}
	if s.logRoot != nil {
		s.logRoot.Close()
	}
	s.scriptsRoot, s.logRoot, s.runtimeRoot = scripts, logs, absolute
	return runtimeRoot.Close()
}

func (s *Service) SubmitInstall(ctx context.Context, queue *jobs.Service, request operations.Request, scriptID, catalogVersion string) (jobs.Submission, error) {
	if queue == nil || !sourceIDPattern.MatchString(scriptID) || !validDigest(catalogVersion) {
		return jobs.Submission{}, ErrInvalid
	}
	options, _ := json.Marshal(map[string]string{"script_id": scriptID, "catalog_version": catalogVersion})
	request.Intent = operations.Intent{Kind: InstallKind, ResourceType: "online_script", Options: options}
	return queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, _ string) (json.RawMessage, *string, error) {
		var scriptVersion, metadata, taskJSON, currentCatalogVersion string
		if err := tx.QueryRowContext(ctx, `SELECT o.version,o.cache_json,o.tasks_json,src.version
FROM online_scripts o JOIN online_sources src ON src.id=o.source_id WHERE o.id=?`, scriptID).
			Scan(&scriptVersion, &metadata, &taskJSON, &currentCatalogVersion); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, nil, operations.ErrNotFound
			}
			return nil, nil, err
		}
		if currentCatalogVersion != catalogVersion {
			return nil, nil, ErrInstallStale
		}
		var script sourceItem
		var definitions []taskDefinition
		if json.Unmarshal([]byte(metadata), &script) != nil || json.Unmarshal([]byte(taskJSON), &definitions) != nil || definitions == nil {
			return nil, nil, ErrCorrupt
		}
		script.Tasks = definitions
		if !validSourceItem(script) || digest(append([]byte(metadata), []byte(taskJSON)...)) != scriptVersion {
			return nil, nil, ErrCorrupt
		}
		input := installInput{CatalogVersion: catalogVersion, ScriptID: script.ID, Type: script.Type, Link: script.Link, LinkName: script.LinkName, Name: script.Name, Command: script.Install}
		encoded, err := json.Marshal(input)
		if err != nil {
			return nil, nil, err
		}
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs
WHERE kind=? AND status IN ('queued','running') AND json_extract(input_json,'$.link_name')=?)`, InstallKind, input.LinkName).Scan(&active); err != nil {
			return nil, nil, err
		}
		if active {
			return nil, nil, ErrInstallActive
		}
		resourceID := scriptID
		return encoded, &resourceID, nil
	})
}

func (s *Service) InstallHandler(ctx context.Context, job jobs.Job, progress jobs.Progress) (operations.Change, error) {
	var input installInput
	if job.Kind != InstallKind || job.ResourceType != "online_script" || job.ResourceID == nil ||
		json.Unmarshal(job.Input, &input) != nil || input.ScriptID != *job.ResourceID || !sourceIDPattern.MatchString(input.ScriptID) ||
		!validDigest(input.CatalogVersion) || (input.Type != "raw" && input.Type != "repo") || validHTTPS(input.Link) != nil ||
		!files.ValidPath(input.LinkName) || !text(input.Name, 200, true) || !text(input.Command, 65536, false) || strings.ContainsRune(input.Command, 0) {
		return operations.Change{State: "failed", Code: "invalid_install_input", Message: "Invalid online script install request"}, nil
	}
	if s.scriptsRoot == nil || s.logRoot == nil || s.runtimeRoot == "" {
		return operations.Change{State: "failed", Code: "install_root_unavailable", Message: "Script install directories are unavailable"}, nil
	}
	log, err := s.createInstallLog(job)
	if err != nil {
		return operations.Change{State: "failed", Code: "install_log_unavailable", Message: "Install log could not be created"}, nil
	}
	defer log.file.Close()
	fail := func(code, message string) (operations.Change, error) {
		_, _ = fmt.Fprintf(log.file, "\n[fls-go] %s: %s\n", code, message)
		_ = log.file.Sync()
		return operations.Change{State: "failed", Code: code, Message: message}, nil
	}
	if err := progressJSON(progress, map[string]any{"phase": "preparing", "completed": 0, "total": 1}); err != nil {
		return operations.Change{}, err
	}
	if err := ctx.Err(); err != nil {
		return operations.Change{State: "cancelled", Code: "install_cancelled", Message: "Install cancelled before download"}, nil
	}
	parent, name, err := s.openInstallParent(input.LinkName, true)
	if err != nil {
		return fail("install_target_unavailable", "Install target directory is unavailable")
	}
	defer parent.Close()
	if _, err := parent.Lstat(name); err == nil {
		return fail("install_target_exists", "Install target already exists; it was not overwritten")
	} else if !errors.Is(err, os.ErrNotExist) {
		return fail("install_target_unavailable", "Install target could not be inspected")
	}
	_, _ = fmt.Fprintf(log.file, "Install %q (%s) to %s\n", input.Name, input.Type, input.LinkName)
	var repoTarget *repoInstallTarget
	if input.Type == "raw" {
		if err := s.downloadRaw(ctx, input, parent, name, job.ID, log.file, progress); err != nil {
			if errors.Is(err, ErrInstallPublished) {
				return operations.Change{State: "partial", Code: "install_publish_cleanup_failed", Message: "Script was published but temporary download cleanup failed"}, nil
			}
			if ctx.Err() != nil {
				return operations.Change{State: "cancelled", Code: "install_cancelled", Message: "Install cancelled during download"}, nil
			}
			return fail("install_download_failed", "Script download failed")
		}
	} else {
		repoTarget, err = s.cloneRepo(ctx, input, job.ID, log.file)
		if repoTarget != nil {
			defer repoTarget.close()
		}
		if err != nil {
			if ctx.Err() != nil {
				return operations.Change{State: "partial", Code: "install_clone_stopped", Message: "Repository clone stopped; inspect the log and staging directory before retrying"}, nil
			}
			_, _ = fmt.Fprintln(log.file, "[fls-go] repository clone failed; the private staging directory may be partial")
			_ = log.file.Sync()
			return operations.Change{State: "partial", Code: "install_clone_failed", Message: "Repository clone failed; inspect the install log before retrying"}, nil
		}
	}
	if err := progressJSON(progress, map[string]any{"phase": "installing", "completed": 1, "total": 1}); err != nil {
		if ctx.Err() != nil {
			message := "Downloaded script remains installed; the job stopped before completion"
			if repoTarget != nil {
				message = "Repository remains in private staging; the job stopped before publication"
			}
			return operations.Change{State: "partial", Code: "install_cancelled_partial", Message: message}, nil
		}
		return operations.Change{}, err
	}
	if input.Command != "" {
		if err := ctx.Err(); err != nil {
			return operations.Change{State: "partial", Code: "install_cancelled_partial", Message: "Downloaded script remains installed; source command did not run"}, nil
		}
		if _, err := fmt.Fprintln(log.file, "Running the install command provided by the online catalog"); err != nil {
			return operations.Change{}, err
		}
		if _, err := s.runInstallCommand(ctx, input, repoTarget, log.file); err != nil {
			if ctx.Err() != nil {
				message := "The install command stopped after the script was published"
				if repoTarget != nil {
					message = "The install command stopped; the repository remains in private staging and was not published"
				}
				return operations.Change{State: "partial", Code: "install_cancelled_partial", Message: message}, nil
			}
			message := "Script was published, but its install command failed"
			if repoTarget != nil {
				_, _ = fmt.Fprintln(log.file, "[fls-go] repository remains in private staging; it was not published")
				_ = log.file.Sync()
				message = "Repository install command failed; the target was not published"
			} else {
				_, _ = fmt.Fprintln(log.file, "[fls-go] install command failed after the script was published")
				_ = log.file.Sync()
			}
			return operations.Change{State: "partial", Code: "install_command_failed", Message: message}, nil
		}
	}
	if repoTarget != nil {
		if err := ctx.Err(); err != nil {
			return operations.Change{State: "partial", Code: "install_cancelled_partial", Message: "Repository was prepared but remains in private staging; inspect the log before retrying"}, nil
		}
		if err := progressJSON(progress, map[string]any{"phase": "publishing", "completed": 0, "total": 1}); err != nil {
			if ctx.Err() != nil {
				return operations.Change{State: "partial", Code: "install_cancelled_partial", Message: "Repository was prepared but remains in private staging"}, nil
			}
			return operations.Change{}, err
		}
		if err := publishInstallDirectory(repoTarget.parent, repoTarget.stage, repoTarget.stageName, repoTarget.targetName); err != nil {
			_, _ = fmt.Fprintln(log.file, "[fls-go] repository install completed in private staging but no-overwrite publication failed")
			_ = log.file.Sync()
			return operations.Change{State: "partial", Code: "install_publish_failed", Message: "Repository install remains in private staging; inspect the log and target before retrying"}, nil
		}
		if err := platform.SyncDirectory(repoTarget.parent); err != nil {
			return operations.Change{State: "unknown", Code: "install_publish_sync_failed", Message: "Repository was published but its directory could not be synced; inspect the target and log"}, nil
		}
	}
	if err := log.file.Sync(); err != nil {
		return operations.Change{State: "unknown", Code: "install_log_sync_failed", Message: "Install finished but its log could not be synced"}, nil
	}
	result, _ := json.Marshal(map[string]any{"script_id": input.ScriptID, "target": input.LinkName, "downloaded": true, "install_command_executed": input.Command != ""})
	return operations.Change{State: "succeeded", Result: result}, nil
}

type installLogFile struct {
	file *os.File
	path string
}

func (s *Service) createInstallLog(job jobs.Job) (installLogFile, error) {
	name := "online-install-" + job.ID + ".log"
	file, err := s.logRoot.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return installLogFile{}, err
	}
	identity, err := runner.LogIdentity(file)
	if err != nil {
		file.Close()
		s.logRoot.Remove(name)
		return installLogFile{}, err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		file.Close()
		s.logRoot.Remove(name)
		return installLogFile{}, err
	}
	logID := "log_" + hex.EncodeToString(random[:])
	now := time.Now().UTC().Format(time.RFC3339Nano)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tx, err := s.db.DB.BeginTx(ctx, nil)
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO logs(id,relative_path,source,resource_type,resource_id,file_identity_json,created_at,updated_at)
VALUES(?,?,'online-script-install','job',?,?,?,?)`, logID, name, job.ID, identity, now, now)
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, "UPDATE jobs SET log_id=? WHERE id=? AND principal=? AND kind=?", logID, job.ID, job.Principal, InstallKind)
	}
	if err == nil {
		err = tx.Commit()
	} else if tx != nil {
		_ = tx.Rollback()
	}
	if err != nil {
		file.Close()
		s.logRoot.Remove(name)
		return installLogFile{}, err
	}
	return installLogFile{file: file}, nil
}

func (s *Service) TailInstallLog(ctx context.Context, principal, jobID string, lines int) (InstallLog, error) {
	if _, err := operations.Digest(principal, operations.Intent{Kind: InstallKind, ResourceType: "online_script"}); err != nil || !validJobID(jobID) || lines < 1 || lines > maxInstallLogLines {
		return InstallLog{}, ErrInvalid
	}
	if s.logRoot == nil {
		return InstallLog{}, operations.ErrNotFound
	}
	var result InstallLog
	var filename, identity string
	err := s.db.DB.QueryRowContext(ctx, `SELECT j.status,l.relative_path,l.file_identity_json
FROM jobs j JOIN logs l ON l.id=j.log_id
WHERE j.id=? AND j.principal=? AND j.kind=? AND l.source='online-script-install' AND l.resource_type='job' AND l.resource_id=j.id`, jobID, principal, InstallKind).
		Scan(&result.Status, &filename, &identity)
	if errors.Is(err, sql.ErrNoRows) {
		return InstallLog{}, operations.ErrNotFound
	}
	if err != nil {
		return InstallLog{}, err
	}
	if filename != "online-install-"+jobID+".log" || !json.Valid([]byte(identity)) {
		return InstallLog{}, operations.ErrCorrupt
	}
	file, err := s.logRoot.OpenFile(filename, os.O_RDONLY, 0)
	if err != nil {
		return InstallLog{}, runner.ErrLog
	}
	defer file.Close()
	actual, err := runner.LogIdentity(file)
	if err != nil || actual != identity {
		return InstallLog{}, runner.ErrLog
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return InstallLog{}, runner.ErrLog
	}
	start := info.Size() - maxInstallLogBytes
	if start < 0 {
		start = 0
	}
	result.Truncated = start > 0
	if _, err := file.Seek(start, io.SeekStart); err != nil {
		return InstallLog{}, runner.ErrLog
	}
	content, err := io.ReadAll(io.LimitReader(file, maxInstallLogBytes+1))
	if err != nil || len(content) > maxInstallLogBytes {
		return InstallLog{}, runner.ErrLog
	}
	if result.Truncated {
		if newline := bytesIndexByte(content, '\n'); newline >= 0 {
			content = content[newline+1:]
		}
	}
	if count := strings.Count(string(content), "\n"); count > lines {
		remaining := lines
		cut := len(content)
		for index := len(content) - 1; index >= 0; index-- {
			if content[index] == '\n' {
				remaining--
				if remaining == 0 {
					cut = index + 1
					break
				}
			}
		}
		content = content[cut:]
		result.Truncated = true
	}
	result.JobID = jobID
	result.Text = strings.ToValidUTF8(string(content), "�")
	return result, nil
}

func bytesIndexByte(value []byte, target byte) int {
	for index, current := range value {
		if current == target {
			return index
		}
	}
	return -1
}

func (s *Service) downloadRaw(ctx context.Context, input installInput, parent *os.Root, name, jobID string, log *os.File, progress jobs.Progress) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, input.Link, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/octet-stream, text/plain;q=0.9, */*;q=0.1")
	request.Header.Set("User-Agent", "FLS-Go/online-script-install")
	dlClient := *s.installClient
	if s.proxyMgr != nil {
		if prefix, gerr := s.proxyMgr.GitPrefix(ctx, "online_scripts"); gerr == nil && prefix != "" {
			if strings.HasPrefix(input.Link, "https://github.com/") {
				if req2, e2 := http.NewRequestWithContext(ctx, http.MethodGet, prefix+input.Link, nil); e2 == nil {
					req2.Header.Set("Accept", "application/octet-stream, text/plain;q=0.9, */*;q=0.1")
					req2.Header.Set("User-Agent", "FLS-Go/online-script-install")
					request = req2
				}
			}
		}
		if pc, perr := s.proxyMgr.HTTPClient(ctx, "online_scripts", 60*time.Second); perr == nil && pc != nil && pc.Transport != nil {
			dlClient.Transport = pc.Transport
		}
	}
	response, err := dlClient.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 || response.ContentLength > maxInstallDownload {
		return errors.New("download response rejected")
	}
	if err := progressJSON(progress, map[string]any{"phase": "downloading", "completed": 0, "total": 1}); err != nil {
		return err
	}
	temp := ".online-install-" + jobID + ".part"
	file, err := parent.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer parent.Remove(temp)
	count, copyErr := io.Copy(file, io.LimitReader(response.Body, maxInstallDownload+1))
	if copyErr == nil && count > maxInstallDownload {
		copyErr = errors.New("script download exceeds the size limit")
	}
	if copyErr == nil && strings.EqualFold(path.Ext(name), ".sh") {
		copyErr = file.Chmod(0700)
	}
	if copyErr == nil {
		copyErr = file.Sync()
	}
	closeErr := file.Close()
	if err := errors.Join(copyErr, closeErr); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := progressJSON(progress, map[string]any{"phase": "publishing", "completed": 0, "total": 1}); err != nil {
		return err
	}
	if err := publishInstall(parent, temp, name); err != nil {
		return err
	}
	if err := platform.SyncDirectory(parent); err != nil {
		return errors.Join(ErrInstallPublished, err)
	}
	_, _ = fmt.Fprintf(log, "Downloaded %d bytes to %s\n", count, input.LinkName)
	return nil
}

func (s *Service) cloneRepo(ctx context.Context, input installInput, jobID string, log *os.File) (*repoInstallTarget, error) {
	parent, target, err := s.openInstallParent(input.LinkName, false)
	if err != nil {
		return nil, err
	}
	if _, err := parent.Lstat(target); err == nil {
		parent.Close()
		return nil, ErrInstallTarget
	} else if !errors.Is(err, os.ErrNotExist) {
		parent.Close()
		return nil, err
	}
	stageName := ".fls-repo-online-install-" + jobID
	if err := parent.Mkdir(stageName, 0700); err != nil {
		parent.Close()
		return nil, err
	}
	before, err := parent.Lstat(stageName)
	if err != nil || !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		parent.Close()
		return nil, errors.Join(os.ErrInvalid, err)
	}
	stage, err := parent.OpenRoot(stageName)
	if err != nil {
		parent.Close()
		return nil, err
	}
	after, err := stage.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		stage.Close()
		parent.Close()
		return nil, errors.Join(os.ErrInvalid, err)
	}
	parentPath := path.Dir(input.LinkName)
	workingDir := filepath.Join(s.runtimeRoot, "scripts")
	if parentPath != "." {
		workingDir = filepath.Join(workingDir, filepath.FromSlash(parentPath))
	}
	workingDir = filepath.Join(workingDir, stageName)
	repo := &repoInstallTarget{parent: parent, stage: stage, stageName: stageName, targetName: target, workingDir: workingDir}
	git, err := exec.LookPath("git")
	if err != nil {
		return repo, err
	}
	if err := ctx.Err(); err != nil {
		return repo, err
	}
	link := input.Link
	env := s.installEnvWithProxy(ctx)
	if s.proxyMgr != nil {
		if prefix, gerr := s.proxyMgr.GitPrefix(ctx, "online_scripts"); gerr == nil && prefix != "" {
			if strings.HasPrefix(link, "https://github.com/") {
				link = prefix + link
			}
		}
	}
	_, err = runManaged(ctx, []string{git, "clone", "--", link, workingDir}, s.scriptsRootPath(), env, log)
	return repo, err
}

func (s *Service) runInstallCommand(ctx context.Context, input installInput, repo *repoInstallTarget, log *os.File) (platform.ProcessExit, error) {
	command := []string{}
	if runtime.GOOS == "windows" {
		shell, err := exec.LookPath("cmd.exe")
		if err != nil {
			return platform.ProcessExit{}, err
		}
		command = []string{shell, "/d", "/s", "/c", input.Command}
	} else {
		shell, err := exec.LookPath("sh")
		if err != nil {
			return platform.ProcessExit{}, err
		}
		command = []string{shell, "-c", input.Command}
	}
	workingDir := s.scriptsRootPath()
	if repo != nil {
		workingDir = repo.workingDir
	} else if parent := path.Dir(input.LinkName); parent != "." {
		workingDir = filepath.Join(workingDir, filepath.FromSlash(parent))
	}
	return runManaged(ctx, command, workingDir, s.installEnvWithProxy(ctx), log)
}

func (s *Service) scriptsRootPath() string { return filepath.Join(s.runtimeRoot, "scripts") }

func runManaged(ctx context.Context, args []string, workingDir string, environment []string, output *os.File) (platform.ProcessExit, error) {
	reader, writer, err := os.Pipe()
	if err != nil {
		return platform.ProcessExit{}, err
	}
	process, err := platform.StartManagedProcess(platform.ProcessSpec{Args: args, WorkingDir: workingDir, Env: environment, Output: writer})
	_ = writer.Close()
	if err != nil {
		_ = reader.Close()
		return platform.ProcessExit{}, err
	}
	outputDone := make(chan error, 1)
	go func() {
		outputDone <- captureInstallOutput(reader, output)
	}()
	timeout := time.NewTimer(30 * time.Minute)
	defer timeout.Stop()
	done := make(chan struct {
		exit platform.ProcessExit
		err  error
	}, 1)
	go func() {
		exit, err := process.Wait(context.Background())
		done <- struct {
			exit platform.ProcessExit
			err  error
		}{exit, err}
	}()
	select {
	case result := <-done:
		if !result.exit.TreeReleased {
			_ = reader.Close()
		}
		outputErr := <-outputDone
		if result.err != nil || !result.exit.TreeReleased || result.exit.ReturnCode == nil || *result.exit.ReturnCode != 0 {
			return result.exit, errors.Join(result.err, outputErr, errors.New("managed process failed"))
		}
		if outputErr != nil {
			return result.exit, outputErr
		}
		return result.exit, nil
	case <-ctx.Done():
		if err := process.Interrupt(time.Second); err != nil {
			_ = process.Terminate()
		}
		result := <-done
		if !result.exit.TreeReleased {
			_ = reader.Close()
		}
		if outputErr := <-outputDone; outputErr != nil {
			return result.exit, errors.Join(ctx.Err(), outputErr)
		}
		return result.exit, ctx.Err()
	case <-timeout.C:
		if err := process.Interrupt(time.Second); err != nil {
			_ = process.Terminate()
		}
		result := <-done
		if !result.exit.TreeReleased {
			_ = reader.Close()
		}
		if outputErr := <-outputDone; outputErr != nil {
			return result.exit, errors.Join(ErrInstallTimeout, outputErr)
		}
		return result.exit, ErrInstallTimeout
	}
}

func captureInstallOutput(reader *os.File, output *os.File) error {
	defer reader.Close()
	info, err := output.Stat()
	if err != nil {
		return err
	}
	writer := &installOutputWriter{file: output, remaining: maxInstallLogBytes - info.Size()}
	_, copyErr := io.Copy(writer, reader)
	return errors.Join(copyErr, writer.err)
}

type installOutputWriter struct {
	file      *os.File
	remaining int64
	err       error
	truncated bool
}

func (w *installOutputWriter) Write(value []byte) (int, error) {
	if w.err != nil {
		return len(value), nil
	}
	writeSize := len(value)
	if w.remaining <= 0 {
		writeSize = 0
	} else if int64(writeSize) > w.remaining {
		writeSize = int(w.remaining)
	}
	if writeSize > 0 {
		written, err := w.file.Write(value[:writeSize])
		w.remaining -= int64(written)
		if err != nil {
			w.err = err
			return len(value), nil
		}
		if written != writeSize {
			w.err = io.ErrShortWrite
			return len(value), nil
		}
	}
	if writeSize < len(value) && !w.truncated {
		w.truncated = true
		_, w.err = io.WriteString(w.file, "\n[fls-go] process output truncated at the install log limit\n")
	}
	return len(value), nil
}

func installEnvironment() []string {
	allowed := map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "TMPDIR": true, "TMP": true, "TEMP": true, "LANG": true, "LC_ALL": true, "SYSTEMROOT": true, "WINDIR": true, "PATHEXT": true, "COMSPEC": true}
	values := make([]string, 0, len(allowed))
	for _, entry := range os.Environ() {
		key, _, found := strings.Cut(entry, "=")
		if found && allowed[strings.ToUpper(key)] {
			values = append(values, entry)
		}
	}
	return values
}

func (s *Service) openInstallParent(target string, create bool) (*os.Root, string, error) {
	if !files.ValidPath(target) {
		return nil, "", ErrInvalid
	}
	parts := strings.Split(path.Dir(target), "/")
	if len(parts) == 1 && parts[0] == "." {
		parts = nil
	}
	current, err := s.scriptsRoot.OpenRoot(".")
	if err != nil {
		return nil, "", err
	}
	for _, part := range parts {
		info, err := current.Lstat(part)
		if errors.Is(err, os.ErrNotExist) && create {
			if err := current.Mkdir(part, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				current.Close()
				return nil, "", err
			}
			info, err = current.Lstat(part)
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			current.Close()
			return nil, "", errors.Join(os.ErrInvalid, err)
		}
		next, err := current.OpenRoot(part)
		current.Close()
		if err != nil {
			return nil, "", err
		}
		current = next
	}
	return current, path.Base(target), nil
}

func validJobID(value string) bool {
	return len(value) == len("job_")+32 && strings.HasPrefix(value, "job_") && validHex(value[len("job_"):])
}

func validHex(value string) bool {
	for _, character := range value {
		if !(character >= '0' && character <= '9' || character >= 'a' && character <= 'f') {
			return false
		}
	}
	return true
}

func (s *Service) SetProxyManager(m *serviceproxy.Manager) {
	s.proxyMgr = m
}

func (s *Service) installEnvWithProxy(ctx context.Context) []string {
	env := installEnvironment()
	if s.proxyMgr == nil {
		return env
	}
	pc, perr := s.proxyMgr.HTTPClient(ctx, "online_scripts", 60*time.Second)
	if perr != nil || pc == nil || pc.Transport == nil {
		return env
	}
	tr, ok := pc.Transport.(*http.Transport)
	if !ok || tr.Proxy == nil {
		return env
	}
	req, rerr := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if rerr != nil {
		return env
	}
	pu, perr2 := tr.Proxy(req)
	if perr2 != nil || pu == nil {
		return env
	}
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "all_proxy"} {
		env = setEnvValue(env, k, pu.String())
	}
	return env
}

func setEnvValue(env []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, prefix) {
			out = append(out, kv)
		}
	}
	return append(out, prefix+val)
}
