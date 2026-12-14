package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"sort"
	"strings"

	"fls-go/internal/platform"
)

type ImportFile struct {
	Path          string `json:"path"`
	Version       string `json:"version"`
	ContentSHA256 string `json:"content_sha256"`
	Size          int64  `json:"size"`
	Mode          uint32 `json:"mode"`
}

type ImportRecord struct {
	ImportFile
	Temporary      string `json:"temporary"`
	ParentIdentity string `json:"parent_identity"`
	StageIdentity  string `json:"stage_identity"`
	Identity       string `json:"identity"`
}

// ImportSnapshot describes one referenced file without scanning unrelated logs.
func (s *Service) ImportSnapshot(ctx context.Context, name string) (ImportFile, error) {
	if !ValidPath(name) {
		return ImportFile{}, ErrInvalid
	}
	end, err := s.begin(ctx)
	if err != nil {
		return ImportFile{}, err
	}
	defer end()
	hash := sha256.New()
	snapshot, _, err := s.readFile(ctx, name, "", MaxSnapshot, hash)
	if err != nil {
		return ImportFile{}, err
	}
	return ImportFile{name, snapshot.Version, hex.EncodeToString(hash.Sum(nil)), snapshot.Size, uint32(0600 | snapshot.mode.Perm()&0100)}, nil
}

// OpenImported verifies content and, for a published copy, its recorded identity.
// The caller owns the returned descriptor.
func (s *Service) OpenImported(ctx context.Context, item ImportFile, expectedIdentity string) (*os.File, error) {
	if !validImportFile(item) || expectedIdentity != "" && !validVersion(expectedIdentity) {
		return nil, ErrInvalid
	}
	end, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer end()
	file, before, err := s.open(item.Path, false)
	if err != nil {
		return nil, err
	}
	info := before[len(before)-1].info
	hash := sha256.New()
	snapshot, err := readHandle(ctx, file, info, item.Path, MaxSnapshot, hash)
	if err == nil && (snapshot.Size != item.Size || hex.EncodeToString(hash.Sum(nil)) != item.ContentSHA256 || !importModeMatches(info, item.Mode)) {
		err = ErrUpdateUnknown
	}
	if err == nil && expectedIdentity != "" {
		var actual string
		actual, err = fileIdentity(file, info)
		if err == nil && actual != expectedIdentity {
			err = ErrUpdateUnknown
		}
	}
	if err == nil {
		err = s.verify(before)
	}
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		file.Close()
		return nil, err
	}
	return file, nil
}

// ImportManifest is read-only, bounded, and never follows unsupported entries.
func (s *Service) ImportManifest(ctx context.Context) ([]ImportFile, []string, error) {
	end, err := s.begin(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer end()
	var result []ImportFile
	var skipped []string
	var bytes int64
	var entries int
	seen := map[string]bool{}
	var walk func(string) error
	walk = func(name string) error {
		file, before, err := s.open(name, true)
		if err != nil {
			return err
		}
		children, err := file.ReadDir(MaxEntries + 1)
		file.Close()
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if len(children) > MaxEntries {
			return ErrTooLarge
		}
		sort.Slice(children, func(i, j int) bool { return children[i].Name() < children[j].Name() })
		for _, child := range children {
			if err := ctx.Err(); err != nil {
				return err
			}
			entries++
			if entries > MaxEntries {
				return ErrTooLarge
			}
			logical := path.Join(name, child.Name())
			if !ValidPath(logical) || seen[strings.ToLower(logical)] {
				skipped = append(skipped, logical)
				continue
			}
			seen[strings.ToLower(logical)] = true
			info, err := s.scripts.Lstat(logical)
			if err != nil {
				return err
			}
			if info.Mode()&os.ModeSymlink != 0 {
				skipped = append(skipped, logical)
				continue
			}
			if info.IsDir() {
				if err := walk(logical); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
				skipped = append(skipped, logical)
				continue
			}
			hash := sha256.New()
			snapshot, _, err := s.readFile(ctx, logical, "", MaxSnapshot, hash)
			if errors.Is(err, ErrUnsafe) {
				skipped = append(skipped, logical)
				continue
			}
			if err != nil {
				return err
			}
			bytes += snapshot.Size
			if bytes > MaxSnapshot {
				return ErrTooLarge
			}
			result = append(result, ImportFile{logical, snapshot.Version, hex.EncodeToString(hash.Sum(nil)), snapshot.Size, uint32(0600 | snapshot.mode.Perm()&0100)})
		}
		return s.verify(before)
	}
	if err := walk(""); err != nil {
		return nil, nil, err
	}
	return result, skipped, nil
}

func validImportFile(item ImportFile) bool {
	return ValidPath(item.Path) && validVersion(item.Version) && validVersion(item.ContentSHA256) && item.Size >= 0 && item.Size <= MaxSnapshot && (item.Mode == 0600 || item.Mode == 0700)
}

func (s *Service) importParent(name string, create bool) (*os.Root, error) {
	if !ValidPath(name) {
		return nil, ErrInvalid
	}
	if err := s.anchor(); err != nil {
		return nil, err
	}
	parent := path.Dir(name)
	if parent != "." {
		parts := strings.Split(parent, "/")
		for i := range parts {
			part := strings.Join(parts[:i+1], "/")
			if create {
				if err := s.scripts.Mkdir(part, 0700); err != nil && !errors.Is(err, os.ErrExist) {
					return nil, err
				}
			}
			if _, err := s.inspect(part, true); err != nil {
				return nil, err
			}
		}
	}
	before, err := s.inspect(parent, true)
	if err != nil {
		return nil, err
	}
	root, err := s.scripts.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	actual, err := root.Stat(".")
	if err != nil || !os.SameFile(before[len(before)-1].info, actual) {
		root.Close()
		return nil, errors.Join(ErrStale, err)
	}
	return root, nil
}

func (s *Service) ImportDisposition(ctx context.Context, item ImportFile) (string, error) {
	if !validImportFile(item) {
		return "", ErrInvalid
	}
	parent, err := s.importParent(item.Path, false)
	if errors.Is(err, os.ErrNotExist) {
		return "new", nil
	}
	if errors.Is(err, ErrUnsafe) {
		return "unsafe", nil
	}
	if err != nil {
		return "", err
	}
	defer parent.Close()
	if _, err := parent.Lstat(path.Base(item.Path)); errors.Is(err, os.ErrNotExist) {
		return "new", nil
	} else if err != nil {
		return "", err
	}
	hash := sha256.New()
	snapshot, _, err := s.readFile(ctx, item.Path, "", MaxSnapshot, hash)
	if errors.Is(err, ErrUnsafe) {
		return "unsafe", nil
	}
	if errors.Is(err, ErrTooLarge) {
		return "conflict", nil
	}
	if err != nil {
		return "", err
	}
	if snapshot.Size == item.Size && hex.EncodeToString(hash.Sum(nil)) == item.ContentSHA256 {
		return "identical", nil
	}
	return "conflict", nil
}

// ReserveImport creates only private directories. Persist the returned record
// before PrepareImport; an unresolved import must block service startup.
func (s *Service) ReserveImport(item ImportFile) (ImportRecord, error) {
	if !validImportFile(item) {
		return ImportRecord{}, ErrInvalid
	}
	parent, err := s.importParent(item.Path, true)
	if err != nil {
		return ImportRecord{}, err
	}
	defer parent.Close()
	stage, err := privateUpdateRoot(parent, true)
	if err != nil {
		return ImportRecord{}, err
	}
	defer stage.Close()
	parentID, err := rootIdentity(parent)
	if err != nil {
		return ImportRecord{}, err
	}
	stageID, err := rootIdentity(stage)
	if err != nil {
		return ImportRecord{}, err
	}
	temporary, err := newTemporary()
	return ImportRecord{ImportFile: item, Temporary: temporary, ParentIdentity: parentID, StageIdentity: stageID}, err
}

func (s *Service) importRoots(record ImportRecord) (*os.Root, *os.Root, error) {
	if !validImportFile(record.ImportFile) || !validTemporary(record.Temporary) || !validVersion(record.ParentIdentity) || !validVersion(record.StageIdentity) || record.Identity != "" && !validVersion(record.Identity) {
		return nil, nil, ErrInvalid
	}
	parent, err := s.importParent(record.Path, false)
	if err != nil {
		return nil, nil, err
	}
	stage, err := privateUpdateRoot(parent, false)
	if err != nil {
		parent.Close()
		return nil, nil, err
	}
	parentID, err := rootIdentity(parent)
	stageID, stageErr := rootIdentity(stage)
	if err != nil || stageErr != nil || parentID != record.ParentIdentity || stageID != record.StageIdentity {
		parent.Close()
		stage.Close()
		return nil, nil, errors.Join(ErrUpdateUnknown, err, stageErr)
	}
	return parent, stage, nil
}

func (s *Service) PrepareImport(ctx context.Context, source *Service, record ImportRecord, save func(ImportRecord) error) (ImportRecord, error) {
	return s.PrepareImportFrom(ctx, source, record.Path, record, save)
}

// PrepareImportReader stages bytes that do not originate in the scripts tree
// (for example an authenticated multipart upload). The caller supplies the
// expected digest and size in record and persists each phase transition.
func (s *Service) PrepareImportReader(ctx context.Context, record ImportRecord, reader io.Reader, save func(ImportRecord, string) error) (ImportRecord, error) {
	if reader == nil || !validImportFile(record.ImportFile) || !validTemporary(record.Temporary) || !validVersion(record.ParentIdentity) || !validVersion(record.StageIdentity) || record.Identity != "" {
		return record, ErrInvalid
	}
	parent, stage, err := s.importRoots(record)
	if err != nil {
		return record, err
	}
	defer parent.Close()
	defer stage.Close()
	file, err := stage.OpenFile(record.Temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return record, err
	}
	info, err := file.Stat()
	if err == nil {
		record.Identity, err = fileIdentity(file, info)
	}
	if err == nil {
		err = save(record, "staging")
	}
	if err == nil {
		hash := sha256.New()
		limited := io.LimitReader(contextReader{ctx, reader}, record.Size+1)
		var size int64
		size, err = io.Copy(io.MultiWriter(file, hash), limited)
		if err == nil && (size != record.Size || hex.EncodeToString(hash.Sum(nil)) != record.ContentSHA256) {
			err = ErrStale
		}
	}
	if err == nil {
		err = file.Chmod(os.FileMode(record.Mode))
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err == nil {
		var id, hash string
		var size int64
		id, hash, size, err = importEvidence(ctx, stage, record.Temporary)
		if err == nil && (id != record.Identity || hash != record.ContentSHA256 || size != record.Size) {
			err = ErrUpdateUnknown
		}
	}
	if err == nil {
		err = platform.SyncDirectory(stage)
	}
	if err == nil {
		err = save(record, "prepared")
	}
	return record, err
}

// PrepareImportFrom supports a source name distinct from the stable destination.
func (s *Service) PrepareImportFrom(ctx context.Context, source *Service, sourcePath string, record ImportRecord, save func(ImportRecord) error) (ImportRecord, error) {
	if source == nil || !ValidPath(sourcePath) {
		return record, ErrInvalid
	}
	parent, stage, err := s.importRoots(record)
	if err != nil {
		return record, err
	}
	defer parent.Close()
	defer stage.Close()
	file, err := stage.OpenFile(record.Temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return record, err
	}
	info, err := file.Stat()
	if err == nil {
		record.Identity, err = fileIdentity(file, info)
	}
	if err == nil {
		err = save(record)
	}
	if err == nil {
		hash := sha256.New()
		_, _, err = source.readFile(ctx, sourcePath, record.Version, MaxSnapshot, io.MultiWriter(file, hash))
		if err == nil && hex.EncodeToString(hash.Sum(nil)) != record.ContentSHA256 {
			err = ErrStale
		}
	}
	if err == nil {
		err = file.Chmod(os.FileMode(record.Mode))
	}
	if err == nil {
		err = file.Sync()
	}
	err = errors.Join(err, file.Close())
	if err == nil {
		err = platform.SyncDirectory(stage)
	}
	return record, err
}

// Recovery binds both content and file identity, not just a staging name.
func importEvidence(ctx context.Context, root *os.Root, name string) (string, string, int64, error) {
	before, err := root.Lstat(name)
	if err != nil {
		return "", "", 0, err
	}
	if !before.Mode().IsRegular() {
		return "", "", 0, ErrUnsafe
	}
	file, err := openRead(root, name)
	if err != nil {
		return "", "", 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !sameMetadata(before, info) {
		return "", "", 0, errors.Join(ErrStale, err)
	}
	if err := singleLink(file, info); err != nil {
		return "", "", 0, err
	}
	id, err := fileIdentity(file, info)
	if err != nil {
		return "", "", 0, err
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(contextReader{ctx, file}, MaxSnapshot+1))
	if err != nil || n > MaxSnapshot {
		return "", "", 0, errors.Join(ErrTooLarge, err)
	}
	actual, err := file.Stat()
	current, pathErr := root.Lstat(name)
	if err != nil || pathErr != nil || n != info.Size() || !sameMetadata(info, actual) || !sameMetadata(info, current) {
		return "", "", 0, errors.Join(ErrStale, err, pathErr)
	}
	return id, hex.EncodeToString(hash.Sum(nil)), n, nil
}

func (s *Service) ResolveImport(ctx context.Context, record ImportRecord) (string, error) {
	parent, stage, err := s.importRoots(record)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	defer stage.Close()
	targetID, targetHash, targetSize, targetErr := importEvidence(ctx, parent, path.Base(record.Path))
	stageID, stageHash, stageSize, stageErr := importEvidence(ctx, stage, record.Temporary)
	if targetErr != nil && !errors.Is(targetErr, os.ErrNotExist) {
		return "", targetErr
	}
	if stageErr != nil && !errors.Is(stageErr, os.ErrNotExist) {
		return "", stageErr
	}
	if stageErr == nil && (record.Identity == "" || stageID != record.Identity) {
		return "", ErrUpdateUnknown
	}
	removeStage := func() error {
		if errors.Is(stageErr, os.ErrNotExist) {
			return nil
		}
		current, _, _, err := importEvidence(ctx, stage, record.Temporary)
		if err != nil || current != record.Identity {
			return errors.Join(ErrUpdateUnknown, err)
		}
		if err := stage.Remove(record.Temporary); err != nil {
			return err
		}
		return platform.SyncDirectory(stage)
	}
	if targetErr == nil && targetID != record.Identity {
		return "conflict", removeStage()
	}
	if targetErr == nil && (targetHash != record.ContentSHA256 || targetSize != record.Size) {
		return "", ErrUpdateUnknown
	}
	if errors.Is(targetErr, os.ErrNotExist) {
		if errors.Is(stageErr, os.ErrNotExist) {
			return UpdateNotApplied, nil
		}
		if stageHash != record.ContentSHA256 || stageSize != record.Size {
			return UpdateNotApplied, removeStage()
		}
		info, err := stage.Stat(record.Temporary)
		if err != nil {
			return "", err
		}
		if !importModeMatches(info, record.Mode) {
			return UpdateNotApplied, removeStage()
		}
		currentParent, currentStage, err := s.importRoots(record)
		if err != nil {
			return "", err
		}
		currentParent.Close()
		currentStage.Close()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := publishImport(parent, stage, record); err != nil {
			return "", err
		}
		stageErr = os.ErrNotExist
		if err := platform.SyncDirectory(parent); err != nil {
			return "", err
		}
	}
	if err := removeStage(); err != nil {
		return "", err
	}
	if err := platform.SyncDirectory(parent); err != nil {
		return "", err
	}
	currentParent, currentStage, err := s.importRoots(record)
	if err != nil {
		return "", err
	}
	defer currentParent.Close()
	defer currentStage.Close()
	id, hash, size, err := importEvidence(ctx, currentParent, path.Base(record.Path))
	if err != nil || id != record.Identity || hash != record.ContentSHA256 || size != record.Size {
		return "", errors.Join(ErrUpdateUnknown, err)
	}
	file, err := currentParent.OpenFile(path.Base(record.Path), os.O_RDWR, 0)
	if err != nil {
		return "", err
	}
	info, err := file.Stat()
	if err == nil {
		err = singleLink(file, info)
	}
	if err == nil {
		id, err = fileIdentity(file, info)
	}
	if err != nil || id != record.Identity || !importModeMatches(info, record.Mode) {
		file.Close()
		return "", errors.Join(ErrUpdateUnknown, err)
	}
	err = errors.Join(file.Sync(), file.Close())
	return UpdateApplied, err
}

// VerifyImport reports only outcomes proven by the persisted file identities.
// Unlike ResolveImport it never publishes a staged file.
func (s *Service) VerifyImport(ctx context.Context, record ImportRecord) (string, error) {
	parent, stage, err := s.importRoots(record)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	defer stage.Close()
	targetID, targetHash, targetSize, targetErr := importEvidence(ctx, parent, path.Base(record.Path))
	stageID, stageHash, stageSize, stageErr := importEvidence(ctx, stage, record.Temporary)
	if targetErr != nil && !errors.Is(targetErr, os.ErrNotExist) {
		return "", targetErr
	}
	if stageErr != nil && !errors.Is(stageErr, os.ErrNotExist) {
		return "", stageErr
	}
	stageExists := stageErr == nil
	if stageExists && (record.Identity == "" || stageID != record.Identity) {
		return "", ErrUpdateUnknown
	}
	if targetErr == nil {
		if targetID == record.Identity && targetHash == record.ContentSHA256 && targetSize == record.Size {
			return UpdateApplied, nil
		}
		if targetID != record.Identity && stageExists {
			return "conflict", nil
		}
		return "", ErrUpdateUnknown
	}
	if !stageExists || stageHash != record.ContentSHA256 || stageSize != record.Size {
		return "", ErrUpdateUnknown
	}
	info, err := stage.Stat(record.Temporary)
	if err != nil || !importModeMatches(info, record.Mode) {
		return "", errors.Join(ErrUpdateUnknown, err)
	}
	return UpdateNotApplied, nil
}

func (s *Service) PublishCreate(ctx context.Context, record ImportRecord) (string, error) {
	outcome, err := s.VerifyImport(ctx, record)
	if err != nil || outcome != UpdateNotApplied {
		return outcome, err
	}
	parent, stage, err := s.importRoots(record)
	if err != nil {
		return "", err
	}
	defer parent.Close()
	defer stage.Close()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := publishImport(parent, stage, record); err != nil {
		outcome, verifyErr := s.VerifyImport(ctx, record)
		if verifyErr == nil {
			return outcome, nil
		}
		return "", errors.Join(err, verifyErr)
	}
	if err := platform.SyncDirectory(parent); err != nil {
		return "", err
	}
	return s.VerifyImport(ctx, record)
}

func (s *Service) SyncImport(ctx context.Context, record ImportRecord) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	parent, stage, err := s.importRoots(record)
	if err != nil {
		return err
	}
	defer parent.Close()
	defer stage.Close()
	return errors.Join(platform.SyncDirectory(parent), platform.SyncDirectory(stage))
}

// CleanupImport removes only a staged file whose recorded identity still
// matches. It never touches a published target.
func (s *Service) CleanupImport(ctx context.Context, record ImportRecord) error {
	parent, stage, err := s.importRoots(record)
	if err != nil {
		return err
	}
	defer parent.Close()
	defer stage.Close()
	id, _, _, err := importEvidence(ctx, stage, record.Temporary)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || record.Identity == "" || id != record.Identity {
		return errors.Join(ErrUpdateUnknown, err)
	}
	if err := stage.Remove(record.Temporary); err != nil {
		return err
	}
	return platform.SyncDirectory(stage)
}
