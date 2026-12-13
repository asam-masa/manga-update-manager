package application

import (
	"context"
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
