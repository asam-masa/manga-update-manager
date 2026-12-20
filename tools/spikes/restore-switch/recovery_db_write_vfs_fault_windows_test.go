package restoreswitch

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestRestoreWriteVFSFailureStopsRecordSequence(t *testing.T) {
	for _, operation := range []string{"write", "sync", "close"} {
		t.Run(operation, func(t *testing.T) {
			root := canonicalRecoveryTestDirectory(t, t.TempDir())
			write(t, root, recoveryProcessFixture, recoveryProcessFixture)
			write(t, root, "manga.sqlite", "old database fixture")
			write(t, root, "covers/old-image", "old image fixture")
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			child := recoveryProcessCommand(t, ctx, root, "vfs-fault-"+operation)
			if output, err := child.CombinedOutput(); err != nil {
				t.Fatalf("fault fixture: %v\n%s", err, output)
			}
			plan := interruptedRestoreFixturePlan(t, t.Context(), root)
			workspace := filepath.Join(root, ".manga-update-backup-db-"+plan.WorkspaceID)
			database := filepath.Join(workspace, ".manga-update-restore-"+plan.NewDatabase.StagedID+".partial")
			if info, err := os.Stat(database); err != nil || info.Size() == 0 {
				t.Fatalf("staged DB was not preserved: %v, %v", info, err)
			}
			if _, err := os.Lstat(filepath.Join(root, "manga.sqlite")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("DB was placed after a VFS fault: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(root, restore.ActiveDirectory, restore.CompletionName)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("completion was published after a VFS fault: %v", err)
			}
		})
	}
}

func runWriteVFSFaultFixture(t *testing.T, root, operation string) {
	t.Helper()
	fault := fmt.Errorf("injected VFS %s failure", operation)
	placed := false
	err := runRestoreSwitchFixture(t, root, func(ctx context.Context, path string, _ []byte) error {
		updateErr, closeErr, vfsErr := observeRestoreWriteVFSFault(t, ctx, path, operation, fault)
		if !errors.Is(vfsErr, fault) || (operation == "close") != (updateErr == nil) {
			t.Fatalf("unexpected fault observation: update=%v, close=%v, VFS=%v", updateErr, closeErr, vfsErr)
		}
		if closeErr != nil {
			t.Fatalf("unexpected SQL DB.Close result: %v", closeErr)
		}
		if err := errors.Join(updateErr, closeErr, vfsErr); err != nil {
			return err
		}
		placed = true // Represents the DB placement continuation in the fixture.
		return nil
	})
	if placed || !errors.Is(err, fault) {
		t.Fatalf("failed VFS session did not stop the sequence: placed=%t, err=%v", placed, err)
	}
}

func observeRestoreWriteVFSFault(t *testing.T, ctx context.Context, path, operation string, fault error) (updateErr, closeErr, vfsErr error) {
	t.Helper()
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE,
		0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(handle), path)
	t.Cleanup(func() { checkHandoffFixtureClose(t, file.Close()) })
	physicalID := handoffFixtureIdentity(t, handle)
	registerHeldWriteFixture(t, file)
	db, err := sql.Open("sqlite", "file:"+heldFixtureDBName+"?mode=rw&vfs="+heldFixtureVFSName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	var mode string
	if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=MEMORY").Scan(&mode); err != nil || mode != "memory" {
		t.Fatalf("memory journal mode = %q, err = %v", mode, err)
	}
	heldWriteFixture.fail = func(observed string) error {
		if observed == operation {
			return fault
		}
		return nil
	}
	_, updateErr = db.ExecContext(ctx, `UPDATE fixture SET payload=CAST(printf('%.*c', 12000, 'x') AS BLOB)`)
	closeErr = db.Close()
	if handoffFixtureIdentity(t, handle) != physicalID {
		t.Fatal("fault changed the identity of the retained preparation")
	}
	if operation == "sync" && heldWriteFixture.writes == 0 {
		t.Fatal("sync failed before a prepared DB write")
	}
	return updateErr, closeErr, heldWriteFixture.firstFault
}
