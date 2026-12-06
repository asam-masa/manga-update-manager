package platform

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestMoveHeldRestoreFileToStage(t *testing.T) {
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	open := func(path string, access, share, flags uint32) windows.Handle {
		t.Helper()
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		handle, err := windows.CreateFile(name, access, share, nil, windows.OPEN_EXISTING, flags, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := windows.CloseHandle(handle); err != nil {
				t.Error(err)
			}
		})
		return handle
	}
	parent := open(workspace, windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, windows.FILE_FLAG_BACKUP_SEMANTICS)
	sourcePath := filepath.Join(root, "manga.sqlite")
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(sourcePath, "new")
	source := open(sourcePath, windows.DELETE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ, 0)
	before, err := restoreRecordHandleIdentity(source)
	if err != nil {
		t.Fatal(err)
	}
	stagedID := strings.Repeat("a", 32)
	destination := filepath.Join(workspace, ".manga-update-restore-"+stagedID+".partial")
	write(destination, "already here")
	if err := moveHeldRestoreFileToStage(source, parent, stagedID); !errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) {
		t.Fatalf("expected name collision, got %v", err)
	}
	if contents, err := os.ReadFile(destination); err != nil || string(contents) != "already here" {
		t.Fatalf("destination changed: %q, %v", contents, err)
	}
	if err := moveHeldRestoreFileToStage(source, parent, "../wrong"); !errors.Is(err, errInvalidRestorePlacementID) {
		t.Fatalf("expected invalid ID, got %v", err)
	}
	if err := os.Remove(destination); err != nil {
		t.Fatal(err)
	}
	if err := moveHeldRestoreFileToStage(source, parent, stagedID); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sourcePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source still visible: %v", err)
	}
	moved := open(destination, windows.FILE_READ_ATTRIBUTES, windows.FILE_SHARE_READ|windows.FILE_SHARE_DELETE, 0)
	after, err := restoreRecordHandleIdentity(moved)
	if err != nil || after != before {
		t.Fatalf("moved identity=%+v err=%v want=%+v", after, err, before)
	}
}
