package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

type restoreReturnKind uint8

const (
	returnOriginalDatabase restoreReturnKind = iota + 1
	returnOriginalCovers
	restoreLiveCoversOccupied
	restoreOriginalsInPlace
)

type restoreReturnCandidate struct {
	kind     restoreReturnKind
	identity restore.FileIdentity
}

type heldRetiredRestoreDatabase struct {
	root, directory, file windows.Handle
}

func (held *heldRetiredRestoreDatabase) close() (err error) {
	for _, handle := range [...]windows.Handle{held.file, held.directory, held.root} {
		if handle != 0 {
			err = errors.Join(err, closeRestorePlacementChild(handle))
		}
	}
	*held = heldRetiredRestoreDatabase{}
	return err
}

// holdRetiredRestoreDatabase borrows the verified storage and its enumeration
// cursor under the storage lock. The caller owns the successful result.
func holdRetiredRestoreDatabase(ctx context.Context, storage windows.Handle, restoreID string, candidate restoreReturnCandidate) (result *heldRetiredRestoreDatabase, err error) {
	if !validRestorePlacementID(restoreID) || candidate.kind != returnOriginalDatabase ||
		candidate.identity == (restore.FileIdentity{}) {
		return nil, restore.ErrIncompletePlacement
	}
	held := &heldRetiredRestoreDatabase{}
	defer func() {
		err = errors.Join(err, ctx.Err())
		if err != nil {
			err = errors.Join(err, held.close())
			result = nil
		}
	}()
	var missing bool
	held.root, missing, err = matchHeldDirectoryChild(ctx, storage, "restore-retired", true)
	if err != nil || missing {
		return nil, fmt.Errorf("hold restore retirement root: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	held.directory, missing, err = matchHeldDirectoryChild(ctx, held.root, restoreID, true)
	if err != nil || missing {
		return nil, fmt.Errorf("hold restore retirement directory: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	held.file, err = holdRestoreMoveFile(ctx, held.directory, "manga.sqlite", candidate.identity)
	if err != nil {
		return nil, err
	}
	return held, nil
}

// restoreOriginalDatabase borrows the verified storage root and its cursor
// under the storage lock. The root must permit listing and traversal, with
// read/write sharing and no delete sharing so it can also be the rename target.
func restoreOriginalDatabase(ctx context.Context, storage windows.Handle, restoreID string, candidate restoreReturnCandidate) (result restoreFileMoveResult, err error) {
	held, err := holdRetiredRestoreDatabase(ctx, storage, restoreID, candidate)
	if err != nil {
		return result, err
	}
	defer func() {
		closeErr := held.close()
		if closeErr != nil {
			result.confirmed = false
		}
		err = errors.Join(err, closeErr, ctx.Err())
	}()
	const name = "manga.sqlite"
	live := observeRestorePlacement(ctx, storage, name, restore.PlacementFile)
	if live.State != restore.Absent || live.Err != nil {
		return result, fmt.Errorf("confirm original DB destination absent: %w", errors.Join(restore.ErrIncompletePlacement, live.Err))
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.attempted = true
	moveErr := renameHeldRestoreFileNoReplace(held.file, storage, name)
	closeErr := closeRestorePlacementChild(held.file)
	held.file = 0
	if closeErr != nil {
		return result, errors.Join(moveErr, closeErr)
	}
	checkContext := context.WithoutCancel(ctx)
	for range 2 {
		restored := observeRestorePlacement(checkContext, storage, name, restore.PlacementFile)
		retired := observeRestorePlacement(checkContext, held.directory, name, restore.PlacementFile)
		if restored.Err != nil || retired.Err != nil || restored.State != restore.Present ||
			restored.Identity != candidate.identity || retired.State != restore.Absent {
			return result, fmt.Errorf("confirm original DB return: %w", errors.Join(restore.ErrIncompletePlacement, moveErr, restored.Err, retired.Err))
		}
	}
	result.confirmed = true
	return result, moveErr
}

// nextRestoreReturn uses the same plan and verified placement as evacuation.
// A result describes the next candidate or current state; callers must
// independently verify any operation and reobserve after it.
func nextRestoreReturn(plan *restore.Plan, placement incompleteRestorePlacement) (restoreReturnCandidate, error) {
	pending, err := nextRestoreEvacuation(plan, placement)
	if err != nil {
		return restoreReturnCandidate{}, err
	}
	if pending.kind != 0 {
		return restoreReturnCandidate{}, fmt.Errorf("new restore data is still live: %w", restore.ErrIncompletePlacement)
	}
	if placement.originals.Covers.LiveOccupied && placement.liveCovers == (restore.FileIdentity{}) {
		return restoreReturnCandidate{}, fmt.Errorf("unidentified live covers: %w", restore.ErrIncompletePlacement)
	}
	if placement.originals.Database.Location == restore.OriginalRetired {
		return restoreReturnCandidate{kind: returnOriginalDatabase, identity: plan.OldDatabase}, nil
	}
	if placement.originals.Covers.LiveOccupied {
		return restoreReturnCandidate{kind: restoreLiveCoversOccupied, identity: placement.liveCovers}, nil
	}
	if placement.originals.Covers.Location == restore.OriginalRetired {
		return restoreReturnCandidate{kind: returnOriginalCovers, identity: *plan.OldCovers}, nil
	}
	return restoreReturnCandidate{kind: restoreOriginalsInPlace}, nil
}
