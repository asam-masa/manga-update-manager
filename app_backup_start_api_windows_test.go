package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/desktop"
)

func waitBackupAPIResult(t *testing.T, a *App, id string) BackupResultDTO {
	t.Helper()
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		if a.GetBackupStatus().Result != nil {
			r, err := a.GetBackupResult(id)
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		select {
		case <-deadline.C:
			t.Fatal("backup result not retained")
		case <-tick.C:
		}
	}
}

func TestBackupStartAPIRealSave(t *testing.T) {
	for _, mode := range []string{"save", "collision", "relative"} {
		t.Run(mode, func(t *testing.T) {
			a, root := backupArchiveApp(t)
			path := filepath.Join(root, "公開 API 確認.zip")
			if mode == "collision" {
				if err := os.WriteFile(path, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if mode == "relative" {
				path = "relative.zip"
			}
			a.chooseBackup = func(context.Context, string) (string, error) { return path, nil }
			got, err := a.SelectAndStartBackup()
			if err != nil || got.Cancelled || got.ExecutionID != "1" {
				t.Fatal(got, err)
			}
			result := waitBackupAPIResult(t, a, got.ExecutionID)
			want := map[string]string{"save": "saved", "collision": "collision", "relative": "not_saved"}[mode]
			if result.Outcome != want {
				t.Fatal(result)
			}
			if mode == "relative" {
				return
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "collision" {
				if string(data) != "keep" {
					t.Fatal("overwritten")
				}
				return
			}
			f, err := os.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			m, checkErr := backup.ValidateArchive(f, int64(len(data)))
			closeErr := f.Close()
			if checkErr != nil || closeErr != nil || m.AppVersion != backupBuildVersion() || len(m.Images) != 1 {
				t.Fatal(m, checkErr, closeErr)
			}
		})
	}
}

func TestBackupStartAPICancelAndFailurePreserveResult(t *testing.T) {
	for _, failed := range []bool{false, true} {
		a := testApp(t, t.TempDir())
		run, err := a.startBackupRun("previous.zip", syntheticBackupSuccess)
		if err != nil {
			t.Fatal(err)
		}
		waitBackupRun(t, run.done)
		before := a.backupRuns.snapshot()
		a.chooseBackup = func(context.Context, string) (string, error) {
			if failed {
				return "", errors.New("private-picker-path")
			}
			return "", nil
		}
		got, err := a.SelectAndStartBackup()
		if failed {
			if errorCode(t, err) != "backup_start_failed" || err.Error() == "private-picker-path" {
				t.Fatal(err)
			}
		} else if err != nil || !got.Cancelled {
			t.Fatal(got, err)
		}
		if got.ExecutionID != "" || !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
			t.Fatal("prior result changed")
		}
		op, err := a.operationGate.ReserveBackup(context.Background())
		if err != nil {
			t.Fatal("reservation leaked", err)
		}
		op.End()
	}
}

func TestBackupStartAPISelectionAndNaming(t *testing.T) {
	at := time.Date(2026, 11, 15, 16, 2, 3, 0, time.UTC)
	if got := backupDefaultFilename(at); got != "manga-update-manager-20261116-010203.zip" {
		t.Fatal(got)
	}
	a := testApp(t, t.TempDir())
	a.chooseBackup = func(context.Context, string) (string, error) { t.Error("second picker opened"); return "", nil }
	op, err := a.operationGate.ReserveBackup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.SelectAndStartBackup(); errorCode(t, err) != "backup_in_progress" {
		t.Fatal(err)
	}
	op.End()
	_, err = a.fileSelections.Choose(context.Background(), func(context.Context) (string, error) {
		if _, err := a.SelectAndStartBackup(); errorCode(t, err) != "file_selection_busy" {
			t.Fatal(err)
		}
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if errorCode(t, backupStartAPIError(application.ErrOperationsStopped)) != "database_stopped" {
		t.Fatal("stop classification")
	}
}

func TestBackupSelectionAdmissionAndHandoff(t *testing.T) {
	a := testApp(t, t.TempDir())
	a.backupBusyNotice = func(context.Context) {}
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/picker", Title: "Synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	a.chooseCover = func(context.Context) (string, error) { t.Error("second picker opened"); return "", nil }
	previous, err := a.startBackupRun("previous.zip", syntheticBackupSuccess)
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, previous.done)
	before := a.backupRuns.snapshot()
	entered := make(chan struct{})
	release, finish := holdBackupRun(t)
	returned := make(chan struct{})
	var run backupRun
	var selectErr error
	workerEntered := make(chan struct{})
	workerRelease, workerFinish := holdBackupRun(t)
	go func() {
		defer close(returned)
		run, selectErr = a.selectBackupRun(func(context.Context) (string, error) {
			close(entered)
			<-release
			return "selected.zip", nil
		}, func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error) {
			close(workerEntered)
			<-workerRelease
			return backupSaveRunResult{}, true, nil
		})
	}()
	waitBackupRun(t, entered)
	if !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
		t.Fatal("selection erased prior result")
	}
	if !a.beforeClose(context.Background()) {
		t.Fatal("selection allowed close")
	}
	if _, err := a.startBackupRun("duplicate.zip", syntheticBackupSuccess); !errors.Is(err, application.ErrBackupBusy) {
		t.Fatal(err)
	}
	if _, err := a.SelectWorkCover(w.ID); errorCode(t, err) != "file_selection_busy" {
		t.Fatal(err)
	}
	// Normal work is admitted during selection and drains only after acceptance.
	end, err := a.operationGate.BeginNormal()
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	if _, err := a.ListWorks(); err != nil {
		t.Fatal(err)
	}
	finish()
	waitBackupRun(t, returned)
	if selectErr != nil || run.id == previous.id {
		t.Fatal(run, selectErr)
	}
	select {
	case <-workerEntered:
		t.Fatal("worker passed active normal operation")
	default:
	}
	if !a.beforeClose(context.Background()) {
		t.Fatal("handoff released reservation")
	}
	end()
	waitBackupRun(t, workerEntered)
	workerFinish()
	waitBackupRun(t, run.done)
	if got := a.backupRuns.snapshot(); got.destination != "selected.zip" || got.result == nil {
		t.Fatal(got)
	}
}

func TestCoverSelectionRejectsBackupWithoutQueue(t *testing.T) {
	a := testApp(t, t.TempDir())
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/reverse", Title: "Synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release, finish := holdBackupRun(t)
	a.chooseCover = func(context.Context) (string, error) { close(entered); <-release; return "", nil }
	done := make(chan struct{})
	var coverErr error
	go func() { defer close(done); _, coverErr = a.SelectWorkCover(w.ID) }()
	waitBackupRun(t, entered)
	if _, err := a.selectBackupRun(func(context.Context) (string, error) {
		t.Error("queued/second picker opened")
		return "unexpected.zip", nil
	}, syntheticBackupSuccess); !errors.Is(err, desktop.ErrFileSelectionBusy) {
		t.Fatal(err)
	}
	finish()
	waitBackupRun(t, done)
	if coverErr != nil {
		t.Fatal(coverErr)
	}
	// Rejected reservation and picker were released; no queued callback runs.
	run, err := a.selectBackupRun(func(context.Context) (string, error) { return "retry.zip", nil }, syntheticBackupSuccess)
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, run.done)
}

func TestBackupSelectionFailuresKeepResult(t *testing.T) {
	for _, kind := range []string{"cancel", "picker error", "stop after selection", "context cancelled"} {
		t.Run(kind, func(t *testing.T) {
			a := testApp(t, t.TempDir())
			run, err := a.startBackupRun("previous.zip", syntheticBackupSuccess)
			if err != nil {
				t.Fatal(err)
			}
			waitBackupRun(t, run.done)
			before := a.backupRuns.snapshot()
			pickerErr := errors.New("synthetic picker failure")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			a.ctx = ctx
			run, err = a.selectBackupRun(func(context.Context) (string, error) {
				switch kind {
				case "cancel":
					return "", nil
				case "picker error":
					return "", pickerErr
				case "stop after selection":
					a.coverOperations.Stop()
				case "context cancelled":
					cancel()
				}
				return "rejected.zip", nil
			}, func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error) {
				t.Error("rejected worker started")
				return backupSaveRunResult{}, true, nil
			})
			if run.id != 0 || !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
				t.Fatal("previous result lost", err)
			}
			if kind == "cancel" && err != nil || kind != "cancel" && err == nil {
				t.Fatal(err)
			}
			if kind == "picker error" && !errors.Is(err, pickerErr) {
				t.Fatal(err)
			}
			// Inspect release directly: stop/cancel must not mask a leaked ticket.
			op, reserveErr := a.operationGate.ReserveBackup(context.Background())
			if reserveErr != nil {
				t.Fatal("reservation leaked", reserveErr)
			}
			op.End()
			if _, err := a.fileSelections.Choose(context.Background(), func(context.Context) (string, error) { return "", nil }); err != nil {
				t.Fatal("picker leaked", err)
			}
		})
	}
}

func TestBackupSelectionCloseDoesNotStackNotice(t *testing.T) {
	a := testApp(t, t.TempDir())
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	a.backupBusyNotice = func(context.Context) { t.Error("notice stacked over picker") }
	entered := make(chan struct{})
	release, finish := holdBackupRun(t)
	done := make(chan struct{})
	go func() {
		defer close(done)
		run, err := a.selectBackupRun(func(context.Context) (string, error) { close(entered); <-release; return "", nil }, syntheticBackupSuccess)
		if err != nil || run.id != 0 {
			t.Error("cancel started backup", run, err)
		}
	}()
	waitBackupRun(t, entered)
	for i := 0; i < 3; i++ {
		if !a.beforeClose(context.Background()) {
			t.Fatal("selection allowed close")
		}
	}
	finish()
	waitBackupRun(t, done)
	_, err := a.fileSelections.Choose(context.Background(), func(context.Context) (string, error) { return "", nil })
	if err != nil {
		t.Fatal("selection gate leaked", err)
	}
	if a.beforeClose(context.Background()) {
		t.Fatal("cancelled selection still prevents close")
	}
}

func TestBackupCloseNoticePreventsRacingPicker(t *testing.T) {
	a := testApp(t, t.TempDir())
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	entered := make(chan struct{})
	release, finish := holdBackupRun(t)
	run, err := a.startBackupRun("synthetic", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error) {
		close(entered)
		<-release
		return backupSaveRunResult{}, true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, entered)
	called := false
	a.backupBusyNotice = func(ctx context.Context) {
		called = true
		_, err := a.fileSelections.Choose(ctx, func(context.Context) (string, error) { t.Error("picker raced notice"); return "", nil })
		if !errors.Is(err, desktop.ErrFileSelectionBusy) {
			t.Error(err)
		}
	}
	if !a.beforeClose(context.Background()) || !called {
		t.Fatal("processing notice lost")
	}
	_, err = a.fileSelections.Choose(context.Background(), func(context.Context) (string, error) { return "", nil })
	if err != nil {
		t.Fatal("notice gate leaked", err)
	}
	finish()
	waitBackupRun(t, run.done)
	if a.beforeClose(context.Background()) {
		t.Fatal("completed backup prevents close")
	}
}
