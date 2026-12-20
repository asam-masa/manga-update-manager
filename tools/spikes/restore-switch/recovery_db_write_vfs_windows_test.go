package restoreswitch

import (
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"golang.org/x/sys/windows"
	"modernc.org/libc"
	sqlite "modernc.org/sqlite/lib"
)

const heldFixtureDBName = "held-fixture.sqlite"
const heldFixtureVFSName = "restore-held-write-spike"

// The fixture registers one named VFS, uses it serially and unregisters it
// after SQL closes. No native file is opened or deleted by a VFS callback.
type heldFixtureVFS struct {
	file        *os.File
	open        bool
	writes      int
	syncs       int
	journalOpen int
	afterWrite  func([]byte)
	fail        func(string) error
	firstFault  error
}

func (v *heldFixtureVFS) injectFault(operation string) bool {
	if v.fail == nil {
		return false
	}
	err := v.fail(operation)
	if err != nil && v.firstFault == nil {
		v.firstFault = err
	}
	return err != nil
}

var heldWriteFixture heldFixtureVFS
var heldWriteMethods sqlite.Tsqlite3_io_methods
var heldWriteVFS sqlite.Tsqlite3_vfs

func fixtureCallback[F any](slot *uintptr, callback F) {
	*(*F)(unsafe.Pointer(slot)) = callback
}

// The translated SQLite ABI supplies C storage addresses as uintptr. A view
// of that storage is borrowed only for the callback or the VFS table copy.
func fixtureAddress[T any](address uintptr) *T {
	return *(**T)(unsafe.Pointer(&address))
}

func registerHeldWriteFixture(t testing.TB, file *os.File) {
	t.Helper()
	tls := libc.NewTLS()
	t.Cleanup(tls.Close)
	// Keep the default VFS's non-file utilities, such as time and randomness.
	base := sqlite.Xsqlite3_vfs_find(tls, 0)
	if base == 0 {
		t.Fatal("no default SQLite VFS")
	}
	name, err := libc.CString(heldFixtureVFSName)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { libc.Xfree(tls, name) })
	heldWriteFixture = heldFixtureVFS{file: file}
	heldWriteMethods = sqlite.Tsqlite3_io_methods{FiVersion: 1}
	fixtureCallback(&heldWriteMethods.FxClose, func(_ *libc.TLS, _ uintptr) int32 {
		heldWriteFixture.open = false
		if heldWriteFixture.injectFault("close") {
			return sqlite.SQLITE_IOERR_CLOSE
		}
		return sqlite.SQLITE_OK
	})
	fixtureCallback(&heldWriteMethods.FxRead, heldFixtureRead)
	fixtureCallback(&heldWriteMethods.FxWrite, heldFixtureWrite)
	fixtureCallback(&heldWriteMethods.FxTruncate, heldFixtureTruncate)
	fixtureCallback(&heldWriteMethods.FxSync, heldFixtureSync)
	fixtureCallback(&heldWriteMethods.FxFileSize, heldFixtureSize)
	// The DB already has an exclusive Windows handle. The fixture permits
	// only one SQLite open, so it needs no independent inter-connection locks.
	fixtureCallback(&heldWriteMethods.FxLock, heldFixtureLock)
	fixtureCallback(&heldWriteMethods.FxUnlock, heldFixtureLock)
	fixtureCallback(&heldWriteMethods.FxCheckReservedLock, func(_ *libc.TLS, _, out uintptr) int32 {
		*fixtureAddress[int32](out) = 0
		return sqlite.SQLITE_OK
	})
	fixtureCallback(&heldWriteMethods.FxFileControl, func(_ *libc.TLS, _ uintptr, _ int32, _ uintptr) int32 { return sqlite.SQLITE_NOTFOUND })
	fixtureCallback(&heldWriteMethods.FxSectorSize, func(_ *libc.TLS, _ uintptr) int32 { return 4096 })
	fixtureCallback(&heldWriteMethods.FxDeviceCharacteristics, func(_ *libc.TLS, _ uintptr) int32 { return 0 })

	heldWriteVFS = *fixtureAddress[sqlite.Tsqlite3_vfs](base)
	heldWriteVFS.FiVersion = 1
	heldWriteVFS.FszOsFile = int32(unsafe.Sizeof(sqlite.Tsqlite3_file{}))
	heldWriteVFS.FpNext, heldWriteVFS.FzName = 0, name
	heldWriteVFS.FxDlOpen, heldWriteVFS.FxDlError, heldWriteVFS.FxDlSym, heldWriteVFS.FxDlClose = 0, 0, 0, 0
	fixtureCallback(&heldWriteVFS.FxOpen, heldFixtureOpen)
	fixtureCallback(&heldWriteVFS.FxAccess, heldFixtureAccess)
	fixtureCallback(&heldWriteVFS.FxFullPathname, heldFixtureFullPathname)
	fixtureCallback(&heldWriteVFS.FxDelete, func(_ *libc.TLS, _, _ uintptr, _ int32) int32 { return sqlite.SQLITE_IOERR_DELETE })
	vfs := uintptr(unsafe.Pointer(&heldWriteVFS))
	if rc := sqlite.Xsqlite3_vfs_register(tls, vfs, 0); rc != sqlite.SQLITE_OK {
		t.Fatalf("register fixture VFS: %d", rc)
	}
	t.Cleanup(func() {
		if rc := sqlite.Xsqlite3_vfs_unregister(tls, vfs); rc != sqlite.SQLITE_OK || heldWriteFixture.open {
			t.Errorf("unregister fixture VFS: %d, open=%t", rc, heldWriteFixture.open)
		}
		heldWriteFixture = heldFixtureVFS{}
	})
}

func heldFixtureOpen(_ *libc.TLS, _, name, file uintptr, flags int32, out uintptr) int32 {
	f := fixtureAddress[sqlite.Tsqlite3_file](file)
	f.FpMethods = 0
	if flags&sqlite.SQLITE_OPEN_MAIN_JOURNAL != 0 {
		heldWriteFixture.journalOpen++
	}
	const allowed = sqlite.SQLITE_OPEN_MAIN_DB | sqlite.SQLITE_OPEN_READWRITE | sqlite.SQLITE_OPEN_URI
	if libc.GoString(name) != heldFixtureDBName || flags&^allowed != 0 || flags&sqlite.SQLITE_OPEN_MAIN_DB == 0 ||
		flags&sqlite.SQLITE_OPEN_READWRITE == 0 || heldWriteFixture.open {
		return sqlite.SQLITE_CANTOPEN
	}
	heldWriteFixture.open = true
	f.FpMethods = uintptr(unsafe.Pointer(&heldWriteMethods))
	if out != 0 {
		*fixtureAddress[int32](out) = flags
	}
	return sqlite.SQLITE_OK
}

func heldFixtureFullPathname(tls *libc.TLS, _, name uintptr, size int32, out uintptr) int32 {
	if libc.GoString(name) != heldFixtureDBName || int(size) <= len(heldFixtureDBName) {
		return sqlite.SQLITE_CANTOPEN
	}
	libc.Xstrncpy(tls, out, name, uint64(size))
	return sqlite.SQLITE_OK
}

func heldFixtureAccess(_ *libc.TLS, _, name uintptr, _ int32, out uintptr) int32 {
	switch libc.GoString(name) {
	case heldFixtureDBName:
		*fixtureAddress[int32](out) = 1
	case heldFixtureDBName + "-journal", heldFixtureDBName + "-wal":
		*fixtureAddress[int32](out) = 0 // The fixture has no native sidecars.
	default:
		return sqlite.SQLITE_IOERR_ACCESS
	}
	return sqlite.SQLITE_OK
}

func heldFixtureLock(_ *libc.TLS, _ uintptr, _ int32) int32 { return sqlite.SQLITE_OK }

func heldFixtureRead(_ *libc.TLS, _, out uintptr, size int32, offset int64) int32 {
	buffer := unsafe.Slice(fixtureAddress[byte](out), int(size))
	n, err := heldWriteFixture.file.ReadAt(buffer, offset)
	if errors.Is(err, io.EOF) {
		clear(buffer[n:])
		return sqlite.SQLITE_IOERR_SHORT_READ
	}
	if err != nil || n != len(buffer) {
		return sqlite.SQLITE_IOERR_READ
	}
	return sqlite.SQLITE_OK
}

func heldFixtureWrite(_ *libc.TLS, _, in uintptr, size int32, offset int64) int32 {
	if heldWriteFixture.injectFault("write") {
		return sqlite.SQLITE_IOERR_WRITE
	}
	buffer := unsafe.Slice(fixtureAddress[byte](in), int(size))
	if n, err := heldWriteFixture.file.WriteAt(buffer, offset); err != nil || n != len(buffer) {
		return sqlite.SQLITE_IOERR_WRITE
	}
	heldWriteFixture.writes++
	if heldWriteFixture.afterWrite != nil {
		heldWriteFixture.afterWrite(buffer)
	}
	return sqlite.SQLITE_OK
}

func heldFixtureTruncate(_ *libc.TLS, _ uintptr, size int64) int32 {
	if err := heldWriteFixture.file.Truncate(size); err != nil {
		return sqlite.SQLITE_IOERR_TRUNCATE
	}
	return sqlite.SQLITE_OK
}

func heldFixtureSync(_ *libc.TLS, _ uintptr, _ int32) int32 {
	if heldWriteFixture.injectFault("sync") {
		return sqlite.SQLITE_IOERR_FSYNC
	}
	if err := heldWriteFixture.file.Sync(); err != nil {
		return sqlite.SQLITE_IOERR_FSYNC
	}
	heldWriteFixture.syncs++
	return sqlite.SQLITE_OK
}

func heldFixtureSize(_ *libc.TLS, _, out uintptr) int32 {
	info, err := heldWriteFixture.file.Stat()
	if err != nil {
		return sqlite.SQLITE_IOERR_FSTAT
	}
	*fixtureAddress[int64](out) = info.Size()
	return sqlite.SQLITE_OK
}

func TestHeldRestoreDatabaseWritableVFS(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "physical.sqlite")
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE,
		0, nil, windows.CREATE_NEW, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		t.Fatal(err)
	}
	file := os.NewFile(uintptr(handle), path)
	t.Cleanup(func() { checkHandoffFixtureClose(t, file.Close()) })
	id := handoffFixtureIdentity(t, handle)
	input := memoryDBFixture(t, ctx, nil, "CREATE TABLE fixture(value INTEGER); INSERT INTO fixture VALUES (1)", "")
	if _, err := file.WriteAt(input, 0); err != nil {
		t.Fatal(err)
	}
	registerHeldWriteFixture(t, file)
	open := func(logicalName string) *sql.DB {
		db, err := sql.Open("sqlite", "file:"+logicalName+"?mode=rw&vfs="+heldFixtureVFSName)
		if err != nil {
			t.Fatal(err)
		}
		db.SetMaxOpenConns(1)
		t.Cleanup(func() { checkHandoffFixtureClose(t, db.Close()) })
		return db
	}
	other := open("unknown.sqlite")
	if err := other.PingContext(ctx); err == nil {
		t.Fatal("unexpected logical file opened")
	}
	owner := open(heldFixtureDBName)
	var mode string
	if err := owner.QueryRowContext(ctx, "PRAGMA journal_mode=MEMORY").Scan(&mode); err != nil || mode != "memory" {
		t.Fatalf("journal mode = %q, err = %v", mode, err)
	}
	second := open(heldFixtureDBName)
	if err := second.PingContext(ctx); err == nil {
		t.Fatal("a second SQLite connection opened the held database")
	}
	checkHandoffFixtureClose(t, second.Close())
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	if writer, err := windows.CreateFile(name, windows.GENERIC_WRITE, share, nil, windows.OPEN_EXISTING, 0, 0); err == nil {
		checkHandoffFixtureClose(t, windows.CloseHandle(writer))
		t.Fatal("external writer opened the held database")
	} else if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) {
		t.Fatalf("external writer: %v", err)
	}
	if _, err := owner.ExecContext(ctx, "UPDATE fixture SET value=2"); err != nil {
		t.Fatal(err)
	}
	checkHandoffFixtureClose(t, owner.Close())
	if heldWriteFixture.open || heldWriteFixture.writes == 0 || heldWriteFixture.syncs == 0 || heldWriteFixture.journalOpen != 0 {
		t.Fatalf("unexpected write/close observation: %+v", heldWriteFixture)
	}
	if handoffFixtureIdentity(t, handle) != id {
		t.Fatal("retained file identity changed")
	}
	reader := open(heldFixtureDBName)
	var value int
	if err := reader.QueryRowContext(ctx, "SELECT value FROM fixture").Scan(&value); err != nil || value != 2 {
		t.Fatalf("reopened value = %d, err = %v", value, err)
	}
	if err := reader.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode); err != nil || mode != "delete" {
		t.Fatalf("disk journal mode = %q, err = %v", mode, err)
	}
	writesBefore := heldWriteFixture.writes
	if _, err := reader.ExecContext(ctx, "UPDATE fixture SET value=3"); err == nil || heldWriteFixture.journalOpen == 0 {
		t.Fatalf("expected a rejected disk journal open, attempts=%d, err=%v", heldWriteFixture.journalOpen, err)
	}
	if heldWriteFixture.writes != writesBefore {
		t.Fatal("the failed journal open allowed a write to the retained database")
	}
	if err := reader.QueryRowContext(ctx, "SELECT value FROM fixture").Scan(&value); err != nil || value != 2 {
		t.Fatalf("value after journal refusal = %d, err = %v", value, err)
	}
	checkHandoffFixtureClose(t, reader.Close())
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("unexpected fixture directory contents: %v, %v", entries, err)
	}
}
