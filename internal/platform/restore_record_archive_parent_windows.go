package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// prepareRestoreRecordArchiveParent borrows the validated storage directory
// and its enumeration cursor under the caller's storage lock. The returned
// owner holds both archive directories until the caller finishes using them.
func prepareRestoreRecordArchiveParent(ctx context.Context, storage windows.Handle, decision restore.Decision) (_ *restoreRecordDirectory, err error) {
	var outcome string
	switch decision {
	case restore.CompleteCandidate:
		outcome = "completed"
	case restore.IncompleteCandidate:
		outcome = "rolled-back"
	default:
		return nil, fmt.Errorf("invalid restore record archive decision %d", decision)
	}
	root, err := holdOrCreateRestoreRecordArchiveChild(ctx, storage, "restore-records")
	if err != nil {
		return nil, err
	}
	owner := &restoreRecordDirectory{
		closeChild: windows.CloseHandle,
		closeParents: func() error {
			if err := windows.CloseHandle(root); err != nil {
				return errors.Join(errRestoreRecordRelease, err)
			}
			return nil
		},
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, owner.Close(), ctx.Err())
		}
	}()
	owner.handle, err = holdOrCreateRestoreRecordArchiveChild(ctx, root, outcome)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return owner, nil
}

func holdOrCreateRestoreRecordArchiveChild(ctx context.Context, parent windows.Handle, name string) (windows.Handle, error) {
	const access = windows.FILE_LIST_DIRECTORY | windows.FILE_TRAVERSE | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	handle, missing, err := matchHeldDirectoryChildWithAccess(ctx, parent, name, true, access, share)
	if err != nil || !missing {
		return handle, err
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	handle, err = createRestoreRecordDirectoryChild(parent, name, access, share)
	if err != nil {
		return 0, fmt.Errorf("create restore record archive parent %q: %w", name, err)
	}
	if err := verifyCreatedRestoreRecordArchiveChild(ctx, parent, handle, name); err != nil {
		return 0, errors.Join(err, closeRestorePlacementChild(handle))
	}
	return handle, nil
}

func verifyCreatedRestoreRecordArchiveChild(ctx context.Context, parent, child windows.Handle, name string) error {
	if err := checkRestoreRecordChild(child, true); err != nil {
		return err
	}
	entry, count, err := listRestoreRecordDirectoryName(ctx, parent, name)
	if err != nil {
		return err
	}
	if count != 1 || !matchesHeldDirectoryEntry(entry, name, true) {
		return errRestoreRecordMismatch
	}
	return errors.Join(matchOpenRestoreRecordChild(parent, child, entry), ctx.Err())
}
