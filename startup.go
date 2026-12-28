package main

import (
	"context"
	"errors"
	"io"
	"log"

	"github.com/asam-masa/manga-update-manager/internal/platform"
)

// runApplication gates every production DB/file operation before Wails starts.
// App's stopped state rejects delayed Wails startup callbacks after shutdown.
func runApplication(app *App, acquire func(string) (io.Closer, error), recoverRestore func(context.Context, string) error, run func(*App) error) error {
	directory, err := app.dataDirectory()
	if err != nil {
		return err
	}
	lock, err := acquire(directory)
	if err != nil {
		return err
	}
	var heldLock io.Closer
	defer func() {
		// Wails also invokes shutdown. Repeat it safely on early run failures,
		// and keep the storage lock until the connection has been closed.
		app.shutdown(context.Background())
		if heldLock == nil {
			app.mu.Lock()
			if app.retainedRestore != nil || app.restoreStoreCloseUnconfirmed || app.restoreSelectionErr != nil {
				app.retainedRestoreLock = lock
				heldLock = lock
			}
			app.mu.Unlock()
		}
		if heldLock == nil {
			if err := lock.Close(); err != nil {
				log.Print("保存先の排他を解放できませんでした。アプリ終了時に解放されます。")
			}
		}
	}()
	if err := recoverRestore(context.Background(), directory); err != nil {
		var release interface{ RestoreReleaseUnconfirmed() bool }
		if errors.As(err, &release) && release.RestoreReleaseUnconfirmed() {
			heldLock = lock
		}
		return &startupRestoreError{cause: err, heldLock: heldLock}
	}
	// Resolve once so the lock and database always use the same directory.
	app.dataDirectory = func() (string, error) { return directory, nil }
	return run(app)
}

type startupRestoreError struct {
	cause    error
	heldLock io.Closer
}

func (e *startupRestoreError) Error() string { return "restore recovery stopped startup" }
func (e *startupRestoreError) Unwrap() error { return e.cause }

func startupErrorMessage(err error) string {
	var recoveryErr *startupRestoreError
	if errors.As(err, &recoveryErr) {
		if errors.Is(err, platform.ErrUnsafeBackupDirectory) || errors.Is(err, platform.ErrUnsafeCoverDirectory) {
			return "保存先を安全に確認できなかったため、起動を停止しました。保存先とその親が、リンクを経由しないローカルNTFS上にあることをご確認ください。"
		}
		return "復元記録の確認または復旧を完了できなかったため、起動を停止しました。復元記録とデータを移動・削除せず、保存先の状態をご確認ください。"
	}
	if errors.Is(err, platform.ErrStorageInUse) {
		return "既に起動しています。開いているアプリをご利用ください。"
	}
	return "安全に起動できませんでした。保存先の空き容量とアクセス権限を確認し、アプリを終了して再度お試しください。"
}
