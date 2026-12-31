package main

import (
	"context"
	"errors"
	"io"
	"runtime/debug"
	"slices"
	"strconv"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/desktop"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

type BackupStartDTO struct {
	Cancelled   bool   `json:"cancelled"`
	ExecutionID string `json:"executionId"`
}

// Selection and acceptance are synchronous; the owned save runs independently.
// The frontend never supplies a destination or an application-lifetime context.
func (a *App) SelectAndStartBackup() (BackupStartDTO, error) {
	choose := a.chooseBackup
	if choose == nil {
		choose = chooseBackupDestination
	}
	return a.selectAndStartBackup(choose, time.Now(), backupBuildVersion())
}

func (a *App) selectAndStartBackup(choose func(context.Context, string) (string, error), at time.Time, version string) (BackupStartDTO, error) {
	var destination string
	run, err := a.selectBackupRun(func(ctx context.Context) (string, error) {
		path, err := choose(ctx, backupDefaultFilename(at))
		destination = path // Written before the worker goroutine is started; never changed afterwards.
		return path, err
	}, func(ctx context.Context, id application.BackupExecutionID) (backupSaveRunResult, bool, error) {
		return a.backupSaveWorker(destination, at, version)(ctx, id)
	})
	if err != nil {
		return BackupStartDTO{}, backupStartAPIError(err)
	}
	if run.id == 0 {
		return BackupStartDTO{Cancelled: true}, nil
	}
	return BackupStartDTO{ExecutionID: strconv.FormatUint(uint64(run.id), 10)}, nil
}

func backupDefaultFilename(at time.Time) string {
	return "manga-update-manager-" + platform.InJapan(at).Format("20060102-150405") + ".zip"
}

func chooseBackupDestination(ctx context.Context, name string) (string, error) {
	return runtime.SaveFileDialog(ctx, runtime.SaveDialogOptions{
		Title: "バックアップの保存先（既存ファイルには保存できません）", DefaultFilename: name,
		Filters: []runtime.FileFilter{{DisplayName: "バックアップ（ZIP）", Pattern: "*.zip"}},
	})
}

func backupBuildVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "development"
}

func backupStartAPIError(err error) error {
	var api *APIError
	if errors.As(err, &api) {
		return api
	}
	switch {
	case errors.Is(err, desktop.ErrFileSelectionBusy):
		return &APIError{Code: "file_selection_busy", Message: "別の選択画面を閉じてから、もう一度操作してください。"}
	case errors.Is(err, application.ErrBackupBusy):
		return &APIError{Code: "backup_in_progress", Message: "バックアップの保存先選択中または処理中です。結果を確認してから再度操作してください。"}
	case errors.Is(err, errBackupRetryUnsafe):
		return &APIError{Code: "backup_retry_blocked", Message: "前回の保存結果を確認できません。候補を保全し、再保存せず状態を確認してください。"}
	case errors.Is(err, application.ErrOperationsStopped), errors.Is(err, storage.ErrDBStopped):
		return databaseStoppedError()
	case errors.Is(err, application.ErrCoverStopped), errors.Is(err, application.ErrCoverClosing):
		return &APIError{Code: "cover_unavailable", Message: "画像機能を利用できません。保存先を確認し、アプリを再起動して状態を確認してください。"}
	case errors.Is(err, context.Canceled), errors.Is(err, errBackupRunsClosed):
		return unavailableError()
	default:
		return &APIError{Code: "backup_start_failed", Message: "バックアップを開始できませんでした。保存先選択を閉じ、現在の状況を確認してから再度操作してください。"}
	}
}

// selectBackupRun is an internal seam for the later native save picker/API.
// It never accepts a path from the frontend. Empty selection means no start.
// Picker callbacks must return only after their native resources are released.
func (a *App) selectBackupRun(choose func(context.Context) (string, error),
	work func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error),
) (backupRun, error) {
	if choose == nil || work == nil {
		return backupRun{}, errBackupWorkerRequired
	}
	a.mu.RLock()
	ctx := a.ctx
	ready := !a.stopped && ctx != nil && a.store != nil && a.covers != nil
	a.mu.RUnlock()
	if !ready {
		return backupRun{}, unavailableError()
	}
	op, err := a.operationGate.ReserveBackup(ctx)
	if err != nil {
		return backupRun{}, err
	}
	defer func() {
		if op != nil {
			op.End()
		}
	}()
	if err := a.checkBackupStart(ctx); err != nil {
		return backupRun{}, err
	}
	path, err := a.fileSelections.Choose(ctx, choose)
	if err != nil || path == "" {
		return backupRun{}, err
	}
	// The callee consumes ownership even if acceptance is rejected.
	reserved := op
	op = nil
	return a.startReservedBackupRun(ctx, reserved, path, work)
}

// startBackupRun is internal and accepts only an approved destination. The
// worker borrows admission, owns its resources, and must return after cleanup.
// released reports all worker-owned releases, never merely err == nil. App
// combines it with existing DB/image stop checks before resuming normal work.
// startBackupSave supplies the real save worker. Native selection/Wails remain
// separate from this internal approved-destination entry.
func (a *App) startBackupRun(destination string,
	work func(context.Context, application.BackupExecutionID) (result backupSaveRunResult, released bool, err error),
) (backupRun, error) {
	if work == nil {
		return backupRun{}, errBackupWorkerRequired
	}
	a.mu.RLock()
	ctx := a.ctx
	ready := !a.stopped && ctx != nil && a.store != nil && a.covers != nil
	a.mu.RUnlock()
	if !ready {
		return backupRun{}, unavailableError()
	}
	op, err := a.operationGate.ReserveBackup(ctx)
	if err != nil {
		return backupRun{}, err
	}
	return a.startReservedBackupRun(ctx, op, destination, work)
}

// startReservedBackupRun consumes the existing reservation on every path.
// Selection must not release/reacquire it between the picker and acceptance.
func (a *App) startReservedBackupRun(ctx context.Context, op *application.BackupOperation, destination string,
	work func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error),
) (backupRun, error) {
	if err := a.checkBackupStart(ctx); err != nil {
		op.End()
		return backupRun{}, err // Rejection must not erase the previous result.
	}
	appContext := ctx
	run, err := a.backupRuns.start(appContext, destination, func(ctx context.Context, id application.BackupExecutionID) (backupSaveRunResult, error) {
		defer op.End() // Preflight failure; finished worker tickets are idempotent.
		a.backupRuns.reportStage(id, backupStageWaiting)
		warnings, err := a.prepareReservedBackup(ctx, op)
		if err != nil {
			var result backupSaveRunResult
			result.Warnings = warnings
			// No worker resources were acquired. Cancellation of this wait is not
			// itself a safety stop; cleanup uncertainty and existing stops are.
			result.RetrySafetyConfirmed = len(warnings) == 0 && !errors.Is(err, errBackupCleanupUnverified) && a.checkBackupStart(appContext) == nil
			return result, err
		}
		result, released, err := work(ctx, id)
		result.Warnings = append(slices.Clone(warnings), result.Warnings...)
		result.FinishError = errors.Join(result.FinishError, a.finishBackup(op, released))
		result.RetrySafetyConfirmed = result.FinishError == nil && a.checkBackupStart(appContext) == nil
		return result, errors.Join(err, result.FinishError)
	})
	if err != nil {
		op.End() // No worker or I/O was started; preserve the previous result.
	}
	return run, err
}

// Observe existing stop latches before acceptance, without requiring cleanup to
// have run or all earlier operations to be idle. A later stop is checked again
// after cleanup/drain and becomes the accepted run's outcome.
func (a *App) checkBackupStart(ctx context.Context) error {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.stopped || a.store == nil || a.covers == nil {
		return unavailableError()
	}
	if err := a.store.CheckAdmission(); err != nil {
		return err
	}
	if err := a.coverOperations.CheckIdle(); err != nil && !errors.Is(err, application.ErrCoverBusy) {
		return err
	}
	return ctx.Err()
}

var errBackupPublicationDenied = errors.New("backup execution did not allow publication")

// startBackupSave accepts only a Go-approved destination. The public picker/API
// remains separate; this worker uses the application's lifetime and reservation.
func (a *App) startBackupSave(destination string, createdAt time.Time, version string) (backupRun, error) {
	return a.startBackupRun(destination, a.backupSaveWorker(destination, createdAt, version))
}

func (a *App) backupSaveWorker(destination string, createdAt time.Time, version string) func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error) {
	return func(ctx context.Context, id application.BackupExecutionID) (backupSaveRunResult, bool, error) {
		return a.runReservedBackupSave(ctx, id, destination, createdAt, version,
			func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
				return platform.CreateBackupDatabaseWork(ctx, root)
			}, func(ctx context.Context, target string) (backupSaveFile, error) {
				return platform.CreateBackupTemp(ctx, target)
			}, storage.DatabaseCopyCoverWorks)
	}
}

// Caller retains prepared admission until all releases and the outcome return.
// The same pipeline serves synchronous and managed saves; only the DB owner and
// the publication permission differ. No context values or App-wide mode switch.
func (a *App) runReservedBackupSave(ctx context.Context, id application.BackupExecutionID, destination string, createdAt time.Time, version string,
	createWork func(context.Context, string) (application.BackupDatabaseWork, error),
	createOutput func(context.Context, string) (backupSaveFile, error),
	loadDetails func(context.Context, string, []string) ([]storage.CopyCoverWork, error),
) (result backupSaveRunResult, released bool, err error) {
	database := func(ctx context.Context, use func(context.Context, io.ReaderAt, int64) error,
		create func(context.Context, string) (application.BackupDatabaseWork, error), finalize backupDatabaseFinalizer, report application.BackupProgress,
	) (backupDatabaseRunResult, error) {
		var r backupDatabaseRunResult
		var err error
		r, released, err = a.runReservedBackupDatabase(ctx, use, create, finalize, report)
		return r, err
	}
	result, err = a.runBackupSaveWithDatabase(ctx, destination, createdAt, version, createWork,
		func(ctx context.Context, target string) (backupSaveFile, error) {
			file, err := createOutput(ctx, target)
			if err != nil {
				return nil, err
			}
			return backupExecutionFile{backupSaveFile: file, owner: &a.backupRuns, id: id}, nil
		}, loadDetails, func(stage application.BackupStage) { a.backupRuns.reportStage(id, stage) }, database)
	return result, released, err
}

// Gate the real publication call, after preparation and DB cleanup. Cancel and
// BeginPublication share the execution lock; no I/O occurs under that lock.
type backupExecutionFile struct {
	backupSaveFile
	owner *backupRunState
	id    application.BackupExecutionID
}

func (f backupExecutionFile) PublishNoReplace(ctx context.Context) (platform.BackupPublication, error) {
	if !f.owner.beginPublication(f.id) {
		return platform.BackupPublication{State: platform.BackupPublishNotAttempted, TemporaryPath: f.Path()}, errors.Join(errBackupPublicationDenied, ctx.Err())
	}
	return f.backupSaveFile.PublishNoReplace(ctx)
}
