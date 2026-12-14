package files

import (
	"context"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

type ChangeSnapshot struct {
	Path               string `json:"path"`
	Kind               string `json:"kind"`
	Version            string `json:"version"`
	Files              int    `json:"files"`
	Directories        int    `json:"directories"`
	Bytes              int64  `json:"bytes"`
	identity           string
	contentFingerprint string
}

type changeEntry struct {
	Entry
	Mode          os.FileMode `json:"mode"`
	Identity      string      `json:"identity"`
	ContentSHA256 string      `json:"content_sha256,omitempty"`
}

// ReferencePath resolves only lexical paths in this pinned root. It does not
// follow aliases, expand variables or inspect unrelated absolute paths.
func (s *Service) ReferencePath(value string) (string, bool) {
	if filepath.IsAbs(value) {
		relative, err := filepath.Rel(s.scripts.Name(), value)
		if err != nil {
			return "", false
		}
		value = filepath.ToSlash(relative)
	} else if strings.ContainsRune(value, '\\') {
		return "", false
	}
	value = path.Clean(value)
	return value, ValidPath(value)
}

// InspectChange hashes the whole target, not the first directory page. It is a
// read-only observation, not a transaction with external filesystem writers.
func (s *Service) InspectChange(ctx context.Context, name string) (ChangeSnapshot, error) {
	if !ValidPath(name) {
		return ChangeSnapshot{}, ErrInvalid
	}
	return s.inspectChange(ctx, name, name)
}

func (s *Service) inspectChange(ctx context.Context, physical, logical string) (ChangeSnapshot, error) {
	end, err := s.begin(ctx)
	if err != nil {
		return ChangeSnapshot{}, err
	}
	defer end()
	return s.inspectChangeRoot(ctx, s.scripts, physical, logical, true)
}

func (s *Service) inspectChangeRoot(ctx context.Context, root *os.Root, physical, logical string, anchored bool) (ChangeSnapshot, error) {
	result := ChangeSnapshot{Path: logical}
	var err error
	queue := []string{physical}
	records := []changeEntry{}
	observed := map[string]os.FileInfo{}
	for len(queue) != 0 {
		if err := ctx.Err(); err != nil {
			return ChangeSnapshot{}, err
		}
		current := queue[0]
		queue = queue[1:]
		if len(records)+len(queue) >= MaxEntries {
			return ChangeSnapshot{}, ErrTooLarge
		}
		parent := path.Dir(current)
		if parent == "." {
			parent = ""
		}
		before, err := inspectChangePath(root, parent, true)
		if err != nil {
			return ChangeSnapshot{}, err
		}
		info, err := root.Lstat(current)
		if err != nil {
			return ChangeSnapshot{}, err
		}
		if info.Mode().IsRegular() {
			file, err := root.Open(current)
			if err != nil {
				return ChangeSnapshot{}, err
			}
			actual, err := file.Stat()
			if err == nil {
				err = singleLink(file, actual)
			}
			if err != nil || !sameMetadata(info, actual) {
				file.Close()
				return ChangeSnapshot{}, errors.Join(ErrStale, err)
			}
			snapshot, err := readHandle(ctx, file, actual, current, MaxSnapshot-result.Bytes, nil)
			closeErr := file.Close()
			if err != nil || closeErr != nil {
				return ChangeSnapshot{}, errors.Join(err, closeErr)
			}
			currentInfo, statErr := root.Lstat(current)
			if statErr != nil || !sameMetadata(actual, currentInfo) {
				return ChangeSnapshot{}, errors.Join(ErrStale, statErr)
			}
			records = append(records, changeEntry{Entry: normalizedChangeEntry(snapshot.Entry, physical, current), Mode: snapshot.mode, Identity: snapshot.identity, ContentSHA256: snapshot.contentSHA256})
			if current == physical {
				result.identity = snapshot.identity
			}
			result.Files++
			result.Bytes += snapshot.Size
			addObserved(observed, before)
			observed[current] = actual
		} else if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			before, err := inspectChangePath(root, current, true)
			if err != nil {
				return ChangeSnapshot{}, err
			}
			file, err := root.Open(current)
			if err != nil {
				return ChangeSnapshot{}, err
			}
			actual, err := file.Stat()
			if err != nil || !sameMetadata(before[len(before)-1].info, actual) || !actual.IsDir() {
				file.Close()
				return ChangeSnapshot{}, errors.Join(ErrStale, err)
			}
			id, identityErr := fileIdentity(file, actual)
			children, readErr := file.ReadDir(MaxEntries + 1)
			closeErr := file.Close()
			if identityErr != nil || readErr != nil && !errors.Is(readErr, io.EOF) || closeErr != nil {
				return ChangeSnapshot{}, errors.Join(identityErr, readErr, closeErr)
			}
			if len(children)+len(queue)+len(records)+1 > MaxEntries {
				return ChangeSnapshot{}, ErrTooLarge
			}
			records = append(records, changeEntry{Entry: normalizedChangeEntry(entry(current, actual), physical, current), Mode: actual.Mode(), Identity: id})
			if current == physical {
				result.identity = id
			}
			result.Directories++
			addObserved(observed, before)
			observed[current] = actual
			for _, child := range children {
				childPath := path.Join(current, child.Name())
				if strings.EqualFold(child.Name(), updateDirectory) {
					internal, metadata, err := emptyChangeStageAt(root, current, child.Name())
					if err != nil {
						return ChangeSnapshot{}, err
					}
					internal.Entry = normalizedChangeEntry(internal.Entry, physical, childPath)
					records = append(records, internal)
					observed[childPath] = metadata
					continue
				}
				if !ValidPath(childPath) {
					return ChangeSnapshot{}, ErrUnsafe
				}
				queue = append(queue, childPath)
			}
		} else {
			return ChangeSnapshot{}, ErrUnsafe
		}
	}
	if anchored {
		if err := s.anchor(); err != nil {
			return ChangeSnapshot{}, err
		}
	}
	for name, before := range observed {
		current, err := root.Lstat(name)
		if err != nil || !sameMetadata(before, current) {
			return ChangeSnapshot{}, errors.Join(ErrStale, err)
		}
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Path < records[j].Path })
	if len(records) == 0 {
		return ChangeSnapshot{}, ErrUnsafe
	}
	result.Kind = records[0].Kind
	result.Version, err = digest(records)
	if err != nil {
		return ChangeSnapshot{}, err
	}
	result.contentFingerprint, err = changeContentFingerprint(records)
	if err != nil {
		return ChangeSnapshot{}, err
	}
	return result, ctx.Err()
}

// sameChangeContent compares the bytes, identities and metadata that must
// survive a rename. Directory mtime can legitimately change when its parent
// entry is moved, so it is deliberately excluded from this post-stage check.
func sameChangeContent(a, b ChangeSnapshot) bool {
	if a.Kind != b.Kind || a.Files != b.Files || a.Directories != b.Directories || a.Bytes != b.Bytes || a.identity != b.identity || a.contentFingerprint == "" || a.contentFingerprint != b.contentFingerprint {
		return false
	}
	return true
}

func changeContentFingerprint(records []changeEntry) (string, error) {
	type stable struct {
		Path, Name, Kind, Identity, ContentSHA256 string
		Size                                      int64
		Mode                                      os.FileMode
	}
	values := make([]stable, len(records))
	for i, item := range records {
		values[i] = stable{Path: item.Path, Name: item.Name, Kind: item.Kind, Identity: item.Identity, ContentSHA256: item.ContentSHA256, Size: item.Size, Mode: item.Mode}
	}
	return digest(values)
}

func inspectChangePath(root *os.Root, name string, directory bool) ([]identity, error) {
	names := []string{"."}
	if name != "" && name != "." {
		parts := strings.Split(name, "/")
		for i := range parts {
			names = append(names, strings.Join(parts[:i+1], "/"))
		}
	}
	result := make([]identity, 0, len(names))
	for i, item := range names {
		info, err := root.Lstat(item)
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || (i < len(names)-1 || directory) && !info.IsDir() || i == len(names)-1 && !directory && !info.Mode().IsRegular() {
			return nil, ErrUnsafe
		}
		result = append(result, identity{item, info})
	}
	return result, nil
}

func addObserved(observed map[string]os.FileInfo, before []identity) {
	for _, item := range before {
		observed[item.name] = item.info
	}
}

func emptyChangeStageAt(root *os.Root, parent, base string) (changeEntry, os.FileInfo, error) {
	parentRoot, err := root.OpenRoot(parent)
	if err != nil {
		return changeEntry{}, nil, err
	}
	defer parentRoot.Close()
	if base != updateDirectory {
		return changeEntry{}, nil, ErrUnsafe
	}
	stage, err := privateUpdateRoot(parentRoot, false)
	if err != nil {
		return changeEntry{}, nil, err
	}
	defer stage.Close()
	file, err := stage.Open(".")
	if err != nil {
		return changeEntry{}, nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return changeEntry{}, nil, err
	}
	children, err := file.ReadDir(1)
	if err != nil && !errors.Is(err, io.EOF) {
		return changeEntry{}, nil, err
	}
	if len(children) != 0 {
		return changeEntry{}, nil, ErrBusy
	}
	id, err := fileIdentity(file, info)
	return changeEntry{Entry: entry(base, info), Mode: info.Mode(), Identity: id}, info, err
}

func normalizedChangeEntry(item Entry, root, current string) Entry {
	relative := strings.TrimPrefix(strings.TrimPrefix(current, root), "/")
	item.Path, item.Name = relative, path.Base(relative)
	if relative == "" {
		item.Name = ""
	}
	return item
}

// InspectDestination verifies an existing parent and an absent target without
// creating directories or replacing any existing file, link or special entry.
func (s *Service) InspectDestination(ctx context.Context, name string) (string, error) {
	if !ValidPath(name) {
		return "", ErrInvalid
	}
	end, err := s.begin(ctx)
	if err != nil {
		return "", err
	}
	defer end()
	parent := path.Dir(name)
	if parent == "." {
		parent = ""
	}
	file, before, err := s.open(parent, true)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if _, err := s.scripts.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			err = ErrTargetExists
		}
		return "", err
	}
	info := before[len(before)-1].info
	id, err := fileIdentity(file, info)
	if err != nil {
		return "", err
	}
	if err := s.verify(before); err != nil {
		return "", err
	}
	return digest(changeEntry{Entry: entry(parent, info), Mode: info.Mode(), Identity: id})
}
