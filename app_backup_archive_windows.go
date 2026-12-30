package main

import (
	"context"
	"io"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"

	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func (a *App) useBackupArchiveObserved(ctx context.Context, createdAt time.Time, appVersion string,
	create func(context.Context, string) (application.BackupDatabaseWork, error),
	load func(context.Context, string) ([]storage.ManagedCover, error),
	use func(context.Context, []byte, io.ReaderAt, string, []storage.ManagedCover) error,
	finalize backupDatabaseFinalizer,
	observe func(context.Context, string, []byte) error,
	report application.BackupProgress,
	database backupDatabaseRunner,
) (backupManifestRunResult, error) {
	return a.useBackupManifest(ctx, createdAt, appVersion, create, storage.DatabaseCopyMigrations,
		func(ctx context.Context, reader io.ReaderAt, copyPath string, manifest []byte) error {
			// Capture confirmed observations before later metadata/output failures
			// can invalidate prepared artifacts. Observation never permits saving.
			if observe != nil {
				if err := observe(ctx, copyPath, manifest); err != nil {
					return err
				}
			}
			// SQL readers are closed before ZIP I/O. Preserve any SQL release mark
			// for runBackupDatabase's final admission decision.
			records, err := load(ctx, copyPath)
			if err != nil {
				return err
			}
			a.mu.RLock()
			root := a.dataDirectoryPath // Pinned at startup, never resolve again.
			a.mu.RUnlock()
			return use(ctx, manifest, reader, root, records)
		}, finalize, report, database)
}
