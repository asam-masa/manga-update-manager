package application

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
	sqlite "modernc.org/sqlite/lib"
)

func TestRegisteredRestoreWriteVFS(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "fixture.sqlite")
	uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path), RawQuery: "mode=rwc"}
	seed, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	_, seedErr := seed.ExecContext(ctx, "CREATE TABLE fixture(value INTEGER); INSERT INTO fixture VALUES(1)")
	if err := errors.Join(seedErr, seed.Close()); err != nil {
		t.Fatal(err)
	}
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE, 0,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	held := os.NewFile(uintptr(handle), path)
	t.Cleanup(func() { _ = held.Close() })
	for _, want := range []int{1, 2} {
		vfs, err := newRestoreWriteVFS(ctx, restoreWriteFixture{held}, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		registration, err := registerRestoreWriteVFS(vfs)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = registration.Close() })
		if state, err := registration.viewRelease(); state != restoreSQLNotAcquired || err != nil {
			t.Fatalf("view before open: state=%v err=%v", state, err)
		}
		if _, err := registerRestoreWriteVFS(vfs); !errors.Is(err, errRestoreWriteVFSInUse) {
			t.Fatalf("re-registered the same VFS: %v", err)
		}
		wrong, err := sql.Open("sqlite", "file:unknown.sqlite?mode=rw&vfs="+registration.name)
		if err != nil {
			t.Fatal(err)
		}
		wrongErr := wrong.PingContext(ctx)
		if err := wrong.Close(); err != nil || wrongErr == nil {
			t.Fatalf("unknown path: open=%v close=%v", wrongErr, err)
		}
		db, err := sql.Open("sqlite", "file:"+restoreSQLName+"?mode=rw&vfs="+registration.name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		db.SetMaxOpenConns(1)
		var value int
		if err := db.QueryRowContext(ctx, "SELECT value FROM fixture").Scan(&value); err != nil || value != want {
			t.Fatalf("value=%d want=%d err=%v", value, want, err)
		}
		if err := registration.Close(); !errors.Is(err, errRestoreWriteVFSInUse) {
			t.Fatalf("unregistered an active VFS: %v", err)
		}
		if state, err := registration.viewRelease(); state != restoreSQLAcquired || err != nil {
			t.Fatalf("active view: state=%v err=%v", state, err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE fixture SET value=9"); err == nil {
			t.Fatal("disk journal update unexpectedly succeeded")
		}
		var mode string
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=MEMORY").Scan(&mode); err != nil || mode != "memory" {
			t.Fatalf("journal mode=%q, err=%v", mode, err)
		}
		if _, err := db.ExecContext(ctx, "UPDATE fixture SET value=2"); err != nil {
			t.Fatal(err)
		}
		release := restoreWriteSQLRelease{
			db: db, registration: registration,
			dbState: restoreSQLAcquired, vfsState: restoreSQLAcquired,
		}
		if err := release.release(nil); err != nil {
			t.Fatal(err)
		}
		if release.dbState != restoreSQLReleased || release.vfsState != restoreSQLReleased || registration.address != 0 {
			t.Fatalf("SQL resources still held: %+v", release)
		}
		if state, err := registration.viewRelease(); state != restoreSQLReleased || err != nil {
			t.Fatalf("closed view: state=%v err=%v", state, err)
		}
		if err := vfs.Fault(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := held.Stat(); err != nil {
		t.Fatalf("VFS closed the borrowed handle: %v", err)
	}
}

func TestRestoreWriteABICloseFailureRetainsBorrow(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("DB"); err != nil {
		t.Fatal(err)
	}
	vfs, err := newRestoreWriteVFS(t.Context(), restoreWriteFixture{f}, 8)
	if err != nil {
		t.Fatal(err)
	}
	view, err := vfs.Open(restoreSQLName)
	if err != nil {
		t.Fatal(err)
	}
	// Use a synthetic ABI entry, without allocating a native registration.
	const file, registrationAddress = uintptr(1), uintptr(2)
	vfs.abiView = restoreSQLAcquired
	registration := &registeredRestoreWriteVFS{vfs: vfs, address: registrationAddress}
	restoreWriteFiles.Store(file, view)
	t.Cleanup(func() { restoreWriteFiles.Delete(file) })
	failure := errors.New("view close outcome unknown")
	if rc := closeRestoreWriteABIFile(file, func(view *restoreWriteView) error {
		return errors.Join(view.Close(), failure)
	}); rc != sqlite.SQLITE_IOERR_CLOSE {
		t.Fatalf("SQLite close result=%v", rc)
	}
	if rc := restoreWriteABIClose(nil, file); rc != sqlite.SQLITE_IOERR_CLOSE {
		t.Fatalf("SQLite close retried: result=%v", rc)
	}
	if state, err := registration.viewRelease(); state != restoreSQLUnknown || !errors.Is(err, failure) {
		t.Fatalf("failed view: state=%v err=%v", state, err)
	}
	if err := registration.Close(); !errors.Is(err, failure) || registration.address != registrationAddress || vfs.db == nil {
		t.Fatalf("lost registration or borrow after close failure: err=%v", err)
	}
}
