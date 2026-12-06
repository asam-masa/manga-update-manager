package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestMoveHeldRestoreFileToStage(t *testing.T) {
	root := t.TempDir()
	storage := openRestoreTestDirectory(t, root)
	workspaceID := strings.Repeat("b", 32)
	workspaceName := ".manga-update-backup-db-" + workspaceID
	workspace := filepath.Join(root, workspaceName)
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
	ctx := context.Background()
	observed, missing, err := matchHeldDirectoryChild(ctx, storage, workspaceName, true)
	if err != nil || missing {
		t.Fatalf("observe workspace: missing=%v err=%v", missing, err)
	}
	expected, err := restoreRecordHandleIdentity(observed)
	if err := errors.Join(err, closeRestorePlacementChild(observed)); err != nil {
		t.Fatal(err)
	}
	refuse := func(ctx context.Context, id string, expected BackupWorkDirectoryIdentity, cause error) {
		t.Helper()
		handle, err := holdRestoreEvacuationWorkspace(ctx, storage, id, expected)
		if handle != 0 {
			if closeErr := closeRestorePlacementChild(handle); closeErr != nil {
				t.Error(closeErr)
			}
		}
		if handle != 0 || !errors.Is(err, cause) {
			t.Fatalf("handle=%v err=%v, want %v", handle, err, cause)
		}
	}
	refuse(ctx, "../invalid", expected, restore.ErrIncompletePlacement)
	refuse(ctx, strings.Repeat("c", 32), expected, restore.ErrIncompletePlacement)
	mismatch := expected
	mismatch.FileID[0] ^= 1
	refuse(ctx, workspaceID, mismatch, restore.ErrIncompletePlacement)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	refuse(cancelled, workspaceID, expected, context.Canceled)
	parent, err := holdRestoreEvacuationWorkspace(ctx, storage, workspaceID, expected)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := closeRestorePlacementChild(parent); err != nil {
			t.Error(err)
		}
	}()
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
	if attempted, err := attemptRestoreEvacuation(ctx, storage, source, workspaceID, expected, stagedID); attempted || !errors.Is(err, restore.ErrIncompletePlacement) {
		t.Fatalf("expected refusal before rename, attempted=%v err=%v", attempted, err)
	}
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
	if attempted, err := attemptRestoreEvacuation(cancelled, storage, source, workspaceID, expected, stagedID); attempted || !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation before rename, attempted=%v err=%v", attempted, err)
	}
	if attempted, err := attemptRestoreEvacuation(ctx, storage, source, workspaceID, expected, stagedID); !attempted || err != nil {
		t.Fatalf("expected rename, attempted=%v err=%v", attempted, err)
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

func TestEvacuateRestoreFileConfirmsPlacement(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	storage := openRestoreTestDirectory(t, root)
	workspaceID, stagedID := strings.Repeat("b", 32), strings.Repeat("a", 32)
	workspaceName := ".manga-update-backup-db-" + workspaceID
	workspace := filepath.Join(root, workspaceName)
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	parent, missing, err := matchHeldDirectoryChild(ctx, storage, workspaceName, true)
	if err != nil || missing {
		t.Fatalf("workspace missing=%v err=%v", missing, err)
	}
	expected, err := restoreRecordHandleIdentity(parent)
	if err := errors.Join(err, closeRestorePlacementChild(parent)); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(root, "manga.sqlite")
	if err := os.WriteFile(live, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	original := observeRestorePlacement(ctx, storage, "manga.sqlite", restore.PlacementFile)
	if original.State != restore.Present {
		t.Fatalf("original: %+v", original)
	}
	candidate := restoreEvacuation{kind: evacuateRestoreDatabase, staged: restore.StagedFile{StagedID: stagedID, Identity: original.Identity}}
	result, err := evacuateRestoreFile(ctx, storage, storage, workspaceID, expected, candidate)
	if err != nil || !result.attempted || !result.confirmed {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	conflicting := candidate
	conflicting.staged.Identity.FileID = strings.Repeat("0", 32)
	if err := confirmRestoreEvacuation(ctx, storage, storage, workspaceID, expected, conflicting); !errors.Is(err, restore.ErrIncompletePlacement) {
		t.Fatalf("wrong file identity was not refused: %v", err)
	}
	if err := os.WriteFile(live, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := confirmRestoreEvacuation(ctx, storage, storage, workspaceID, expected, candidate); !errors.Is(err, restore.ErrIncompletePlacement) {
		t.Fatalf("reappeared original name was not refused: %v", err)
	}
}
