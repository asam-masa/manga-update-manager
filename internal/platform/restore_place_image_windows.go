package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// placeImages borrows covers under the storage lock. Its caller verifies plan
// publication and excludes SQL use and destructive cleanup. It returns the
// number of confirmed placements, including one confirmed with an error.
func (p *RestorePreparation) placeImages(ctx context.Context, covers windows.Handle, plan restore.Plan) (int, error) {
	if p == nil {
		return 0, os.ErrClosed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if _, _, err := restore.EncodeRecordPair(plan); err != nil {
		return 0, err
	}
	workspaceID, observed, err := p.observePlanFilesLocked(ctx)
	if err != nil {
		return 0, err
	}
	if workspaceID != plan.WorkspaceID || len(observed) != 1+len(plan.NewImages) {
		return 0, ErrRestorePreparationFileIdentity
	}
	held := make(map[restore.StagedFile]*RestorePreparationFile, len(observed))
	for i, staged := range observed {
		held[staged] = p.children[i].file
	}
	if held[plan.NewDatabase] == nil {
		return 0, ErrRestorePreparationFileIdentity
	}
	for _, image := range plan.NewImages {
		if held[image.StagedFile] == nil {
			return 0, ErrRestorePreparationFileIdentity
		}
	}
	confirmed := 0
	for _, image := range plan.NewImages {
		result, err := held[image.StagedFile].placeImage(ctx, covers, image)
		if result.confirmed {
			confirmed++
		}
		if err != nil || !result.confirmed {
			return confirmed, fmt.Errorf("place restore image %s: %w", image.ImageID, errors.Join(restore.ErrIncompletePlacement, err))
		}
	}
	return confirmed, ctx.Err()
}

// placeImage borrows the verified covers handle and its cursor under the
// storage lock. The preparation owner must exclude cleanup and SQL use.
func (f *RestorePreparationFile) placeImage(ctx context.Context, covers windows.Handle, image restore.StagedImage) (restoreFileMoveResult, error) {
	if !validRestorePlacementID(image.StagedID) || !validRestorePlacementID(image.ImageID) {
		return restoreFileMoveResult{}, errInvalidRestorePlacementID
	}
	if err := ctx.Err(); err != nil {
		return restoreFileMoveResult{}, err
	}
	if f == nil || f.work == nil {
		return restoreFileMoveResult{}, os.ErrClosed
	}
	work := f.work
	work.mu.Lock()
	defer work.mu.Unlock()
	if err := work.verifyIdentityLocked(); err != nil {
		return restoreFileMoveResult{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	staged, err := f.observePlanFileLocked()
	if err != nil {
		return restoreFileMoveResult{}, err
	}
	if staged != image.StagedFile {
		return restoreFileMoveResult{}, ErrRestorePreparationFileIdentity
	}
	return moveRestoreObject(ctx, windows.Handle(work.file.Fd()), covers, windows.Handle(f.file.Fd()),
		filepath.Base(f.path), image.ImageID+".png", restore.PlacementFile, image.Identity, f.closeLocked)
}

// createRestoreCoversDirectory borrows the verified storage directory and its
// cursor under the storage lock. The caller closes the returned handle.
func createRestoreCoversDirectory(ctx context.Context, storage windows.Handle) (windows.Handle, error) {
	return prepareRestoreDestinationChild(ctx, storage, "covers", false)
}

// placeRestoreImage borrows verified, held workspace and covers directories
// and their enumeration cursors under the caller's storage lock. The staged
// file must be available for exclusive acquisition by this operation.
func placeRestoreImage(ctx context.Context, workspace, covers windows.Handle, image restore.StagedImage) (restoreFileMoveResult, error) {
	if !validRestorePlacementID(image.StagedID) || !validRestorePlacementID(image.ImageID) {
		return restoreFileMoveResult{}, errInvalidRestorePlacementID
	}
	stagedName := ".manga-update-restore-" + image.StagedID + ".partial"
	object, err := holdRestoreMoveChild(ctx, workspace, stagedName, false, image.Identity)
	if err != nil {
		return restoreFileMoveResult{}, err
	}
	return moveHeldRestoreObject(ctx, workspace, covers, object, stagedName, image.ImageID+".png", restore.PlacementFile, image.Identity)
}
