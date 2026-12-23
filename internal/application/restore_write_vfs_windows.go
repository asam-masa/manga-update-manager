package application

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"sync"
)

var (
	errRestoreWriteVFSInUse  = errors.New("restore write VFS view is in use")
	errRestoreWriteVFSBounds = errors.New("restore write VFS file bounds exceeded")
)

type restoreWriteDatabase interface {
	io.ReaderAt
	io.WriterAt
	Size() (int64, error)
	Truncate(int64) error
	Sync() error
}

// restoreWriteVFS owns one view and borrows positional I/O. It does not own
// the native file or register with SQLite. All view state is protected by mu.
type restoreWriteVFS struct {
	mu             sync.Mutex
	ctx            context.Context
	db             restoreWriteDatabase
	size, limit    int64
	view           *restoreWriteView
	opened, closed bool
	registered     bool
	fault          error
	abiView        restoreSQLResource
	abiCloseErr    error
}

func newRestoreWriteVFS(ctx context.Context, db restoreWriteDatabase, limit int64) (*restoreWriteVFS, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if db == nil || limit <= 0 {
		return nil, errRestoreWriteVFSBounds
	}
	size, err := db.Size()
	if err := errors.Join(err, ctx.Err()); err != nil {
		return nil, err
	}
	if size <= 0 || size > limit {
		return nil, errRestoreWriteVFSBounds
	}
	return &restoreWriteVFS{ctx: ctx, db: db, size: size, limit: limit}, nil
}

func (v *restoreWriteVFS) Open(name string) (*restoreWriteView, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if name != restoreSQLName {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	if v.closed {
		return nil, fs.ErrClosed
	}
	if v.opened {
		return nil, errRestoreWriteVFSInUse
	}
	if err := v.ctx.Err(); err != nil {
		return nil, err
	}
	v.view = &restoreWriteView{owner: v}
	v.opened = true
	return v.view, nil
}

func (v *restoreWriteVFS) Close() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.abiCloseErr != nil {
		return v.abiCloseErr
	}
	if v.view != nil || v.abiView == restoreSQLAcquired {
		return errRestoreWriteVFSInUse
	}
	v.closed = true
	v.db = nil
	return nil
}

func (v *restoreWriteVFS) Fault() error {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.fault
}

type restoreWriteView struct{ owner *restoreWriteVFS }

func (f *restoreWriteView) Close() error {
	v := f.owner
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.view == f {
		v.view = nil
	}
	return nil
}

// check and finish require the owner lock. A plain EOF is an allowed read
// result only when it agrees with the known file size.
func (f *restoreWriteView) check() error {
	v := f.owner
	if v.view != f {
		return fs.ErrClosed
	}
	if v.fault != nil {
		return v.fault
	}
	return v.ctx.Err()
}

func (v *restoreWriteVFS) finish(err error) error {
	if err != nil && err != io.EOF {
		v.fault = err
	}
	if cancelErr := v.ctx.Err(); cancelErr != nil {
		return errors.Join(err, cancelErr)
	}
	return err
}

func (f *restoreWriteView) ReadAt(b []byte, offset int64) (int, error) {
	v := f.owner
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := f.check(); err != nil {
		return 0, err
	}
	if offset < 0 || offset > v.limit || int64(len(b)) > v.limit-offset {
		return 0, v.finish(errRestoreWriteVFSBounds)
	}
	n, err := v.db.ReadAt(b, offset)
	if n < 0 || n > len(b) {
		return 0, v.finish(errors.Join(io.ErrUnexpectedEOF, err))
	}
	expected := min(int64(len(b)), max(0, v.size-offset))
	if err == nil || err == io.EOF {
		switch {
		case int64(n) != expected || err == nil && n != len(b):
			err = io.ErrUnexpectedEOF
		case n == len(b):
			err = nil
		}
	}
	return n, v.finish(err)
}

func (f *restoreWriteView) WriteAt(b []byte, offset int64) (int, error) {
	v := f.owner
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := f.check(); err != nil {
		return 0, err
	}
	if offset < 0 || offset > v.limit || int64(len(b)) > v.limit-offset {
		return 0, v.finish(errRestoreWriteVFSBounds)
	}
	n, err := v.db.WriteAt(b, offset)
	if n < 0 || n > len(b) {
		return 0, v.finish(errors.Join(io.ErrShortWrite, err))
	}
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	if err == io.EOF {
		err = errors.Join(io.ErrShortWrite, err)
	}
	if err == nil && n != 0 {
		v.size = max(v.size, offset+int64(n))
	}
	return n, v.finish(err)
}

func (f *restoreWriteView) Truncate(size int64) error {
	v := f.owner
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := f.check(); err != nil {
		return err
	}
	if size < 0 || size > v.limit {
		return v.finish(errRestoreWriteVFSBounds)
	}
	err := v.db.Truncate(size)
	if err == nil {
		v.size = size
	}
	return v.finishNonRead(err)
}

func (f *restoreWriteView) Sync() error {
	v := f.owner
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := f.check(); err != nil {
		return err
	}
	return v.finishNonRead(v.db.Sync())
}

func (f *restoreWriteView) Size() (int64, error) {
	v := f.owner
	v.mu.Lock()
	defer v.mu.Unlock()
	if err := f.check(); err != nil {
		return 0, err
	}
	return v.size, nil
}

func (v *restoreWriteVFS) finishNonRead(err error) error {
	if err == io.EOF {
		err = errors.Join(io.ErrUnexpectedEOF, err)
	}
	return v.finish(err)
}
