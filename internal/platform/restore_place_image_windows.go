package platform

import (
	"context"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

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
