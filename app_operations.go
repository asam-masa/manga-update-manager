package main

import (
	"context"
	"errors"

	"github.com/asam-masa/manga-update-manager/internal/application"
)

// Admit before App/work/reference locks, and defer this release first so it
// runs after all existing defers. This gate does not grant DB/image permission.
func (a *App) beginNormalOperation() (func(), error) {
	end, err := a.operationGate.BeginNormal()
	return end, normalOperationError(err)
}

func normalOperationError(err error) error {
	if errors.Is(err, application.ErrOperationsStopped) {
		return databaseStoppedError()
	}
	if errors.Is(err, application.ErrOperationsPaused) {
		return &APIError{Code: "backup_in_progress", Message: "バックアップの開始待ちまたは処理中です。完了または取消の結果を確認してから、もう一度操作してください。"}
	}
	if err != nil {
		return unavailableError()
	}
	return nil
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
