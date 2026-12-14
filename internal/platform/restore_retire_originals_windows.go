package platform

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// RetireRestoreOriginals requires the storage lock and closed normal DB
// connections. It leaves partial moves and records for startup recovery.
func RetireRestoreOriginals(ctx context.Context, directory string, plan restore.Plan) (err error) {
	if _, err := coverDirectoryPrefixes(directory); err != nil {
		return err
	}
	body, _, err := restore.EncodeRecordPair(plan)
	if err != nil {
		return err
	}
	guard, err := HoldBackupDirectory(ctx, filepath.Join(directory, restore.ActiveDirectory))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guard.Close(), ctx.Err()) }()
	storage := guard.handles[len(guard.handles)-1]
	if err := verifyRestoreRecordParent(storage, directory); err != nil {
		return err
	}
	records, err := acquireHeldRestoreRecords(ctx, storage)
	if err != nil {
		return err
	}
	if records.unpublished != restore.Absent || records.files[0].State != restore.Present ||
		records.files[1].State != restore.Absent || !bytes.Equal(records.files[0].Bytes, body) {
		return errRestoreRecordMismatch
	}
	originals, err := observeRestorePlanOriginals(ctx, storage)
	if err != nil {
		return err
	}
	if originals.database != plan.OldDatabase || (originals.covers == nil) != (plan.OldCovers == nil) ||
		originals.covers != nil && *originals.covers != *plan.OldCovers {
		return restore.ErrIncompletePlacement
	}
	retirement, err := prepareRestoreRetirement(ctx, storage, plan.RestoreID)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, retirement.Close()) }()
	result, err := retireRestoreDatabase(ctx, storage, retirement.handle, plan.OldDatabase)
	if err != nil || !result.confirmed {
		return errors.Join(restore.ErrIncompletePlacement, err)
	}
	if plan.OldCovers != nil {
		result, err := retireRestoreCovers(ctx, storage, retirement.handle, *plan.OldCovers)
		if err != nil || !result.confirmed {
			return errors.Join(restore.ErrIncompletePlacement, err)
		}
	} else {
		for range 2 {
			for _, parent := range [...]windows.Handle{storage, retirement.handle} {
				observed := observeRestorePlacement(ctx, parent, "covers", restore.PlacementDirectory)
				if observed.State != restore.Absent || observed.Err != nil {
					return errors.Join(restore.ErrIncompletePlacement, observed.Err, ctx.Err())
				}
			}
		}
	}
	return verifyRestoreRecordParent(storage, directory)
}
