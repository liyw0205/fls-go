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
	Path        string `json:"path"`
	Kind        string `json:"kind"`
	Version     string `json:"version"`
	Files       int    `json:"files"`
	Directories int    `json:"directories"`
	Bytes       int64  `json:"bytes"`
}

type changeEntry struct {
	Entry
	Mode     os.FileMode `json:"mode"`
	Identity string      `json:"identity"`
	Version  string      `json:"version"`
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
	end, err := s.begin(ctx)
	if err != nil {
		return ChangeSnapshot{}, err
	}
	defer end()
	result := ChangeSnapshot{Path: name}
	queue := []string{name}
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
		if _, err := s.inspect(parent, true); err != nil {
			return ChangeSnapshot{}, err
		}
		info, err := s.scripts.Lstat(current)
		if err != nil {
			return ChangeSnapshot{}, err
		}
		if info.Mode().IsRegular() {
			snapshot, before, err := s.readFile(ctx, current, "", MaxSnapshot-result.Bytes, nil)
			if err != nil {
				return ChangeSnapshot{}, err
			}
			records = append(records, changeEntry{Entry: snapshot.Entry, Mode: snapshot.mode, Identity: snapshot.identity, Version: snapshot.Version})
			result.Files++
			result.Bytes += snapshot.Size
			for _, item := range before {
				if previous, ok := observed[item.name]; ok && !sameMetadata(previous, item.info) {
					return ChangeSnapshot{}, ErrStale
				}
				observed[item.name] = item.info
			}
		} else if info.IsDir() && info.Mode()&os.ModeSymlink == 0 {
			file, before, err := s.open(current, true)
			if err != nil {
				return ChangeSnapshot{}, err
			}
			actual := before[len(before)-1].info
			id, identityErr := fileIdentity(file, actual)
			children, readErr := file.ReadDir(MaxEntries + 1)
			closeErr := file.Close()
			if identityErr != nil || readErr != nil && !errors.Is(readErr, io.EOF) || closeErr != nil {
				return ChangeSnapshot{}, errors.Join(identityErr, readErr, closeErr)
			}
			if len(children)+len(queue)+len(records)+1 > MaxEntries {
				return ChangeSnapshot{}, ErrTooLarge
			}
			records = append(records, changeEntry{Entry: entry(current, actual), Mode: actual.Mode(), Identity: id})
			result.Directories++
			for _, item := range before {
				if previous, ok := observed[item.name]; ok && !sameMetadata(previous, item.info) {
					return ChangeSnapshot{}, ErrStale
				}
				observed[item.name] = item.info
			}
			for _, child := range children {
				childPath := path.Join(current, child.Name())
				if strings.EqualFold(child.Name(), updateDirectory) {
					internal, metadata, err := s.emptyChangeStage(current, child.Name())
					if err != nil {
						return ChangeSnapshot{}, err
					}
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
	if err := s.anchor(); err != nil {
		return ChangeSnapshot{}, err
	}
	for name, before := range observed {
		current, err := s.scripts.Lstat(name)
		if err != nil || !sameMetadata(before, current) {
			return ChangeSnapshot{}, errors.Join(ErrStale, err)
		}
	}
	sort.Slice(records, func(i, j int) bool { return records[i].Path < records[j].Path })
	result.Kind = records[0].Kind
	result.Version, err = digest(records)
	if err != nil {
		return ChangeSnapshot{}, err
	}
	return result, ctx.Err()
}

func (s *Service) emptyChangeStage(parent, base string) (changeEntry, os.FileInfo, error) {
	root, err := s.scripts.OpenRoot(parent)
	if err != nil {
		return changeEntry{}, nil, err
	}
	defer root.Close()
	// The canonical helper also checks the staging permissions/DACL. Case aliases
	// are not accepted as a second private namespace on case-sensitive platforms.
	if base != updateDirectory {
		return changeEntry{}, nil, ErrUnsafe
	}
	stage, err := privateUpdateRoot(root, false)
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
	return changeEntry{Entry: entry(path.Join(parent, base), info), Mode: info.Mode(), Identity: id}, info, err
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
