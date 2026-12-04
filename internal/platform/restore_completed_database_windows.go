package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// HeldCompletedRestoreDatabase owns a read-only file handle. The caller
// retains the storage lock and parent until it finishes using and closing
// this owner. Close must wait for every borrower to finish.
type HeldCompletedRestoreDatabase struct {
	file *os.File
	size int64
	once sync.Once
	err  error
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
		if err := d.file.Close(); err != nil {
			d.err = errors.Join(errRestoreRecordRelease, err)
		}
	})
	return d.err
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
