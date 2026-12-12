package files

import (
	"context"
	"errors"
	"os"
)

const replaceProtocol = "windows-replace-v1"

func replaceBackup(record UpdateRecord) string { return record.Temporary + ".bak" }

func replaceState(record UpdateRecord, target Snapshot, temporary, backup *Snapshot) (string, error) {
	if target.identity == record.BeforeIdentity && target.Version == record.BeforeVersion && temporary != nil && temporary.identity == record.AfterIdentity && temporary.Version == record.AfterVersion && writeHash(string(temporary.Data)) == record.ContentSHA256 && backup == nil {
		return UpdateNotApplied, nil
	}
	if target.identity == record.AfterIdentity && target.Version == record.AfterVersion && writeHash(string(target.Data)) == record.ContentSHA256 && temporary == nil && backup != nil && backup.identity == record.BeforeIdentity && backup.Version == record.BeforeVersion {
		return UpdateApplied, nil
	}
	return "", ErrUpdateUnknown
}

func optionalUpdateFile(ctx context.Context, root *os.Root, name, logical string) (*Snapshot, error) {
	value, err := readPinned(ctx, root, name, logical)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &value, nil
}

func cleanupReplace(ctx context.Context, parent, stage *os.Root, record UpdateRecord, target Snapshot, temporary *Snapshot, outcome string) error {
	backup, err := optionalUpdateFile(ctx, stage, replaceBackup(record), record.Path)
	if err != nil {
		return errors.Join(ErrUpdateUnknown, err)
	}
	name, candidate := record.Temporary, temporary
	if outcome == UpdateApplied {
		if target.identity != record.AfterIdentity || target.Version != record.AfterVersion || writeHash(string(target.Data)) != record.ContentSHA256 || temporary != nil || backup != nil && (backup.identity != record.BeforeIdentity || backup.Version != record.BeforeVersion) {
			return ErrUpdateUnknown
		}
		name, candidate = replaceBackup(record), backup
	} else if target.identity != record.BeforeIdentity || target.Version != record.BeforeVersion || backup != nil || temporary != nil && (temporary.identity != record.AfterIdentity || temporary.Version != record.AfterVersion || writeHash(string(temporary.Data)) != record.ContentSHA256) {
		return ErrUpdateUnknown
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if candidate != nil {
		if err := removeUpdateFile(ctx, stage, name, record.Path, *candidate); err != nil {
			return err
		}
	}
	return syncUpdateCleanup(ctx, parent, stage, record, outcome)
}
