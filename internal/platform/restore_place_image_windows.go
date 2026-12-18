package platform

import (
	"context"
	"os"
	"path/filepath"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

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
