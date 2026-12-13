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
	const name = "manga.sqlite"
	object, err := holdRestoreMoveChild(ctx, storage, name, false, expected)
	if err != nil {
		return restoreFileMoveResult{}, err
	}
	return moveHeldRestoreOriginal(ctx, storage, retirement, object, name, restore.PlacementFile, expected)
}
