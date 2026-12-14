package files

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"path"
	"runtime"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

const updateDirectory = ".fls-write"

const (
	UpdateApplied    = "applied"
	UpdateNotApplied = "not_applied"
)

// The caller persists this record with its original operation before Publish,
// blocks unresolved paths, and commits the outcome before removing evidence.
type UpdateRecord struct {
	Path           string `json:"path"`
	Temporary      string `json:"temporary"`
	BeforeVersion  string `json:"before_version"`
	AfterVersion   string `json:"after_version"`
	ParentIdentity string `json:"parent_identity"`
	StageIdentity  string `json:"stage_identity"`
	BeforeIdentity string `json:"before_identity"`
	AfterIdentity  string `json:"after_identity"`
	ContentSHA256  string `json:"content_sha256"`
	Protocol       string `json:"protocol,omitempty"`
}

type Update struct {
	mu                         sync.Mutex
	service                    *Service
	parent, stage              *os.Root
	record                     UpdateRecord
	before                     []identity
	end                        func()
	published, cleaned, closed bool
	closeErr                   error
}

func (u *Update) Record() UpdateRecord { return u.record }

func (s *Service) beginUpdate(ctx context.Context, name string) (func(), error) {
	s.mu.RLock()
	if s.closed {
		s.mu.RUnlock()
		return nil, ErrClosed
	}
	if err := ctx.Err(); err != nil {
		s.mu.RUnlock()
		return nil, err
	}
	s.updateMu.Lock()
	occupied := false
	for existing := range s.updates {
		occupied = occupied || PathsOverlap(existing, name)
	}
	if occupied || len(s.updates) >= MaxUpdates {
		s.updateMu.Unlock()
		s.mu.RUnlock()
		return nil, ErrBusy
	}
	s.updates[name] = true
	s.updateMu.Unlock()
	return func() {
		s.updateMu.Lock()
		delete(s.updates, name)
		s.updateMu.Unlock()
		s.mu.RUnlock()
	}, nil
}

func textContent(content string) bool {
	return utf8.ValidString(content) && !strings.ContainsFunc(content, func(r rune) bool {
		return unicode.IsControl(r) && r != '\t' && r != '\r' && r != '\n'
	})
}

func privateUpdateRoot(parent *os.Root, create bool) (*os.Root, error) {
	created := false
	if create {
		if err := parent.Mkdir(updateDirectory, 0700); err == nil {
			created = true
		} else if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	before, err := parent.Lstat(updateDirectory)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() || before.Mode()&os.ModeSymlink != 0 {
		return nil, ErrUnsafe
	}
	root, err := parent.OpenRoot(updateDirectory)
	if err != nil {
		return nil, err
	}
	actual, err := root.Stat(".")
	current, pathErr := parent.Lstat(updateDirectory)
	if err != nil || pathErr != nil || current.Mode()&os.ModeSymlink != 0 || !os.SameFile(before, actual) || !os.SameFile(actual, current) {
		root.Close()
		return nil, errors.Join(ErrUnsafe, err, pathErr)
	}
	if err := secureUpdateDirectory(root, created); err != nil {
		root.Close()
		return nil, err
	}
	return root, nil
}

func rootIdentity(root *os.Root) (string, error) {
	file, err := root.Open(".")
	if err != nil {
		return "", err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return "", err
	}
	return fileIdentity(file, info)
}

func readPinned(ctx context.Context, root *os.Root, name, logical string) (Snapshot, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return Snapshot{}, err
	}
	if !before.Mode().IsRegular() {
		return Snapshot{}, ErrUnsafe
	}
	file, err := openRead(root, name)
	if err != nil {
		return Snapshot{}, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !sameMetadata(before, actual) {
		return Snapshot{}, errors.Join(ErrStale, err)
	}
	result, err := readHandle(ctx, file, actual, logical, MaxContent, nil)
	if err != nil {
		return Snapshot{}, err
	}
	current, err := root.Lstat(name)
	if err != nil || !sameMetadata(actual, current) {
		return Snapshot{}, errors.Join(ErrStale, err)
	}
	return result, nil
}

// PrepareUpdate only writes a hidden private staging file; the original is intact.
func (s *Service) PrepareUpdate(ctx context.Context, name, content, expectedVersion string) (*Update, error) {
	return s.prepareUpdate(ctx, name, content, expectedVersion, "")
}

func validTemporary(name string) bool {
	return strings.HasSuffix(name, ".tmp") && validVersion(strings.TrimSuffix(name, ".tmp"))
}

func newTemporary() (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(random[:]) + ".tmp", nil
}

func validateUpdateInput(name, content, version string) error {
	if !validPath(name, false) || !validVersion(version) {
		return ErrInvalid
	}
	if len(content) > MaxContent {
		return ErrTooLarge
	}
	if !textContent(content) {
		return ErrInvalid
	}
	if runtime.GOOS != "linux" && runtime.GOOS != "android" && runtime.GOOS != "windows" {
		return ErrUnsupported
	}
	return nil
}

// PrepareReservedUpdate requires a name already owned by a durable intent.
func (s *Service) PrepareReservedUpdate(ctx context.Context, name, content, expectedVersion, temporary string) (*Update, error) {
	if !validTemporary(temporary) {
		return nil, ErrInvalid
	}
	return s.prepareUpdate(ctx, name, content, expectedVersion, temporary)
}

func (s *Service) prepareUpdate(ctx context.Context, name, content, expectedVersion, temporary string) (*Update, error) {
	if err := validateUpdateInput(name, content, expectedVersion); err != nil {
		return nil, err
	}
	end, err := s.beginUpdate(ctx, name)
	if err != nil {
		return nil, err
	}
	original, before, err := s.readFile(ctx, name, expectedVersion, MaxContent, nil)
	if err != nil {
		end()
		return nil, err
	}
	if !original.Editable || original.mode&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		end()
		return nil, ErrUnsafe
	}
	parent, err := s.scripts.OpenRoot(path.Dir(name))
	if err != nil {
		end()
		return nil, err
	}
	u := &Update{service: s, parent: parent, before: before, end: end}
	fail := func(err error) (*Update, error) { return nil, errors.Join(err, u.Close()) }
	parentKey, err := rootIdentity(parent)
	if err != nil {
		return fail(err)
	}
	actual, err := parent.Stat(".")
	if err != nil || !os.SameFile(before[len(before)-2].info, actual) {
		return fail(errors.Join(ErrStale, err))
	}
	u.stage, err = privateUpdateRoot(parent, true)
	if err != nil {
		return fail(err)
	}
	stageKey, err := rootIdentity(u.stage)
	if err != nil {
		return fail(err)
	}
	if temporary == "" {
		temporary, err = newTemporary()
		if err != nil {
			return fail(err)
		}
	}
	file, err := u.stage.OpenFile(temporary, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return fail(err)
	}
	created, err := file.Stat()
	removeOwn := func() error {
		current, pathErr := u.stage.Lstat(temporary)
		if pathErr != nil || created == nil || !current.Mode().IsRegular() || !os.SameFile(created, current) {
			return errors.Join(ErrUpdateUnknown, pathErr)
		}
		return u.stage.Remove(temporary)
	}
	if err == nil {
		_, err = file.WriteString(content)
	}
	if err == nil {
		err = file.Chmod(original.mode.Perm())
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close(), ctx.Err())
	if err != nil {
		return fail(errors.Join(err, removeOwn()))
	}
	next, err := readPinned(ctx, u.stage, temporary, name)
	if err == nil && string(next.Data) != content {
		err = ErrStale
	}
	if err == nil {
		err = s.verify(before)
	}
	if err == nil {
		err = syncPreparedUpdate(parent, u.stage)
	}
	if err != nil {
		return fail(errors.Join(err, removeOwn()))
	}
	u.record = UpdateRecord{Path: name, Temporary: temporary, BeforeVersion: original.Version, AfterVersion: next.Version, ParentIdentity: parentKey, StageIdentity: stageKey, BeforeIdentity: original.identity, AfterIdentity: next.identity, ContentSHA256: writeHash(content), Protocol: updateProtocol()}
	return u, nil
}

func validUpdate(record UpdateRecord) bool {
	return validPath(record.Path, false) && validTemporary(record.Temporary) && validVersion(record.BeforeVersion) && validVersion(record.AfterVersion) && validVersion(record.ParentIdentity) && validVersion(record.StageIdentity) && validVersion(record.BeforeIdentity) && validVersion(record.AfterIdentity) && validVersion(record.ContentSHA256) && record.BeforeIdentity != record.AfterIdentity && (record.Protocol == "" || record.Protocol == replaceProtocol)
}

// ReservationEmpty never removes an unproven partial preparation or a collision.
func (s *Service) ReservationEmpty(ctx context.Context, name, temporary string) error {
	if !validPath(name, false) || !validTemporary(temporary) {
		return ErrInvalid
	}
	end, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	parentName := path.Dir(name)
	if parentName == "." {
		parentName = ""
	}
	before, err := s.inspect(parentName, true)
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	parent, err := s.scripts.OpenRoot(path.Dir(name))
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	defer parent.Close()
	actual, err := parent.Stat(".")
	if err != nil || !os.SameFile(before[len(before)-1].info, actual) {
		return errors.Join(ErrUpdateUnknown, err)
	}
	stage, err := privateUpdateRoot(parent, false)
	if errors.Is(err, os.ErrNotExist) {
		return s.verify(before)
	}
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	defer stage.Close()
	_, err = stage.Lstat(temporary)
	if !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrUpdateUnknown, err)
	}
	_, err = stage.Lstat(temporary + ".bak")
	if !errors.Is(err, os.ErrNotExist) {
		return errors.Join(ErrUpdateUnknown, err)
	}
	current, pathErr := parent.Lstat(updateDirectory)
	pinned, statErr := stage.Stat(".")
	if pathErr != nil || statErr != nil || !os.SameFile(current, pinned) || secureUpdateDirectory(stage, false) != nil {
		return errors.Join(ErrUpdateUnknown, pathErr, statErr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.verify(before)
}

// SyncUpdate establishes durable exchange evidence before a recovered result commit.
func (s *Service) SyncUpdate(ctx context.Context, record UpdateRecord, outcome string) error {
	if !validUpdate(record) || outcome != UpdateApplied && outcome != UpdateNotApplied {
		return ErrInvalid
	}
	end, err := s.beginUpdate(ctx, record.Path)
	if err != nil {
		return err
	}
	defer end()
	state, _, err := s.inspectUpdate(ctx, record)
	if err != nil || state != outcome {
		return errors.Join(ErrUpdateUnknown, err)
	}
	parent, err := s.scripts.OpenRoot(path.Dir(record.Path))
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	defer parent.Close()
	key, err := rootIdentity(parent)
	if err != nil || key != record.ParentIdentity {
		return errors.Join(ErrUpdateUnknown, err)
	}
	stage, err := privateUpdateRoot(parent, false)
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	defer stage.Close()
	key, err = rootIdentity(stage)
	if err != nil || key != record.StageIdentity {
		return errors.Join(ErrUpdateUnknown, err)
	}
	if err := syncUpdateEvidence(ctx, parent, stage, record, outcome); err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	state, _, err = s.inspectUpdate(ctx, record)
	if err != nil || state != outcome {
		return errors.Join(ErrUpdateUnknown, err)
	}
	return nil
}

func (s *Service) inspectUpdate(ctx context.Context, record UpdateRecord) (string, Snapshot, error) {
	if !validUpdate(record) {
		return "", Snapshot{}, ErrInvalid
	}
	before, err := s.inspect(record.Path, false)
	if err != nil {
		return "", Snapshot{}, errors.Join(ErrUpdateUnknown, err)
	}
	parent, err := s.scripts.OpenRoot(path.Dir(record.Path))
	if err != nil {
		return "", Snapshot{}, errors.Join(ErrUpdateUnknown, err)
	}
	defer parent.Close()
	parentKey, err := rootIdentity(parent)
	if err != nil || parentKey != record.ParentIdentity {
		return "", Snapshot{}, errors.Join(ErrUpdateUnknown, err)
	}
	stage, err := privateUpdateRoot(parent, false)
	if err != nil {
		return "", Snapshot{}, errors.Join(ErrUpdateUnknown, err)
	}
	defer stage.Close()
	stageKey, err := rootIdentity(stage)
	if err != nil || stageKey != record.StageIdentity {
		return "", Snapshot{}, errors.Join(ErrUpdateUnknown, err)
	}
	target, err := readPinned(ctx, parent, path.Base(record.Path), record.Path)
	if err != nil {
		return "", Snapshot{}, errors.Join(ErrUpdateUnknown, err)
	}
	temporary, err := readPinned(ctx, stage, record.Temporary, record.Path)
	var replacement, backup *Snapshot
	if record.Protocol == replaceProtocol {
		if err == nil {
			replacement = &temporary
		} else if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
		if err == nil {
			backup, err = optionalUpdateFile(ctx, stage, replaceBackup(record), record.Path)
		}
	}
	if err == nil {
		err = s.verify(before)
	}
	current, pathErr := parent.Lstat(updateDirectory)
	pinned, statErr := stage.Stat(".")
	if err != nil || pathErr != nil || statErr != nil || !os.SameFile(current, pinned) || secureUpdateDirectory(stage, false) != nil {
		return "", Snapshot{}, errors.Join(ErrUpdateUnknown, err, pathErr, statErr)
	}
	if record.Protocol == replaceProtocol {
		state, err := replaceState(record, target, replacement, backup)
		return state, target, err
	}
	if target.identity == record.BeforeIdentity && target.Version == record.BeforeVersion && temporary.identity == record.AfterIdentity && temporary.Version == record.AfterVersion && writeHash(string(temporary.Data)) == record.ContentSHA256 {
		return UpdateNotApplied, target, nil
	}
	if target.identity == record.AfterIdentity && target.Version == record.AfterVersion && temporary.identity == record.BeforeIdentity && temporary.Version == record.BeforeVersion && writeHash(string(target.Data)) == record.ContentSHA256 {
		return UpdateApplied, target, nil
	}
	return "", Snapshot{}, ErrUpdateUnknown
}

// InspectUpdate proves both sides of the recorded exchange, never content alone.
// It does not publish, roll back, or remove any files during restart inspection.
func (s *Service) InspectUpdate(ctx context.Context, record UpdateRecord) (string, Snapshot, error) {
	end, err := s.begin(ctx)
	if err != nil {
		return "", Snapshot{}, err
	}
	defer end()
	return s.inspectUpdate(ctx, record)
}

func (u *Update) Publish(ctx context.Context) (Snapshot, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return Snapshot{}, ErrClosed
	}
	if u.published || u.cleaned {
		return Snapshot{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if err := u.service.verify(u.before); err != nil {
		return Snapshot{}, err
	}
	if _, err := u.service.readInto(ctx, u.record.Path, u.record.BeforeVersion, MaxContent, nil); err != nil {
		return Snapshot{}, err
	}
	state, _, err := u.service.inspectUpdate(ctx, u.record)
	if err != nil || state != UpdateNotApplied {
		return Snapshot{}, errors.Join(ErrUpdateUnknown, err)
	}
	if err := u.service.verify(u.before); err != nil {
		return Snapshot{}, err
	}
	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}
	if err := publishUpdate(ctx, u); err != nil {
		return Snapshot{}, err
	}
	u.published = true
	if err := syncUpdateEvidence(ctx, u.parent, u.stage, u.record, UpdateApplied); err != nil {
		return Snapshot{}, errors.Join(ErrUpdateUnknown, err)
	}
	state, result, err := u.service.inspectUpdate(ctx, u.record)
	if err != nil || state != UpdateApplied {
		return Snapshot{}, errors.Join(ErrUpdateUnknown, err)
	}
	return result, nil
}

// Cleanup follows the caller's durable outcome commit; Close alone preserves evidence.
func (u *Update) Cleanup(ctx context.Context) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return ErrClosed
	}
	if u.cleaned {
		return nil
	}
	state := UpdateNotApplied
	if u.published {
		state = UpdateApplied
	}
	if err := u.service.cleanupUpdate(ctx, u.record, state); err != nil {
		return err
	}
	u.cleaned = true
	return nil
}

func (s *Service) cleanupUpdate(ctx context.Context, record UpdateRecord, expected string) error {
	before, err := s.inspect(record.Path, false)
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	parent, err := s.scripts.OpenRoot(path.Dir(record.Path))
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	defer parent.Close()
	key, err := rootIdentity(parent)
	if err != nil || key != record.ParentIdentity {
		return errors.Join(ErrUpdateUnknown, err)
	}
	stage, err := privateUpdateRoot(parent, false)
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	defer stage.Close()
	stageKey, err := rootIdentity(stage)
	if err != nil || stageKey != record.StageIdentity {
		return errors.Join(ErrUpdateUnknown, err)
	}
	target, err := readPinned(ctx, parent, path.Base(record.Path), record.Path)
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	candidate, candidateErr := readPinned(ctx, stage, record.Temporary, record.Path)
	if candidateErr != nil && !errors.Is(candidateErr, os.ErrNotExist) {
		return errors.Join(ErrUpdateUnknown, candidateErr)
	}
	current, pathErr := parent.Lstat(updateDirectory)
	pinned, statErr := stage.Stat(".")
	if err := s.verify(before); err != nil || pathErr != nil || statErr != nil || !os.SameFile(current, pinned) || secureUpdateDirectory(stage, false) != nil {
		return errors.Join(ErrUpdateUnknown, err, pathErr, statErr)
	}
	if record.Protocol == replaceProtocol {
		var temporary *Snapshot
		if candidateErr == nil {
			temporary = &candidate
		}
		return cleanupReplace(ctx, parent, stage, record, target, temporary, expected)
	}
	key, version := record.BeforeIdentity, record.BeforeVersion
	if expected == UpdateApplied {
		key, version = record.AfterIdentity, record.AfterVersion
	}
	if target.identity != key || target.Version != version || expected == UpdateApplied && writeHash(string(target.Data)) != record.ContentSHA256 {
		return ErrUpdateUnknown
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Only the caller's durable outcome permits a missing temporary file.
	// Inspection still requires both sides; cleanup retries the directory sync.
	if errors.Is(candidateErr, os.ErrNotExist) {
		return syncUpdateCleanup(ctx, parent, stage, record, expected)
	}
	key, version = record.AfterIdentity, record.AfterVersion
	if expected == UpdateApplied {
		key, version = record.BeforeIdentity, record.BeforeVersion
	}
	if candidate.identity != key || candidate.Version != version || expected == UpdateNotApplied && writeHash(string(candidate.Data)) != record.ContentSHA256 {
		return ErrUpdateUnknown
	}
	if err := stage.Remove(record.Temporary); err != nil {
		return err
	}
	return syncUpdateCleanup(ctx, parent, stage, record, expected)
}

// CleanupUpdate requires the caller's durably committed outcome, not a guess.
func (s *Service) CleanupUpdate(ctx context.Context, record UpdateRecord, outcome string) error {
	if !validUpdate(record) || outcome != UpdateApplied && outcome != UpdateNotApplied {
		return ErrInvalid
	}
	end, err := s.beginUpdate(ctx, record.Path)
	if err != nil {
		return err
	}
	defer end()
	return s.cleanupUpdate(ctx, record, outcome)
}

func (u *Update) Close() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.closed {
		return u.closeErr
	}
	u.closed = true
	if u.stage != nil {
		u.closeErr = u.stage.Close()
	}
	u.closeErr = errors.Join(u.closeErr, u.parent.Close())
	u.end()
	return u.closeErr
}
