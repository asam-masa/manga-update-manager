package main

import (
	"context"
	"errors"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

type RestoreSelectionDTO struct {
	Cancelled bool   `json:"cancelled"`
	ID        string `json:"id"`
	FileName  string `json:"fileName"`
	CreatedAt string `json:"createdAt"`
	Included  int    `json:"included"`
	Omitted   int    `json:"omitted"`
}

type RestoreStartDTO struct {
	Status string `json:"status"`
}

func (a *App) restoreAPIContext() context.Context {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.ctx
}

// SelectRestoreArchive opens the native ZIP picker without starting restoration.
func (a *App) SelectRestoreArchive() (RestoreSelectionDTO, error) {
	ctx := a.restoreAPIContext()
	if ctx == nil {
		return RestoreSelectionDTO{}, unavailableError()
	}
	preview, err := a.selectRestoreArchive(ctx)
	if err != nil {
		if application.RestoreArchiveReleaseUnconfirmed(err) || errors.Is(err, application.ErrOperationsStopped) {
			return RestoreSelectionDTO{}, &APIError{Code: "restore_restart_required", Message: "復元の準備を続けられません。アプリを終了して再起動してください。"}
		}
		return RestoreSelectionDTO{}, &APIError{Code: "restore_selection_failed", Message: "復元するバックアップを選択できませんでした。現在の操作を確認して、もう一度お試しください。"}
	}
	return RestoreSelectionDTO{
		Cancelled: preview.ID == "", ID: preview.ID, FileName: preview.FileName,
		CreatedAt: preview.CreatedAt, Included: preview.Included, Omitted: preview.Omitted,
	}, nil
}

// CancelRestoreSelection invalidates only the specified confirmation.
func (a *App) CancelRestoreSelection(id string) bool {
	return a.cancelRestoreSelection(id)
}

// StartRestore is invoked after the frontend's explicit replacement confirmation.
// The only input it accepts is the App-issued selection ID.
func (a *App) StartRestore(id string) RestoreStartDTO {
	ctx := a.restoreAPIContext()
	if ctx == nil || id == "" {
		return RestoreStartDTO{Status: "rejected"}
	}
	err := a.startSelectedRestore(ctx, id)
	if err == nil {
		return RestoreStartDTO{Status: "completed"}
	}
	switch {
	case errors.Is(err, errRestoreSelectionExpired), errors.Is(err, application.ErrBackupBusy),
		errors.Is(err, application.ErrOperationsClosing):
		return RestoreStartDTO{Status: "rejected"}
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.restoreStoreCloseAttempted || a.retainedRestore != nil || a.restoreSelectionErr != nil ||
		errors.Is(err, application.ErrOperationsStopped) || errors.Is(err, storage.ErrDBStopped) ||
		errors.Is(err, application.ErrCoverStopped) || errors.Is(err, errBackupCleanupUnverified) {
		return RestoreStartDTO{Status: "restart_required"}
	}
	if errors.Is(err, application.ErrRestoreSelectionChanged) {
		return RestoreStartDTO{Status: "selection_changed"}
	}
	return RestoreStartDTO{Status: "stopped"}
}
