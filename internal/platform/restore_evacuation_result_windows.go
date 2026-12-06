package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

type restoreEvacuationResult struct {
	attempted bool
	confirmed bool
}

// evacuateRestoreFile borrows the verified storage and source parent under
// the caller's storage lock, and owns the file acquired for this one attempt.
// A confirmed placement does not clear any operation error or cancellation.
func evacuateRestoreFile(ctx context.Context, storage, sourceParent windows.Handle, workspaceID string, expected BackupWorkDirectoryIdentity, candidate restoreEvacuation) (restoreEvacuationResult, error) {
	source, err := holdRestoreEvacuationSource(ctx, sourceParent, candidate)
	if err != nil {
		return restoreEvacuationResult{}, err
	}
	attempted, moveErr := attemptRestoreEvacuation(ctx, storage, source, workspaceID, expected, candidate.staged.StagedID)
	result := restoreEvacuationResult{attempted: attempted}
	closeErr := closeRestorePlacementChild(source)
	if !attempted || closeErr != nil || errors.Is(moveErr, errRestoreRecordRelease) {
		return result, errors.Join(moveErr, closeErr, ctx.Err())
	}
	confirmErr := confirmRestoreEvacuation(context.WithoutCancel(ctx), storage, sourceParent, workspaceID, expected, candidate)
	result.confirmed = confirmErr == nil
	return result, errors.Join(moveErr, confirmErr, ctx.Err())
}

func confirmRestoreEvacuation(ctx context.Context, storage, sourceParent windows.Handle, workspaceID string, expected BackupWorkDirectoryIdentity, candidate restoreEvacuation) error {
	name, err := candidate.sourceName()
	if err != nil {
		return err
	}
	if !validRestorePlacementID(workspaceID) || !validRestorePlacementID(candidate.staged.StagedID) ||
		expected == (BackupWorkDirectoryIdentity{}) {
		return restore.ErrIncompletePlacement
	}
	for range 2 {
		live := observeRestorePlacement(ctx, sourceParent, name, restore.PlacementFile)
		if live.State != restore.Absent || live.Err != nil {
			return fmt.Errorf("confirm original source name absent: %w", errors.Join(restore.ErrIncompletePlacement, live.Err))
		}
		if err := confirmStagedRestoreEvacuation(ctx, storage, workspaceID, expected, candidate.staged); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func confirmStagedRestoreEvacuation(ctx context.Context, storage windows.Handle, workspaceID string, expected BackupWorkDirectoryIdentity, staged restore.StagedFile) (err error) {
	parent, missing, err := matchHeldDirectoryChild(ctx, storage, ".manga-update-backup-db-"+workspaceID, true)
	if err != nil || missing {
		return fmt.Errorf("hold workspace for move confirmation: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	defer func() { err = errors.Join(err, closeRestorePlacementChild(parent)) }()
	id, err := restoreRecordHandleIdentity(parent)
	if err != nil || id != expected {
		return fmt.Errorf("confirm moved file workspace: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	observation := observeRestorePlacement(ctx, parent, ".manga-update-restore-"+staged.StagedID+".partial", restore.PlacementFile)
	if observation.State != restore.Present || observation.Identity != staged.Identity || observation.Err != nil {
		return fmt.Errorf("confirm moved file identity: %w", errors.Join(restore.ErrIncompletePlacement, observation.Err))
	}
	return nil
}
