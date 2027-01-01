package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/desktop"
	"github.com/asam-masa/manga-update-manager/internal/manga"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

// App exposes the application boundary to the Wails frontend.
type App struct {
	mu                     sync.RWMutex
	ctx                    context.Context
	works                  *application.Works
	tags                   *application.TagReader
	library                *application.LibraryReader
	tagManagement          *application.TagManagementReader
	tagManager             *application.TagManager
	editor                 *application.WorkEditor
	deleter                *application.WorkDeleter
	display                *application.DisplaySettings
	opener                 *application.WorkOpener
	covers                 *application.CoverImporter
	coverReader            coverHTTPReader
	coverOperations        application.CoverOperations
	workOperations         application.WorkOperations
	operationGate          application.OperationGate
	coverProgress          application.CoverProgressState
	backupRuns             backupRunState
	fileSelections         desktop.FileSelectionGate
	chooseCover            func(context.Context) (string, error)
	chooseBackup           func(context.Context, string) (string, error) // Set before startup; nil uses the native save picker.
	coverSelectionFinished func(context.Context, int64, string)
	coverBusyNotice        func(context.Context)
	workBusyNotice         func(context.Context)
	deleteBusyNotice       func(context.Context)
	tagBusyNotice          func(context.Context)
	backupBusyNotice       func(context.Context)
	openURL                func(string) error
	store                  *storage.Store
	dataDirectory          func() (string, error)
	dataDirectoryPath      string
	stopped                bool
	startupFinished        chan struct{}
	startupFinishedOnce    sync.Once
	coverCleanupOnce       sync.Once
	coverCleanupPhase      atomic.Uint32 // 0: pending, 1: claimed, 2: cancelled before start
	coverCleanupTicket     *application.CoverOperation
	coverCleanupWarnings   []CoverWarningDTO

	restoreStoreCloseAttempted   bool
	restoreStoreCloseUnconfirmed bool
	retainedRestore              *application.RestoreArchiveResult
	retainedRestoreLock          io.Closer
	restoreSelection             *restoreArchiveChoice
	restoreSelectionErr          error
}

// NewApp creates the Wails application boundary.
func NewApp() *App {
	return &App{dataDirectory: platform.DataDirectory, openURL: platform.OpenURL, chooseCover: desktop.ChooseCover, coverSelectionFinished: desktop.EmitCoverSelectionFinished, coverBusyNotice: desktop.CoverBusyNotice, workBusyNotice: desktop.WorkBusyNotice, deleteBusyNotice: desktop.DeleteBusyNotice, tagBusyNotice: desktop.TagBusyNotice, backupBusyNotice: desktop.BackupBusyNotice, startupFinished: make(chan struct{})}
}

// Status confirms that the frontend can call the Go boundary.
func (a *App) Status() string {
	return "ready"
}

func (a *App) startup(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	defer a.startupFinishedOnce.Do(func() { close(a.startupFinished) })
	if a.stopped || a.store != nil {
		return
	}
	a.ctx = ctx
	directory, err := a.dataDirectory()
	if err != nil {
		log.Print("アプリデータ保存先を初期化できません")
		return
	}
	store, err := storage.Open(ctx, filepath.Join(directory, "manga.sqlite"))
	if err != nil {
		log.Print("作品データベースを初期化できません")
		return
	}
	a.store = store
	a.dataDirectoryPath = directory
	a.works = application.NewWorks(store, time.Now)
	a.tags = application.NewTagReader(store)
	a.library = application.NewLibraryReader(store)
	a.tagManagement = application.NewTagManagementReader(store)
	a.tagManager = application.NewTagManager(store)
	a.editor = application.NewWorkEditor(store, time.Now)
	a.display = application.NewDisplaySettings(store)
	a.opener = application.NewWorkOpener(store, a.openURL, time.Now)
	a.covers = application.NewCoverImporter(store, &a.coverOperations, directory, a.selectCoverFile, time.Now)
	a.deleter = application.NewWorkDeleter(store, a.covers)
	a.coverReader = application.NewCoverReader(store, &a.coverOperations, directory)
	a.coverCleanupTicket, err = a.coverOperations.BeginCleanup()
	if err != nil {
		a.coverCleanupWarnings = []CoverWarningDTO{{Code: "cover_cleanup_failed", Message: "画像整理を開始できませんでした。アプリを再起動して状態を確認してください。"}}
	}
}

func (a *App) shutdown(_ context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	// Wails starts OnStartup asynchronously. A queued callback must never
	// reopen storage after shutdown (and the production storage lock release).
	a.stopped = true
	a.backupRuns.close()
	a.coverCleanupPhase.CompareAndSwap(0, 2)
	a.startupFinishedOnce.Do(func() { close(a.startupFinished) })
	if a.coverCleanupTicket != nil {
		_ = a.coverCleanupTicket.End()
	}
	a.works = nil
	a.tags = nil
	a.library = nil
	a.tagManagement = nil
	a.tagManager = nil
	a.editor = nil
	a.deleter = nil
	a.display = nil
	a.opener = nil
	a.covers = nil
	a.coverReader = nil
	if a.store != nil && !a.restoreStoreCloseAttempted {
		if err := a.store.Close(); err != nil {
			log.Print("作品データベースを閉じられませんでした")
		}
		a.store = nil
	}
}

// The frontend calls this after an initial paint opportunity. Repeated calls join
// one execution and return copies of retained warnings, never retry deletion.
func (a *App) LoadCoverWarnings() ([]CoverWarningDTO, error) {
	// This wait must not delay close: shutdown can be its only release when the
	// startup callback has not run. Backup orchestration waits for startup too.
	<-a.startupFinished
	end, admissionErr := a.operationGate.BeginNormal()
	closing := errors.Is(admissionErr, application.ErrOperationsClosing)
	if admissionErr != nil && !closing {
		return nil, normalOperationError(admissionErr)
	}
	if end != nil {
		defer end()
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.covers == nil {
		return nil, unavailableError()
	}
	cleanup := func() {
		if !a.coverCleanupPhase.CompareAndSwap(0, 1) {
			return
		}
		if a.coverCleanupTicket == nil {
			return
		}
		// sync.Once owns this reserved non-client ID; an unexpected duplicate
		// must not block the actual cleanup or retire somebody else's record.
		progress, finish, _ := a.coverProgress.Begin("startup-cleanup", 0, "cleanup")
		defer finish()
		codes, err := a.covers.CleanupWithProgress(a.ctx, a.coverCleanupTicket, progress)
		for _, code := range codes {
			if code == "cover_cleanup_unverified" {
				a.coverCleanupWarnings = append(a.coverCleanupWarnings, CoverWarningDTO{Code: code, Message: "保存完了を確認できない画像の管理記録を保持しています。安全性を確認できない画像は削除していません。"})
			}
		}
		if err != nil {
			code, message := "cover_cleanup_failed", "画像整理を完了できませんでした。画像や管理記録が残っている場合があります。作品の画像設定は変更していません。"
			if errors.Is(err, storage.ErrDBStopped) {
				code, message = "database_stopped", "画像整理中にデータの安全性を確認できないため、新たな読み書きを停止しています。アプリを再起動して状態を確認してください。"
			} else if errors.Is(err, platform.ErrCoverRelease) || errors.Is(err, platform.ErrUnsafeCoverDirectory) || errors.Is(err, application.ErrCoverStopped) {
				code, message = "cover_unavailable", "画像整理を中断し、画像機能を停止しています。保存先を確認し、アプリを再起動して状態を確認してください。"
			}
			a.coverCleanupWarnings = append(a.coverCleanupWarnings, CoverWarningDTO{Code: code, Message: message})
		}
	}
	if closing {
		// Join any already running publication, but never start cleanup after
		// shutdown admission closed. Preserve late warning reads as observations.
		a.coverCleanupOnce.Do(func() {})
	} else {
		a.coverCleanupOnce.Do(cleanup)
	}
	result := make([]CoverWarningDTO, len(a.coverCleanupWarnings))
	copy(result, a.coverCleanupWarnings)
	return result, nil
}

// APIError is formatted as a structured Wails Promise rejection.
type APIError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *APIError) Error() string { return e.Message }

const apiErrorWirePrefix = "manga-update-manager:api-error:v1:"
const apiErrorWireLimit = 8192

func formatAPIError(err error) any {
	var apiError *APIError
	if !errors.As(err, &apiError) || apiError == nil {
		apiError = &APIError{Code: "internal_error", Message: "処理に失敗しました。アプリを再起動して再度お試しください。"}
	}
	// Wails wraps the formatted value with new Error(value). A string survives;
	// an object loses its fields through JavaScript's default string conversion.
	payload, marshalErr := json.Marshal(apiError)
	if marshalErr != nil || len(apiErrorWirePrefix)+len(payload) > apiErrorWireLimit {
		return apiErrorWirePrefix + `{"code":"internal_error","message":"処理に失敗しました。アプリを再起動して再度お試しください。"}`
	}
	return apiErrorWirePrefix + string(payload)
}

func workAPIError(err error) error {
	if errors.Is(err, storage.ErrDBStopped) {
		if errors.Is(err, application.ErrAccessSave) {
			return &APIError{Code: "access_save_failed", Message: "ページを開きましたが、最終アクセス日時の保存を確認できません。データの安全性を確認できないため、新たな読み書きを停止しています。アプリを再起動して状態を確認してください。"}
		}
		return databaseStoppedError()
	}
	for _, entry := range []struct {
		err           error
		code, message string
	}{
		{application.ErrAccessSave, "access_save_failed", "ページを開きましたが、最終アクセス日時を保存できませんでした。保存先を確認してください。"},
		{manga.ErrWorkNotFound, "work_not_found", "作品が見つかりません。一覧を再読み込みしてください。"},
		{application.ErrBrowserOpen, "browser_open_failed", "ページを開けませんでした。既定ブラウザーの設定を確認して再度お試しください。"},
		{application.ErrOpenInProgress, "work_open_in_progress", "この作品を開いています。処理が終わるまでお待ちください。"},
	} {
		if errors.Is(err, entry.err) {
			return &APIError{Code: entry.code, Message: entry.message}
		}
	}
	if errors.Is(err, manga.ErrDuplicateURL) {
		return &APIError{Code: "duplicate_url", Message: manga.ErrDuplicateURL.Error()}
	}
	for _, validation := range []error{manga.ErrURLRequired, manga.ErrURLScheme, manga.ErrTitleRequired, manga.ErrThumbnailPathInvalid, manga.ErrTimestampInvalid} {
		if errors.Is(err, validation) {
			return &APIError{Code: "invalid_input", Message: validation.Error()}
		}
	}
	return &APIError{Code: "storage_error", Message: "作品データを読み書きできません。保存先の空き容量とアクセス権限を確認し、アプリを再起動してください。"}
}

func databaseStoppedError() error {
	return &APIError{Code: "database_stopped", Message: "データの安全性を確認できないため、新たな読み書きを停止しています。アプリを再起動して状態を確認してください。表示中の一覧は最新とは限りません。"}
}

func unavailableError() error {
	return &APIError{Code: "database_unavailable", Message: "作品データを利用できません。アプリデータ保存先の空き容量とアクセス権限を確認し、アプリを再起動してください。"}
}

type CreateWorkInput struct {
	URL           string `json:"url"`
	Title         string `json:"title"`
	SiteName      string `json:"siteName"`
	ThumbnailPath string `json:"thumbnailPath"`
	Notes         string `json:"notes"`
}

type WorkDTO struct {
	ID             int64   `json:"id"`
	URL            string  `json:"url"`
	Title          string  `json:"title"`
	SiteName       string  `json:"siteName"`
	ThumbnailPath  string  `json:"thumbnailPath"`
	Notes          string  `json:"notes"`
	CreatedAt      string  `json:"createdAt"`
	UpdatedAt      string  `json:"updatedAt"`
	LastAccessedAt *string `json:"lastAccessedAt"`
	ScheduledDate  *string `json:"scheduledDate"`
}

func workDTO(work manga.Work) WorkDTO {
	var accessed *string
	var scheduled *string
	if work.ScheduledDate != "" {
		value := string(work.ScheduledDate)
		scheduled = &value
	}
	if work.LastAccessedAt != nil {
		value := platform.InJapan(*work.LastAccessedAt).Format(time.RFC3339Nano)
		accessed = &value
	}
	return WorkDTO{
		ID: work.ID, URL: work.URL, Title: work.Title, SiteName: work.SiteName,
		ThumbnailPath: work.ThumbnailPath, Notes: work.Notes,
		CreatedAt:      platform.InJapan(work.CreatedAt).Format(time.RFC3339Nano),
		UpdatedAt:      platform.InJapan(work.UpdatedAt).Format(time.RFC3339Nano),
		LastAccessedAt: accessed,
		ScheduledDate:  scheduled,
	}
}

func (a *App) OpenWork(id int64) (WorkDTO, error) {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return WorkDTO{}, err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.opener == nil {
		return WorkDTO{}, unavailableError()
	}
	end, err := a.workOperations.Begin(id)
	if err != nil {
		if errors.Is(err, application.ErrWorkClosing) {
			return WorkDTO{}, unavailableError()
		}
		return WorkDTO{}, workAPIError(application.ErrOpenInProgress)
	}
	defer end()
	work, err := a.opener.OpenWork(a.ctx, id)
	if err != nil {
		a.coverOperations.ObserveError(err)
		return WorkDTO{}, workAPIError(err)
	}
	return workDTO(work), nil
}

func (a *App) CreateWork(input CreateWorkInput) (WorkDTO, error) {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return WorkDTO{}, err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.works == nil {
		return WorkDTO{}, unavailableError()
	}
	// Registration can supply a thumbnail reference too; it must not race
	// managed-image reference changes or future unreferenced-file cleanup.
	unlock, err := a.coverOperations.LockReferences(a.ctx)
	if err != nil {
		return WorkDTO{}, workAPIError(err)
	}
	defer unlock()
	work, err := a.works.CreateWork(a.ctx, manga.NewWorkInput{URL: input.URL, Title: input.Title, SiteName: input.SiteName, ThumbnailPath: input.ThumbnailPath, Notes: input.Notes})
	if err != nil {
		a.coverOperations.ObserveError(err)
		return WorkDTO{}, workAPIError(err)
	}
	return workDTO(work), nil
}

func (a *App) ListWorks() ([]WorkDTO, error) {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return nil, err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.works == nil {
		return nil, unavailableError()
	}
	works, err := a.works.ListWorks(a.ctx)
	if err != nil {
		a.coverOperations.ObserveError(err)
		return nil, workAPIError(err)
	}
	result := make([]WorkDTO, 0, len(works))
	for _, work := range works {
		result = append(result, workDTO(work))
	}
	return result, nil
}
