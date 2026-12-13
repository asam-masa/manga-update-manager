package application

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"

	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
)

type preparedRestorePlanFiles struct {
	workspaceID string
	database    restore.StagedFile
	images      []restore.StagedImage
}

// observePlanFiles ties the retained staged files to the validated manifest
// mapping. It neither transfers ownership nor permits a switch.
func (p *PreparedRestore) observePlanFiles(ctx context.Context) (preparedRestorePlanFiles, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.observePlanFilesLocked(ctx)
}

// buildPlan requires the caller to keep the same storage lock and stop normal
// DB/file activity. It returns observations, not permission to move files.
func (p *PreparedRestore) buildPlan(ctx context.Context, directory string) (restore.Plan, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	files, err := p.observePlanFilesLocked(ctx)
	if err != nil {
		return restore.Plan{}, err
	}
	oldDatabase, oldCovers, err := p.preparation.ObservePlanOriginals(ctx, directory)
	if err != nil {
		return restore.Plan{}, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return restore.Plan{}, err
	}
	plan := restore.Plan{
		RestoreID: hex.EncodeToString(id[:]), WorkspaceID: files.workspaceID,
		OldDatabase: oldDatabase, OldCovers: oldCovers, NewDatabase: files.database, NewImages: files.images,
	}
	_, _, err = restore.EncodeRecordPair(plan)
	if err := errors.Join(err, ctx.Err()); err != nil {
		return restore.Plan{}, err
	}
	return plan, nil
}

func (p *PreparedRestore) observePlanFilesLocked(ctx context.Context) (preparedRestorePlanFiles, error) {
	if p.cleanupStarted {
		return preparedRestorePlanFiles{}, ErrPreparedRestoreCleanupStarted
	}
	if p.preparation == nil {
		return preparedRestorePlanFiles{}, os.ErrClosed
	}
	if p.sqlReleaseErr != nil {
		return preparedRestorePlanFiles{}, errors.Join(ErrPreparedRestoreSQLReleaseUnconfirmed, p.sqlReleaseErr)
	}
	if p.sqlUse != nil {
		return preparedRestorePlanFiles{}, ErrPreparedRestoreSQLInUse
	}
	workspaceID, files, err := p.preparation.ObservePlanFiles(ctx)
	if err != nil {
		return preparedRestorePlanFiles{}, err
	}
	if len(files) != len(p.files) || len(files) != 1+len(p.manifest.Images) {
		return preparedRestorePlanFiles{}, platform.ErrRestorePreparationFileIdentity
	}
	result := preparedRestorePlanFiles{workspaceID: workspaceID}
	for i, prepared := range p.files {
		if prepared.ImageID == "" {
			if result.database.StagedID != "" {
				return preparedRestorePlanFiles{}, platform.ErrRestorePreparationFileIdentity
			}
			result.database = files[i]
		} else {
			result.images = append(result.images, restore.StagedImage{ImageID: prepared.ImageID, StagedFile: files[i]})
		}
	}
	if result.database.StagedID == "" {
		return preparedRestorePlanFiles{}, platform.ErrRestorePreparationFileIdentity
	}
	if err := ctx.Err(); err != nil {
		return preparedRestorePlanFiles{}, err
	}
	return result, nil
}
