package platform

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// CheckRestoreCompletedPlacement requires the caller to retain the storage
// lock and supply the decision and plan returned by record classification.
// The check covers physical placement. Its two passes are not an atomic
// observation and do not validate the database's management records.
func CheckRestoreCompletedPlacement(ctx context.Context, directory string, decision restore.Decision, plan *restore.Plan) (err error) {
	if decision != restore.CompleteCandidate || plan == nil {
		return restore.ErrCompletedPlacement
	}
	if _, err := coverDirectoryPrefixes(directory); err != nil {
		return err
	}
	guard, err := HoldBackupDirectory(ctx, filepath.Join(directory, restore.ActiveDirectory))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guard.Close(), ctx.Err()) }()
	parent := guard.handles[len(guard.handles)-1]
	if err := verifyRestoreRecordParent(parent, directory); err != nil {
		return err
	}
	if err := checkHeldCompletedRestorePlacement(ctx, parent, decision, plan); err != nil {
		return err
	}
	return verifyRestoreRecordParent(parent, directory)
}

func checkHeldCompletedRestorePlacement(ctx context.Context, parent windows.Handle, decision restore.Decision, plan *restore.Plan) error {
	return checkRestorePlacementTwice(ctx, decision, plan, func(ctx context.Context) (restore.CompletedPlacement, error) {
		return observeCompletedRestorePlacement(ctx, parent, plan)
	})
}

func checkRestorePlacementTwice(ctx context.Context, decision restore.Decision, plan *restore.Plan,
	observe func(context.Context) (restore.CompletedPlacement, error)) error {
	for pass := 1; pass <= 2; pass++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		placement, err := observe(ctx)
		if err == nil {
			err = restore.CheckCompletedPlacement(decision, plan, placement)
		}
		if err = errors.Join(err, ctx.Err()); err != nil {
			return fmt.Errorf("check restore placement pass %d: %w", pass, err)
		}
	}
	return nil
}

func observeCompletedRestorePlacement(ctx context.Context, parent windows.Handle, plan *restore.Plan) (restore.CompletedPlacement, error) {
	placement, err := observeRestoreDatabasePlacement(ctx, parent, plan)
	if err != nil {
		return restore.CompletedPlacement{}, err
	}
	images, err := observeRestoreImagePlacement(ctx, parent, plan, false)
	if err != nil {
		return restore.CompletedPlacement{}, err
	}
	placement.LiveImages, placement.StagedImages = images.LiveImages, images.StagedImages
	return placement, nil
}
