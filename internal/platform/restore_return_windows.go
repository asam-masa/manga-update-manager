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

type heldRetiredRestoreObject struct {
	root, directory, object windows.Handle
	name                    string
	kind                    restore.PlacementKind
}

func (held *heldRetiredRestoreObject) close() (err error) {
	for _, handle := range [...]windows.Handle{held.object, held.directory, held.root} {
		if handle != 0 {
			err = errors.Join(err, closeRestorePlacementChild(handle))
		}
	}
	*held = heldRetiredRestoreObject{}
	return err
}

// holdRetiredRestoreObject borrows the verified storage and its enumeration
// cursor under the storage lock. The caller owns the successful result.
func holdRetiredRestoreObject(ctx context.Context, storage windows.Handle, restoreID string, candidate restoreReturnCandidate) (result *heldRetiredRestoreObject, err error) {
	if !validRestorePlacementID(restoreID) || candidate.identity == (restore.FileIdentity{}) {
		return nil, restore.ErrIncompletePlacement
	}
	held := &heldRetiredRestoreObject{}
	switch candidate.kind {
	case returnOriginalDatabase:
		held.name, held.kind = "manga.sqlite", restore.PlacementFile
	case returnOriginalCovers:
		held.name, held.kind = "covers", restore.PlacementDirectory
	default:
		return nil, restore.ErrIncompletePlacement
	}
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
	held.object, err = holdRestoreMoveChild(ctx, held.directory, held.name, held.kind == restore.PlacementDirectory, candidate.identity)
	if err != nil {
		return nil, err
	}
	return held, nil
}

// restoreOriginalObject borrows the verified storage root and its cursor
// under the storage lock. The root must permit listing and traversal, with
// read/write sharing and no delete sharing so it can also be the rename target.
func restoreOriginalObject(ctx context.Context, storage windows.Handle, restoreID string, candidate restoreReturnCandidate) (result restoreFileMoveResult, err error) {
	held, err := holdRetiredRestoreObject(ctx, storage, restoreID, candidate)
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
	object := held.object
	held.object = 0
	return moveHeldRestoreObject(ctx, held.directory, storage, object, held.name, held.name, held.kind, candidate.identity)
}

// moveHeldRestoreObject consumes the source handle and borrows both parent
// handles under the storage lock. A confirmed placement never clears an error.
func moveHeldRestoreObject(ctx context.Context, source, destination, object windows.Handle, sourceName, destinationName string,
	kind restore.PlacementKind, identity restore.FileIdentity) (result restoreFileMoveResult, err error) {
	defer func() {
		if !result.attempted {
			err = errors.Join(err, closeRestorePlacementChild(object), ctx.Err())
		}
	}()
	return moveRestoreObject(ctx, source, destination, object, sourceName, destinationName, kind, identity,
		func() error { return closeRestorePlacementChild(object) })
}

// moveRestoreObject releases the source through its owner once a rename is
// attempted. Before that point the caller still owns the source.
func moveRestoreObject(ctx context.Context, source, destination, object windows.Handle, sourceName, destinationName string,
	kind restore.PlacementKind, identity restore.FileIdentity, release func() error) (result restoreFileMoveResult, err error) {
	defer func() { err = errors.Join(err, ctx.Err()) }()
	target := observeRestorePlacement(ctx, destination, destinationName, kind)
	if target.State != restore.Absent || target.Err != nil {
		return result, fmt.Errorf("confirm restore destination %s absent: %w", destinationName, errors.Join(restore.ErrIncompletePlacement, target.Err))
	}
	if err := checkRestoreRecordChild(destination, true); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	result.attempted = true
	moveErr := renameHeldRestoreObjectNoReplace(object, destination, destinationName)
	closeErr := release()
	if closeErr != nil {
		return result, errors.Join(moveErr, closeErr)
	}
	checkContext := context.WithoutCancel(ctx)
	for range 2 {
		moved := observeRestorePlacement(checkContext, destination, destinationName, kind)
		left := observeRestorePlacement(checkContext, source, sourceName, kind)
		if moved.Err != nil || left.Err != nil || moved.State != restore.Present ||
			moved.Identity != identity || left.State != restore.Absent {
			return result, fmt.Errorf("confirm restore move to %s: %w", destinationName, errors.Join(restore.ErrIncompletePlacement, moveErr, moved.Err, left.Err))
		}
	}
	result.confirmed = true
	return result, moveErr
}

// recoverIncompleteRestore borrows the verified, move-compatible storage
// handle and its enumeration cursor under the caller's storage lock.
func recoverIncompleteRestore(ctx context.Context, storage windows.Handle, decision restore.Decision, plan *restore.Plan) (incompleteRestorePlacement, error) {
	staged, err := evacuateRestoreSet(ctx, storage, decision, plan)
	if err != nil {
		return incompleteRestorePlacement{}, err
	}
	return returnRestoreOriginals(ctx, storage, decision, plan, staged)
}

// returnRestoreOriginals borrows the verified, move-compatible storage
// handle and its enumeration cursor under the caller's storage lock.
func returnRestoreOriginals(ctx context.Context, storage windows.Handle, decision restore.Decision, plan *restore.Plan, staged incompleteRestorePlacement) (incompleteRestorePlacement, error) {
	current, err := locateIncompleteRestorePlacement(ctx, storage, decision, plan)
	if err != nil {
		return incompleteRestorePlacement{}, err
	}
	if !sameIncompleteRestorePlacement(current, staged) {
		return incompleteRestorePlacement{}, fmt.Errorf("restore placement changed before original return: %w", restore.ErrIncompletePlacement)
	}
	for {
		if err := ctx.Err(); err != nil {
			return incompleteRestorePlacement{}, err
		}
		candidate, err := nextRestoreReturn(plan, current)
		if err != nil {
			return incompleteRestorePlacement{}, err
		}
		// Do not begin even the DB move when the original set cannot be
		// restored without first resolving an occupied covers directory.
		if current.originals.Covers.LiveOccupied {
			return incompleteRestorePlacement{}, fmt.Errorf("live covers blocks original restore return: %w", restore.ErrIncompletePlacement)
		}
		switch candidate.kind {
		case restoreOriginalsInPlace:
			return current, nil
		case returnOriginalDatabase:
			current.originals.Database.Location = restore.OriginalLive
		case returnOriginalCovers:
			current.originals.Covers.Location = restore.OriginalLive
			current.liveCovers = candidate.identity
		default:
			return incompleteRestorePlacement{}, restore.ErrIncompletePlacement
		}
		result, err := restoreOriginalObject(ctx, storage, plan.RestoreID, candidate)
		if err != nil {
			return incompleteRestorePlacement{}, err
		}
		if !result.attempted || !result.confirmed {
			return incompleteRestorePlacement{}, restore.ErrIncompletePlacement
		}
		observed, err := locateIncompleteRestorePlacement(ctx, storage, decision, plan)
		if err != nil {
			return incompleteRestorePlacement{}, err
		}
		if !sameIncompleteRestorePlacement(observed, current) {
			return incompleteRestorePlacement{}, fmt.Errorf("restore placement changed outside the selected return: %w", restore.ErrIncompletePlacement)
		}
		current = observed
	}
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
