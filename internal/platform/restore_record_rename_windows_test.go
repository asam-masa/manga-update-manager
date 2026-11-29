package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestRenameRestoreRecordNoReplace(t *testing.T) {
	for _, name := range []string{restore.PlanName, restore.CompletionName} {
		t.Run(name, func(t *testing.T) {
			directory, err := backupHandlePath(openRestoreTestDirectory(t, t.TempDir()))
			if err != nil {
				t.Fatal(err)
			}
			target := filepath.Join(directory, name)
			create := func(body string) *BackupTemp {
				t.Helper()
				candidate, err := CreateBackupTemp(context.Background(), target)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := candidate.Close(); err != nil {
						t.Error(err)
					}
				})
				if _, err := candidate.Write([]byte(body)); err != nil {
					t.Fatal(err)
				}
				return candidate
			}
			check := func(path, want string) {
				t.Helper()
				got, err := os.ReadFile(path)
				if err != nil || string(got) != want {
					t.Fatalf("record at %s: got %q, err=%v", path, got, err)
				}
			}
			candidate := create("first record")
			handle := windows.Handle(candidate.file.Fd())
			if err := renameRestoreRecordNoReplace(handle, "../"+name); err == nil {
				t.Fatal("accepted a path as a fixed name")
			}
			before, err := restoreRecordHandleIdentity(handle)
			if err != nil {
				t.Fatal(err)
			}
			if err := renameRestoreRecordNoReplace(handle, name); err != nil {
				t.Fatal(err)
			}
			after, err := restoreRecordHandleIdentity(handle)
			if err != nil || before != after {
				t.Fatalf("physical identity changed: before=%+v after=%+v err=%v", before, after, err)
			}
			if err := candidate.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(candidate.Path()); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("prior name did not disappear: %v", err)
			}
			check(target, "first record")

			collision := create("second record")
			err = renameRestoreRecordNoReplace(windows.Handle(collision.file.Fd()), name)
			if !errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) {
				t.Fatalf("same-name publication: %v", err)
			}
			if err := collision.Close(); err != nil {
				t.Fatal(err)
			}
			check(target, "first record")
			check(collision.Path(), "second record")
		})
	}
}
