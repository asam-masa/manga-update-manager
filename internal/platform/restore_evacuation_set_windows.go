package platform

import (
	"context"
	"errors"
	"fmt"
	"maps"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// evacuateRestoreSet borrows the verified storage handle under the caller's
// storage lock. Failure leaves any already moved objects where they are.
func evacuateRestoreSet(ctx context.Context, storage windows.Handle, decision restore.Decision, plan *restore.Plan) (incompleteRestorePlacement, error) {
	current, err := locateIncompleteRestorePlacement(ctx, storage, decision, plan)
	if err != nil {
		return incompleteRestorePlacement{}, err
	}
	trackedCovers := false
	for _, location := range current.images {
		if location == restore.NewImageLive {
			trackedCovers = true
			break
		}
	}
	if current.originals.Covers.LiveOccupied && !trackedCovers {
		return incompleteRestorePlacement{}, fmt.Errorf("empty live covers has no move history in this recovery: %w", restore.ErrIncompletePlacement)
	}
	for {
		if err := ctx.Err(); err != nil {
			return incompleteRestorePlacement{}, err
		}
		candidate, err := nextRestoreEvacuation(plan, current)
		if err != nil {
			return incompleteRestorePlacement{}, err
		}
		if candidate.kind == 0 {
			if !current.originals.Covers.LiveOccupied {
				return current, nil
			}
			if err := discardTrackedRestoreCovers(ctx, storage, current.liveCovers); err != nil {
				return incompleteRestorePlacement{}, err
			}
			current.originals.Covers.LiveOccupied = false
			current.liveCovers = restore.FileIdentity{}
		} else if err := evacuateRestoreSetCandidate(ctx, storage, plan, current, candidate); err != nil {
			return incompleteRestorePlacement{}, err
		}
		observed, err := locateIncompleteRestorePlacement(ctx, storage, decision, plan)
		if err != nil {
			return incompleteRestorePlacement{}, err
		}
		switch candidate.kind {
		case evacuateRestoreDatabase:
			current.database = restore.NewDatabaseStaged
			current.originals.Database.LiveOccupied = false
		case evacuateRestoreImage:
			current.images[candidate.imageID] = restore.NewImageStaged
		}
		if !sameIncompleteRestorePlacement(observed, current) {
			return incompleteRestorePlacement{}, fmt.Errorf("restore placement changed outside the selected move: %w", restore.ErrIncompletePlacement)
		}
		current = observed
	}
}

func sameIncompleteRestorePlacement(a, b incompleteRestorePlacement) bool {
	return a.originals == b.originals && a.database == b.database && a.workspace == b.workspace &&
		a.liveCovers == b.liveCovers && maps.Equal(a.images, b.images)
}

// discardTrackedRestoreCovers is used only after this recovery has moved the
// recorded images out of the same observed directory.
func discardTrackedRestoreCovers(ctx context.Context, storage windows.Handle, expected restore.FileIdentity) error {
	covers, missing, err := matchHeldDirectoryChildWithAccess(ctx, storage, "covers", true,
		windows.DELETE|windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, 0)
	if err != nil || missing {
		return fmt.Errorf("hold empty restore covers: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	id, err := restoreRecordHandleIdentity(covers)
	if err == nil && imagePlacementIdentity(id.VolumeSerial, id.FileID) != expected {
		err = restore.ErrIncompletePlacement
	}
	if err == nil {
		nonempty := false
		err = walkRestoreRecordDirectory(ctx, covers, func(_ restoreRecordDirectoryEntry) {
			nonempty = true
		})
		if nonempty {
			err = errors.Join(err, restore.ErrIncompletePlacement)
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		mark := byte(1)
		err = windows.SetFileInformationByHandle(covers, windows.FileDispositionInfo, &mark, 1)
	}
	return errors.Join(err, closeRestorePlacementChild(covers), ctx.Err())
}

func evacuateRestoreSetCandidate(ctx context.Context, storage windows.Handle, plan *restore.Plan, current incompleteRestorePlacement, candidate restoreEvacuation) (err error) {
	parent := storage
	if candidate.kind == evacuateRestoreImage {
		covers, missing, openErr := matchHeldDirectoryChild(ctx, storage, "covers", true)
		if openErr != nil || missing {
			return fmt.Errorf("hold covers for restore move: %w", errors.Join(restore.ErrIncompletePlacement, openErr))
		}
		defer func() { err = errors.Join(err, closeRestorePlacementChild(covers)) }()
		id, err := restoreRecordHandleIdentity(covers)
		if err != nil || imagePlacementIdentity(id.VolumeSerial, id.FileID) != current.liveCovers {
			return fmt.Errorf("confirm covers for restore move: %w", errors.Join(restore.ErrIncompletePlacement, err))
		}
		parent = covers
	}
	result, err := evacuateRestoreFile(ctx, storage, parent, plan.WorkspaceID, current.workspace, candidate)
	if err != nil {
		return err
	}
	if !result.attempted || !result.confirmed {
		return restore.ErrIncompletePlacement
	}
	return nil
}
