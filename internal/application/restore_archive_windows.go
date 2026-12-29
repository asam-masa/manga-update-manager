package application

import (
	"context"
	"errors"

	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
)

// RestoreArchiveResult retains preparation and release evidence when the
// caller must preserve the storage lock and stop normal admission.
type RestoreArchiveResult struct {
	retained *PreparedRestore
	failure  error
	cleanup  *platform.RestorePreparationCleanupResult
}

func (r RestoreArchiveResult) RequiresRestart() bool {
	return r.retained != nil || r.failure != nil
}

// RestoreFromArchive requires the storage lock and quiescent normal use.
// closeLive must confirm the old store has been closed before returning nil.
func RestoreFromArchive(ctx context.Context, source, directory string, closeLive func() error) (RestoreArchiveResult, error) {
	return restoreFromArchive(ctx, source, directory, closeLive, restorePreparationOperations())
}

func restoreFromArchive(ctx context.Context, source, directory string, closeLive func() error, ops restorePrepareOps) (RestoreArchiveResult, error) {
	if closeLive == nil {
		return RestoreArchiveResult{}, errors.New("missing live store close operation")
	}
	prepared, err := prepareRestore(ctx, source, directory, ops)
	if err != nil {
		if RestoreArchiveReleaseUnconfirmed(err) {
			return RestoreArchiveResult{failure: err}, err
		}
		return RestoreArchiveResult{}, err
	}
	expected, _, err := checkPreparedRestoreWithImages(ctx, prepared, restoreDatabaseWriteLimit)
	if err == nil {
		err = closeLive()
	}
	if err == nil {
		result, switchErr := prepared.publishPlanWithDatabaseUpdate(ctx, directory, expected, restoreDatabaseWriteLimit,
			func(ctx context.Context, plan restore.Plan) error {
				return prepared.preparation.PlaceRestoreDatabase(ctx, directory, plan)
			})
		if result.MayHavePublishedPlan() {
			return RestoreArchiveResult{retained: prepared, failure: switchErr}, switchErr
		}
		err = switchErr
	}
	cleanup, cleanupErr := prepared.Cleanup(err)
	if cleanupErr != nil {
		cause := errors.Join(err, cleanupErr)
		return RestoreArchiveResult{retained: prepared, failure: cause, cleanup: &cleanup}, cause
	}
	if RestoreArchiveReleaseUnconfirmed(err) {
		return RestoreArchiveResult{failure: err, cleanup: &cleanup}, err
	}
	return RestoreArchiveResult{}, err
}

// RestoreArchiveReleaseUnconfirmed reports restore input or work that must
// remain protected after an acquisition or release failure.
func RestoreArchiveReleaseUnconfirmed(err error) bool {
	if errors.Is(err, platform.ErrRestoreSourceRelease) || errors.Is(err, platform.ErrRestorePreparationCleanup) ||
		errors.Is(err, platform.ErrRestorePreparationFileRelease) || errors.Is(err, platform.ErrBackupWorkDirectoryRelease) ||
		errors.Is(err, platform.ErrBackupDirectoryRelease) || platform.RestoreRecordReleaseUnconfirmed(err) {
		return true
	}
	var source *platform.RestoreSourceError
	var work *platform.BackupWorkDirectoryError
	var parent *platform.BackupDirectoryHoldError
	return (errors.As(err, &source) && !source.Release.Confirmed()) ||
		(errors.As(err, &work) && !work.Release.Confirmed()) ||
		(errors.As(err, &parent) && !parent.Release.Confirmed())
}
