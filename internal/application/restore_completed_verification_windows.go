package application

import (
	"context"
	"crypto/sha256"
	"database/sql/driver"

	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
)

// RecoverRestoreOnStartup checks and archives restore records with the storage
// lock already held. The returned error retains unconfirmed SQL resources.
func RecoverRestoreOnStartup(ctx context.Context, directory string) error {
	_, result, err := processRestoreRecovery(ctx, directory)
	if result.session != nil {
		return &restoreStartupReleaseError{cause: err, retained: result}
	}
	return err
}

type restoreStartupReleaseError struct {
	cause    error
	retained completedRestoreSQLResult
}

func (e *restoreStartupReleaseError) Error() string {
	return "restore SQL resources were not confirmed released"
}

func (e *restoreStartupReleaseError) Unwrap() error { return e.cause }

func (e *restoreStartupReleaseError) RestoreReleaseUnconfirmed() bool {
	return e.retained.session != nil
}

// processRestoreRecovery requires the caller's storage lock and returns the
// SQL owner even on failure. Retain it and the lock on unconfirmed release.
func processRestoreRecovery(ctx context.Context, directory string) (restore.Decision, completedRestoreSQLResult, error) {
	var result completedRestoreSQLResult
	decision, err := platform.ProcessRestoreRecords(ctx, directory, func(ctx context.Context, plan *restore.Plan) error {
		var err error
		result, err = checkCompletedRestoreDatabase(ctx, directory, restore.CompleteCandidate, plan)
		return err
	})
	return decision, result, err
}

// checkCompletedRestore requires the caller's storage lock. If SQL release is
// unconfirmed, the caller must retain the result and the lock until shutdown.
func checkCompletedRestore(ctx context.Context, directory string, decision restore.Decision, plan *restore.Plan) (completedRestoreSQLResult, error) {
	if err := platform.CheckRestoreCompletedPlacement(ctx, directory, decision, plan); err != nil {
		return completedRestoreSQLResult{}, err
	}
	return checkCompletedRestoreDatabase(ctx, directory, decision, plan)
}

func checkCompletedRestoreDatabase(ctx context.Context, directory string, decision restore.Decision, plan *restore.Plan) (completedRestoreSQLResult, error) {
	ops := preparedRestoreSQLOps()
	if len(plan.NewImages) != 0 {
		ops.check = func(ctx context.Context, session *restoreSQLSession, result *restoreSQLResult) {
			session.checkCompletedCoverRows(ctx, result, plan.NewImages)
		}
	}
	return probeCompletedRestoreSQL(ctx, directory, decision, plan, ops)
}

func (s *restoreSQLSession) checkCompletedCoverRows(ctx context.Context, result *restoreSQLResult, images []restore.StagedImage) {
	const query = `SELECT id,relative_path,state,volume_serial,file_id,byte_size,sha256
FROM main.managed_covers WHERE id=? LIMIT 2`
	for _, image := range images {
		s.compareRows(ctx, result, query, []driver.NamedValue{{Ordinal: 1, Value: image.ImageID}}, 1, 7,
			ErrRestoreCompletedCovers, func(_ int, row []driver.Value) bool {
				id, _ := row[0].(string)
				path, _ := row[1].(string)
				state, _ := row[2].(string)
				volume, _ := row[3].(string)
				fileID, _ := row[4].(string)
				size, _ := row[5].(int64)
				digest, _ := row[6].([]byte)
				return size > 0 && len(digest) == sha256.Size && matchesCompletedCover(image, id, path, state, volume, fileID)
			})
		if result.OperationErr != nil || result.ReleaseErr != nil || s.failure() != nil || ctx.Err() != nil {
			return
		}
	}
}
