package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

type restoreRecordArchiveResult struct {
	attempted bool
	// confirmed reports placement only. The returned error includes the
	// operation and release outcomes and determines overall success.
	confirmed bool
}

// archiveRestoreRecords borrows validated storage and its enumeration cursor
// under the storage lock. The caller must have verified the candidate's
// outcome and supply the observations used in that verification.
func archiveRestoreRecords(ctx context.Context, storage windows.Handle, decision restore.Decision, expected restoreRecordObservations) (restoreRecordArchiveResult, error) {
	return archiveRestoreRecordsWithRename(ctx, storage, decision, expected, renameHeldRestoreObjectNoReplace)
}

func archiveRestoreRecordsWithRename(ctx context.Context, storage windows.Handle, decision restore.Decision, expected restoreRecordObservations,
	rename func(windows.Handle, windows.Handle, string) error) (result restoreRecordArchiveResult, err error) {
	classified, plan, err := classifyAcquiredRestoreRecords(ctx, expected)
	if err != nil {
		return result, err
	}
	if classified != decision || plan == nil || !validRestorePlacementID(plan.RestoreID) ||
		expected.identities.active == (BackupWorkDirectoryIdentity{}) {
		return result, errRestoreRecordMismatch
	}
	destination, err := prepareRestoreRecordArchiveParent(ctx, storage, decision)
	if err != nil {
		return result, err
	}
	defer func() {
		if closeErr := destination.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("release restore record archive parents: %w", closeErr))
		}
		err = errors.Join(err, ctx.Err())
	}()

	source, missing, err := matchHeldDirectoryChildWithAccess(ctx, storage, restore.ActiveDirectory, true,
		windows.DELETE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, windows.FILE_SHARE_READ)
	if err != nil || missing {
		return result, errors.Join(err, errRestoreRecordMismatch)
	}
	attempted, moveErr := attemptRestoreRecordArchive(ctx, storage, source, destination.handle, plan.RestoreID, expected, rename)
	result.attempted = attempted
	closeErr := closeRestorePlacementChild(source)
	if closeErr != nil {
		return result, errors.Join(moveErr, fmt.Errorf("release restore record move source: %w", closeErr), ctx.Err())
	}
	if !attempted {
		return result, errors.Join(moveErr, ctx.Err())
	}
	confirmErr := confirmRestoreRecordArchive(context.WithoutCancel(ctx), storage, destination.handle, plan.RestoreID, expected)
	result.confirmed = confirmErr == nil
	if confirmErr != nil {
		confirmErr = fmt.Errorf("confirm restore record archive placement: %w", confirmErr)
	}
	return result, errors.Join(moveErr, confirmErr, ctx.Err())
}

func attemptRestoreRecordArchive(ctx context.Context, storage, source, destination windows.Handle, restoreID string, expected restoreRecordObservations,
	rename func(windows.Handle, windows.Handle, string) error) (bool, error) {
	id, err := restoreRecordHandleIdentity(source)
	if err != nil || id != expected.identities.active {
		return false, errors.Join(err, errRestoreRecordMismatch)
	}
	if err := requireRestoreArchiveNameAbsent(ctx, destination, restoreID); err != nil {
		return false, err
	}
	observed, err := acquireHeldRestoreRecordsAt(ctx, storage, restore.ActiveDirectory, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE)
	if err != nil {
		return false, err
	}
	if err := compareRestoreRecordObservations(expected, observed); err != nil {
		return false, err
	}
	if err := errors.Join(checkRestoreRecordChild(source, true), checkRestoreRecordChild(destination, true), ctx.Err()); err != nil {
		return false, err
	}
	if err := rename(source, destination, restoreID); err != nil {
		return true, fmt.Errorf("rename restore record directory: %w", err)
	}
	return true, nil
}

func confirmRestoreRecordArchive(ctx context.Context, storage, destination windows.Handle, restoreID string, expected restoreRecordObservations) error {
	for range 2 {
		if err := requireRestoreArchiveNameAbsent(ctx, storage, restore.ActiveDirectory); err != nil {
			return fmt.Errorf("confirm active restore record directory absent: %w", err)
		}
		if err := checkRestoreRecordChild(destination, true); err != nil {
			return err
		}
		observed, err := acquireHeldRestoreRecordsAt(ctx, destination, restoreID, windows.FILE_SHARE_READ)
		if err != nil {
			return err
		}
		if err := compareRestoreRecordObservations(expected, observed); err != nil {
			return fmt.Errorf("confirm archived restore records: %w", err)
		}
	}
	return nil
}

func requireRestoreArchiveNameAbsent(ctx context.Context, parent windows.Handle, name string) error {
	handle, missing, err := matchHeldDirectoryChild(ctx, parent, name, true)
	if err != nil {
		return err
	}
	if !missing {
		return errors.Join(windows.STATUS_OBJECT_NAME_COLLISION, closeRestorePlacementChild(handle))
	}
	return nil
}
