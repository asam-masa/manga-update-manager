package platform

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

type restoreRecordPublication uint8

const (
	restoreRecordNotAttempted restoreRecordPublication = iota
	restoreRecordCollision
	restoreRecordPublicationUnknown
	restoreRecordPublished
)

type restoreRecordPublicationOps struct {
	prepare func(context.Context, windows.Handle, string, []byte) (restoreRecordCandidate, error)
	rename  func(windows.Handle, string) error
	verify  func(context.Context, windows.Handle, restoreRecordCandidate, string) error
	sync    func(windows.Handle) error
	close   func(windows.Handle) error
}

// publishRestoreRecord borrows the verified record directory and storage lock.
// The caller reserves exclusive use of the directory enumeration cursor and
// decides when this record can be published. A late cancellation can accompany
// an observed publication. The caller must check both the state and error.
func publishRestoreRecord(ctx context.Context, parent windows.Handle, name string, body []byte) (restoreRecordPublication, error) {
	return publishRestoreRecordWithOps(ctx, parent, name, body, restoreRecordPublicationOps{
		prepareRestoreRecordCandidate, renameRestoreRecordNoReplace, verifyPublishedRestoreRecord,
		windows.FlushFileBuffers, windows.CloseHandle,
	})
}

func publishRestoreRecordWithOps(ctx context.Context, parent windows.Handle, name string, body []byte,
	ops restoreRecordPublicationOps) (state restoreRecordPublication, err error) {
	candidate, err := ops.prepare(ctx, parent, name, body)
	if err != nil {
		return restoreRecordNotAttempted, err
	}
	defer func() {
		if closeErr := ops.close(candidate.handle); closeErr != nil {
			if state == restoreRecordPublished {
				state = restoreRecordPublicationUnknown
			}
			err = errors.Join(err, errRestoreRecordRelease, closeErr)
		}
		err = errors.Join(err, ctx.Err())
		if err != nil {
			err = fmt.Errorf("publish restore record %q from candidate %q: %w", name, candidate.name, err)
		}
	}()
	if err := ctx.Err(); err != nil {
		return restoreRecordNotAttempted, err
	}
	if err := ops.rename(candidate.handle, name); err != nil {
		if err == windows.STATUS_OBJECT_NAME_COLLISION {
			return restoreRecordCollision, err
		}
		return restoreRecordPublicationUnknown, err
	}
	// Renaming is irreversible here. Finish observing and releasing the
	// published candidate even when cancellation arrives during the rename.
	if err := ops.verify(context.WithoutCancel(ctx), parent, candidate, name); err != nil {
		return restoreRecordPublicationUnknown, err
	}
	if err := ops.sync(candidate.handle); err != nil {
		return restoreRecordPublicationUnknown, err
	}
	return restoreRecordPublished, nil
}

func verifyPublishedRestoreRecord(ctx context.Context, parent windows.Handle, candidate restoreRecordCandidate, name string) error {
	var matched restoreRecordDirectoryEntry
	matches := 0
	unpublished := false
	err := walkRestoreRecordDirectory(ctx, parent, func(entry restoreRecordDirectoryEntry) {
		if strings.EqualFold(entry.Name, name) {
			matched = entry
			matches++
		} else if entry.Name != restore.PlanName && entry.Name != restore.CompletionName {
			unpublished = true
		}
	})
	if err != nil {
		return err
	}
	if unpublished || matches != 1 || !matchesRestoreRecordName(matched, name) ||
		matched.FileID != candidate.identity.FileID {
		return errRestoreRecordMismatch
	}
	if err := matchOpenRestoreRecordChild(parent, candidate.handle, matched); err != nil {
		return err
	}
	id, err := restoreRecordHandleIdentity(candidate.handle)
	if err != nil {
		return err
	}
	if id != candidate.identity {
		return errRestoreRecordMismatch
	}
	return nil
}
