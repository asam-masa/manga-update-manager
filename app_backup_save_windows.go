package main

import (
	"context"
	"errors"
	"io"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

type backupSaveFile interface {
	io.Writer
	io.ReaderAt
	Sync() error
	Size() (int64, error)
	VerifyIdentity() error
	Path() string
	PublishNoReplace(context.Context) (platform.BackupPublication, error)
	Discard() (platform.BackupDiscardResult, error)
	Close() error
}

type backupSaveRunResult struct {
	backupManifestRunResult
	Save                   application.BackupSaveResult
	Omissions              application.BackupOmissionObservation
	OutputCreationError    error
	OutputReleaseConfirmed bool
}

// saveBackupArchive is internal; callers must provide an approved destination.
// Publication observations survive postprocessing/finish errors and cancellation.
func (a *App) saveBackupArchive(ctx context.Context, destination string, createdAt time.Time, appVersion string) (backupSaveRunResult, error) {
	return a.saveBackupArchiveWithProgress(ctx, destination, createdAt, appVersion, nil)
}

// report is bound to one run by the caller; no global current run is inferred.
// The synchronous entry owns admission; managed execution selects a borrowing
// runner through runBackupSaveWithDatabase and gates the actual publication.
func (a *App) saveBackupArchiveWithProgress(ctx context.Context, destination string, createdAt time.Time, appVersion string, report application.BackupProgress) (backupSaveRunResult, error) {
	return a.runBackupSaveObserved(ctx, destination, createdAt, appVersion,
		func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
			return platform.CreateBackupDatabaseWork(ctx, root)
		}, func(ctx context.Context, target string) (backupSaveFile, error) {
			return platform.CreateBackupTemp(ctx, target)
		}, storage.DatabaseCopyCoverWorks, report)
}

func (a *App) runBackupSave(ctx context.Context, destination string, createdAt time.Time, appVersion string,
	createWork func(context.Context, string) (application.BackupDatabaseWork, error),
	createOutput func(context.Context, string) (backupSaveFile, error),
) (result backupSaveRunResult, err error) {
	return a.runBackupSaveObserved(ctx, destination, createdAt, appVersion, createWork, createOutput, storage.DatabaseCopyCoverWorks, nil)
}

func (a *App) runBackupSaveObserved(ctx context.Context, destination string, createdAt time.Time, appVersion string,
	createWork func(context.Context, string) (application.BackupDatabaseWork, error),
	createOutput func(context.Context, string) (backupSaveFile, error),
	loadDetails func(context.Context, string, []string) ([]storage.CopyCoverWork, error),
	report application.BackupProgress,
) (result backupSaveRunResult, err error) {
	return a.runBackupSaveWithDatabase(ctx, destination, createdAt, appVersion, createWork, createOutput, loadDetails, report, a.runBackupDatabaseFinalized)
}

func (a *App) runBackupSaveWithDatabase(ctx context.Context, destination string, createdAt time.Time, appVersion string,
	createWork func(context.Context, string) (application.BackupDatabaseWork, error),
	createOutput func(context.Context, string) (backupSaveFile, error),
	loadDetails func(context.Context, string, []string) ([]storage.CopyCoverWork, error),
	report application.BackupProgress, database backupDatabaseRunner,
) (result backupSaveRunResult, err error) {
	var file backupSaveFile
	result.OutputReleaseConfirmed = true // No output handles acquired yet.
	result.backupManifestRunResult, err = a.useBackupArchiveObserved(ctx, createdAt, appVersion, createWork,
		func(ctx context.Context, copyPath string) ([]storage.ManagedCover, error) {
			return storage.DatabaseCopyCovers(ctx, copyPath, backup.MaxImages)
		}, func(ctx context.Context, manifest []byte, reader io.ReaderAt, root string, records []storage.ManagedCover) error {
			report.Notify(backupStageZIP)
			created, err := createOutput(ctx, destination)
			if err != nil {
				result.OutputCreationError = err
				return err
			}
			file = created // Creation failure never returns an owner.
			_, err = application.PrepareBackupArchiveOutput(ctx, file, func(dst io.Writer) error {
				return application.WriteBackupArchiveWithOperations(ctx, dst, manifest, reader, root, records, &a.coverOperations)
			})
			return err
		}, func(preparationErr error) (bool, error) {
			// The copy's rechecks and Cleanup have finished, but admission is still
			// reserved. Never publish after a source/cleanup/stop/cancellation error.
			err := errors.Join(preparationErr, a.checkBackupState(ctx))
			if file != nil {
				result.Save, err = application.FinishBackupArchive(ctx, file, err, report)
			}
			result.OutputReleaseConfirmed = !errors.Is(err, platform.ErrBackupTempRelease) && !errors.Is(err, platform.ErrBackupDirectoryRelease)
			return result.OutputReleaseConfirmed, err
		}, func(ctx context.Context, copyPath string, manifest []byte) error {
			var detailErr error
			result.Omissions, detailErr = application.ObserveBackupOmissions(ctx, copyPath, manifest, loadDetails, a.checkBackupState)
			return detailErr
		}, report, database)
	return result, err
}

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

type backupImagesRunResult struct {
	backupDatabaseRunResult
	Covers application.BackupCoverInventory
}

// use must be synchronous, borrow only, and never publish a completed backup.
// Admission and DB work ownership outlive use, including all cleanup attempts.
func (a *App) useBackupImages(ctx context.Context,
	create func(context.Context, string) (application.BackupDatabaseWork, error),
	inspect func(context.Context, string, string, *application.CoverOperations) (application.BackupCoverInventory, error),
	use func(context.Context, io.ReaderAt, int64, string, application.BackupCoverInventory) error,
	finalize backupDatabaseFinalizer,
	report application.BackupProgress,
	database backupDatabaseRunner,
) (result backupImagesRunResult, err error) {
	var copyPath, directory string
	result.backupDatabaseRunResult, err = database(ctx,
		func(ctx context.Context, reader io.ReaderAt, size int64) error {
			// runBackupDatabase owns and validates the copy before calling use,
			// and retains it and normal admission through image release/cleanup.
			var err error
			report.Notify(backupStageImages)
			result.Covers, err = inspect(ctx, copyPath, directory, &a.coverOperations)
			if err != nil {
				return err
			}
			return use(ctx, reader, size, copyPath, result.Covers)
		},
		func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
			work, err := create(ctx, root)
			if err == nil {
				copyPath, directory = work.Path(), root
			}
			return work, err
		}, finalize, report)
	if err != nil {
		// Even a successful inventory cannot be used after a later copy check,
		// cleanup, cancellation or admission-finish failure.
		result.Covers = application.BackupCoverInventory{}
	}
	return result, err
}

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
