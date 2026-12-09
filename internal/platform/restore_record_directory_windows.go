package platform

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"unsafe"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// restoreRecordDirectory owns the record directory and its held ancestors.
// Close only releases handles. The caller keeps the storage instance lock.
type restoreRecordDirectory struct {
	handle       windows.Handle
	closeChild   func(windows.Handle) error
	closeParents func() error
	once         sync.Once
	err          error
}

func (d *restoreRecordDirectory) Close() error {
	d.once.Do(func() {
		if d.handle != 0 {
			if err := d.closeChild(d.handle); err != nil {
				d.err = errors.Join(errRestoreRecordRelease, err)
			}
		}
		d.err = errors.Join(d.err, d.closeParents())
	})
	return d.err
}

// createRestoreRecordDirectory creates a new restore-active under a validated
// storage path. Any created directory survives failure or cancellation.
func createRestoreRecordDirectory(ctx context.Context, storagePath string) (_ *restoreRecordDirectory, err error) {
	if _, err := coverDirectoryPrefixes(storagePath); err != nil {
		return nil, err
	}
	path := filepath.Join(storagePath, restore.ActiveDirectory)
	parents, err := HoldBackupDirectory(ctx, path)
	if err != nil {
		return nil, err
	}
	owner := &restoreRecordDirectory{closeChild: windows.CloseHandle, closeParents: parents.Close}
	defer func() {
		if err != nil {
			err = fmt.Errorf("create restore record directory %q: %w", path, errors.Join(err, owner.Close(), ctx.Err()))
		}
	}()
	parent := parents.handles[len(parents.handles)-1]
	if err := verifyRestoreRecordParent(parent, storagePath); err != nil {
		return nil, err
	}
	_, count, err := listRestoreRecordDirectoryName(ctx, parent, restore.ActiveDirectory)
	if err != nil {
		return nil, err
	}
	if count != 0 {
		return nil, windows.STATUS_OBJECT_NAME_COLLISION
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	owner.handle, err = createRestoreRecordDirectoryChild(parent, restore.ActiveDirectory,
		windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, windows.FILE_SHARE_READ)
	if err != nil {
		return nil, err
	}
	if err := checkRestoreRecordChild(owner.handle, true); err != nil {
		return nil, err
	}
	entry, count, err := listRestoreRecordDirectoryName(ctx, parent, restore.ActiveDirectory)
	if err != nil {
		return nil, err
	}
	if count != 1 || !matchesRestoreRecordName(entry, restore.ActiveDirectory) {
		return nil, errRestoreRecordMismatch
	}
	if err := matchOpenRestoreRecordChild(parent, owner.handle, entry); err != nil {
		return nil, err
	}
	if err := verifyRestoreRecordParent(parent, storagePath); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return owner, nil
}

func listRestoreRecordDirectoryName(ctx context.Context, parent windows.Handle, name string) (entry restoreRecordDirectoryEntry, count int, err error) {
	err = walkRestoreRecordDirectory(ctx, parent, func(candidate restoreRecordDirectoryEntry) {
		if strings.EqualFold(candidate.Name, name) {
			entry = candidate
			count++
		}
	})
	return entry, count, err
}

// createRestoreRecordDirectoryChild requires a validated single component.
func createRestoreRecordDirectoryChild(parent windows.Handle, component string, access, share uint32) (windows.Handle, error) {
	name, err := windows.NewNTUnicodeString(component)
	if err != nil {
		return 0, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{
		Length:        uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})),
		RootDirectory: parent,
		ObjectName:    name,
		Attributes:    windows.OBJ_DONT_REPARSE | windows.OBJ_CASE_INSENSITIVE,
	}
	var status windows.IO_STATUS_BLOCK
	var handle windows.Handle
	err = windows.NtCreateFile(&handle, access,
		&attributes, &status, nil, windows.FILE_ATTRIBUTE_NORMAL, share, windows.FILE_CREATE,
		windows.FILE_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return 0, err
	}
	return handle, nil
}
