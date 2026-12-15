package files

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"fls-go/internal/jobs"
	"fls-go/internal/operations"
	"fls-go/internal/platform"
	"fls-go/internal/proxies"
	"fls-go/internal/store"
)

const (
	RepoKind        = "scripts.repo_pull"
	maxRepoURL      = 2048
	maxRepoRef      = 255
	maxRepoEntries  = 10000
	maxRepoBytes    = 512 << 20
	repoStagePrefix = ".fls-repo-"
	repoCloneDir    = "repo"
	repoProcessWait = 15 * time.Minute
	repoHeadWait    = 10 * time.Second
)

var repoRefPart = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,254}$`)
var repoProgressPart = regexp.MustCompile(`(?:remote: )?(?:Counting|Compressing|Receiving|Resolving|Writing) (?:objects|deltas):[^%\r\n]*([0-9]{1,3})%`)
var repoProxyID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,200}$`)
var repoStagePart = regexp.MustCompile(`^\.fls-repo-[0-9a-f]{32}\.tmp$`)

var (
	ErrRepoInvalid = errors.New("invalid repository pull request")
	ErrRepoTarget  = errors.New("repository target already exists")
	ErrRepoStale   = errors.New("repository target changed")
	ErrRepoUnknown = errors.New("repository result cannot be proven")
)

// RepoInput intentionally contains no repository URL. URLs are kept only in
// the process-local source map; a restart therefore cannot silently clone it.
type RepoInput struct {
	Path          string `json:"path"`
	Ref           string `json:"ref"`
	ProxyID       string `json:"proxy_id"`
	ProxyRevision int64  `json:"proxy_revision"`
	SourceHost    string `json:"source_host"`
	SourceSHA256  string `json:"source_sha256"`
	StageName     string `json:"stage_name"`
	ParentID      string `json:"parent_identity"`
}

type RepoResult struct {
	Path       string `json:"path"`
	SourceHost string `json:"source_host"`
	Ref        string `json:"ref,omitempty"`
	Head       string `json:"head,omitempty"`
	Outcome    string `json:"outcome"`
}

type RepoService struct {
	db      *store.Store
	ops     *operations.Service
	files   *Service
	dataDir string
	mu      sync.Mutex
	sources map[string]string
}

func NewRepoService(database *store.Store, receipts *operations.Service, fileService *Service, dataDir string) (*RepoService, error) {
	if database == nil || receipts == nil || fileService == nil || dataDir == "" {
		return nil, operations.ErrInvalid
	}
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	return &RepoService{db: database, ops: receipts, files: fileService, dataDir: abs, sources: make(map[string]string)}, nil
}

func validateRepoURL(raw string) (string, string, string, error) {
	if len(raw) == 0 || len(raw) > maxRepoURL || strings.ContainsAny(raw, "\x00\r\n\t?#") {
		return "", "", "", ErrRepoInvalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" {
		return "", "", "", ErrRepoInvalid
	}
	if strings.ContainsAny(u.Host, "\\") {
		return "", "", "", ErrRepoInvalid
	}
	u.Scheme = strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Host)
	u.Host = host
	value := u.String()
	sum := sha256.Sum256([]byte(value))
	return value, host, hex.EncodeToString(sum[:]), nil
}

func validRepoRef(ref string) bool {
	if ref == "" {
		return true
	}
	if len(ref) > maxRepoRef || !repoRefPart.MatchString(ref) || strings.Contains(ref, "..") || strings.Contains(ref, "//") || strings.Contains(ref, "@{") || strings.HasSuffix(ref, ".") || strings.HasSuffix(ref, "/") || strings.Contains(ref, "/.") || strings.HasPrefix(ref, "-") {
		return false
	}
	for _, part := range strings.Split(ref, "/") {
		if strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	return true
}

func validRepoInput(input RepoInput) bool {
	return ValidPath(input.Path) && input.Path != "" && validRepoRef(input.Ref) && (input.ProxyID == "" || repoProxyID.MatchString(input.ProxyID)) && len(input.SourceHost) > 0 && len(input.SourceHost) <= 255 && validVersion(input.SourceSHA256) && validVersion(input.ParentID) && repoStagePart.MatchString(input.StageName)
}

func repoIntent(input RepoInput) operations.Intent {
	options, _ := json.Marshal(struct {
		Path       string `json:"path"`
		Ref        string `json:"ref"`
		ProxyID    string `json:"proxy_id"`
		SourceHost string `json:"source_host"`
		SourceHash string `json:"source_sha256"`
	}{input.Path, input.Ref, input.ProxyID, input.SourceHost, input.SourceSHA256})
	return operations.Intent{Kind: RepoKind, ResourceType: "script_directory", Options: options}
}

func (s *RepoService) Submit(ctx context.Context, queue *jobs.Service, request operations.Request, rawURL, target, ref, proxyID string) (jobs.Submission, error) {
	if queue == nil {
		return jobs.Submission{}, ErrRepoInvalid
	}
	value, host, digest, err := validateRepoURL(rawURL)
	if err != nil || !ValidPath(target) || target == "" || !validRepoRef(ref) || proxyID != "" && !repoProxyID.MatchString(proxyID) {
		return jobs.Submission{}, ErrRepoInvalid
	}
	input := RepoInput{Path: target, Ref: ref, ProxyID: proxyID, SourceHost: host, SourceSHA256: digest}
	request.Intent = repoIntent(input)
	var admittedID string
	result, err := queue.SubmitWithAdmission(ctx, request, func(ctx context.Context, tx *sql.Tx, jobID string) (json.RawMessage, *string, error) {
		parentID, exists, err := s.targetState(ctx, target)
		if err != nil {
			return nil, nil, err
		}
		if exists {
			return nil, nil, ErrRepoTarget
		}
		if err := pathCapacityManyTx(ctx, tx, []string{target}); err != nil {
			return nil, nil, err
		}
		proxyRevision, err := s.proxyRevision(ctx, tx, proxyID)
		if err != nil {
			return nil, nil, err
		}
		input.ParentID = parentID
		input.ProxyRevision = proxyRevision
		input.StageName = repoStageName(jobID)
		encoded, err := json.Marshal(input)
		if err != nil {
			return nil, nil, err
		}
		var operationID string
		if err := tx.QueryRowContext(ctx, `SELECT operation_id FROM operation_requests WHERE principal=? AND request_id=?`, request.Principal, request.RequestID).Scan(&operationID); err != nil {
			return nil, nil, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO script_repo_pulls(operation_id,principal,path,source_host,source_sha256,ref,proxy_id,stage_name,parent_identity,phase)
VALUES(?,?,?,?,?,?,?,?,?,'reserved')`, operationID, request.Principal, input.Path, input.SourceHost, input.SourceSHA256, input.Ref, input.ProxyID, input.StageName, input.ParentID)
		if err != nil {
			return nil, nil, err
		}
		admittedID = jobID
		s.mu.Lock()
		s.sources[jobID] = value
		s.mu.Unlock()
		return encoded, nil, nil
	})
	if err != nil {
		s.forgetSource(admittedID)
		return jobs.Submission{}, err
	}
	return result, nil
}

func (s *RepoService) source(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sources[id]
}

func (s *RepoService) forgetSource(id string) {
	s.mu.Lock()
	delete(s.sources, id)
	s.mu.Unlock()
}

func (s *RepoService) proxyRevision(ctx context.Context, tx *sql.Tx, id string) (int64, error) {
	if id == "" {
		return 0, nil
	}
	var revision int64
	var enabled bool
	if err := tx.QueryRowContext(ctx, "SELECT revision,enabled FROM proxies WHERE id=?", id).Scan(&revision, &enabled); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, operations.ErrNotFound
		}
		return 0, err
	}
	if !enabled {
		return 0, proxies.ErrDisabled
	}
	if revision < 1 {
		return 0, operations.ErrCorrupt
	}
	return revision, nil
}

func (s *RepoService) targetState(ctx context.Context, name string) (string, bool, error) {
	parent, err := s.files.importParent(name, false)
	if err != nil {
		return "", false, err
	}
	defer parent.Close()
	id, err := rootIdentity(parent)
	if err != nil {
		return "", false, err
	}
	info, err := parent.Lstat(path.Base(name))
	if errors.Is(err, os.ErrNotExist) {
		return id, false, nil
	}
	if err != nil {
		return "", false, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", true, ErrRepoTarget
	}
	return id, true, nil
}

func repoStageName(jobID string) string {
	return repoStagePrefix + strings.TrimPrefix(jobID, "job_") + ".tmp"
}

func (s *RepoService) stagePath(input RepoInput) string {
	parent := path.Dir(input.Path)
	if parent == "." {
		parent = ""
	}
	return filepath.Join(s.dataDir, "scripts", filepath.FromSlash(parent), input.StageName)
}

func (s *RepoService) targetPath(input RepoInput) string {
	return filepath.Join(s.dataDir, "scripts", filepath.FromSlash(input.Path))
}

func (s *RepoService) parentPath(input RepoInput) string {
	parent := path.Dir(input.Path)
	if parent == "." {
		parent = ""
	}
	return filepath.Join(s.dataDir, "scripts", filepath.FromSlash(parent))
}

func (s *RepoService) openRoots(input RepoInput) (*os.Root, *os.Root, error) {
	parent, err := s.files.importParent(input.Path, false)
	if err != nil {
		return nil, nil, err
	}
	parentID, err := rootIdentity(parent)
	if err != nil || parentID != input.ParentID {
		parent.Close()
		return nil, nil, errors.Join(ErrRepoStale, err)
	}
	stage, err := parent.OpenRoot(input.StageName)
	if err != nil {
		parent.Close()
		return nil, nil, err
	}
	stageID, err := rootIdentity(stage)
	if err != nil {
		parent.Close()
		stage.Close()
		return nil, nil, err
	}
	if stageID == "" {
		parent.Close()
		stage.Close()
		return nil, nil, ErrRepoUnknown
	}
	return parent, stage, nil
}

func repoEnv(ctx context.Context, db *store.Store, proxyID string, expected int64) ([]string, error) {
	values := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok && key != "" {
			values[key] = value
		}
	}
	tx, err := db.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if proxyID != "" {
		var revision int64
		if err := tx.QueryRowContext(ctx, "SELECT revision FROM proxies WHERE id=? AND enabled=1", proxyID).Scan(&revision); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil, proxies.ErrDisabled
			}
			return nil, err
		}
		if revision != expected {
			return nil, proxies.ErrStale
		}
		if err := proxies.Inject(ctx, tx, db, proxyID, values); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	values["GIT_TERMINAL_PROMPT"] = "0"
	values["GIT_ASKPASS"] = ""
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	result := make([]string, 0, len(keys))
	for _, key := range keys {
		result = append(result, key+"="+values[key])
	}
	return result, nil
}

func (s *RepoService) Handler(ctx context.Context, job jobs.Job, progress jobs.Progress) (change operations.Change, err error) {
	defer s.forgetSource(job.ID)
	var input RepoInput
	decoder := json.NewDecoder(strings.NewReader(string(job.Input)))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF || !validRepoInput(input) {
		return operations.Change{State: "failed", Code: "invalid_input", Message: "Repository input is invalid"}, nil
	}
	urlValue := s.source(job.ID)
	if urlValue == "" {
		return operations.Change{State: "unknown", Code: "source_unavailable", Message: "Repository source is unavailable after restart"}, nil
	}
	parent, err := s.files.importParent(input.Path, false)
	if err != nil {
		return s.failRepoWithoutStage(ctx, job, input, repoCode(err), "Repository target parent is unavailable")
	}
	defer parent.Close()
	parentID, err := rootIdentity(parent)
	if err != nil || parentID != input.ParentID {
		return s.failRepoWithoutStage(ctx, job, input, "path_changed", "Repository target parent changed")
	}
	if info, statErr := parent.Lstat(path.Base(input.Path)); statErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return s.failRepoWithoutStage(ctx, job, input, "target_exists", "Repository target already exists")
		}
		return s.failRepoWithoutStage(ctx, job, input, "target_exists", "Repository target already exists")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return s.failRepoWithoutStage(ctx, job, input, repoCode(statErr), "Repository target cannot be inspected")
	}
	if err := parent.Mkdir(input.StageName, 0700); err != nil {
		return s.failRepoWithoutStage(ctx, job, input, repoCode(err), "Repository staging directory cannot be created")
	}
	stage, err := parent.OpenRoot(input.StageName)
	if err != nil {
		_ = parent.Remove(input.StageName)
		return operations.Change{State: "unknown", Code: "stage_unknown", Message: "Repository staging evidence is unavailable"}, nil
	}
	stageID, err := rootIdentity(stage)
	stage.Close()
	if err != nil {
		_ = parent.Remove(input.StageName)
		return operations.Change{State: "unknown", Code: "stage_unknown", Message: "Repository staging evidence is unavailable"}, nil
	}
	if err := s.updateRow(ctx, job, input, "cloning", "", stageID, "", "", ""); err != nil {
		return operations.Change{State: "unknown", Code: "ledger_unavailable", Message: "Repository ledger cannot be updated"}, nil
	}
	if progress != nil {
		if err := progress(repoProgress("connecting", input.Path, 0)); err != nil && ctx.Err() == nil {
			return operations.Change{State: "unknown", Code: "progress_unknown", Message: "Repository progress cannot be persisted"}, nil
		}
	}
	env, err := repoEnv(ctx, s.db, input.ProxyID, input.ProxyRevision)
	if err != nil {
		return s.failRepo(ctx, job, input, parent, stageID, "proxy_changed", err)
	}
	command, err := repoCommand(urlValue, s.stagePath(input)+string(filepath.Separator)+repoCloneDir, input.Ref)
	if err != nil {
		return s.failRepo(ctx, job, input, parent, stageID, "git_unavailable", err)
	}
	cloneCtx, cancelClone := context.WithTimeout(ctx, repoProcessWait)
	err = runRepoGit(cloneCtx, command, s.stagePath(input), env, func(percent int) {
		if progress != nil {
			_ = progress(repoProgressPercent("cloning", input.Path, percent))
		}
	})
	if cloneCtx.Err() != nil {
		err = cloneCtx.Err()
	}
	cancelClone()
	if err != nil {
		if errors.Is(err, ErrRepoUnknown) {
			return operations.Change{State: "unknown", Code: "process_unknown", Message: "Repository clone process release cannot be proven"}, nil
		}
		code := "clone_failed"
		if errors.Is(err, context.Canceled) {
			code = "cancelled"
		} else if errors.Is(err, context.DeadlineExceeded) {
			code = "clone_timeout"
		}
		return s.failRepo(ctx, job, input, parent, stageID, code, err)
	}
	if ctx.Err() != nil {
		return s.failRepo(ctx, job, input, parent, stageID, "cancelled", ctx.Err())
	}
	if err := validateRepoTree(filepath.Join(s.stagePath(input), repoCloneDir)); err != nil {
		return s.failRepo(ctx, job, input, parent, stageID, repoCode(err), err)
	}
	head, err := repoHead(ctx, filepath.Join(s.stagePath(input), repoCloneDir), env)
	if err != nil {
		return s.failRepo(ctx, job, input, parent, stageID, "head_unavailable", err)
	}
	if err := s.updateRow(ctx, job, input, "publishing", "", stageID, "", head, ""); err != nil {
		return operations.Change{State: "unknown", Code: "ledger_unavailable", Message: "Repository ledger cannot be updated"}, nil
	}
	if progress != nil {
		if err := progress(repoProgress("publishing", input.Path, 1)); err != nil && ctx.Err() == nil {
			return operations.Change{State: "unknown", Code: "progress_unknown", Message: "Repository progress cannot be persisted"}, nil
		}
	}
	targetID, err := s.publishRepo(ctx, job, input, parent, stageID, head, env)
	if err != nil {
		return operations.Change{State: "unknown", Code: "publish_unknown", Message: "Repository publication cannot be proven"}, nil
	}
	if err := s.updateRow(ctx, job, input, "terminal", "", stageID, targetID, head, UpdateApplied); err != nil {
		return operations.Change{State: "unknown", Code: "ledger_unavailable", Message: "Repository result cannot be committed"}, nil
	}
	result, _ := json.Marshal(RepoResult{Path: input.Path, SourceHost: input.SourceHost, Ref: input.Ref, Head: head, Outcome: UpdateApplied})
	if progress != nil {
		_ = progress(repoProgress("complete", input.Path, 1))
	}
	return operations.Change{State: "succeeded", Result: result}, nil
}

func repoProgress(phase, path string, completed int) json.RawMessage {
	value, _ := json.Marshal(map[string]any{"phase": phase, "path": path, "completed": completed, "total": 1})
	return value
}

func repoProgressPercent(phase, path string, percent int) json.RawMessage {
	value, _ := json.Marshal(map[string]any{"phase": phase, "path": path, "completed": 0, "total": 1, "percent": percent})
	return value
}

func repoChange(input RepoInput, state, code, message, head string) (operations.Change, error) {
	result, _ := json.Marshal(RepoResult{Path: input.Path, SourceHost: input.SourceHost, Ref: input.Ref, Head: head, Outcome: UpdateNotApplied})
	return operations.Change{State: state, Code: code, Message: message, Result: result}, nil
}

func (s *RepoService) failRepoWithoutStage(ctx context.Context, job jobs.Job, input RepoInput, code, message string) (operations.Change, error) {
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.updateRow(durable, job, input, "terminal", "", "", "", "", code); err != nil {
		return operations.Change{State: "unknown", Code: "ledger_unavailable", Message: "Repository result cannot be committed"}, nil
	}
	return repoChange(input, "failed", code, message, "")
}

func repoCode(err error) string {
	switch {
	case errors.Is(err, ErrRepoTarget), errors.Is(err, os.ErrExist):
		return "target_exists"
	case errors.Is(err, ErrRepoStale):
		return "path_changed"
	case errors.Is(err, proxies.ErrDisabled), errors.Is(err, proxies.ErrStale):
		return "proxy_changed"
	case errors.Is(err, ErrTooLarge):
		return "too_large"
	default:
		return "repo_failed"
	}
}

func (s *RepoService) failRepo(ctx context.Context, job jobs.Job, input RepoInput, parent *os.Root, stageID, code string, cause error) (operations.Change, error) {
	if errors.Is(cause, context.Canceled) {
		code = "cancelled"
	}
	if removeErr := removeOwnedRepoStage(parent, input.StageName, stageID); removeErr != nil {
		return operations.Change{State: "unknown", Code: "cleanup_pending", Message: "Repository staging cleanup is unresolved"}, nil
	}
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.updateRow(durable, job, input, "terminal", "", stageID, "", "", code); err != nil {
		return operations.Change{State: "unknown", Code: "ledger_unavailable", Message: "Repository result cannot be committed"}, nil
	}
	state := "failed"
	if code == "cancelled" {
		state = "cancelled"
	}
	return repoChange(input, state, code, "Repository pull did not publish a target", "")
}

func (s *RepoService) updateRow(ctx context.Context, job jobs.Job, input RepoInput, phase, parentID, stageID, targetID, head, outcomeOrCode string) error {
	outcome, code := "", ""
	if phase == "terminal" {
		if outcomeOrCode == UpdateApplied {
			outcome = UpdateApplied
		} else {
			outcome, code = UpdateNotApplied, outcomeOrCode
		}
	}
	result, err := s.db.DB.ExecContext(ctx, `UPDATE script_repo_pulls SET phase=?,
parent_identity=CASE WHEN ?<>'' THEN ? ELSE parent_identity END,
stage_identity=CASE WHEN ?<>'' THEN ? ELSE stage_identity END,
target_identity=CASE WHEN ?<>'' THEN ? ELSE target_identity END,
head=CASE WHEN ?<>'' THEN ? ELSE head END,
outcome=?,code=? WHERE operation_id=? AND principal=?`, phase, parentID, parentID, stageID, stageID, targetID, targetID, head, head, outcome, code, job.OperationID, job.Principal)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return operations.ErrCorrupt
	}
	return nil
}

func repoCommand(rawURL, target, ref string) ([]string, error) {
	git, err := exec.LookPath("git")
	if err != nil {
		return nil, err
	}
	args := []string{git, "clone", "--progress"}
	if ref != "" {
		args = append(args, "--branch", ref, "--single-branch")
	}
	return append(args, "--", rawURL, target), nil
}

func runRepoGit(ctx context.Context, args []string, cwd string, env []string, onProgress func(int)) error {
	if len(args) == 0 {
		return ErrRepoInvalid
	}
	output, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer output.Close()
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buffer := make([]byte, 32<<10)
		line := make([]byte, 0, 256)
		parseLine := func() {
			match := repoProgressPart.FindSubmatch(line)
			if len(match) == 2 && onProgress != nil {
				if percent, parseErr := strconv.Atoi(string(match[1])); parseErr == nil && percent <= 100 {
					onProgress(percent)
				}
			}
			line = line[:0]
		}
		for {
			n, readErr := reader.Read(buffer)
			for _, value := range buffer[:n] {
				if value == '\r' || value == '\n' {
					parseLine()
				} else if len(line) < 1024 {
					line = append(line, value)
				}
			}
			if readErr != nil {
				parseLine()
				return
			}
		}
	}()
	process, err := platform.StartManagedProcess(platform.ProcessSpec{Args: args, WorkingDir: cwd, Env: env, Output: output, ErrorOutput: writer})
	if err != nil {
		writer.Close()
		reader.Close()
		<-readDone
		return err
	}
	writer.Close()
	exit, waitErr := process.Wait(ctx)
	if ctx.Err() != nil {
		waitErr = errors.Join(waitErr, process.Terminate())
		exit, waitErr = process.Wait(context.Background())
	}
	if waitErr != nil && process.ReleasePending() {
		exit, waitErr = process.RetryRelease(context.Background())
	}
	reader.Close()
	<-readDone
	if waitErr != nil || !exit.TreeReleased || exit.ReturnCode == nil {
		return ErrRepoUnknown
	}
	if *exit.ReturnCode != 0 {
		return fmt.Errorf("git exited with status %d", *exit.ReturnCode)
	}
	return nil
}

func validateRepoTree(root string) error {
	count, varBytes := 0, int64(0)
	return filepath.WalkDir(root, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return ErrUnsafe
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return ErrUnsafe
		}
		count++
		if count > maxRepoEntries {
			return ErrTooLarge
		}
		varBytes += info.Size()
		if varBytes > maxRepoBytes {
			return ErrTooLarge
		}
		return nil
	})
}

func repoHead(ctx context.Context, root string, env []string) (string, error) {
	command, err := exec.LookPath("git")
	if err != nil {
		return "", err
	}
	check, cancel := context.WithTimeout(ctx, repoHeadWait)
	defer cancel()
	process := exec.CommandContext(check, command, "-C", root, "rev-parse", "HEAD")
	process.Env = env
	output, err := process.Output()
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(output))
	if len(value) != 40 && len(value) != 64 || strings.Trim(value, "0123456789abcdef") != "" {
		return "", ErrRepoUnknown
	}
	return value, nil
}

func removeOwnedRepoStage(parent *os.Root, name, expectedID string) error {
	stage, err := parent.OpenRoot(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	actualID, idErr := rootIdentity(stage)
	if idErr != nil || expectedID == "" || actualID != expectedID {
		stage.Close()
		return errors.Join(ErrRepoUnknown, idErr)
	}
	if err := removeRepoContents(stage); err != nil {
		stage.Close()
		return err
	}
	if err := stage.Close(); err != nil {
		return err
	}
	return parent.Remove(name)
}

func removeRepoContents(root *os.Root) error {
	directory, err := root.Open(".")
	if err != nil {
		return err
	}
	entries, readErr := directory.ReadDir(-1)
	closeErr := directory.Close()
	if err := errors.Join(readErr, closeErr); err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			child, err := root.OpenRoot(name)
			if err != nil {
				return err
			}
			actual, statErr := child.Stat(".")
			if statErr == nil && !os.SameFile(info, actual) {
				statErr = ErrRepoUnknown
			}
			if statErr == nil {
				statErr = removeRepoContents(child)
			}
			closeErr := child.Close()
			if err := errors.Join(statErr, closeErr); err != nil {
				return err
			}
		}
		if err := root.Remove(name); err != nil {
			return err
		}
	}
	return nil
}

func (s *RepoService) publishRepo(ctx context.Context, job jobs.Job, input RepoInput, parent *os.Root, stageID, head string, env []string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	parentID, exists, err := s.targetState(ctx, input.Path)
	if err != nil || exists || parentID != input.ParentID {
		return "", errors.Join(ErrRepoStale, err)
	}
	stage, err := parent.OpenRoot(input.StageName)
	if err != nil {
		return "", err
	}
	defer stage.Close()
	actualStageID, err := rootIdentity(stage)
	if err != nil || actualStageID != stageID {
		return "", errors.Join(ErrRepoUnknown, err)
	}
	repo, err := stage.OpenRoot(repoCloneDir)
	if err != nil {
		return "", err
	}
	repoID, err := rootIdentity(repo)
	if err != nil {
		repo.Close()
		return "", err
	}
	repo.Close()
	if err := s.updateRow(ctx, job, input, "publishing", "", stageID, repoID, head, ""); err != nil {
		return "", err
	}
	if err := publishRepoDirectory(parent, stage, s.parentPath(input), s.stagePath(input), path.Base(input.Path)); err != nil {
		return "", err
	}
	actualParent, err := s.files.importParent(input.Path, false)
	if err != nil {
		return "", err
	}
	defer actualParent.Close()
	target, err := actualParent.OpenRoot(path.Base(input.Path))
	if err != nil {
		return "", err
	}
	defer target.Close()
	identity, err := rootIdentity(target)
	if err != nil {
		return "", err
	}
	if identity != repoID {
		return "", ErrRepoUnknown
	}
	if actualHead, err := repoHead(ctx, s.targetPath(input), env); err != nil || actualHead != head {
		return "", errors.Join(ErrRepoUnknown, err)
	}
	if err := removeOwnedRepoStage(parent, input.StageName, stageID); err != nil {
		return "", err
	}
	return identity, nil
}

func (s *RepoService) Reconcile(ctx context.Context, tx *sql.Tx, job jobs.Job, action string) (operations.Change, error) {
	if action != "verify" && action != "confirm_applied" && action != "confirm_not_applied" {
		return operations.Change{}, operations.ErrInvalid
	}
	var input RepoInput
	var phase, outcome, code, stageID, targetID, expectedHead string
	if err := tx.QueryRowContext(ctx, `SELECT path,ref,proxy_id,source_host,source_sha256,stage_name,parent_identity,phase,outcome,code,stage_identity,target_identity,head
FROM script_repo_pulls WHERE operation_id=? AND principal=?`, job.OperationID, job.Principal).Scan(&input.Path, &input.Ref, &input.ProxyID, &input.SourceHost, &input.SourceSHA256, &input.StageName, &input.ParentID, &phase, &outcome, &code, &stageID, &targetID, &expectedHead); err != nil {
		return operations.Change{}, err
	}
	if !validRepoInput(input) {
		return operations.Change{}, operations.ErrCorrupt
	}
	verified, err := s.verifyRepo(ctx, input, stageID, targetID, expectedHead)
	if err != nil {
		return operations.Change{}, err
	}
	if action == "confirm_applied" && verified.outcome != UpdateApplied || action == "confirm_not_applied" && verified.outcome == UpdateApplied {
		return operations.Change{}, operations.ErrTransition
	}
	if verified.outcome == UpdateApplied {
		parent, err := s.files.importParent(input.Path, false)
		if err != nil {
			return operations.Change{}, errors.Join(ErrRepoUnknown, err)
		}
		cleanupErr := removeOwnedRepoStage(parent, input.StageName, stageID)
		closeErr := parent.Close()
		if err := errors.Join(cleanupErr, closeErr); err != nil {
			return operations.Change{}, errors.Join(ErrRepoUnknown, err)
		}
	}
	if verified.outcome == UpdateApplied && phase != "terminal" {
		_, err = tx.ExecContext(ctx, `UPDATE script_repo_pulls SET phase='terminal',outcome='applied',code='',target_identity=?,head=? WHERE operation_id=? AND principal=?`, verified.targetID, verified.head, job.OperationID, job.Principal)
	} else if verified.outcome == UpdateNotApplied && phase != "terminal" {
		_, err = tx.ExecContext(ctx, `UPDATE script_repo_pulls SET phase='terminal',outcome='not_applied',code='not_applied' WHERE operation_id=? AND principal=?`, job.OperationID, job.Principal)
	}
	if err != nil {
		return operations.Change{}, err
	}
	result, _ := json.Marshal(RepoResult{Path: input.Path, SourceHost: input.SourceHost, Ref: input.Ref, Head: verified.head, Outcome: verified.outcome})
	if verified.outcome == UpdateApplied {
		return operations.Change{State: "succeeded", Result: result}, nil
	}
	return operations.Change{State: "failed", Code: "not_applied", Message: "Repository target was not published", Result: result}, nil
}

type repoEvidence struct {
	outcome  string
	targetID string
	head     string
}

func (s *RepoService) verifyRepo(ctx context.Context, input RepoInput, expectedStageID, expectedTargetID, expectedHead string) (repoEvidence, error) {
	parent, err := s.files.importParent(input.Path, false)
	if err != nil {
		return repoEvidence{}, errors.Join(ErrRepoUnknown, err)
	}
	defer parent.Close()
	parentID, err := rootIdentity(parent)
	if err != nil || parentID != input.ParentID {
		return repoEvidence{}, ErrRepoUnknown
	}
	info, targetErr := parent.Lstat(path.Base(input.Path))
	stageInfo, stageErr := parent.Lstat(input.StageName)
	if targetErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return repoEvidence{}, ErrRepoUnknown
		}
		target, err := parent.OpenRoot(path.Base(input.Path))
		if err != nil {
			return repoEvidence{}, errors.Join(ErrRepoUnknown, err)
		}
		defer target.Close()
		targetID, err := rootIdentity(target)
		if err != nil {
			return repoEvidence{}, errors.Join(ErrRepoUnknown, err)
		}
		if expectedTargetID == "" || targetID != expectedTargetID {
			return repoEvidence{}, ErrRepoUnknown
		}
		if stageErr != nil && !errors.Is(stageErr, os.ErrNotExist) {
			return repoEvidence{}, errors.Join(ErrRepoUnknown, stageErr)
		}
		if stageErr == nil && (stageInfo.Mode()&os.ModeSymlink != 0 || !stageInfo.IsDir() || !repoStageIsEmpty(parent, input.StageName, expectedStageID)) {
			return repoEvidence{}, ErrRepoUnknown
		}
		head, err := repoHead(ctx, s.targetPath(input), nil)
		if err != nil {
			return repoEvidence{}, errors.Join(ErrRepoUnknown, err)
		}
		if expectedHead == "" || head != expectedHead {
			return repoEvidence{}, ErrRepoUnknown
		}
		return repoEvidence{outcome: UpdateApplied, targetID: targetID, head: head}, nil
	}
	if !errors.Is(targetErr, os.ErrNotExist) {
		return repoEvidence{}, errors.Join(ErrRepoUnknown, targetErr)
	}
	if errors.Is(stageErr, os.ErrNotExist) {
		if expectedTargetID != "" || expectedHead != "" {
			return repoEvidence{}, ErrRepoUnknown
		}
		return repoEvidence{outcome: UpdateNotApplied}, nil
	}
	if stageErr != nil || stageInfo.Mode()&os.ModeSymlink != 0 || !stageInfo.IsDir() {
		return repoEvidence{}, ErrRepoUnknown
	}
	stage, err := parent.OpenRoot(input.StageName)
	if err != nil {
		return repoEvidence{}, errors.Join(ErrRepoUnknown, err)
	}
	defer stage.Close()
	stageID, err := rootIdentity(stage)
	if err != nil || stageID == "" || expectedStageID == "" || stageID != expectedStageID {
		return repoEvidence{}, ErrRepoUnknown
	}
	// An unpublished staged tree may be incomplete or contain foreign files.
	// Keep it and require maintenance rather than guessing that it is safe.
	return repoEvidence{}, ErrRepoUnknown
}

func repoStageIsEmpty(parent *os.Root, name, expectedID string) bool {
	stage, err := parent.OpenRoot(name)
	if err != nil {
		return false
	}
	defer stage.Close()
	identity, err := rootIdentity(stage)
	if err != nil || expectedID == "" || identity != expectedID {
		return false
	}
	directory, err := stage.Open(".")
	if err != nil {
		return false
	}
	items, readErr := directory.ReadDir(1)
	closeErr := directory.Close()
	return errors.Join(readErr, closeErr) == nil && len(items) == 0 || errors.Is(readErr, io.EOF) && closeErr == nil
}
