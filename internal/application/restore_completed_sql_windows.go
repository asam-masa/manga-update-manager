package application

import (
	"context"
	"errors"

	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
)

type completedRestoreSQLResult struct {
	SQL restoreSQLResult

	// Both are retained on unconfirmed SQL/VFS release. The caller must
	// retain this result and the storage lock until process termination.
	database *platform.HeldCompletedRestoreDatabase
	session  *restoreSQLSession
}

func probeCompletedRestoreSQL(ctx context.Context, directory string, decision restore.Decision, plan *restore.Plan, ops restoreSQLOps) (completedRestoreSQLResult, error) {
	database, err := platform.HoldCompletedRestoreDatabase(ctx, directory, decision, plan)
	if err != nil {
		return completedRestoreSQLResult{}, errors.Join(err, ctx.Err())
	}
	if err := database.CheckStandalone(ctx); err != nil {
		return completedRestoreSQLResult{}, errors.Join(err, database.Close(), ctx.Err())
	}

	reader, size := database.ReaderAt()
	session := &restoreSQLSession{fs: &restoreSQLFS{ctx: ctx, reader: reader, size: size}}
	var result completedRestoreSQLResult
	session.run(ctx, ops, &result.SQL)
	session.release(&result.SQL)
	result.SQL.ContextErr = ctx.Err()
	if result.SQL.ReleaseErr != nil {
		result.database, result.session = database, session
		return result, result.SQL.err()
	}
	checkErr := database.CheckStandalone(context.WithoutCancel(ctx))
	closeErr := database.Close()
	return result, errors.Join(result.SQL.err(), checkErr, closeErr, ctx.Err())
}
