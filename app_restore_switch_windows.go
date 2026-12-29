package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

// withRestoreSwitch requires the process's storage lock. The callback owns
// any prepared objects and runs only after the live store is closed.
func (a *App) withRestoreSwitch(ctx context.Context, switchDatabase func(context.Context, string) error) error {
	return a.withRestoreSwitchUsing(ctx, switchDatabase, (*storage.Store).Close)
}

func (a *App) withRestoreSwitchUsing(ctx context.Context, switchDatabase func(context.Context, string) error, closeStore func(*storage.Store) error) error {
	if switchDatabase == nil {
		return errors.New("missing restore switch operation")
	}
	return a.withRestoreReservation(ctx, closeStore, func(directory string, closeLive func() error) (bool, error) {
		if err := closeLive(); err != nil {
			return true, err
		}
		return true, errors.Join(switchDatabase(ctx, directory), ctx.Err())
	})
}

func (a *App) restoreFromArchive(ctx context.Context, source string) error {
	return a.withRestoreReservation(ctx, (*storage.Store).Close, func(directory string, closeLive func() error) (bool, error) {
		result, err := application.RestoreFromArchive(ctx, source, directory, closeLive)
		return a.finishRestoreArchive(result, err)
	})
}

var errRestoreSelectionExpired = errors.New("restore selection expired")

func (a *App) startSelectedRestore(ctx context.Context, id string) error {
	return a.withRestoreReservation(ctx, (*storage.Store).Close, func(directory string, closeLive func() error) (bool, error) {
		a.mu.Lock()
		choice := a.restoreSelection
		if choice == nil || choice.id != id {
			a.mu.Unlock()
			return true, errRestoreSelectionExpired
		}
		a.restoreSelection = nil
		a.mu.Unlock()
		result, err := application.RestoreSelectedArchive(ctx, choice.path, directory, choice.observation, closeLive)
		return a.finishRestoreArchive(result, err)
	})
}

func (a *App) finishRestoreArchive(result application.RestoreArchiveResult, err error) (bool, error) {
	if result.RequiresRestart() {
		a.mu.Lock()
		a.retainedRestore = &result
		a.mu.Unlock()
		return false, err
	}
	return true, err
}

func (a *App) withRestoreReservation(ctx context.Context, closeStore func(*storage.Store) error,
	run func(directory string, closeLive func() error) (bool, error)) error {
	// Backup and restore both require close exclusion, startup cleanup and a
	// drain of normal operations. They must share the same admission gate.
	op, _, err := a.beginBackup(ctx)
	if err != nil {
		return err
	}
	resume := true
	defer func() { op.EndWithResume(resume) }()
	a.mu.Lock()
	if err := ctx.Err(); err != nil {
		a.mu.Unlock()
		return err
	}
	if a.stopped || a.store == nil || a.dataDirectoryPath == "" {
		a.mu.Unlock()
		return unavailableError()
	}
	store, directory := a.store, a.dataDirectoryPath
	a.mu.Unlock()
	attempted := false
	resume = false
	canResume, err := run(directory, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if attempted {
			return errors.New("live restore store close already attempted")
		}
		attempted = true
		a.mu.Lock()
		a.stopped = true
		a.restoreStoreCloseAttempted = true
		a.mu.Unlock()
		if err := closeStore(store); err != nil {
			a.mu.Lock()
			a.restoreStoreCloseUnconfirmed = true
			a.mu.Unlock()
			return errors.Join(fmt.Errorf("close live store for restore: %w", err), ctx.Err())
		}
		return ctx.Err()
	})
	resume = canResume && !attempted
	return err
}
