package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func TestAppRestoreUnconfirmedCloseKeepsStorageLock(t *testing.T) {
	dir := backupAppRoot(t)
	a := NewApp()
	a.dataDirectory = func() (string, error) { return dir, nil }
	closedLock := false
	fault := errors.New("synthetic unconfirmed store close")
	err := runApplication(a, func(string) (io.Closer, error) {
		return closeFunc(func() error { closedLock = true; return nil }), nil
	}, noStartupRecovery, func(a *App) error {
		a.startup(t.Context())
		err := a.withRestoreSwitchUsing(t.Context(), func(context.Context, string) error {
			t.Error("cutover called after close failure")
			return nil
		}, func(store *storage.Store) error {
			return errors.Join(store.Close(), fault)
		})
		if _, gateErr := a.operationGate.BeginNormal(); !errors.Is(gateErr, application.ErrOperationsStopped) {
			t.Errorf("normal operations admitted: %v", gateErr)
		}
		return err
	})
	if !errors.Is(err, fault) || closedLock || a.retainedRestoreLock == nil {
		t.Fatalf("unconfirmed close: err=%v, lock closed=%v", err, closedLock)
	}
}

func TestAppRestoreInvalidArchiveKeepsLiveStore(t *testing.T) {
	dir := backupAppRoot(t)
	a := testApp(t, dir)
	path := filepath.Join(dir, "invalid.zip")
	if err := os.WriteFile(path, []byte("invalid ZIP"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := a.restoreFromArchive(t.Context(), path); !errors.Is(err, application.ErrRestorePrepare) {
		t.Fatalf("invalid archive: %v", err)
	}
	if a.restoreStoreCloseAttempted || a.retainedRestore != nil || a.store.CheckAdmission() != nil {
		t.Fatal("invalid archive stopped or released the live store")
	}
	end, err := a.operationGate.BeginNormal()
	if err != nil {
		t.Fatal(err)
	}
	end()
}

func TestAppRestoreSwitchDrainsAndStopsAdmission(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		name := "after store close"
		if cancelled {
			name = "cancel before store close"
		}
		t.Run(name, func(t *testing.T) {
			directory := t.TempDir()
			a := testApp(t, directory)
			a.backupBusyNotice = func(context.Context) {}
			if _, err := a.LoadCoverWarnings(); err != nil {
				t.Fatal(err)
			}
			endNormal, err := a.operationGate.BeginNormal()
			if err != nil {
				t.Fatal(err)
			}
			defer endNormal()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			reached := make(chan string, 1)
			proceed := make(chan struct{})
			defer close(proceed)
			result := make(chan error, 1)
			fault := errors.New("synthetic switch failure")
			go func() {
				result <- a.withRestoreSwitch(ctx, func(ctx context.Context, loc string) error {
					reached <- loc
					select {
					case <-proceed:
					case <-ctx.Done():
					}
					return fault
				})
			}()
			waitAppGate(t, a, application.ErrOperationsPaused)
			if err := a.store.CheckAdmission(); err != nil {
				t.Fatalf("store closed before the normal operation ended: %v", err)
			}
			if !a.beforeClose(ctx) {
				t.Fatal("close accepted during the restore reservation")
			}
			if op, _, err := a.beginBackup(ctx); !errors.Is(err, application.ErrBackupBusy) || op != nil {
				t.Fatalf("backup entered during the restore reservation: %v", err)
			}
			if cancelled {
				cancel()
				if err := <-result; !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				end, err := a.operationGate.BeginNormal()
				if err != nil {
					t.Fatal(err)
				}
				end()
				if err := a.store.CheckAdmission(); err != nil {
					t.Fatal(err)
				}
				return
			}
			endNormal()
			select {
			case got := <-reached:
				if got != directory || !errors.Is(a.store.CheckAdmission(), storage.ErrDBStopped) {
					t.Fatalf("switch started with wrong directory or live store: %q", got)
				}
			case err := <-result:
				t.Fatalf("restore switch callback not reached: %v", err)
			}
			cancel()
			if err := <-result; !errors.Is(err, fault) {
				t.Fatal(err)
			}
			if _, err := a.operationGate.BeginNormal(); !errors.Is(err, application.ErrOperationsStopped) {
				t.Fatalf("normal admission resumed: %v", err)
			}
			if a.beforeClose(t.Context()) {
				t.Fatal("close remained blocked after the restore reservation ended")
			}
		})
	}
}

func TestAppRestoreSwitchStopsAfterCloseAttempt(t *testing.T) {
	for _, failClose := range []bool{false, true} {
		name := "successful switch"
		if failClose {
			name = "unconfirmed store close"
		}
		t.Run(name, func(t *testing.T) {
			a := testApp(t, t.TempDir())
			fault := errors.New("synthetic store close failure")
			var called bool
			err := a.withRestoreSwitchUsing(t.Context(), func(context.Context, string) error {
				called = true
				return nil
			}, func(store *storage.Store) error {
				// Close the isolated fixture, then model an unconfirmed outcome.
				if err := store.Close(); err != nil {
					return err
				}
				if failClose {
					return fault
				}
				return nil
			})
			if (failClose && !errors.Is(err, fault)) || (!failClose && err != nil) || called == failClose {
				t.Fatalf("close and switch result: called=%v, err=%v", called, err)
			}
			if _, err := a.operationGate.BeginNormal(); !errors.Is(err, application.ErrOperationsStopped) {
				t.Fatalf("normal admission resumed: %v", err)
			}
			if a.beforeClose(t.Context()) {
				t.Fatal("close rejected after the restore reservation ended")
			}
		})
	}
}
