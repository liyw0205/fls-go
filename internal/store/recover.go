package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"fls-go/internal/platform"
)

const recoveryPending = ".fls-go-recovery.pending"
const recoveryComplete = ".fls-go-recovery.json"

var ErrRecoveryIncomplete = errors.New("incomplete database recovery; retain this root for inspection and recover to another new directory")

type recoveryManifest struct {
	Format     int                 `json:"format_version"`
	TargetRoot string              `json:"target_root"`
	Checkpoint MigrationCheckpoint `json:"checkpoint"`
}

// RecoverMigrationCheckpoint creates a new offline runtime root. It never
// replaces the source, installs a program, or starts the recovered instance.
func RecoverMigrationCheckpoint(ctx context.Context, runtimeRoot, id, target string) (MigrationCheckpoint, error) {
	return recoverMigrationCheckpoint(ctx, runtimeRoot, id, target, nil)
}

func recoverMigrationCheckpoint(ctx context.Context, runtimeRoot, id, target string, point func(string) error) (MigrationCheckpoint, error) {
	root, lock, err := lockCheckpointSource(runtimeRoot)
	if err != nil {
		return MigrationCheckpoint{}, err
	}
	defer root.Close()
	defer lock.Close()
	checkpoint, err := verifyMigrationCheckpoint(ctx, root, id)
	if err != nil {
		return checkpoint, err
	}
	absolute, err := filepath.Abs(target)
	if err != nil || target == "" {
		return checkpoint, errors.Join(ErrUnsafePath, err)
	}
	relative, err := filepath.Rel(root.Name(), absolute)
	if err != nil || relative == "." || (relative != ".." && !strings.HasPrefix(relative, ".."+string(os.PathSeparator)) && !filepath.IsAbs(relative)) {
		return checkpoint, errors.Join(ErrUnsafePath, err)
	}
	parent, err := openRuntimeRoot(filepath.Dir(absolute))
	if err != nil {
		return checkpoint, err
	}
	defer parent.Close()
	check := func(stage string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := lock.Verify(root, "instance.lock"); err != nil {
			return err
		}
		if point != nil {
			return point(stage)
		}
		return nil
	}
	if err := check("validated"); err != nil {
		return checkpoint, err
	}
	// Exclusive creation prevents adopting an installation or a failed recovery.
	name := filepath.Base(absolute)
	if err := parent.Mkdir(name, 0700); err != nil {
		return checkpoint, err
	}
	file, err := parent.Open(name)
	if err != nil {
		return checkpoint, err
	}
	err = errors.Join(protectSecret(absolute, file, true, true), file.Close())
	if err != nil {
		return checkpoint, err
	}
	destination, err := privateDirectory(parent, name, false)
	if err != nil {
		return checkpoint, err
	}
	defer destination.Close()
	manifest, err := json.Marshal(recoveryManifest{Format: 1, TargetRoot: absolute, Checkpoint: checkpoint})
	if err != nil {
		return checkpoint, err
	}
	if err := writePrivateFile(destination, recoveryPending, append(manifest, '\n')); err != nil {
		return checkpoint, err
	}
	if err := errors.Join(platform.SyncDirectory(destination), platform.SyncDirectory(parent), check("prepared")); err != nil {
		return checkpoint, err
	}
	available, err := platform.AvailableBytes(destination)
	if err != nil || uint64(checkpoint.DatabaseSize+(1<<20)) > available {
		return checkpoint, errors.Join(ErrCheckpoint, err)
	}
	data, err := privateDirectory(destination, "data", true)
	if err != nil {
		return checkpoint, err
	}
	defer data.Close()
	source, err := root.OpenRoot(filepath.Join("data", "migration-checkpoints", id))
	if err != nil {
		return checkpoint, err
	}
	defer source.Close()
	if err := copyCheckpointDatabase(ctx, source, data, checkpoint); err != nil {
		return checkpoint, err
	}
	key, err := readCheckpointKey(root, checkpoint.KeySHA256)
	if err != nil {
		return checkpoint, err
	}
	if key != nil {
		secrets, err := privateDirectory(destination, "secrets", true)
		if err != nil {
			return checkpoint, err
		}
		err = errors.Join(writePrivateFile(secrets, "instance.key", key), platform.SyncDirectory(secrets), secrets.Close())
		if err != nil {
			return checkpoint, err
		}
	}
	if err := check("copied"); err != nil {
		return checkpoint, err
	}
	if err := validateCheckpointDatabase(ctx, filepath.Join(data.Name(), "panel.sqlite"), checkpoint.FromSchema, checkpoint.KeySHA256); err != nil {
		return checkpoint, err
	}
	if _, err := readCheckpointKey(destination, checkpoint.KeySHA256); err != nil {
		return checkpoint, err
	}
	if err := errors.Join(platform.SyncDirectory(data), platform.SyncDirectory(destination), check("verified")); err != nil {
		return checkpoint, err
	}
	if err := destination.Rename(recoveryPending, recoveryComplete); err != nil {
		return checkpoint, err
	}
	if err := platform.SyncDirectory(destination); err != nil {
		return checkpoint, errors.Join(err, destination.Rename(recoveryComplete, recoveryPending), platform.SyncDirectory(destination))
	}
	return checkpoint, nil
}

func copyCheckpointDatabase(ctx context.Context, source, destination *os.Root, checkpoint MigrationCheckpoint) error {
	input, err := privateFile(source, "panel.sqlite", os.O_RDONLY, MaxCheckpointSize)
	if err != nil {
		return err
	}
	defer input.Close()
	output, err := destination.OpenFile("panel.sqlite", os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer output.Close()
	if err := protectSecret(filepath.Join(destination.Name(), "panel.sqlite"), output, true, false); err != nil {
		return err
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	var size int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := input.Read(buffer)
		size += int64(n)
		if size > checkpoint.DatabaseSize {
			return ErrCheckpoint
		}
		written, err := output.Write(buffer[:n])
		if err != nil {
			return err
		}
		if written != n {
			return io.ErrShortWrite
		}
		hash.Write(buffer[:n])
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return readErr
		}
	}
	if size != checkpoint.DatabaseSize || hex.EncodeToString(hash.Sum(nil)) != checkpoint.DatabaseSHA256 {
		return ErrCheckpoint
	}
	return errors.Join(output.Sync(), output.Close())
}
