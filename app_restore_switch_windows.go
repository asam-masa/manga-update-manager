package main

import (
	"context"
	"errors"
	"fmt"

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
	a.stopped = true
	a.restoreStoreCloseAttempted = true
	resume = false
	a.mu.Unlock()
	if err := closeStore(store); err != nil {
		return errors.Join(fmt.Errorf("close live store for restore: %w", err), ctx.Err())
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(switchDatabase(ctx, directory), ctx.Err())
}
