package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// PlaceRestoreDatabase consumes the successful update permit. The caller
// retains the storage lock and the same published plan through completion.
func (p *RestorePreparation) PlaceRestoreDatabase(ctx context.Context, directory string, plan restore.Plan) (err error) {
	if p == nil {
		return os.ErrClosed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.writeUse != nil || p.writeReleaseErr != nil {
		return errors.Join(ErrRestoreDatabaseWriteInUse, p.writeReleaseErr)
	}
	if p.finished || p.placeDB == nil || p.writeRestoreID != plan.RestoreID {
		return ErrRestoreDatabaseWriteUnavailable
	}
	database := p.placeDB
	p.placeDB = nil
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, _, err := restore.EncodeRecordPair(plan); err != nil {
		return err
	}
	if directory != filepath.Dir(p.work.Path()) || filepath.Base(p.work.Path()) != ".manga-update-backup-db-"+plan.WorkspaceID {
		return ErrBackupWorkDirectoryIdentity
	}
	guard, err := HoldBackupDirectory(ctx, filepath.Join(directory, restore.ActiveDirectory))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guard.Close(), ctx.Err()) }()
	destination := guard.handles[len(guard.handles)-1]
	if err := verifyRestoreRecordParent(destination, directory); err != nil {
		return err
	}
	if err := checkRestoreDatabaseSidecars(ctx, destination); err != nil {
		return err
	}
	if err := database.placeDatabase(ctx, destination, plan.NewDatabase); err != nil {
		return err
	}
	if err := checkRestoreDatabaseSidecars(ctx, destination); err != nil {
		return err
	}
	return verifyRestoreRecordParent(destination, directory)
}

func (f *RestorePreparationFile) placeDatabase(ctx context.Context, destination windows.Handle, expected restore.StagedFile) error {
	f.work.mu.Lock()
	defer f.work.mu.Unlock()
	if err := f.work.verifyIdentityLocked(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	actual, err := f.observePlanFileLocked()
	if err != nil || actual != expected {
		return errors.Join(ErrRestorePreparationFileIdentity, err)
	}
	result, err := moveRestoreObject(ctx, windows.Handle(f.work.file.Fd()), destination, windows.Handle(f.file.Fd()),
		filepath.Base(f.path), "manga.sqlite", restore.PlacementFile, expected.Identity, f.closeLocked)
	if !result.confirmed {
		return errors.Join(restore.ErrIncompletePlacement, err)
	}
	return err
}
