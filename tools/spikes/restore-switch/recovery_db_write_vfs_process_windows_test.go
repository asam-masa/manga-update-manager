package restoreswitch

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestRecoveryAfterInterruptedMemoryJournalVFS(t *testing.T) {
	root := canonicalRecoveryTestDirectory(t, t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	write(t, root, recoveryProcessFixture, recoveryProcessFixture)
	write(t, root, "manga.sqlite", "old database fixture")
	write(t, root, "covers/old-image", "old image fixture")
	killRecoveryFixtureAtCheckpoint(t, ctx, root, "interrupted-memory-journal-vfs", "vfs-wrote-payload-page")
	plan := interruptedRestoreFixturePlan(t, ctx, root)
	workspace := filepath.Join(root, ".manga-update-backup-db-"+plan.WorkspaceID)
	database := filepath.Join(workspace, ".manga-update-restore-"+plan.NewDatabase.StagedID+".partial")
	observed, err := os.ReadFile(database)
	if err != nil {
		t.Fatal(err)
	}
	original := createMemoryWritebackFixture(t, ctx)
	updated := changeMemoryWritebackFixture(t, ctx, original)
	// Count just the bytes that change from zero to 'x' in the reference
	// payload. Header bytes can differ between the two SQLite paths.
	oldBytes, newBytes := 0, 0
	if len(observed) != len(original) || len(updated) != len(original) {
		t.Fatal("unexpected database size after interruption")
	}
	for i, value := range observed {
		if original[i] == 0 && updated[i] == 'x' {
			switch value {
			case 0:
				oldBytes++
			case 'x':
				newBytes++
			default:
				t.Fatalf("unexpected payload byte at %d: %x", i, value)
			}
		}
	}
	if oldBytes == 0 || newBytes == 0 {
		t.Fatalf("expected a partial payload write: old=%d, new=%d", oldBytes, newBytes)
	}
	entries, err := os.ReadDir(workspace)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(database) {
		t.Fatalf("unexpected staged entries: %v, %v", entries, err)
	}
	checkInterruptedRestoreRollback(t, ctx, root, plan, workspace, database, observed)
}

func runInterruptedMemoryJournalVFS(t *testing.T, root string) {
	t.Helper()
	runInterruptedRestoreFixture(t, root, func(ctx context.Context, path string, _ []byte) error {
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE,
			0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return err
		}
		file := os.NewFile(uintptr(handle), path)
		t.Cleanup(func() { checkHandoffFixtureClose(t, file.Close()) })
		registerHeldWriteFixture(t, file)
		db, err := sql.Open("sqlite", "file:"+heldFixtureDBName+"?mode=rw&vfs="+heldFixtureVFSName)
		if err != nil {
			return err
		}
		t.Cleanup(func() { checkHandoffFixtureClose(t, db.Close()) })
		db.SetMaxOpenConns(1)
		var mode string
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=MEMORY").Scan(&mode); err != nil || mode != "memory" {
			return fmt.Errorf("memory journal mode = %q, err = %v", mode, err)
		}
		heldWriteFixture.afterWrite = func(page []byte) {
			if bytes.Contains(page, []byte("xxxxxxxxxxxxxxxx")) {
				pauseRecoveryFixture(t, "vfs-wrote-payload-page")
			}
		}
		_, err = db.ExecContext(ctx, `UPDATE fixture SET payload=CAST(printf('%.*c', 12000, 'x') AS BLOB)`)
		return fmt.Errorf("VFS fixture passed interruption point: %v", err)
	})
}
