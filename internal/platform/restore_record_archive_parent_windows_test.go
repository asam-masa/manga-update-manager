package platform

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestPrepareRestoreRecordArchiveParent(t *testing.T) {
	for _, tc := range []struct {
		name, outcome string
		decision      restore.Decision
		existingRoot  bool
	}{
		{"first use", "completed", restore.CompleteCandidate, false},
		{"resume with existing root", "rolled-back", restore.IncompleteCandidate, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			directory, storage := holdRestoreArchiveTestStorage(t)
			root := filepath.Join(directory, "restore-records")
			if tc.existingRoot {
				if err := os.Mkdir(root, 0700); err != nil {
					t.Fatal(err)
				}
			}
			var previous BackupWorkDirectoryIdentity
			for pass := range 2 {
				owner, err := prepareRestoreRecordArchiveParent(context.Background(), storage, tc.decision)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := owner.Close(); err != nil {
						t.Error(err)
					}
				})
				path, err := backupHandlePath(owner.handle)
				if err != nil || path != filepath.Join(root, tc.outcome) {
					t.Fatalf("held outcome path=%q err=%v", path, err)
				}
				identity, err := restoreRecordHandleIdentity(owner.handle)
				if err != nil || pass != 0 && identity != previous {
					t.Fatalf("reacquired outcome identity=%v err=%v", identity, err)
				}
				previous = identity
				if err := owner.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestPrepareRestoreRecordArchiveParentPreservesObstruction(t *testing.T) {
	for _, name := range []string{"case variant", "file", "link", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			directory, storage := holdRestoreArchiveTestStorage(t)
			root := filepath.Join(directory, "restore-records")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			entry := filepath.Join(root, "completed")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var err error
			switch name {
			case "case variant":
				entry = filepath.Join(root, "Completed")
				err = os.Mkdir(entry, 0700)
			case "file":
				err = os.WriteFile(entry, []byte("preserve"), 0600)
			case "link":
				makeRestoreArchiveTestJunction(t, entry, directory)
			case "cancelled":
				cancel()
			}
			if err != nil {
				t.Fatal(err)
			}
			owner, err := prepareRestoreRecordArchiveParent(ctx, storage, restore.CompleteCandidate)
			if owner != nil {
				t.Cleanup(func() { _ = owner.Close() })
			}
			if owner != nil || err == nil || name == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatalf("owner=%v err=%v", owner, err)
			}
			entries, err := os.ReadDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if name == "cancelled" {
				if len(entries) != 0 {
					t.Fatalf("cancelled call created an outcome directory: %v", entries)
				}
			} else if len(entries) != 1 || entries[0].Name() != filepath.Base(entry) {
				t.Fatalf("obstruction was changed: %v", entries)
			}
		})
	}
}

// Use a junction so the reparse-point test runs without symlink privilege.
func makeRestoreArchiveTestJunction(t *testing.T, path, target string) {
	t.Helper()
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	substitute, err := windows.UTF16FromString("\\??\\" + target)
	if err != nil {
		t.Fatal(err)
	}
	printName, err := windows.UTF16FromString(target)
	if err != nil {
		t.Fatal(err)
	}
	// REPARSE_DATA_BUFFER header followed by MountPointReparseBuffer.
	data := make([]byte, 16, 16+2*(len(substitute)+len(printName)))
	binary.LittleEndian.PutUint32(data[0:4], windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(data[4:6], uint16(8+2*(len(substitute)+len(printName))))
	binary.LittleEndian.PutUint16(data[10:12], uint16(2*(len(substitute)-1)))
	binary.LittleEndian.PutUint16(data[12:14], uint16(2*len(substitute)))
	binary.LittleEndian.PutUint16(data[14:16], uint16(2*(len(printName)-1)))
	for _, part := range [][]uint16{substitute, printName} {
		for _, unit := range part {
			data = binary.LittleEndian.AppendUint16(data, unit)
		}
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	var returned uint32
	err = windows.DeviceIoControl(handle, windows.FSCTL_SET_REPARSE_POINT,
		&data[0], uint32(len(data)), nil, 0, &returned, nil)
	if err := errors.Join(err, windows.CloseHandle(handle)); err != nil {
		t.Fatal(err)
	}
}

func holdRestoreArchiveTestStorage(t *testing.T) (string, windows.Handle) {
	t.Helper()
	storage := openRestoreTestDirectory(t, t.TempDir())
	directory, err := backupHandlePath(storage)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireStorageLock(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	return directory, storage
}
