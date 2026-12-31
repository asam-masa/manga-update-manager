package main

import (
	"context"
	"errors"
	"net/http"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/desktop"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
	"github.com/asam-masa/manga-update-manager/internal/thumbnail"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

type CoverWarningDTO struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}
type SelectWorkCoverResult struct {
	Cancelled bool              `json:"cancelled"`
	Work      *WorkDTO          `json:"work"`
	Warnings  []CoverWarningDTO `json:"warnings"`
}

type RemoveWorkCoverResult struct {
	Work     WorkDTO           `json:"work"`
	Warnings []CoverWarningDTO `json:"warnings"`
}

type CoverProgressDTO struct {
	OperationID         string `json:"operationID"`
	WorkID              int64  `json:"workID"`
	Kind                string `json:"kind"`
	Stage               string `json:"stage"`
	Timed               bool   `json:"timed"`
	ElapsedMilliseconds int64  `json:"elapsedMilliseconds"`
}

// LoadCoverProgress copies observations only. Absence is not a completion result.
// It intentionally does not acquire App.mu or consult a DB/image operation.
func (a *App) LoadCoverProgress() []CoverProgressDTO {
	observations := a.coverProgress.Snapshot()
	result := make([]CoverProgressDTO, len(observations))
	for i, observation := range observations {
		result[i] = CoverProgressDTO(observation)
	}
	return result
}

// Preserve the existing image API's closing code. Backup pauses use the same
// common transport as the other APIs; they are not image safety stops.
func (a *App) beginCoverOperation() (func(), error) {
	end, err := a.beginNormalOperation()
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == "database_unavailable" {
		return nil, coverAPIError(application.ErrCoverClosing)
	}
	return end, err
}

func (a *App) RemoveWorkCover(workID int64) (RemoveWorkCoverResult, error) {
	end, err := a.beginCoverOperation()
	if err != nil {
		return RemoveWorkCoverResult{}, err
	}
	defer end()
	return a.removeWorkCover(workID, nil)
}

func (a *App) RemoveWorkCoverWithOperation(workID int64, operationID string) (RemoveWorkCoverResult, error) {
	end, err := a.beginCoverOperation()
	if err != nil {
		return RemoveWorkCoverResult{}, err
	}
	defer end()
	if !validCoverOperationID(operationID) {
		return RemoveWorkCoverResult{}, invalidCoverOperationID()
	}
	progress, finish, ok := a.coverProgress.Begin(operationID, workID, "remove")
	if !ok {
		return RemoveWorkCoverResult{}, coverAPIError(application.ErrCoverBusy)
	}
	defer finish()
	return a.removeWorkCover(workID, progress)
}

// The public caller retains one normal ticket through this call and any
// progress-record release; do not acquire another ticket in this shared worker.
func (a *App) removeWorkCover(workID int64, progress application.CoverProgress) (RemoveWorkCoverResult, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.covers == nil {
		return RemoveWorkCoverResult{}, unavailableError()
	}
	end, err := a.workOperations.Begin(workID)
	if err != nil {
		return RemoveWorkCoverResult{}, workAdmissionCoverError(err)
	}
	defer end()
	result, err := a.covers.RemoveWithProgress(a.ctx, workID, progress)
	if err != nil {
		apiErr := coverAPIError(err)
		if converted, ok := apiErr.(*APIError); ok && converted.Code == "cover_import_failed" {
			apiErr = &APIError{Code: "cover_remove_failed", Message: "画像を解除できませんでした。保存先を確認してから再度操作してください。"}
		}
		return RemoveWorkCoverResult{}, apiErr
	}
	return RemoveWorkCoverResult{Work: workDTO(*result.Work), Warnings: coverWarnings(result.Warnings, "画像を解除しましたが、")}, nil
}

func chooseCover(ctx context.Context) (string, error) {
	return runtime.OpenFileDialog(ctx, runtime.OpenDialogOptions{Title: "作品の画像を選択", Filters: []runtime.FileFilter{{DisplayName: "画像（JPEG・PNG・WebP）", Pattern: "*.jpg;*.jpeg;*.png;*.webp"}}})
}

func (a *App) SelectWorkCover(workID int64) (SelectWorkCoverResult, error) {
	end, err := a.beginCoverOperation()
	if err != nil {
		return SelectWorkCoverResult{}, err
	}
	defer end()
	return a.selectWorkCover(workID, nil)
}

// SelectWorkCoverWithOperation keeps source paths inside Go. The opaque ID is
// only for correlating notifications; it grants no authority over an operation.
func (a *App) SelectWorkCoverWithOperation(workID int64, operationID string) (SelectWorkCoverResult, error) {
	end, err := a.beginCoverOperation()
	if err != nil {
		return SelectWorkCoverResult{}, err
	}
	defer end()
	if !validCoverOperationID(operationID) {
		return SelectWorkCoverResult{}, invalidCoverOperationID()
	}
	progress, finish, ok := a.coverProgress.Begin(operationID, workID, "select")
	if !ok {
		return SelectWorkCoverResult{}, coverAPIError(application.ErrCoverBusy)
	}
	defer finish()
	return a.selectWorkCoverWithProgress(workID, func() { a.coverSelectionFinished(a.ctx, workID, operationID) }, progress)
}

func validCoverOperationID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func invalidCoverOperationID() error {
	return &APIError{Code: "invalid_input", Message: "画像操作を開始できませんでした。画面を再読み込みして再度操作してください。"}
}

func emitCoverSelectionFinished(ctx context.Context, workID int64, operationID string) {
	runtime.EventsEmit(ctx, "cover-selection-finished", struct {
		WorkID      int64  `json:"workID"`
		OperationID string `json:"operationID"`
	}{workID, operationID})
}

func (a *App) selectWorkCover(workID int64, selectionDone func()) (SelectWorkCoverResult, error) {
	return a.selectWorkCoverWithProgress(workID, selectionDone, nil)
}

func (a *App) selectWorkCoverWithProgress(workID int64, selectionDone func(), progress application.CoverProgress) (SelectWorkCoverResult, error) {
	// The public caller owns normal admission, including selection notifications
	// and progress release after this shared worker returns.
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.covers == nil {
		return SelectWorkCoverResult{}, unavailableError()
	}
	end, err := a.workOperations.Begin(workID)
	if err != nil {
		return SelectWorkCoverResult{}, workAdmissionCoverError(err)
	}
	defer end()
	result, err := a.covers.SelectWithProgress(a.ctx, workID, selectionDone, progress)
	if err != nil {
		return SelectWorkCoverResult{}, coverAPIError(err)
	}
	dto := SelectWorkCoverResult{Cancelled: result.Cancelled, Warnings: make([]CoverWarningDTO, 0, len(result.Warnings))}
	if result.Work != nil {
		work := workDTO(*result.Work)
		dto.Work = &work
	}
	dto.Warnings = coverWarnings(result.Warnings, "画像を設定しましたが、")
	return dto, nil
}

func workAdmissionCoverError(err error) error {
	if errors.Is(err, application.ErrWorkClosing) {
		return coverAPIError(application.ErrCoverClosing)
	}
	return coverAPIError(application.ErrCoverBusy)
}

func coverWarnings(codes []string, prefix string) []CoverWarningDTO {
	warnings := make([]CoverWarningDTO, 0, len(codes))
	for _, code := range codes {
		message := prefix + "旧画像の後処理を確認できませんでした。確定済みの設定は維持しています。旧画像や管理記録が残っている場合があります。"
		if code == "cover_unavailable_after_commit" {
			message = prefix + "画像機能を停止しています。アプリを再起動して状態を確認してください。"
		}
		if code == "cover_release_unconfirmed" {
			message = prefix + "資源の解放を確認できないため画像機能を停止しています。アプリを再起動して状態を確認してください。"
		}
		if code == "database_stopped_after_commit" {
			message = prefix + "後始末を確認できないため新たな読み書きを停止しています。アプリを再起動して状態を確認してください。"
		}
		warnings = append(warnings, CoverWarningDTO{Code: code, Message: message})
	}
	return warnings
}

func coverAPIError(err error) error {
	if errors.Is(err, desktop.ErrFileSelectionBusy) {
		return &APIError{Code: "file_selection_busy", Message: "別の選択画面を閉じてから、もう一度操作してください。"}
	}
	if errors.Is(err, storage.ErrWorkCoverOutcomeUnknown) {
		return &APIError{Code: "cover_outcome_unknown", Message: "画像の変更結果を確認できませんでした。画像は削除せず保持しています。アプリを再起動して状態を確認してください。"}
	}
	if errors.Is(err, storage.ErrDBStopped) {
		return databaseStoppedError()
	}
	if errors.Is(err, application.ErrCoverBusy) {
		return &APIError{Code: "cover_busy", Message: "画像の選択または処理中です。完了後に再度操作してください。"}
	}
	if errors.Is(err, application.ErrCoverStopped) || errors.Is(err, application.ErrCoverClosing) || errors.Is(err, platform.ErrCoverRelease) || errors.Is(err, platform.ErrUnsafeCoverDirectory) {
		return &APIError{Code: "cover_unavailable", Message: "画像機能を利用できません。保存先を確認し、アプリを再起動して状態を確認してください。"}
	}
	for _, inputErr := range []error{thumbnail.ErrTooLarge, thumbnail.ErrDimensions, thumbnail.ErrUnsupported, thumbnail.ErrAnimation, thumbnail.ErrInvalid, thumbnail.ErrOrientation} {
		if errors.Is(err, inputErr) {
			return &APIError{Code: "invalid_cover", Message: inputErr.Error()}
		}
	}
	if errors.Is(err, application.ErrCoverOperationInvalid) {
		return &APIError{Code: "invalid_input", Message: "作品IDを確認してください。"}
	}
	if errors.Is(err, storage.ErrWorkNotFound) {
		return workAPIError(err)
	}
	return &APIError{Code: "cover_import_failed", Message: "画像を取り込めませんでした。未完了の画像や管理記録が残っている場合があります。保存先を確認してください。"}
}

func (a *App) beforeClose(ctx context.Context) bool {
	a.mu.RLock()
	// No cleanup has begun yet: closing can discard the pending startup ticket.
	// Once claimed, normal close must not cancel or wait out the running cleanup.
	var done <-chan struct{}
	normalDone, err := a.operationGate.RequestClose(func() error {
		if a.backupRuns.busy() {
			return application.ErrBackupBusy
		}
		var closeErr error
		done, closeErr = a.workOperations.RequestClose(func() (<-chan struct{}, error) {
			if a.coverCleanupTicket != nil && a.coverCleanupPhase.CompareAndSwap(0, 2) {
				_ = a.coverCleanupTicket.End()
			}
			return a.coverOperations.RequestClose()
		})
		return closeErr
	})
	a.mu.RUnlock()
	if err != nil {
		if errors.Is(err, application.ErrOperationsClosing) {
			return true // The first close decision owns both drain waits.
		} else if errors.Is(err, application.ErrBackupBusy) {
			// Do not stack a message dialog over a native file picker. Reserve
			// the same gate through the notice, so a picker cannot race it open.
			_, _ = a.fileSelections.Choose(ctx, func(ctx context.Context) (string, error) {
				a.backupBusyNotice(ctx)
				return "", nil
			})
		} else if errors.Is(err, application.ErrWorkDeleting) {
			a.deleteBusyNotice(ctx)
		} else if errors.Is(err, application.ErrTagBusy) {
			a.tagBusyNotice(ctx)
		} else if errors.Is(err, application.ErrWorkBusy) {
			a.workBusyNotice(ctx)
		} else {
			a.coverBusyNotice(ctx)
		}
		return true
	}
	<-normalDone
	<-done
	return false
}

func backupBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "バックアップの操作中です", Message: "保存先を選択中の場合は、選択画面を閉じてから終了してください。開始待ち・処理中の場合は、保存または取消の結果を確認してから、もう一度閉じてください。"})
}

func workBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "作品情報を保存中です", Message: "作品情報の保存中は終了できません。処理結果を確認してから、もう一度閉じてください。"})
}

func tagBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "タグを変更中です", Message: "タグの名前変更・削除中は終了できません。処理結果を確認してから、もう一度閉じてください。"})
}

func deleteBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "作品を削除中です", Message: "作品の削除・画像の後処理中は終了できません。処理結果を確認してから、もう一度閉じてください。"})
}

func coverBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "画像を処理中です", Message: "画像の処理中は終了できません。処理結果を確認してから、もう一度閉じてください。"})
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

func (a *App) selectCoverFile(ctx context.Context) (string, error) {
	return a.fileSelections.Choose(ctx, a.chooseCover)
}

type coverHTTPReader interface {
	Read(context.Context, int64) ([]byte, error)
}

// Admission and the App lock protect the buffered read and release, not sending.
func (a *App) readHTTPCover(ctx context.Context, id int64) ([]byte, error) {
	select {
	case <-a.startupFinished:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	// Do not count the startup wait: closing must be able to reach shutdown,
	// which also releases this wait if the startup callback never ran.
	end, err := a.operationGate.BeginNormal()
	if err != nil {
		return nil, err
	}
	defer end()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.coverReader == nil || a.stopped {
		return nil, application.ErrCoverStopped
	}
	return a.coverReader.Read(ctx, id)
}

func (a *App) coverMiddleware(next http.Handler) http.Handler {
	return desktop.CoverMiddleware(next, a.readHTTPCover)
}
