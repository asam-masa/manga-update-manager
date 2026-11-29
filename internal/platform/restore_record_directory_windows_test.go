package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestCreateRestoreRecordDirectory(t *testing.T) {
	storagePath, err := backupHandlePath(openRestoreTestDirectory(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireStorageLock(storagePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	owner, err := createRestoreRecordDirectory(ctx, storagePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	})
	path := filepath.Join(storagePath, restore.ActiveDirectory)
	if err := os.Rename(path, filepath.Join(storagePath, "moved")); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) &&
		!errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("rename while held: %v", err)
	}
	state, err := publishRestoreRecord(ctx, owner.handle, restore.PlanName, []byte("fixture"))
	if state != restoreRecordPublished || err != nil {
		t.Fatalf("publish inside newly created directory: state=%v err=%v", state, err)
	}
	if again, err := createRestoreRecordDirectory(ctx, storagePath); again != nil || !errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) {
		if again != nil {
			_ = again.Close()
		}
		t.Fatalf("reuse result=%v err=%v", again, err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(path, restore.PlanName))
	if err != nil || string(body) != "fixture" {
		t.Fatalf("retained record=%q err=%v", body, err)
	}
}

func TestCreateRestoreRecordDirectoryRejectsCaseVariant(t *testing.T) {
	path, err := backupHandlePath(openRestoreTestDirectory(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireStorageLock(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := os.Mkdir(filepath.Join(path, "Restore-Active"), 0700); err != nil {
		t.Fatal(err)
	}
	owner, err := createRestoreRecordDirectory(context.Background(), path)
	if owner != nil {
		_ = owner.Close()
	}
	if owner != nil || !errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) {
		t.Fatalf("case variant: owner=%v err=%v", owner, err)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}
	entries = slices.DeleteFunc(entries, func(entry os.DirEntry) bool { return entry.Name() == storageLockName })
	if len(entries) != 1 || entries[0].Name() != "Restore-Active" {
		t.Fatalf("preserved case variant: entries=%v err=%v", entries, err)
	}
}

func TestRestoreRecordDirectoryCloseRetainsBothCauses(t *testing.T) {
	var calls []string
	childFailure := errors.New("synthetic child close failure")
	parentFailure := errors.New("synthetic parent close failure")
	owner := &restoreRecordDirectory{
		handle: 1,
		closeChild: func(windows.Handle) error {
			calls = append(calls, "child")
			return childFailure
		},
		closeParents: func() error {
			calls = append(calls, "parents")
			return parentFailure
		},
	}
	for range 2 {
		err := owner.Close()
		if !errors.Is(err, childFailure) || !errors.Is(err, parentFailure) {
			t.Fatalf("release error=%v", err)
		}
	}
	if !slices.Equal(calls, []string{"child", "parents"}) {
		t.Fatalf("close calls=%v", calls)
	}
}
