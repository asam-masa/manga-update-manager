package application

import (
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"unsafe"

	"modernc.org/libc"
	"modernc.org/libc/sys/types"
	sqlite "modernc.org/sqlite/lib"
)

var (
	restoreWriteVFSSequence   atomic.Uint64
	restoreWriteRegistrations sync.Map // SQLite VFS address -> *restoreWriteVFS
	restoreWriteFiles         sync.Map // SQLite file address -> *restoreWriteView
	restoreWriteMethods       = newRestoreWriteMethods()
)

// The translated SQLite ABI passes C addresses and function slots as words.
// Views of C storage stay local to its allocation lifetime or callback.
func restoreWriteABIAddress[T any](address uintptr) *T {
	return *(**T)(unsafe.Pointer(&address))
}

func restoreWriteABICallback[F any](slot *uintptr, callback F) {
	*(*F)(unsafe.Pointer(slot)) = callback
}

type registeredRestoreWriteVFS struct {
	mu                   sync.Mutex
	vfs                  *restoreWriteVFS
	name                 string
	address, nameAddress uintptr
	closeErr             error
}

func registerRestoreWriteVFS(vfs *restoreWriteVFS) (*registeredRestoreWriteVFS, error) {
	vfs.mu.Lock()
	defer vfs.mu.Unlock()
	if vfs.registered || vfs.opened || vfs.closed {
		return nil, errRestoreWriteVFSInUse
	}
	tls := libc.NewTLS()
	defer tls.Close()
	base := sqlite.Xsqlite3_vfs_find(tls, 0)
	if base == 0 {
		return nil, fmt.Errorf("find base SQLite VFS")
	}
	name := fmt.Sprintf("manga-restore-write-%d", restoreWriteVFSSequence.Add(1))
	zName, err := libc.CString(name)
	if err != nil {
		return nil, err
	}
	address := libc.Xmalloc(tls, types.Size_t(unsafe.Sizeof(sqlite.Tsqlite3_vfs{})))
	if address == 0 {
		libc.Xfree(tls, zName)
		return nil, fmt.Errorf("allocate restore write VFS")
	}
	// Borrow only the non-file utilities from the default VFS.
	parent := restoreWriteABIAddress[sqlite.Tsqlite3_vfs](base)
	table := restoreWriteABIAddress[sqlite.Tsqlite3_vfs](address)
	*table = sqlite.Tsqlite3_vfs{
		FiVersion: 1, FszOsFile: int32(unsafe.Sizeof(sqlite.Tsqlite3_file{})),
		FmxPathname: int32(len(restoreSQLName) + 16), FzName: zName,
		FxRandomness: parent.FxRandomness, FxSleep: parent.FxSleep, FxCurrentTime: parent.FxCurrentTime,
	}
	restoreWriteABICallback(&table.FxOpen, restoreWriteABIOpen)
	restoreWriteABICallback(&table.FxFullPathname, restoreWriteABIFullPath)
	restoreWriteABICallback(&table.FxAccess, restoreWriteABIAccess)
	restoreWriteABICallback(&table.FxDelete, func(_ *libc.TLS, _, _ uintptr, _ int32) int32 { return sqlite.SQLITE_IOERR_DELETE })
	restoreWriteRegistrations.Store(address, vfs)
	if rc := sqlite.Xsqlite3_vfs_register(tls, address, 0); rc != sqlite.SQLITE_OK {
		restoreWriteRegistrations.Delete(address)
		libc.Xfree(tls, address)
		libc.Xfree(tls, zName)
		return nil, fmt.Errorf("register restore write VFS: SQLite result %d", rc)
	}
	vfs.registered = true
	return &registeredRestoreWriteVFS{vfs: vfs, name: name, address: address, nameAddress: zName}, nil
}

// Close requires confirmed SQL shutdown. A live view rejects the operation
// before unregistering. An unsuccessful unregister retains the whole table.
func (r *registeredRestoreWriteVFS) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.address == 0 || r.closeErr != nil {
		return r.closeErr
	}
	if err := r.vfs.Close(); err != nil {
		return err
	}
	tls := libc.NewTLS()
	defer tls.Close()
	if rc := sqlite.Xsqlite3_vfs_unregister(tls, r.address); rc != sqlite.SQLITE_OK {
		r.closeErr = fmt.Errorf("unregister restore write VFS: SQLite result %d", rc)
		return r.closeErr
	}
	restoreWriteRegistrations.Delete(r.address)
	libc.Xfree(tls, r.address)
	libc.Xfree(tls, r.nameAddress)
	r.address, r.nameAddress = 0, 0
	return nil
}

func restoreWriteABIOpen(_ *libc.TLS, vfs, name, file uintptr, flags int32, out uintptr) int32 {
	libc.AssignPtrUintptr(file, 0) // sqlite3_file.pMethods, also required on failure.
	const required = sqlite.SQLITE_OPEN_MAIN_DB | sqlite.SQLITE_OPEN_READWRITE
	const allowed = required | sqlite.SQLITE_OPEN_URI
	if flags&required != required || flags&^allowed != 0 || name == 0 {
		return sqlite.SQLITE_CANTOPEN
	}
	value, ok := restoreWriteRegistrations.Load(vfs)
	if !ok {
		return sqlite.SQLITE_CANTOPEN
	}
	view, err := value.(*restoreWriteVFS).Open(libc.GoString(name))
	if err != nil {
		return sqlite.SQLITE_CANTOPEN
	}
	restoreWriteFiles.Store(file, view)
	view.owner.mu.Lock()
	view.owner.abiView = restoreSQLAcquired
	view.owner.mu.Unlock()
	libc.AssignPtrUintptr(file, uintptr(unsafe.Pointer(restoreWriteMethods)))
	if out != 0 {
		libc.AssignPtrInt32(out, flags)
	}
	return sqlite.SQLITE_OK
}

func restoreWriteABIFullPath(tls *libc.TLS, _, name uintptr, size int32, out uintptr) int32 {
	if name == 0 || libc.GoString(name) != restoreSQLName || int(size) <= len(restoreSQLName) {
		return sqlite.SQLITE_CANTOPEN
	}
	libc.Xstrncpy(tls, out, name, types.Size_t(size))
	return sqlite.SQLITE_OK
}

func restoreWriteABIAccess(_ *libc.TLS, _, name uintptr, _ int32, out uintptr) int32 {
	switch libc.GoString(name) {
	case restoreSQLName:
		libc.AssignPtrInt32(out, 1)
	case restoreSQLName + "-journal", restoreSQLName + "-wal":
		libc.AssignPtrInt32(out, 0) // These files do not exist in the VFS namespace.
	default:
		return sqlite.SQLITE_IOERR_ACCESS
	}
	return sqlite.SQLITE_OK
}

func newRestoreWriteMethods() *sqlite.Tsqlite3_io_methods {
	m := &sqlite.Tsqlite3_io_methods{FiVersion: 1}
	restoreWriteABICallback(&m.FxClose, restoreWriteABIClose)
	restoreWriteABICallback(&m.FxRead, restoreWriteABIRead)
	restoreWriteABICallback(&m.FxWrite, restoreWriteABIWrite)
	restoreWriteABICallback(&m.FxTruncate, restoreWriteABITruncate)
	restoreWriteABICallback(&m.FxSync, restoreWriteABISync)
	restoreWriteABICallback(&m.FxFileSize, restoreWriteABISize)
	// The preparation hold excludes external access and this VFS opens one view.
	lock := func(_ *libc.TLS, _ uintptr, _ int32) int32 { return sqlite.SQLITE_OK }
	restoreWriteABICallback(&m.FxLock, lock)
	restoreWriteABICallback(&m.FxUnlock, lock)
	restoreWriteABICallback(&m.FxCheckReservedLock, func(_ *libc.TLS, _, out uintptr) int32 {
		libc.AssignPtrInt32(out, 0)
		return sqlite.SQLITE_OK
	})
	restoreWriteABICallback(&m.FxFileControl, func(_ *libc.TLS, _ uintptr, _ int32, _ uintptr) int32 { return sqlite.SQLITE_NOTFOUND })
	restoreWriteABICallback(&m.FxSectorSize, func(_ *libc.TLS, _ uintptr) int32 { return 4096 })
	restoreWriteABICallback(&m.FxDeviceCharacteristics, func(_ *libc.TLS, _ uintptr) int32 { return 0 })
	return m
}

func restoreWriteABIClose(_ *libc.TLS, file uintptr) int32 {
	return closeRestoreWriteABIFile(file, (*restoreWriteView).Close)
}

func closeRestoreWriteABIFile(file uintptr, closeView func(*restoreWriteView) error) int32 {
	value, ok := restoreWriteFiles.LoadAndDelete(file)
	if !ok {
		return sqlite.SQLITE_IOERR_CLOSE
	}
	view := value.(*restoreWriteView)
	err := closeView(view)
	vfs := view.owner
	vfs.mu.Lock()
	defer vfs.mu.Unlock()
	if err != nil {
		vfs.abiView = restoreSQLUnknown
		vfs.abiCloseErr = fmt.Errorf("restore write VFS xClose: %w", err)
		return sqlite.SQLITE_IOERR_CLOSE
	}
	vfs.abiView = restoreSQLReleased
	return sqlite.SQLITE_OK
}

// viewRelease reports the SQLite file callback outcome, independently of
// connection shutdown and VFS unregistration.
func (r *registeredRestoreWriteVFS) viewRelease() (restoreSQLResource, error) {
	r.vfs.mu.Lock()
	defer r.vfs.mu.Unlock()
	return r.vfs.abiView, r.vfs.abiCloseErr
}

func restoreWriteABIRead(_ *libc.TLS, file, out uintptr, size int32, offset int64) int32 {
	value, ok := restoreWriteFiles.Load(file)
	if !ok || size < 0 {
		return sqlite.SQLITE_IOERR_READ
	}
	buffer := unsafe.Slice(restoreWriteABIAddress[byte](out), int(size))
	n, err := value.(*restoreWriteView).ReadAt(buffer, offset)
	if err == io.EOF {
		clear(buffer[n:])
		return sqlite.SQLITE_IOERR_SHORT_READ
	}
	if err != nil {
		return sqlite.SQLITE_IOERR_READ
	}
	return sqlite.SQLITE_OK
}

func restoreWriteABIWrite(_ *libc.TLS, file, in uintptr, size int32, offset int64) int32 {
	value, ok := restoreWriteFiles.Load(file)
	if !ok || size < 0 {
		return sqlite.SQLITE_IOERR_WRITE
	}
	buffer := unsafe.Slice(restoreWriteABIAddress[byte](in), int(size))
	if _, err := value.(*restoreWriteView).WriteAt(buffer, offset); err != nil {
		return sqlite.SQLITE_IOERR_WRITE
	}
	return sqlite.SQLITE_OK
}

func restoreWriteABITruncate(_ *libc.TLS, file uintptr, size int64) int32 {
	value, ok := restoreWriteFiles.Load(file)
	if !ok || value.(*restoreWriteView).Truncate(size) != nil {
		return sqlite.SQLITE_IOERR_TRUNCATE
	}
	return sqlite.SQLITE_OK
}

func restoreWriteABISync(_ *libc.TLS, file uintptr, _ int32) int32 {
	value, ok := restoreWriteFiles.Load(file)
	if !ok || value.(*restoreWriteView).Sync() != nil {
		return sqlite.SQLITE_IOERR_FSYNC
	}
	return sqlite.SQLITE_OK
}

func restoreWriteABISize(_ *libc.TLS, file, out uintptr) int32 {
	value, ok := restoreWriteFiles.Load(file)
	if !ok {
		return sqlite.SQLITE_IOERR_FSTAT
	}
	size, err := value.(*restoreWriteView).Size()
	if err != nil {
		return sqlite.SQLITE_IOERR_FSTAT
	}
	libc.AssignPtrInt64(out, size)
	return sqlite.SQLITE_OK
}
