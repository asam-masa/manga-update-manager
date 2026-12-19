package restoreswitch

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/platform"
	"golang.org/x/sys/windows"
)

func TestRecoveryFixtureDatabaseWriteHandoff(t *testing.T) {
	ctx := context.Background()
	const shareReadWrite = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	for _, mode := range []struct {
		name         string
		deleteAccess uint32
		share        uint32
	}{
		{"current exclusive preparation", windows.DELETE, 0},
		{"read sharing without delete access", 0, windows.FILE_SHARE_READ},
	} {
		t.Run(mode.name, func(t *testing.T) {
			root := canonicalRecoveryTestDirectory(t, t.TempDir())
			lock, err := platform.AcquireStorageLock(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { checkHandoffFixtureClose(t, lock.Close()) })
			work := filepath.Join(root, "staging")
			if err := os.Mkdir(work, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(work, "working.sqlite")
			parents, err := platform.HoldBackupDirectory(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { checkHandoffFixtureClose(t, parents.Close()) })
			filename, err := windows.UTF16PtrFromString(path)
			if err != nil {
				t.Fatal(err)
			}
			openFile := func(access, share uint32) (windows.Handle, error) {
				return windows.CreateFile(filename, access, share, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
			}
			databaseURI := func(mode string) string {
				uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path), RawQuery: "mode=" + mode}
				return uri.String()
			}
			openDB := func(mode string) *sql.DB {
				db, err := sql.Open("sqlite", databaseURI(mode))
				if err != nil {
					t.Fatal(err)
				}
				db.SetMaxOpenConns(1)
				t.Cleanup(func() { _ = db.Close() })
				return db
			}
			fixture := openDB("rwc")
			var journalMode string
			if err := fixture.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&journalMode); err != nil || journalMode != "delete" {
				t.Fatalf("journal mode = %q, err = %v", journalMode, err)
			}
			if _, err := fixture.ExecContext(ctx, "CREATE TABLE fixture(value INTEGER); INSERT INTO fixture VALUES (1)"); err != nil {
				t.Fatal(err)
			}
			checkHandoffFixtureClose(t, fixture.Close())
			initial, err := openFile(windows.GENERIC_READ|windows.GENERIC_WRITE|mode.deleteAccess, mode.share)
			if err != nil {
				t.Fatal(err)
			}
			preparation := os.NewFile(uintptr(initial), path)
			t.Cleanup(func() { _ = preparation.Close() })
			original := handoffFixtureIdentity(t, initial)
			blocked := openDB("rw")
			if _, err := blocked.ExecContext(ctx, "UPDATE fixture SET value=9"); err == nil {
				t.Fatal("SQLite wrote while the preparation denied write sharing")
			}
			checkHandoffFixtureClose(t, blocked.Close())
			hold, err := openFile(windows.GENERIC_READ, shareReadWrite)
			if err == nil {
				t.Cleanup(func() { checkHandoffFixtureClose(t, windows.CloseHandle(hold)) })
			}
			if mode.share == 0 {
				if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
					t.Fatalf("read hold under current preparation: %v", err)
				}
				return
			}
			if err != nil || handoffFixtureIdentity(t, hold) != original {
				t.Fatalf("acquire same-file read hold: %v", err)
			}
			checkHandoffFixtureClose(t, preparation.Close())
			deleteHandle, err := openFile(windows.DELETE, shareReadWrite|windows.FILE_SHARE_DELETE)
			if err == nil {
				checkHandoffFixtureClose(t, windows.CloseHandle(deleteHandle))
			}
			if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
				t.Fatalf("delete/rename access during handoff: %v", err)
			}
			writable := openDB("rw")
			if err := writable.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&journalMode); err != nil || journalMode != "delete" {
				t.Fatalf("writable journal mode = %q, err = %v", journalMode, err)
			}
			if _, err := writable.ExecContext(ctx, "UPDATE fixture SET value=2 WHERE value=1"); err != nil {
				t.Fatal(err)
			}
			// Probe an additional native open while SQLite still holds the DB.
			writer, err := openFile(windows.GENERIC_WRITE, shareReadWrite)
			if err != nil {
				t.Fatalf("probe external write access: %v", err)
			}
			checkHandoffFixtureClose(t, windows.CloseHandle(writer))
			checkHandoffFixtureClose(t, writable.Close())
			readonly := openDB("ro")
			var value int
			if err := readonly.QueryRowContext(ctx, "SELECT value FROM fixture").Scan(&value); err != nil || value != 2 {
				t.Fatalf("reopened value = %d, err = %v", value, err)
			}
			checkHandoffFixtureClose(t, readonly.Close())
			if handoffFixtureIdentity(t, hold) != original {
				t.Fatal("held physical identity changed")
			}
			entries, err := os.ReadDir(work)
			if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
				t.Fatalf("workspace after SQL release: %v, %v", entries, err)
			}
		})
	}
}

func checkHandoffFixtureClose(t testing.TB, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func handoffFixtureIdentity(t *testing.T, handle windows.Handle) fixtureIdentity {
	t.Helper()
	var id fixtureIdentity
	const fileIDInfoSize = 8 + 16 // VolumeSerialNumber and FILE_ID_128.
	if err := windows.GetFileInformationByHandleEx(handle, windows.FileIdInfo, &id[0], fileIDInfoSize); err != nil {
		t.Fatal(err)
	}
	if id == (fixtureIdentity{}) {
		t.Fatal("empty physical identity")
	}
	return id
}
