package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// HeldCompletedRestoreDatabase owns a read-only file handle. The caller
// retains the storage lock and parent until it finishes using and closing
// this owner. Close must wait for every borrower to finish.
type HeldCompletedRestoreDatabase struct {
	file      *os.File
	size      int64
	once      sync.Once
	err       error
	parents   *BackupDirectoryGuard
	directory string
	closed    bool
}

type completedRestoreDatabaseReader struct{ file *os.File }

func (r completedRestoreDatabaseReader) ReadAt(p []byte, offset int64) (int, error) {
	return r.file.ReadAt(p, offset)
}

// ReaderAt borrows the held file and its observed size.
func (d *HeldCompletedRestoreDatabase) ReaderAt() (io.ReaderAt, int64) {
	return completedRestoreDatabaseReader{file: d.file}, d.size
}

func (d *HeldCompletedRestoreDatabase) Close() error {
	d.once.Do(func() {
		d.closed = true
		if err := d.file.Close(); err != nil {
			d.err = errors.Join(errRestoreRecordRelease, err)
		}
		if d.parents != nil {
			d.err = errors.Join(d.err, d.parents.Close())
		}
	})
	return d.err
}

// HoldCompletedRestoreDatabase retains the database and its parents. The
// caller must own the storage lock and serialize use, checks and Close.
func HoldCompletedRestoreDatabase(ctx context.Context, directory string, decision restore.Decision, plan *restore.Plan) (*HeldCompletedRestoreDatabase, error) {
	if _, err := coverDirectoryPrefixes(directory); err != nil {
		return nil, err
	}
	parents, err := HoldBackupDirectory(ctx, filepath.Join(directory, restore.ActiveDirectory))
	if err != nil {
		return nil, err
	}
	parent := parents.handles[len(parents.handles)-1]
	if err := verifyRestoreRecordParent(parent, directory); err != nil {
		return nil, errors.Join(err, parents.Close())
	}
	owner, err := holdCompletedRestoreDatabase(ctx, parent, decision, plan)
	if err != nil {
		return nil, errors.Join(err, parents.Close())
	}
	owner.parents, owner.directory = parents, directory
	return owner, nil
}

// CheckStandalone verifies the held DB and its parent before or after SQL use.
func (d *HeldCompletedRestoreDatabase) CheckStandalone(ctx context.Context) error {
	if d.closed || d.parents == nil {
		return os.ErrClosed
	}
	parent := d.parents.handles[len(d.parents.handles)-1]
	if err := verifyRestoreRecordParent(parent, d.directory); err != nil {
		return err
	}
	return checkCompletedRestoreDatabaseStandalone(ctx, parent, d)
}

// holdCompletedRestoreDatabase borrows a verified storage directory and
// requires exclusive use of the parent's enumeration cursor.
func holdCompletedRestoreDatabase(ctx context.Context, parent windows.Handle, decision restore.Decision, plan *restore.Plan) (_ *HeldCompletedRestoreDatabase, err error) {
	if decision != restore.CompleteCandidate || plan == nil {
		return nil, restore.ErrCompletedPlacement
	}
	const name = "manga.sqlite"
	handle, missing, err := matchHeldDirectoryChild(ctx, parent, name, false)
	if err != nil {
		return nil, err
	}
	if missing {
		return nil, restore.ErrCompletedPlacement
	}
	file := os.NewFile(uintptr(handle), name)
	if file == nil {
		return nil, errors.Join(windows.ERROR_INVALID_HANDLE, closeRestorePlacementChild(handle))
	}
	owner := &HeldCompletedRestoreDatabase{file: file}
	defer func() {
		if err != nil {
			err = errors.Join(err, owner.Close(), ctx.Err())
		}
	}()
	id, err := restoreRecordHandleIdentity(handle)
	if err != nil {
		return nil, err
	}
	expected := plan.NewDatabase.Identity
	if fmt.Sprintf("%016x", id.VolumeSerial) != expected.VolumeSerial || fmt.Sprintf("%x", id.FileID[:]) != expected.FileID {
		return nil, restore.ErrCompletedPlacement
	}
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner.size = info.Size()
	return owner, nil
}
