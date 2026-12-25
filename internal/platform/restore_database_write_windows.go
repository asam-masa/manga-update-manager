package platform

import (
	"context"
	"errors"
	"os"
	"sync"

	"github.com/asam-masa/manga-update-manager/internal/restore"
)

var (
	ErrRestoreDatabaseWriteUnavailable = errors.New("prepared database write is unavailable")
	ErrRestoreDatabaseWriteInUse       = errors.New("prepared database write is in use")
	ErrRestoreDatabaseWriteRelease     = errors.New("prepared database write release is unconfirmed")
)

// RestoreDatabaseWriteUse owns the reservation. Do not copy. The caller must
// end all consumers before confirming release.
type RestoreDatabaseWriteUse struct{ state *restoreDatabaseWriteState }

// RestoreDatabaseWriteIO borrows I/O without exposing the reservation's End,
// path or handle. The consumer owns I/O bounds.
type RestoreDatabaseWriteIO struct{ *restoreDatabaseWriteState }

func (u *RestoreDatabaseWriteUse) IO() RestoreDatabaseWriteIO {
	return RestoreDatabaseWriteIO{u.state}
}

type restoreDatabaseWriteState struct {
	owner *RestorePreparation
	mu    sync.Mutex
	file  *RestorePreparationFile
}

// BeginDatabaseWrite consumes the permit from successful image placement.
// The caller still holds the storage lock and owns the switch sequence.
func (p *RestorePreparation) BeginDatabaseWrite(ctx context.Context, expected restore.StagedFile) (*RestoreDatabaseWriteUse, error) {
	if p == nil {
		return nil, os.ErrClosed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.writeReleaseErr != nil {
		return nil, p.writeReleaseErr
	}
	if p.writeUse != nil {
		return nil, ErrRestoreDatabaseWriteInUse
	}
	if p.finished || p.writeStarted || p.writeDB == nil {
		return nil, ErrRestoreDatabaseWriteUnavailable
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := p.work.VerifyIdentity(); err != nil {
		return nil, err
	}
	actual, err := p.writeDB.observePlanFile()
	if err != nil || actual != expected {
		return nil, errors.Join(ErrRestorePreparationFileIdentity, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	use := &RestoreDatabaseWriteUse{state: &restoreDatabaseWriteState{owner: p, file: p.writeDB}}
	p.writeUse, p.writeDB = use, nil
	p.writeStarted = true
	return use, nil
}

// End revokes borrowed I/O, waits for an I/O already in progress, and records
// the caller's release observation. It never closes the original file.
func (u *RestoreDatabaseWriteUse) End(confirmed bool, cause error) error {
	if u == nil || u.state == nil {
		return ErrRestoreDatabaseWriteUnavailable
	}
	state := u.state
	p := state.owner
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.writeUse != u {
		return ErrRestoreDatabaseWriteUnavailable
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if confirmed && cause == nil {
		p.placeDB = state.file
	}
	state.file = nil
	p.writeUse = nil
	if !confirmed {
		p.writeReleaseErr = errors.Join(ErrRestoreDatabaseWriteRelease, cause)
	}
	return p.writeReleaseErr
}

func (u *restoreDatabaseWriteState) ReadAt(b []byte, offset int64) (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.file.ReadAt(b, offset)
}

func (u *restoreDatabaseWriteState) Size() (int64, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.file.Size()
}

func (u *restoreDatabaseWriteState) Sync() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.file.Sync()
}

func (u *restoreDatabaseWriteState) WriteAt(b []byte, offset int64) (int, error) {
	var n int
	err := u.withWritableFile(func(file *os.File) error {
		var err error
		n, err = file.WriteAt(b, offset)
		return err
	})
	return n, err
}

func (u *restoreDatabaseWriteState) Truncate(size int64) error {
	return u.withWritableFile(func(file *os.File) error { return file.Truncate(size) })
}

func (u *restoreDatabaseWriteState) withWritableFile(operation func(*os.File) error) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	f := u.file
	if f == nil {
		return os.ErrClosed
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.release.CloseAttempted || f.discardAttempted || f.file == nil {
		return os.ErrClosed
	}
	return operation(f.file)
}
