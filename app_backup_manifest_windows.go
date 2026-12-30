package main

import (
	"context"
	"io"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
)

type backupManifestRunResult struct {
	backupImagesRunResult
	Manifest []byte
}

// use borrows the copy synchronously, before DB checks, cleanup and finish.
// It must not publish a final backup or retain the reader after returning.
func (a *App) useBackupManifest(ctx context.Context, createdAt time.Time, appVersion string,
	create func(context.Context, string) (application.BackupDatabaseWork, error),
	load func(context.Context, string) ([]string, error),
	use func(context.Context, io.ReaderAt, string, []byte) error,
	finalize backupDatabaseFinalizer,
	report application.BackupProgress,
	database backupDatabaseRunner,
) (result backupManifestRunResult, err error) {
	result.backupImagesRunResult, err = a.useBackupImages(ctx, create, application.InspectBackupCopyCovers,
		func(ctx context.Context, reader io.ReaderAt, size int64, copyPath string, covers application.BackupCoverInventory) error {
			report.Notify(backupStageMetadata)
			versions, err := load(ctx, copyPath)
			if err != nil {
				return err // Preserve SQL release marks for the outer finish decision.
			}
			result.Manifest, err = application.BuildBackupManifest(ctx, reader, size, application.BackupManifestMetadata{
				CreatedAt: createdAt, AppVersion: appVersion, Migrations: versions, Covers: covers,
			})
			if err != nil {
				return err
			}
			return use(ctx, reader, copyPath, result.Manifest)
		}, finalize, report, database)
	if err != nil {
		// Successful encoding is insufficient if later DB checks/cleanup/finish
		// fail. The image path likewise clears its inventory on any outer error.
		result.Manifest = nil
	}
	return result, err
}
