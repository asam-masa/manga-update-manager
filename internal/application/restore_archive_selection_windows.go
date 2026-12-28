package application

import (
	"context"
	"errors"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/platform"
)

// RestoreArchiveSelection is an observation for the App's selection state.
// It does not grant permission to prepare or restore an archive.
type RestoreArchiveSelection struct {
	Identity platform.BackupTempIdentity
	Manifest backup.Manifest
}

// InspectRestoreArchive verifies the selected archive on a single retained
// handle and returns results only after source release is confirmed.
func InspectRestoreArchive(ctx context.Context, path string) (RestoreArchiveSelection, error) {
	return inspectRestoreArchive(ctx, path, restorePreparationOperations())
}

func inspectRestoreArchive(ctx context.Context, path string, ops restorePrepareOps) (result RestoreArchiveSelection, err error) {
	if err := ctx.Err(); err != nil {
		return result, err
	}
	source, err := ops.open(ctx, path)
	if err != nil {
		return result, err
	}
	if source == nil {
		return result, platform.ErrRestoreSource
	}
	defer func() {
		release, closeErr := ops.close(source)
		err = errors.Join(err, ctx.Err())
		if !release.Confirmed() || closeErr != nil {
			detail := &RestorePrepareError{OriginalErr: err, SourceErr: closeErr, SourceRelease: release}
			if !release.Confirmed() {
				detail.SourceErr = errors.Join(platform.ErrRestoreSourceRelease, closeErr)
				detail.retainedSource = source
			}
			err = detail
		}
		if err != nil {
			result = RestoreArchiveSelection{}
		}
	}()
	manifest, _, err := inspectHeldRestoreArchive(ctx, source, ops)
	if err != nil {
		return result, err
	}
	return RestoreArchiveSelection{Identity: source.Identity(), Manifest: manifest}, nil
}

func inspectHeldRestoreArchive(ctx context.Context, source *platform.RestoreSource, ops restorePrepareOps) (backup.Manifest, int64, error) {
	size, err := source.Size(ctx)
	if err != nil {
		return backup.Manifest{}, 0, err
	}
	if err := ops.verify(ctx, source); err != nil {
		return backup.Manifest{}, 0, err
	}
	manifest, err := ops.validate(source.Reader(ctx), size)
	if err != nil {
		return backup.Manifest{}, 0, err
	}
	if err := errors.Join(ops.verify(ctx, source), ctx.Err()); err != nil {
		return backup.Manifest{}, 0, err
	}
	return manifest, size, nil
}
