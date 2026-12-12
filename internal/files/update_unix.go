//go:build linux || android

package files

import (
	"context"
	"errors"
	"os"
	"path"

	"fls-go/internal/platform"
)

func updateProtocol() string { return "" }

func secureUpdateDirectory(root *os.Root, _ bool) error {
	info, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return ErrUnsafe
	}
	return nil
}

func syncPreparedUpdate(parent, stage *os.Root) error {
	return errors.Join(platform.SyncDirectory(stage), platform.SyncDirectory(parent))
}

func syncUpdateEvidence(_ context.Context, parent, stage *os.Root, _ UpdateRecord, _ string) error {
	return syncPreparedUpdate(parent, stage)
}

func syncUpdateCleanup(_ context.Context, _ *os.Root, stage *os.Root, _ UpdateRecord, _ string) error {
	return platform.SyncDirectory(stage)
}

func publishUpdate(_ context.Context, u *Update) error {
	if u.record.Protocol != "" {
		return ErrUnsupported
	}
	return platform.ExchangeDirectories(u.parent, path.Base(u.record.Path), path.Join(updateDirectory, u.record.Temporary))
}

func removeUpdateFile(ctx context.Context, root *os.Root, name, logical string, expected Snapshot) error {
	current, err := readPinned(ctx, root, name, logical)
	if err != nil {
		return err
	}
	if current.identity != expected.identity || current.Version != expected.Version {
		return ErrUpdateUnknown
	}
	return root.Remove(name)
}
