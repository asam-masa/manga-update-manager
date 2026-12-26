package application

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/storage"
	"golang.org/x/sys/windows"
	"modernc.org/sqlite"
	sqliteABI "modernc.org/sqlite/lib"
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
	if seedErr == nil {
		_, seedErr = seed.ExecContext(ctx, `CREATE TABLE managed_covers(
id TEXT PRIMARY KEY, relative_path TEXT, state TEXT, volume_serial TEXT, file_id TEXT, byte_size INTEGER, sha256 BLOB)`)
	}
	ids := []string{strings.Repeat("1", 32), strings.Repeat("2", 32)}
	original := storage.ManagedCoverInfo{ByteSize: 1}
	for _, id := range ids {
		if seedErr == nil {
			_, seedErr = seed.ExecContext(ctx, "INSERT INTO managed_covers VALUES (?, ?, 'ready', ?, ?, ?, ?)",
				id, "covers/"+id+".png", strings.Repeat("0", 16), strings.Repeat("0", 32), original.ByteSize, original.SHA256[:])
		}
	}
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
	t.Run("write session", func(t *testing.T) {
		s, err := openRestoreWriteSQL(t.Context(), restoreWriteFixture{held}, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if s.conn == nil || s.rows != nil || s.shutdown.dbState != restoreSQLAcquired {
			t.Fatalf("session is not ready: %+v", s.shutdown)
		}
		if err := s.close(); err != nil || s.shutdown.vfsState != restoreSQLReleased {
			t.Fatalf("session release: state=%v err=%v", s.shutdown.vfsState, err)
		}
	})
	t.Run("connection outcome unknown", func(t *testing.T) {
		fault := errors.New("synthetic connection failure")
		s, err := openRestoreWriteSQLWith(t.Context(), restoreWriteFixture{held}, 1<<20, func(string) (driver.Conn, error) {
			return nil, fault
		})
		if s.shutdown.registration == nil {
			t.Fatalf("registration was not acquired: %v", err)
		}
		// The stub is known never to have touched SQLite.
		t.Cleanup(func() { _ = s.shutdown.registration.Close() })
		if !errors.Is(err, fault) || s.shutdown.err == nil || s.shutdown.dbState != restoreSQLUnknown ||
			s.shutdown.vfsState != restoreSQLAcquired || s.shutdown.registration.address == 0 {
			t.Fatalf("connection failure lost registration or cause: state=%+v err=%v", s.shutdown, err)
		}
	})
	t.Run("cancel after connection", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s, err := openRestoreWriteSQLWith(ctx, restoreWriteFixture{held}, 1<<20, func(dsn string) (driver.Conn, error) {
			conn, err := (&sqlite.Driver{}).Open(dsn)
			cancel()
			return conn, err
		})
		if !errors.Is(err, context.Canceled) || s.shutdown.dbState != restoreSQLReleased || s.shutdown.vfsState != restoreSQLReleased {
			t.Fatalf("cancellation did not finish release: state=%+v err=%v", s.shutdown, err)
		}
	})
	t.Run("cover transaction", func(t *testing.T) {
		updates := []storage.RestoreCoverIdentityUpdate{
			{ID: ids[0], Expected: original, VolumeSerial: 1, FileID: [16]byte{1}},
			{ID: ids[1], Expected: original, VolumeSerial: 1, FileID: [16]byte{2}},
		}
		updates[1].Expected.ByteSize++
		s, err := updateRestoreWriteSQL(t.Context(), restoreWriteFixture{held}, 1<<20, updates)
		if !errors.Is(err, storage.ErrInvalidManagedCover) || s.shutdown.vfsState != restoreSQLReleased {
			t.Fatalf("mismatching second row: release=%+v err=%v", s.shutdown, err)
		}
		updates[1].Expected = original
		// This can succeed only if the first update above was rolled back.
		s, err = updateRestoreWriteSQL(t.Context(), restoreWriteFixture{held}, 1<<20, updates)
		if err != nil || s.shutdown.vfsState != restoreSQLReleased || s.readback.VFS != restoreSQLReleased {
			t.Fatalf("commit and release: release=%+v err=%v", s.shutdown, err)
		}
		wrong := append([]storage.RestoreCoverIdentityUpdate(nil), updates...)
		wrong[1].Expected.SHA256[0] ^= 1
		mismatch, retained := readBackUpdatedRestoreSQL(t.Context(), restoreWriteFixture{held}, 1<<20, wrong, preparedRestoreSQLOps())
		if !errors.Is(mismatch.err(), errUpdatedRestoreCover) || mismatch.VFS != restoreSQLReleased || retained != nil {
			t.Fatalf("readback mismatch: result=%+v", mismatch)
		}
		syncFault := errors.New("synthetic readback sync failure")
		failed, retained := readBackUpdatedRestoreSQL(t.Context(), restoreWriteSyncFault{restoreWriteFixture{held}, syncFault}, 1<<20, updates, preparedRestoreSQLOps())
		if !errors.Is(failed.err(), syncFault) || failed.VFS != restoreSQLNotAcquired || retained != nil {
			t.Fatalf("readback sync failure: result=%+v", failed)
		}
		for i := range updates {
			updates[i].Expected.VolumeSerial, updates[i].Expected.FileID = updates[i].VolumeSerial, updates[i].FileID
		}
		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		if s, err = updateRestoreWriteSQL(cancelled, restoreWriteFixture{held}, 1<<20, updates); !errors.Is(err, context.Canceled) ||
			s.shutdown.vfsState != restoreSQLNotAcquired {
			t.Fatalf("cancelled update: release=%+v err=%v", s.shutdown, err)
		}
		// Match both committed values after reopening only the logical VFS.
		if s, err = updateRestoreWriteSQL(t.Context(), restoreWriteFixture{held}, 1<<20, updates); err != nil ||
			s.shutdown.vfsState != restoreSQLReleased {
			t.Fatalf("committed identity mismatch: release=%+v err=%v", s.shutdown, err)
		}
		syncErr := errors.New("synthetic commit sync failure")
		updates[0].FileID = [16]byte{3}
		s, err = updateRestoreWriteSQL(t.Context(), restoreWriteSyncFault{restoreWriteFixture{held}, syncErr}, 1<<20, updates)
		// Dispose of the isolated fixture after observing the production stop.
		t.Cleanup(func() {
			if s.conn != nil {
				if err := s.conn.Close(); err != nil {
					t.Error(err)
					return
				}
			}
			if registration := s.shutdown.registration; registration != nil {
				if err := registration.Close(); err != nil {
					t.Error(err)
				}
			}
		})
		if !errors.Is(err, syncErr) || s.operation == nil || s.txErr == nil || s.pendingTx == nil ||
			s.shutdown.err == nil || s.shutdown.dbState != restoreSQLAcquired ||
			s.shutdown.vfsState != restoreSQLAcquired || s.shutdown.registration.address == 0 ||
			s.readback.VFS != restoreSQLNotAcquired {
			t.Fatalf("commit sync failure lost cause or hold: release=%+v err=%v", s.shutdown, err)
		}
	})
	t.Run("unconfirmed readback release", func(t *testing.T) {
		borrow := restoreWriteFixture{held}
		size, err := borrow.Size()
		if err != nil {
			t.Fatal(err)
		}
		fault := errors.New("synthetic readback rows close failure")
		registration := &restoreSQLTestCloser{}
		queries := 0
		rows := &restoreSQLTestRows{next: func() error { return io.EOF }, close: func() error { return fault }}
		ops := restoreSQLOps{
			register: func(fs *restoreSQLFS) (string, io.Closer, error) {
				if fs.reader != borrow || fs.size != size {
					t.Fatal("readback did not use the current held file and size")
				}
				return "fixtureVFS", registration, nil
			},
			connect: func(string) (driver.Conn, error) {
				return restoreSQLTestConn{query: func() (driver.Rows, error) {
					queries++
					return rows, nil
				}, close: func() error { return nil }}, nil
			},
		}
		updates := []storage.RestoreCoverIdentityUpdate{{ID: ids[0]}, {ID: ids[1]}}
		result, retained := readBackUpdatedRestoreSQL(t.Context(), borrow, 1<<20, updates, ops)
		s := restoreWriteSQLSession{readback: result, retainedReadback: retained}
		if !errors.Is(s.releaseError(), fault) || !errors.Is(result.OperationErr, errUpdatedRestoreCover) ||
			result.DB != restoreSQLUnknown || registration.calls != 0 || queries != 1 || retained == nil ||
			retained.rows != rows || retained.vfs != registration || retained.fs.reader != borrow {
			t.Fatalf("readback release did not preserve causes and resources: result=%+v, queries=%d", result, queries)
		}
	})
}

func TestRestoreWriteSQLDatabaseSizeBoundary(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "boundary.sqlite")
	uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path), RawQuery: "mode=rwc"}
	seed, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	_, seedErr := seed.ExecContext(ctx, "CREATE TABLE fixture(value INTEGER)")
	if err := errors.Join(seedErr, seed.Close()); err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	db := restoreWriteFixture{file}
	size, err := db.Size()
	if err != nil {
		t.Fatal(err)
	}
	rejected, err := openRestoreWriteSQL(ctx, db, size-1)
	if !errors.Is(err, errRestoreWriteVFSBounds) || rejected.shutdown.vfsState != restoreSQLNotAcquired {
		t.Fatalf("oversized input: session=%+v err=%v", rejected.shutdown, err)
	}
	s, err := openRestoreWriteSQL(ctx, db, size)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.close(); err != nil {
			t.Error(err)
		}
	})
	exec := s.conn.(driver.ExecerContext)
	if _, err := exec.ExecContext(ctx, "CREATE TABLE growth(value INTEGER)", nil); err == nil ||
		!errors.Is(s.vfs.Fault(), errRestoreWriteVFSBounds) {
		t.Fatalf("growth beyond limit: SQL=%v VFS=%v", err, s.vfs.Fault())
	}
	if after, err := db.Size(); err != nil || after != size {
		t.Fatalf("file size after rejected growth: %d, %v", after, err)
	}
}

type restoreWriteSyncFault struct {
	restoreWriteFixture
	err error
}

func (f restoreWriteSyncFault) Sync() error { return f.err }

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
	}); rc != sqliteABI.SQLITE_IOERR_CLOSE {
		t.Fatalf("SQLite close result=%v", rc)
	}
	if rc := restoreWriteABIClose(nil, file); rc != sqliteABI.SQLITE_IOERR_CLOSE {
		t.Fatalf("SQLite close retried: result=%v", rc)
	}
	if state, err := registration.viewRelease(); state != restoreSQLUnknown || !errors.Is(err, failure) {
		t.Fatalf("failed view: state=%v err=%v", state, err)
	}
	if err := registration.Close(); !errors.Is(err, failure) || registration.address != registrationAddress || vfs.db == nil {
		t.Fatalf("lost registration or borrow after close failure: err=%v", err)
	}
}
