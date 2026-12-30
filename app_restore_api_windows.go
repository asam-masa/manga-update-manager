package main

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/storage"
	"github.com/wailsapp/wails/v2/pkg/runtime"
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

type restoreArchiveChoice struct {
	id          string
	path        string
	observation application.RestoreArchiveSelection
}

type restoreSelectionPreview struct {
	ID, FileName, CreatedAt string
	Included, Omitted       int
}

// selectRestoreArchive returns a zero preview on selection cancellation.
func (a *App) selectRestoreArchive(ctx context.Context) (restoreSelectionPreview, error) {
	return a.selectRestoreArchiveUsing(ctx, chooseRestoreArchive, application.InspectRestoreArchive)
}

func chooseRestoreArchive(ctx context.Context) (string, error) {
	return runtime.OpenFileDialog(ctx, runtime.OpenDialogOptions{
		Title:   "復元するバックアップを選択",
		Filters: []runtime.FileFilter{{DisplayName: "バックアップZIP", Pattern: "*.zip"}},
	})
}

func (a *App) selectRestoreArchiveUsing(ctx context.Context, choose func(context.Context) (string, error),
	inspect func(context.Context, string) (application.RestoreArchiveSelection, error)) (restoreSelectionPreview, error) {
	var preview restoreSelectionPreview
	op, err := a.operationGate.ReserveBackup(ctx)
	if err != nil {
		return preview, err
	}
	resume := true
	defer func() { op.EndWithResume(resume) }()
	a.mu.Lock()
	ready := !a.stopped && a.store != nil
	a.restoreSelection = nil
	a.mu.Unlock()
	if !ready {
		return preview, unavailableError()
	}
	path, err := a.fileSelections.choose(ctx, choose)
	if err = errors.Join(err, ctx.Err()); err != nil || path == "" {
		return preview, err
	}
	observation, err := inspect(ctx, path)
	if application.RestoreArchiveReleaseUnconfirmed(err) {
		a.mu.Lock()
		a.restoreSelectionErr = err
		a.mu.Unlock()
		resume = false
	}
	if err = errors.Join(err, ctx.Err()); err != nil {
		return preview, err
	}
	choice := &restoreArchiveChoice{id: rand.Text(), path: path, observation: observation}
	m := choice.observation.Manifest
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return preview, err
	}
	a.restoreSelection = choice
	return restoreSelectionPreview{choice.id, filepath.Base(choice.path), m.CreatedAt, len(m.Images), len(m.OmittedImages)}, nil
}

// cancelRestoreSelection only clears the selection the caller observed.
func (a *App) cancelRestoreSelection(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.restoreSelection == nil || a.restoreSelection.id != id {
		return false
	}
	a.restoreSelection = nil
	return true
}
