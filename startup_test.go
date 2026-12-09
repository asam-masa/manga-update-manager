package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
)

type closeFunc func() error

func (f closeFunc) Close() error { return f() }

func noStartupRecovery(context.Context, string) error { return nil }

func TestStartupGateDoesNotStartDesktopOrDatabaseOnFailure(t *testing.T) {
	for _, failure := range []string{"directory", "busy", "lock"} {
		t.Run(failure, func(t *testing.T) {
			app := NewApp()
			directory := t.TempDir()
			app.dataDirectory = func() (string, error) {
				if failure == "directory" {
					return "", errors.New("private directory diagnostic")
				}
				return directory, nil
			}
			acquired := false
			err := runApplication(app, func(string) (io.Closer, error) {
				acquired = true
				if failure == "busy" {
					return nil, platform.ErrStorageInUse
				}
				return nil, errors.New("private lock diagnostic")
			}, noStartupRecovery, func(*App) error {
				t.Fatal("desktop started without a storage lock")
				return nil
			})
			if err == nil || acquired != (failure != "directory") || app.store != nil {
				t.Fatalf("gate result: %v, acquired=%v", err, acquired)
			}
			if _, err := os.Stat(filepath.Join(directory, "manga.sqlite")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("database touched: %v", err)
			}
			if strings.Contains(startupErrorMessage(err), "private") {
				t.Fatal("diagnostic exposed")
			}
		})
	}
}

func TestStartupGateKeepsLockThroughDatabaseShutdown(t *testing.T) {
	for _, result := range []string{"success", "run_error", "panic"} {
		t.Run(result, func(t *testing.T) {
			app := NewApp()
			directory := t.TempDir()
			resolutions := 0
			app.dataDirectory = func() (string, error) { resolutions++; return directory, nil }
			held, closed := false, false
			func() {
				defer func() {
					if got := recover(); (got != nil) != (result == "panic") {
						t.Fatalf("panic = %v", got)
					}
				}()
				err := runApplication(app, func(got string) (io.Closer, error) {
					if got != directory {
						t.Fatal("wrong storage")
					}
					held = true
					return closeFunc(func() error {
						if app.store != nil {
							t.Fatal("lock released before database close")
						}
						closed, held = true, false
						return nil
					}), nil
				}, noStartupRecovery, func(app *App) error {
					if !held {
						t.Fatal("lock not held")
					}
					app.startup(context.Background())
					if app.store == nil {
						t.Fatal("DB initialization failed")
					}
					if result == "panic" {
						panic("synthetic run failure")
					}
					if result == "run_error" {
						return errors.New("synthetic run failure")
					}
					app.shutdown(context.Background())
					return nil
				})
				if (err != nil) != (result == "run_error") {
					t.Fatalf("run result: %v", err)
				}
			}()
			if held || !closed || resolutions != 1 {
				t.Fatalf("held=%v closed=%v resolutions=%d", held, closed, resolutions)
			}
		})
	}
}

func TestStartupMessages(t *testing.T) {
	if !strings.Contains(startupErrorMessage(platform.ErrStorageInUse), "既に起動") {
		t.Fatal("busy message missing")
	}
	if !strings.Contains(startupErrorMessage(errors.New("private diagnostic")), "安全に起動") {
		t.Fatal("failure message missing")
	}
	unsupported := &startupRestoreError{cause: errors.Join(platform.ErrUnsafeBackupDirectory, errors.New("private path"))}
	if msg := startupErrorMessage(unsupported); !strings.Contains(msg, "ローカルNTFS") || strings.Contains(msg, "private") {
		t.Fatalf("unexpected unsupported storage message: %s", msg)
	}
}

func TestStartupChecksRestoreRecordsBeforeOpeningDatabase(t *testing.T) {
	for _, interrupted := range []bool{false, true} {
		name := "no records"
		if interrupted {
			name = "invalid records"
		}
		t.Run(name, func(t *testing.T) {
			app := NewApp()
			directory := canonicalAppTestDirectory(t)
			app.dataDirectory = func() (string, error) { return directory, nil }
			if interrupted {
				recordDirectory := filepath.Join(directory, restore.ActiveDirectory)
				if err := os.Mkdir(recordDirectory, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(recordDirectory, restore.PlanName), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ran := false
			err := runApplication(app, platform.AcquireStorageLock, func(ctx context.Context, dir string) error {
				lock, err := platform.AcquireStorageLock(dir)
				if lock != nil {
					_ = lock.Close()
				}
				if !errors.Is(err, platform.ErrStorageInUse) {
					t.Fatalf("recovery ran without the storage lock: %v", err)
				}
				return application.RecoverRestoreOnStartup(ctx, dir)
			}, func(app *App) error {
				ran = true
				app.startup(context.Background())
				if app.store == nil {
					t.Fatal("normal DB initialization failed")
				}
				return nil
			})
			if interrupted {
				if ran || !errors.Is(err, restore.ErrInvalidRecord) || app.coverCleanupTicket != nil {
					t.Fatalf("unsafe startup: ran=%v err=%v", ran, err)
				}
				if _, err := os.Stat(filepath.Join(directory, "manga.sqlite")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("startup touched DB: %v", err)
				}
			} else if !ran || err != nil {
				t.Fatalf("normal startup: ran=%v err=%v", ran, err)
			}
		})
	}
}

type unconfirmedStartupRecovery struct{ error }

func (unconfirmedStartupRecovery) RestoreReleaseUnconfirmed() bool { return true }

func TestStartupKeepsLockOnUnconfirmedRestoreRelease(t *testing.T) {
	app := NewApp()
	directory := t.TempDir()
	app.dataDirectory = func() (string, error) { return directory, nil }
	cause := unconfirmedStartupRecovery{errors.New("private SQL cause")}
	closed := false
	err := runApplication(app, func(string) (io.Closer, error) {
		return closeFunc(func() error { closed = true; return nil }), nil
	}, func(context.Context, string) error {
		return cause
	}, func(*App) error {
		t.Fatal("desktop ran with unconfirmed restore release")
		return nil
	})
	var stopped *startupRestoreError
	if closed || !errors.As(err, &stopped) || stopped.heldLock == nil || !errors.Is(err, cause) {
		t.Fatalf("retention result: closed=%v err=%v", closed, err)
	}
	if msg := startupErrorMessage(err); strings.Contains(msg, "private") || !strings.Contains(msg, "起動を停止") {
		t.Fatalf("unexpected startup message: %s", msg)
	}
}

func TestDelayedStartupCannotReopenAfterLockRelease(t *testing.T) {
	app := NewApp()
	directory := t.TempDir()
	app.dataDirectory = func() (string, error) { return directory, nil }
	var delayed func(context.Context)
	released := false
	err := runApplication(app, func(string) (io.Closer, error) {
		return closeFunc(func() error { released = true; return nil }), nil
	}, noStartupRecovery, func(app *App) error {
		// Reproduce a Wails callback queued until after Run has returned.
		delayed = app.startup
		app.shutdown(context.Background())
		return nil
	})
	if err != nil || !released {
		t.Fatal("startup gate did not return safely", err)
	}
	delayed(context.Background())
	if app.store != nil {
		t.Fatal("delayed callback reopened database without a lock")
	}
	if _, err := os.Stat(filepath.Join(directory, "manga.sqlite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("delayed callback touched database: %v", err)
	}
}

func TestShutdownWaitsForStartedInitialization(t *testing.T) {
	app := NewApp()
	directory := t.TempDir()
	entered, release := make(chan struct{}), make(chan struct{})
	app.dataDirectory = func() (string, error) {
		close(entered)
		<-release
		return directory, nil
	}
	startupDone, shutdownDone := make(chan struct{}), make(chan struct{})
	go func() { app.startup(context.Background()); close(startupDone) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("startup did not enter initialization")
	}
	go func() { app.shutdown(context.Background()); close(shutdownDone) }()
	select {
	case <-shutdownDone:
		t.Fatal("shutdown did not wait for initialization")
	default:
	}
	close(release)
	for _, done := range []chan struct{}{startupDone, shutdownDone} {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("lifecycle did not finish")
		}
	}
	if app.store != nil {
		t.Fatal("shutdown left database open")
	}
	// If stopped is not checked, another callback calls the directory function
	// again (and attempts to close entered twice), in addition to reopening DB.
	app.startup(context.Background())
	if app.store != nil {
		t.Fatal("stopped App reopened")
	}
}
