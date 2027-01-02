package main

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

type backupRunSnapshot struct {
	backupRunHeader
	result *backupRunResult // Nil while running, including cancellation cleanup.
}

func (s *backupRunState) snapshot() backupRunSnapshot {
	header, stored := s.inspect()
	view := backupRunSnapshot{backupRunHeader: header}
	if stored != nil {
		view.result = &backupRunResult{save: cloneBackupSaveRunResult(stored.save), err: stored.err}
	}
	return view
}

func waitBackupRun(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("backup worker did not finish")
	}
}

func holdBackupRun(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return ch, release
}

func TestBackupRunRetainsOutcomes(t *testing.T) {
	for _, state := range []platform.BackupPublicationState{platform.BackupPublishNotAttempted, platform.BackupPublishCollision, platform.BackupPublishConfirmed, platform.BackupPublishUnknown} {
		t.Run(string(rune('0'+state)), func(t *testing.T) {
			var s backupRunState
			if view := s.snapshot(); view.result != nil || view.execution.ID != 0 {
				t.Fatal(view)
			}
			cause := errors.New("synthetic operation or postprocessing failure")
			original := backupSaveRunResult{OutputReleaseConfirmed: state != platform.BackupPublishUnknown}
			original.Save.Publication = platform.BackupPublication{State: state, TemporaryPath: "synthetic-temp", FinalPath: "synthetic-final"}
			original.Save.Cleanup = &platform.BackupDiscardResult{TemporaryPath: "synthetic-temp", MarkedForDeletion: true, Absent: false}
			original.Warnings = []CoverWarningDTO{{Code: "synthetic", Message: "retained"}}
			original.Manifest = []byte("synthetic-metadata")
			original.Covers.Images = []backup.Image{{ID: "image", Path: "synthetic-image"}}
			original.Covers.OmittedImages = []backup.OmittedImage{{ID: "omitted", Reason: "missing"}}
			original.Omissions = application.BackupOmissionObservation{Known: true, Images: []backup.OmittedImage{{ID: "shared", Reason: "corrupt"}},
				WorkNamesState: application.BackupWorkNamesAvailable, Works: []storage.CopyCoverWork{{CoverID: "shared", WorkID: 1, Title: "保存時1"}, {CoverID: "shared", WorkID: 2, Title: "保存時2"}}}
			original.Database.OperationError, original.Database.CleanupError = cause, cause
			original.CreationError, original.FinishError, original.OutputCreationError = cause, cause, cause
			run, err := s.start(context.Background(), "chosen.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
				return original, cause
			})
			if err != nil {
				t.Fatal(err)
			}
			waitBackupRun(t, run.done)
			view := s.snapshot()
			if view.execution.State != application.BackupExecutionFinished || view.execution.ID != run.id || view.destination != "chosen.zip" || view.result == nil || !errors.Is(view.result.err, cause) || !reflect.DeepEqual(view.result.save, original) {
				t.Fatal("outcome was lost or rewritten", view)
			}
			// Returned metadata cannot rewrite the retained result.
			view.result.save.Manifest[0] = 'X'
			view.result.save.Warnings[0].Message = "changed"
			view.result.save.Covers.Images[0].Path = "changed"
			view.result.save.Covers.OmittedImages[0].Reason = "changed"
			view.result.save.Save.Cleanup.Absent = true
			view.result.save.Omissions.Images[0].Reason = "changed"
			view.result.save.Omissions.Works[0].Title = "changed"
			if !reflect.DeepEqual(s.snapshot().result.save, original) {
				t.Fatal("snapshot aliased retained metadata")
			}
			// The worker's returned slices/pointer were also detached before done.
			original.Manifest[0], original.Warnings[0].Message = 'Y', "changed"
			original.Covers.Images[0].Path, original.Covers.OmittedImages[0].Reason = "changed", "changed"
			original.Save.Cleanup.Absent = true
			original.Omissions.Images[0].Reason, original.Omissions.Works[0].Title = "changed", "changed"
			if got := s.snapshot().result.save; string(got.Manifest) != "synthetic-metadata" || got.Warnings[0].Message != "retained" || got.Covers.Images[0].Path != "synthetic-image" || got.Covers.OmittedImages[0].Reason != "missing" || got.Save.Cleanup.Absent || got.Omissions.Images[0].Reason != "corrupt" || got.Omissions.Works[0].Title != "保存時1" || got.Omissions.Works[1].Title != "保存時2" {
				t.Fatal("worker metadata aliased retained result")
			}
		})
	}
}

func TestBackupRunRejectedStartKeepsResult(t *testing.T) {
	var s backupRunState
	completed, err := s.start(context.Background(), "previous.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, completed.done)
	before := s.snapshot()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.start(ctx, "rejected.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		t.Error("rejected worker ran")
		return backupSaveRunResult{}, nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := s.start(context.Background(), "rejected.zip", nil); !errors.Is(err, errBackupWorkerRequired) || !reflect.DeepEqual(before, s.snapshot()) {
		t.Fatal("rejected begin changed previous result", err)
	}
	release, finish := holdBackupRun(t)
	next, err := s.start(context.Background(), "next.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.snapshot(); got.execution.ID == completed.id || got.execution.ID != next.id || got.result != nil || got.destination != "next.zip" {
		t.Fatal("accepted start did not replace previous result", got)
	}
	if s.cancel(completed.id) != application.BackupCancelStale || s.beginPublication(completed.id) {
		t.Fatal("old request affected next run")
	}
	s.finish(completed.id, backupSaveRunResult{}, errors.New("late outcome"))
	if got := s.snapshot(); got.result != nil || got.execution.ID != next.id {
		t.Fatal("old completion replaced current run", got)
	}
	finish()
	waitBackupRun(t, next.done)
}

func TestBackupRunControlsDuringCleanup(t *testing.T) {
	for _, parentCancel := range []bool{false, true} {
		var s backupRunState
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		release, finish := holdBackupRun(t)
		entered := make(chan struct{})
		run, err := s.start(ctx, "synthetic.zip", func(ctx context.Context, id application.BackupExecutionID) (backupSaveRunResult, error) {
			close(entered)
			<-ctx.Done()
			<-release // Synthetic slow, non-cancellable cleanup.
			return backupSaveRunResult{}, ctx.Err()
		})
		if err != nil {
			t.Fatal(err)
		}
		waitBackupRun(t, entered)
		if parentCancel {
			cancel()
		} else if s.cancel(run.id) != application.BackupCancelAccepted {
			t.Fatal("cancel not accepted")
		}
		var wg sync.WaitGroup
		for range 12 {
			wg.Go(func() {
				view := s.snapshot()
				if view.result != nil || view.execution.State == application.BackupExecutionFinished || view.execution.CanCancel {
					t.Error("cleanup treated as complete", view)
				}
			})
		}
		wg.Wait()
		if _, err := s.start(context.Background(), "duplicate.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
			t.Error("duplicate worker ran")
			return backupSaveRunResult{}, nil
		}); !errors.Is(err, application.ErrBackupBusy) {
			t.Fatal(err)
		}
		select {
		case <-run.done:
			t.Fatal("completed before cleanup")
		default:
		}
		if s.beginPublication(run.id) {
			t.Fatal("publication after cancel")
		}
		finish()
		waitBackupRun(t, run.done)
		if got := s.snapshot(); got.result == nil || !errors.Is(got.result.err, context.Canceled) || got.execution.State != application.BackupExecutionFinished {
			t.Fatal("cancelled result missing", got)
		}
	}
}

func TestBackupRunKeepsConfirmedResultAfterLateCancel(t *testing.T) {
	var s backupRunState
	entered := make(chan struct{})
	release, finish := holdBackupRun(t)
	run, err := s.start(context.Background(), "confirmed.zip", func(ctx context.Context, id application.BackupExecutionID) (backupSaveRunResult, error) {
		if !s.beginPublication(id) {
			t.Error("publication not admitted")
		}
		close(entered)
		<-release
		result := backupSaveRunResult{OutputReleaseConfirmed: true}
		result.Save.Publication = platform.BackupPublication{State: platform.BackupPublishConfirmed, FinalPath: "confirmed.zip"}
		return result, application.ErrBackupPostprocess
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, entered)
	if s.cancel(run.id) != application.BackupCancelTooLate || s.snapshot().result != nil {
		t.Fatal("late cancel accepted or result prematurely finalized")
	}
	finish()
	waitBackupRun(t, run.done)
	got := s.snapshot()
	if got.result == nil || got.result.save.Save.Publication.State != platform.BackupPublishConfirmed || !errors.Is(got.result.err, application.ErrBackupPostprocess) {
		t.Fatal("confirmed result or warning lost", got)
	}
}

func TestBackupProgressLifetime(t *testing.T) {
	var s backupRunState
	var ticks atomic.Int64
	base := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return base.Add(time.Duration(ticks.Load())) }
	release, finish := holdBackupRun(t)
	run, err := s.start(context.Background(), "synthetic.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	view := s.snapshot()
	if view.execution.ID != run.id || view.execution.State != application.BackupExecutionRunning || !view.execution.CanCancel || view.progress != (backupRunProgress{}) || view.result != nil {
		t.Fatal("missing notification became completion", view)
	}
	ticks.Store(int64(3 * time.Second))
	// Reporting a label must not move the publication/cancellation gate.
	if !s.reportStage(run.id, backupStagePublishing) || s.reportStage(0, backupStageImages) || s.reportStage(run.id, "invalid") {
		t.Fatal("stage admission")
	}
	if got := s.snapshot(); got.progress.Stage != backupStagePublishing || got.progress.Elapsed != 3*time.Second || !got.execution.CanCancel {
		t.Fatal("notification changed control", got)
	}
	if s.cancel(run.id) != application.BackupCancelAccepted {
		t.Fatal("observation committed publication")
	}
	ticks.Store(int64(5 * time.Second))
	if !s.reportStage(run.id, backupStageCleanup) {
		t.Fatal("cleanup observation rejected after cancel")
	}
	if got := s.snapshot(); got.progress.Elapsed != 5*time.Second || got.progress.Stage != backupStageCleanup || got.result != nil || got.execution.CanCancel || got.execution.State != application.BackupExecutionCancelling {
		t.Fatal("cancel cleanup stopped observation", got)
	}
	select {
	case <-run.done:
		t.Fatal("notification completed the run")
	default:
	}
	ticks.Store(int64(9 * time.Second))
	finish()
	waitBackupRun(t, run.done)
	ticks.Store(int64(99 * time.Second))
	if got := s.snapshot(); got.result == nil || got.execution.State != application.BackupExecutionFinished || got.progress.Elapsed != 9*time.Second || got.progress.Stage != backupStageCleanup || s.reportStage(run.id, backupStageZIP) {
		t.Fatal("finished observation changed", got)
	}
	release2, finish2 := holdBackupRun(t)
	next, err := s.start(context.Background(), "next.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release2
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.reportStage(run.id, backupStageDatabase) {
		t.Fatal("old notification entered new run")
	}
	if got := s.snapshot(); got.execution.ID != next.id || got.progress != (backupRunProgress{}) || got.result != nil {
		t.Fatal("new run inherited progress", got)
	}
	s.close()
	if s.reportStage(next.id, backupStageCleanup) || s.snapshot().progress != (backupRunProgress{}) {
		t.Fatal("closed owner retained progress")
	}
	finish2()
	waitBackupRun(t, next.done)
	if s.snapshot().execution.ID != 0 || s.snapshot().progress != (backupRunProgress{}) {
		t.Fatal("late finish revived progress")
	}
}

func TestBackupProgressClockOutsideLock(t *testing.T) {
	var s backupRunState
	// Calls are serialized by the held worker/done channel in this test. A clock
	// trying to reenter the owner must not find its own caller holding the mutex.
	s.now = func() time.Time {
		if !s.mu.TryLock() {
			t.Error("clock invoked under owner lock")
		} else {
			s.mu.Unlock()
		}
		return time.Time{}
	}
	release, finish := holdBackupRun(t)
	run, err := s.start(context.Background(), "synthetic.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s.snapshot()
	finish()
	waitBackupRun(t, run.done)
	s.snapshot()
}

func TestBackupProgressConcurrentObservation(t *testing.T) {
	var s backupRunState
	var ticks atomic.Int64
	s.now = func() time.Time { return time.Time{}.Add(time.Duration(ticks.Load())) }
	release, finish := holdBackupRun(t)
	run, err := s.start(context.Background(), "synthetic.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 20 {
				ticks.Add(1)
				s.reportStage(run.id, backupStageCleanup)
				s.cancel(run.id)
				got := s.snapshot()
				if got.execution.ID != run.id || got.result != nil || got.execution.State == application.BackupExecutionFinished || got.progress.Elapsed < 0 {
					t.Error("incoherent observation", got)
				}
			}
		})
	}
	wg.Wait()
	// A backwards synthetic clock never exposes a negative duration.
	ticks.Store(-1)
	if got := s.snapshot(); got.progress.Elapsed != 0 {
		t.Fatal(got)
	}
	finish()
	waitBackupRun(t, run.done)
}

func TestBackupRunRetainsUnavailableDetails(t *testing.T) {
	var s backupRunState
	cause := errors.Join(storage.ErrDatabaseCopyCoverWorks, storage.ErrDatabaseCopyRelease)
	run, err := s.start(context.Background(), "synthetic.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		return backupSaveRunResult{Omissions: application.BackupOmissionObservation{Known: true, WorkNamesState: application.BackupWorkNamesUnavailable, DetailError: cause}}, cause
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, run.done)
	got := s.snapshot().result
	if got == nil || !errors.Is(got.err, storage.ErrDatabaseCopyRelease) || !got.save.Omissions.Known || got.save.Omissions.WorkNamesState != application.BackupWorkNamesUnavailable || got.save.Omissions.Works != nil || !errors.Is(got.save.Omissions.DetailError, cause) {
		t.Fatal("unavailable details or release cause lost", got)
	}
}
