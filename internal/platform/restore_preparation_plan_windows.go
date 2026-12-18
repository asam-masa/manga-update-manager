package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/asam-masa/manga-update-manager/internal/restore"
)

// ObservePlanOriginals observes the current objects through the storage parent
// already retained by the preparation. The caller holds the storage instance
// lock for directory and must close normal DB connections before observing.
func (p *RestorePreparation) ObservePlanOriginals(ctx context.Context, directory string) (restore.FileIdentity, *restore.FileIdentity, error) {
	if p == nil {
		return restore.FileIdentity{}, nil, os.ErrClosed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	work := p.work
	if p.finished || work == nil {
		return restore.FileIdentity{}, nil, os.ErrClosed
	}
	work.mu.Lock()
	defer work.mu.Unlock()
	if work.closed || directory != filepath.Dir(work.Path()) {
		return restore.FileIdentity{}, nil, ErrBackupWorkDirectoryIdentity
	}
	guard, ok := work.parent.(*BackupDirectoryGuard)
	if !ok || guard == nil {
		return restore.FileIdentity{}, nil, ErrBackupWorkDirectoryIdentity
	}
	guard.mu.Lock()
	defer guard.mu.Unlock()
	if guard.closed || len(guard.handles) == 0 {
		return restore.FileIdentity{}, nil, os.ErrClosed
	}
	storage := guard.handles[len(guard.handles)-1]
	if err := verifyRestoreRecordParent(storage, directory); err != nil {
		return restore.FileIdentity{}, nil, err
	}
	originals, err := observeRestorePlanOriginals(ctx, storage)
	if err != nil {
		return restore.FileIdentity{}, nil, err
	}
	if err := errors.Join(verifyRestoreRecordParent(storage, directory), ctx.Err()); err != nil {
		return restore.FileIdentity{}, nil, err
	}
	return originals.database, originals.covers, nil
}

// ObservePlanFiles returns a workspace ID and staged files in creation order.
// The observations are valid only for the retained preparation and do not
// grant permission to move files or reuse the owner after cleanup.
func (p *RestorePreparation) ObservePlanFiles(ctx context.Context) (string, []restore.StagedFile, error) {
	if p == nil {
		return "", nil, os.ErrClosed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.observePlanFilesLocked(ctx)
}

func (p *RestorePreparation) observePlanFilesLocked(ctx context.Context) (string, []restore.StagedFile, error) {
	work := p.work
	if p.finished || work == nil {
		return "", nil, os.ErrClosed
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	workspaceID, ok := strings.CutPrefix(filepath.Base(work.Path()), ".manga-update-backup-db-")
	if !ok || !validRestorePlacementID(workspaceID) {
		return "", nil, ErrBackupWorkDirectoryIdentity
	}
	if err := work.VerifyIdentity(); err != nil {
		return "", nil, err
	}
	files := make([]restore.StagedFile, 0, len(p.children))
	for _, child := range p.children {
		if err := ctx.Err(); err != nil {
			return "", nil, err
		}
		if child.file == nil || child.file.work != work {
			return "", nil, errors.Join(ErrRestorePreparationFileIdentity, child.failed.Err)
		}
		file, err := child.file.observePlanFile()
		if err != nil {
			return "", nil, err
		}
		files = append(files, file)
	}
	if err := errors.Join(work.VerifyIdentity(), ctx.Err()); err != nil {
		return "", nil, err
	}
	return workspaceID, files, nil
}

func (f *RestorePreparationFile) observePlanFile() (restore.StagedFile, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.observePlanFileLocked()
}

func (f *RestorePreparationFile) observePlanFileLocked() (restore.StagedFile, error) {
	if f.release.CloseAttempted || f.discardAttempted || f.file == nil {
		return restore.StagedFile{}, os.ErrClosed
	}
	id, err := identifyBackupTemp(f.file)
	if err != nil {
		return restore.StagedFile{}, err
	}
	name, err := backupHandleName(f.file)
	if err != nil {
		return restore.StagedFile{}, err
	}
	stagedID, prefix := strings.CutPrefix(filepath.Base(name), ".manga-update-restore-")
	stagedID, suffix := strings.CutSuffix(stagedID, ".partial")
	if !prefix || !suffix || !validRestorePlacementID(stagedID) || id != f.identity ||
		id.VolumeSerial != f.work.Identity().VolumeSerial || !strings.EqualFold(name, f.path) ||
		!strings.EqualFold(filepath.Dir(name), f.work.Path()) {
		return restore.StagedFile{}, ErrRestorePreparationFileIdentity
	}
	return restore.StagedFile{StagedID: stagedID, Identity: imagePlacementIdentity(id.VolumeSerial, id.FileID)}, nil
}
