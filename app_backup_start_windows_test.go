package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func syntheticBackupSuccess(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error) {
	return backupSaveRunResult{}, true, nil // No worker-owned resources acquired.
}

func TestAppBackupRunCancellationLifetime(t *testing.T) {
	a := testApp(t, t.TempDir())
	a.backupRuns.now = func() time.Time { return time.Time{} }
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	end, err := a.operationGate.BeginNormal()
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	read, err := a.coverOperations.BeginRead()
	if err != nil {
		t.Fatal(err)
	}
	defer read.End()
	entered := make(chan struct{})
	release, finish := holdBackupRun(t)
	run, err := a.startBackupRun("synthetic.zip", func(ctx context.Context, _ application.BackupExecutionID) (backupSaveRunResult, bool, error) {
		close(entered)
		<-ctx.Done()
		<-release // Cleanup must finish even after cancellation.
		return backupSaveRunResult{}, true, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
		t.Fatal("worker passed active normal/image operations")
	default:
	}
	if err := read.End(); err != nil {
		t.Fatal(err)
	}
	end()
	waitBackupRun(t, entered)
	assertBackupImagesPaused(t, a)
	before := a.backupRuns.snapshot()
	if before.progress.Stage != backupStageWaiting || before.progress.Elapsed != 0 {
		t.Fatal("actual preflight was not reported", before)
	}
	if _, err := a.startBackupRun("duplicate.zip", syntheticBackupSuccess); !errors.Is(err, application.ErrBackupBusy) || !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
		t.Fatal("duplicate changed active run", err)
	}
	if a.backupRuns.cancel(run.id) != application.BackupCancelAccepted {
		t.Fatal("cancel not accepted")
	}
	if got := a.backupRuns.snapshot(); got.result != nil || got.execution.State != application.BackupExecutionCancelling {
		t.Fatal(got)
	}
	if !a.beforeClose(context.Background()) {
		t.Fatal("close passed cancellation cleanup")
	}
	finish()
	waitBackupRun(t, run.done)
	if got := a.backupRuns.snapshot(); got.result == nil || !errors.Is(got.result.err, context.Canceled) || got.result.save.FinishError != nil {
		t.Fatal("cancel result or resume decision lost", got)
	}
	if a.beforeClose(context.Background()) {
		t.Fatal("finished run blocked close")
	}
	previous := a.backupRuns.snapshot()
	if _, err := a.startBackupRun("after-close.zip", syntheticBackupSuccess); !errors.Is(err, application.ErrOperationsClosing) || !reflect.DeepEqual(previous, a.backupRuns.snapshot()) {
		t.Fatal("closing start erased result", err)
	}
	a.shutdown(context.Background())
	if got := a.backupRuns.snapshot(); got.result != nil || got.destination != "" || got.execution.ID != 0 {
		t.Fatal("shutdown retained result", got)
	}
}

func TestAppBackupRunPreexistingStopKeepsResult(t *testing.T) {
	for _, kind := range []string{"database", "images", "image closing"} {
		t.Run(kind, func(t *testing.T) {
			a := testApp(t, t.TempDir())
			run, err := a.startBackupRun("previous.zip", syntheticBackupSuccess)
			if err != nil {
				t.Fatal(err)
			}
			waitBackupRun(t, run.done)
			previous := a.backupRuns.snapshot()
			var want error
			switch kind {
			case "database":
				if err := a.store.Close(); err != nil {
					t.Fatal(err)
				}
				want = storage.ErrDBStopped
			case "images":
				a.coverOperations.Stop()
				want = application.ErrCoverStopped
			case "image closing":
				if _, err := a.coverOperations.RequestClose(); err != nil {
					t.Fatal(err)
				}
				want = application.ErrCoverClosing
			}
			if _, err := a.startBackupRun("rejected.zip", syntheticBackupSuccess); !errors.Is(err, want) || !reflect.DeepEqual(previous, a.backupRuns.snapshot()) {
				t.Fatal("preexisting stop erased previous result", err)
			}
			if a.beforeClose(context.Background()) {
				t.Fatal("rejected start leaked reservation")
			}
		})
	}
}

func TestAppBackupRunUnsafeOutcomes(t *testing.T) {
	for _, kind := range []string{"unknown", "future state", "release unverified"} {
		t.Run(kind, func(t *testing.T) {
			a := testApp(t, t.TempDir())
			run, err := a.startBackupRun("preserve.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error) {
				var result backupSaveRunResult
				if kind == "unknown" {
					result.Save.Publication.State = platform.BackupPublishUnknown
				} else if kind == "future state" {
					result.Save.Publication.State = platform.BackupPublicationState(255)
				}
				return result, kind != "release unverified", nil
			})
			if err != nil {
				t.Fatal(err)
			}
			waitBackupRun(t, run.done)
			before := a.backupRuns.snapshot()
			var want error = errBackupRetryUnsafe
			if kind == "release unverified" {
				want = application.ErrOperationsStopped
				if before.result == nil || !errors.Is(before.result.err, errBackupReleaseUnverified) {
					t.Fatal("missing release warning", before)
				}
			} else {
				end, err := a.operationGate.BeginNormal()
				if err != nil {
					t.Fatal("unknown result stopped released normal work", err)
				}
				end()
			}
			if _, err := a.startBackupRun("retry.zip", syntheticBackupSuccess); !errors.Is(err, want) || !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
				t.Fatal("unsafe retry changed previous result", err)
			}
			if a.beforeClose(context.Background()) {
				t.Fatal("preserved outcome prevented exit")
			}
		})
	}
}

func TestAppBackupRunCloseProtectsOutcomeStorage(t *testing.T) {
	a := testApp(t, t.TempDir())
	a.backupBusyNotice = func(context.Context) {}
	release, finish := holdBackupRun(t)
	// Model the gap after gate release and before result storage: no gate ticket
	// exists, but the run is still active. Check inside RequestClose's callback.
	run, err := a.backupRuns.start(a.ctx, "synthetic.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !a.beforeClose(context.Background()) {
		t.Fatal("close passed unfinished result storage")
	}
	finish()
	waitBackupRun(t, run.done)
	if a.beforeClose(context.Background()) {
		t.Fatal("finished result blocked close")
	}
}

func TestBackupRunCloseDiscardsLateResult(t *testing.T) {
	var state backupRunState
	release, finish := holdBackupRun(t)
	run, err := state.start(context.Background(), "late.zip", func(ctx context.Context, _ application.BackupExecutionID) (backupSaveRunResult, error) {
		<-ctx.Done()
		<-release
		return backupSaveRunResult{}, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	state.close()
	if _, err := state.start(context.Background(), "new.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		t.Error("closed worker started")
		return backupSaveRunResult{}, nil
	}); !errors.Is(err, errBackupRunsClosed) {
		t.Fatal(err)
	}
	finish()
	waitBackupRun(t, run.done)
	if got := state.snapshot(); got.result != nil || got.destination != "" || got.execution.ID != 0 {
		t.Fatal("late result revived closed owner", got)
	}
}

func TestAppBackupRunStartCloseRace(t *testing.T) {
	for range 20 {
		a := testApp(t, t.TempDir())
		a.backupBusyNotice = func(context.Context) {}
		if _, err := a.LoadCoverWarnings(); err != nil {
			t.Fatal(err)
		}
		release, finish := holdBackupRun(t)
		start := make(chan struct{})
		var run backupRun
		var err error
		var refused bool
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			run, err = a.startBackupRun("race.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error) {
				<-release
				return backupSaveRunResult{}, true, nil
			})
		})
		wg.Go(func() { <-start; refused = a.beforeClose(context.Background()) })
		close(start)
		wg.Wait()
		if err == nil {
			if !refused {
				t.Fatal("both start and close accepted")
			}
			finish()
			waitBackupRun(t, run.done)
		} else if !errors.Is(err, application.ErrOperationsClosing) || refused {
			t.Fatal("inconsistent race decision", err, refused)
		}
		a.shutdown(context.Background())
	}
}

type managedSaveProbe struct {
	*appSaveProbe
	onPublish func()
}

func TestStartBackupSaveUsesManagedLifetime(t *testing.T) {
	a, root := backupArchiveApp(t)
	final := filepath.Join(root, "real-managed.zip")
	run, err := a.startBackupSave(final, time.Now(), "managed-entry")
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, run.done)
	view := a.backupRuns.snapshot()
	if view.result == nil || view.result.err != nil || view.result.save.Save.Publication.State != platform.BackupPublishConfirmed {
		t.Fatal(view)
	}
	f, err := os.Open(final)
	if err != nil {
		t.Fatal(err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	m, checkErr := backup.ValidateArchive(f, info.Size())
	closeErr := f.Close()
	if checkErr != nil || closeErr != nil || m.AppVersion != "managed-entry" || len(m.Images) != 1 {
		t.Fatal(m, checkErr, closeErr)
	}
}

func (p *managedSaveProbe) PublishNoReplace(ctx context.Context) (platform.BackupPublication, error) {
	if p.onPublish != nil {
		p.onPublish()
	}
	return p.appSaveProbe.PublishNoReplace(ctx)
}

func TestManagedBackupSaveOutcomes(t *testing.T) {
	for _, mode := range []string{"success", "cancel-first", "publish-first", "unknown", "close", "db-unconfirmed", "collision", "write", "db-cleanup"} {
		t.Run(mode, func(t *testing.T) {
			a, root := backupArchiveApp(t)
			final := filepath.Join(root, "managed.zip")
			if mode == "collision" {
				if err := os.WriteFile(final, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cause := errors.New("synthetic managed save failure")
			var probe *appSaveProbe
			dbCleaned := false
			run, err := a.startBackupRun(final, func(ctx context.Context, id application.BackupExecutionID) (backupSaveRunResult, bool, error) {
				return a.runReservedBackupSave(ctx, id, final, time.Now(), "managed-test",
					func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
						w, err := platform.CreateBackupDatabaseWork(ctx, root)
						if err != nil {
							return nil, err
						}
						return &delayedDatabaseWork{BackupDatabaseWork: w, cleanup: func() (platform.BackupDatabaseCleanupResult, error) {
							r, err := w.Cleanup()
							dbCleaned = true
							if mode == "cancel-first" && a.backupRuns.cancel(id) != application.BackupCancelAccepted {
								t.Error("cancel refused before publication")
							}
							if mode == "db-unconfirmed" {
								r.Transition.DataClosed = false
							}
							if mode == "db-cleanup" {
								err = errors.Join(err, cause)
							}
							return r, err
						}}, nil
					}, func(ctx context.Context, target string) (backupSaveFile, error) {
						f, err := platform.CreateBackupTemp(ctx, target)
						if err != nil {
							return nil, err
						}
						probe = &appSaveProbe{BackupTemp: f, a: a, t: t, mode: mode, cause: cause, dbCleaned: &dbCleaned}
						return &managedSaveProbe{appSaveProbe: probe, onPublish: func() {
							if mode == "publish-first" && a.backupRuns.cancel(id) != application.BackupCancelTooLate {
								t.Error("cancel accepted after publication gate")
							}
						}}, nil
					}, storage.DatabaseCopyCoverWorks)
			})
			if err != nil {
				t.Fatal(err)
			}
			waitBackupRun(t, run.done)
			view := a.backupRuns.snapshot()
			if view.execution.ID != run.id || view.result == nil || view.progress.Stage != backupStageCleanup {
				t.Fatal("wrong retained run", view)
			}
			r, resultErr := view.result.save, view.result.err
			confirmed := mode == "success" || mode == "publish-first" || mode == "close"
			state := platform.BackupPublishNotAttempted
			if confirmed {
				state = platform.BackupPublishConfirmed
			}
			if mode == "unknown" {
				state = platform.BackupPublishUnknown
			}
			if mode == "collision" {
				state = platform.BackupPublishCollision
			}
			if r.Save.Publication.State != state || probe == nil {
				t.Fatal(r, resultErr)
			}
			if (mode == "success" || mode == "publish-first") != (resultErr == nil) {
				t.Fatal("wrong error", mode, resultErr)
			}
			if mode == "cancel-first" && (!errors.Is(resultErr, context.Canceled) || probe.publishes != 0) {
				t.Fatal("accepted cancel published", probe.publishes, resultErr)
			}
			if mode == "unknown" && (probe.discards != 0 || probe.closes != 1) {
				t.Fatal("unknown was discarded/retried", probe)
			}
			if mode == "unknown" || mode == "close" || mode == "write" || mode == "db-cleanup" {
				if !errors.Is(resultErr, cause) {
					t.Fatal("cause lost", resultErr)
				}
			}
			if confirmed {
				f, err := os.Open(final)
				if err != nil {
					t.Fatal(err)
				}
				info, statErr := f.Stat()
				if statErr != nil {
					_ = f.Close()
					t.Fatal(statErr)
				}
				m, checkErr := backup.ValidateArchive(f, info.Size())
				closeErr := f.Close()
				if checkErr != nil || closeErr != nil || m.AppVersion != "managed-test" || len(m.Images) != 1 {
					t.Fatal(m, checkErr, closeErr)
				}
			} else if mode == "collision" {
				if b, err := os.ReadFile(final); err != nil || string(b) != "keep" {
					t.Fatal("collision overwritten", err)
				}
			} else if _, err := os.Stat(final); !os.IsNotExist(err) {
				t.Fatal("unexpected completion", err)
			}
			end, admissionErr := a.operationGate.BeginNormal()
			stopped := mode == "db-unconfirmed" || mode == "close"
			apiResult, apiErr := a.GetBackupResult(strconv.FormatUint(uint64(view.execution.ID), 10))
			if apiErr != nil || apiResult.RetryAllowed != (!stopped && mode != "unknown") {
				t.Fatal("wrong retained retry policy", apiResult, apiErr)
			}
			if stopped {
				if !errors.Is(admissionErr, application.ErrOperationsStopped) || !errors.Is(r.FinishError, errBackupReleaseUnverified) {
					t.Fatal(r, admissionErr)
				}
			} else {
				if admissionErr != nil {
					t.Fatal(admissionErr)
				}
				end()
			}
			if mode == "unknown" {
				if _, err := a.startBackupSave(final, time.Now(), "retry"); !errors.Is(err, errBackupRetryUnsafe) {
					t.Fatal("unknown retried", err)
				}
			}
		})
	}
}

type publicationCallProbe struct {
	backupSaveFile
	calls atomic.Int32
}

func (p *publicationCallProbe) Path() string { return "synthetic-temporary" }
func (p *publicationCallProbe) PublishNoReplace(context.Context) (platform.BackupPublication, error) {
	p.calls.Add(1)
	return platform.BackupPublication{State: platform.BackupPublishConfirmed}, nil
}

func TestManagedPublicationCancelRace(t *testing.T) {
	for range 30 {
		var owner backupRunState
		probe := &publicationCallProbe{}
		start := make(chan struct{})
		run, err := owner.start(context.Background(), "synthetic", func(ctx context.Context, id application.BackupExecutionID) (backupSaveRunResult, error) {
			<-start
			publication, err := (backupExecutionFile{backupSaveFile: probe, owner: &owner, id: id}).PublishNoReplace(ctx)
			return backupSaveRunResult{Save: application.BackupSaveResult{Publication: publication}}, err
		})
		if err != nil {
			t.Fatal(err)
		}
		cancelled := make(chan application.BackupCancelDecision, 1)
		go func() { <-start; cancelled <- owner.cancel(run.id) }()
		close(start)
		decision := <-cancelled
		waitBackupRun(t, run.done)
		if decision == application.BackupCancelAccepted {
			if probe.calls.Load() != 0 || !errors.Is(owner.snapshot().result.err, errBackupPublicationDenied) {
				t.Fatal("accepted cancel reached native publication")
			}
		} else if probe.calls.Load() != 1 || (decision != application.BackupCancelTooLate && decision != application.BackupCancelFinished) {
			t.Fatal("unexpected publication/cancel", decision, probe.calls.Load())
		}
	}
}

// startBackupRun is internal and accepts only an approved destination. The
// worker borrows admission, owns its resources, and must return after cleanup.
// released reports all worker-owned releases, never merely err == nil. App
// combines it with existing DB/image stop checks before resuming normal work.
// startBackupSave supplies the real save worker. Native selection/Wails remain
// separate from this internal approved-destination entry.
func (a *App) startBackupRun(destination string,
	work func(context.Context, application.BackupExecutionID) (result backupSaveRunResult, released bool, err error),
) (backupRun, error) {
	if work == nil {
		return backupRun{}, errBackupWorkerRequired
	}
	a.mu.RLock()
	ctx := a.ctx
	ready := !a.stopped && ctx != nil && a.store != nil && a.covers != nil
	a.mu.RUnlock()
	if !ready {
		return backupRun{}, unavailableError()
	}
	op, err := a.operationGate.ReserveBackup(ctx)
	if err != nil {
		return backupRun{}, err
	}
	return a.startReservedBackupRun(ctx, op, destination, work)
}

// startBackupSave accepts only a Go-approved destination. The public picker/API
// remains separate; this worker uses the application's lifetime and reservation.
func (a *App) startBackupSave(destination string, createdAt time.Time, version string) (backupRun, error) {
	return a.startBackupRun(destination, a.backupSaveWorker(destination, createdAt, version))
}
