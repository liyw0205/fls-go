package files

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"time"

	"fls-go/internal/operations"
	"fls-go/internal/platform"
)

// CopyRequest duplicates a script file or directory tree to a new path.
type CopyRequest struct {
	Principal, RequestID, Key   string
	SourcePath, DestinationPath string
}

type copyResult struct {
	Action      string `json:"action"`
	Path        string `json:"path"`
	Destination string `json:"destination"`
	Outcome     string `json:"outcome"`
}

func copyIntent(request CopyRequest) operations.Intent {
	options, _ := json.Marshal(struct {
		Path        string `json:"path"`
		Destination string `json:"destination"`
	}{request.SourcePath, request.DestinationPath})
	return operations.Intent{Kind: "scripts.copy", ResourceType: "file_tree", Options: options}
}

// Copy duplicates a path while holding the same write coordination as changes.
func (w *Writer) Copy(ctx context.Context, request CopyRequest) (operations.Receipt, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closed || !w.ready {
		return operations.Receipt{}, ErrClosed
	}
	if w.changeCoordinator != nil {
		var receipt operations.Receipt
		err := w.changeCoordinator(func() error {
			var err error
			receipt, err = w.copy(ctx, request)
			return err
		})
		return receipt, err
	}
	return w.copy(ctx, request)
}

func (w *Writer) copy(ctx context.Context, request CopyRequest) (operations.Receipt, error) {
	if !ValidPath(request.SourcePath) || !ValidPath(request.DestinationPath) || PathsOverlap(request.SourcePath, request.DestinationPath) {
		return operations.Receipt{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return operations.Receipt{}, err
	}
	durable, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return w.ops.Execute(durable, operations.Request{Principal: request.Principal, RequestID: request.RequestID, Key: request.Key, Intent: copyIntent(request)}, func(ctx context.Context, _ *sql.Tx) (operations.Change, error) {
		fail := func(code string) (operations.Change, error) {
			return operations.Change{State: "failed", Phase: "copy", Code: code, Message: "Copy did not complete"}, nil
		}
		if _, err := w.files.InspectChange(ctx, request.SourcePath); err != nil {
			if errors.Is(err, ErrStale) {
				return fail("stale_file")
			}
			if errors.Is(err, ErrInvalid) {
				return fail("invalid_path")
			}
			return fail("copy_source_unavailable")
		}
		if _, err := w.files.InspectDestination(ctx, request.DestinationPath); err != nil {
			if errors.Is(err, ErrTargetExists) {
				return fail("target_exists")
			}
			return fail("copy_destination_unavailable")
		}
		if err := w.files.CopyTree(ctx, request.SourcePath, request.DestinationPath); err != nil {
			return fail("copy_failed")
		}
		encoded, _ := json.Marshal(copyResult{Action: "copy", Path: request.SourcePath, Destination: request.DestinationPath, Outcome: UpdateApplied})
		return operations.Change{State: "succeeded", Phase: "copy", Result: encoded}, nil
	})
}

// CopyTree duplicates source into a new destination path. The staged copy is
// published with a same-directory rename only after the whole tree is written.
func (s *Service) CopyTree(ctx context.Context, source, destination string) (resultErr error) {
	if !ValidPath(source) || !ValidPath(destination) || PathsOverlap(source, destination) {
		return ErrInvalid
	}
	end, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer end()
	info, err := s.scripts.Lstat(source)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() && !info.Mode().IsRegular() {
		return ErrUnsafe
	}
	if _, err := s.scripts.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return ErrTargetExists
		}
		return err
	}
	parent, err := s.importParent(destination, false)
	if err != nil {
		return err
	}
	defer parent.Close()
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	temporary := ".fls-copy-" + hex.EncodeToString(random[:]) + ".tmp"
	cleanup := true
	defer func() {
		if cleanup {
			resultErr = errors.Join(resultErr, parent.RemoveAll(temporary))
		}
	}()
	if info.IsDir() {
		dir, err := s.scripts.OpenRoot(source)
		if err != nil {
			return err
		}
		defer dir.Close()
		if err := parent.Mkdir(temporary, 0700); err != nil {
			return err
		}
		entries, err := readDirRoot(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyTreeNode(ctx, dir, entry.Name(), parent, path.Join(temporary, entry.Name())); err != nil {
				return err
			}
		}
	} else {
		if err := copyFileNode(ctx, s.scripts, source, parent, temporary); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	base := path.Base(destination)
	if _, err := parent.Lstat(base); !errors.Is(err, os.ErrNotExist) {
		if err == nil {
			return ErrTargetExists
		}
		return err
	}
	if err := parent.Rename(temporary, base); err != nil {
		return err
	}
	cleanup = false
	return platform.SyncDirectory(parent)
}

func readDirRoot(root *os.Root) ([]os.DirEntry, error) {
	file, err := root.Open(".")
	if err != nil {
		return nil, err
	}
	defer file.Close()
	entries, err := file.ReadDir(MaxEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > MaxEntries {
		return nil, ErrTooLarge
	}
	return entries, nil
}

func copyTreeNode(ctx context.Context, from *os.Root, name string, to *os.Root, target string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	info, err := from.Lstat(name)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return ErrUnsafe
	}
	if info.IsDir() {
		child, err := from.OpenRoot(name)
		if err != nil {
			return err
		}
		defer child.Close()
		if err := to.Mkdir(target, 0700); err != nil {
			return err
		}
		entries, err := readDirRoot(child)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := copyTreeNode(ctx, child, entry.Name(), to, path.Join(target, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	if !info.Mode().IsRegular() {
		return ErrUnsafe
	}
	return copyFileNode(ctx, from, name, to, target)
}

func copyFileNode(ctx context.Context, from *os.Root, name string, to *os.Root, target string) error {
	info, err := from.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return ErrUnsafe
	}
	source, err := openRead(from, name)
	if err != nil {
		return err
	}
	defer source.Close()
	if err := singleLink(source, info); err != nil {
		return err
	}
	destination, err := to.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	written, copyErr := io.Copy(destination, contextReader{ctx, io.LimitReader(source, MaxSnapshot+1)})
	if copyErr == nil && (written > MaxSnapshot || written != info.Size()) {
		copyErr = ErrStale
	}
	return errors.Join(copyErr, destination.Sync(), destination.Close())
}
