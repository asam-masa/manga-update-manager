package platform

import (
	"context"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// retireRestoreDatabase borrows the verified storage directory and its newly
// created retirement directory under the storage lock. The caller is
// responsible for verified plan publication before calling and parent release
// afterward.
func retireRestoreDatabase(ctx context.Context, storage, retirement windows.Handle, expected restore.FileIdentity) (restoreFileMoveResult, error) {
	return retireRestoreOriginal(ctx, storage, retirement, "manga.sqlite", restore.PlacementFile, expected)
}

// retireRestoreCovers moves the original directory as a whole under the same
// lock, plan publication and retained-parent contract as retireRestoreDatabase.
func retireRestoreCovers(ctx context.Context, storage, retirement windows.Handle, expected restore.FileIdentity) (restoreFileMoveResult, error) {
	return retireRestoreOriginal(ctx, storage, retirement, "covers", restore.PlacementDirectory, expected)
}

func retireRestoreOriginal(ctx context.Context, storage, retirement windows.Handle, name string,
	kind restore.PlacementKind, expected restore.FileIdentity) (restoreFileMoveResult, error) {
	object, err := holdRestoreMoveChild(ctx, storage, name, kind == restore.PlacementDirectory, expected)
	if err != nil {
		return restoreFileMoveResult{}, err
	}
	return moveHeldRestoreObject(ctx, storage, retirement, object, name, name, kind, expected)
}
