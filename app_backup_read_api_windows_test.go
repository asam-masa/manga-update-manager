package main

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/platform"
)

func TestBackupStatusAPILifetime(t *testing.T) {
	var a App
	var ticks atomic.Int64
	base := time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC)
	a.backupRuns.now = func() time.Time { return base.Add(time.Duration(ticks.Load())) }
	idle := a.GetBackupStatus()
	data, _ := json.Marshal(idle)
	if idle.State != "idle" || idle.ExecutionID != "" || idle.Stage != "unobserved" || idle.Result != nil || idle.CanCancel || string(data) != `{"executionId":"","state":"idle","stage":"unobserved","elapsedSeconds":0,"canCancel":false,"result":null}` {
		t.Fatal(idle, string(data))
	}
	op, err := a.operationGate.BeginBackup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer op.End()
	release, finish := holdBackupRun(t)
	run, err := a.backupRuns.start(context.Background(), "private-path", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release
		return backupDetailsFixture(0, 0), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ticks.Store(int64(3500 * time.Millisecond))
	before := a.backupRuns.snapshot()
	view := a.GetBackupStatus()
	if !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
		t.Fatal("live observation mutated run")
	}
	if view.State != "running" || view.ExecutionID == "" || view.ElapsedSeconds != 3 || !view.CanCancel || view.Stage != "unobserved" || view.Result != nil {
		t.Fatal(view)
	}
	ticks.Store(int64(^uint64(0) >> 1))
	if long := a.GetBackupStatus(); long.ElapsedSeconds != 9223372036 {
		t.Fatal("elapsed precision", long)
	}
	ticks.Store(-int64(time.Second))
	if backwards := a.GetBackupStatus(); backwards.ElapsedSeconds != 0 {
		t.Fatal("negative elapsed", backwards)
	}
	ticks.Store(int64(3500 * time.Millisecond))
	if !a.backupRuns.reportStage(run.id, backupStagePublishing) {
		t.Fatal("stage refused")
	}
	if view := a.GetBackupStatus(); view.State != "running" || view.Stage != "publishing" || !view.CanCancel {
		t.Fatal("label changed permission", view)
	}
	if _, err := a.CancelBackup(view.ExecutionID); err != nil {
		t.Fatal(err)
	}
	if view := a.GetBackupStatus(); view.State != "cancelling" || view.Result != nil || view.CanCancel {
		t.Fatal(view)
	}
	finish()
	waitBackupRun(t, run.done)
	op.EndWithResume(false)
	finished := a.GetBackupStatus()
	if finished.State != "finished" || finished.Result == nil || finished.CanCancel || finished.Result.Publication != "not_attempted" || finished.Result.HasWarnings || finished.Result.OmittedImageCount == nil || *finished.Result.OmittedImageCount != 0 {
		t.Fatal(finished)
	}
	ticks.Store(int64(100 * time.Second))
	if !reflect.DeepEqual(finished, a.GetBackupStatus()) {
		t.Fatal("completed elapsed moved")
	}
	*finished.Result.OmittedImageCount = 999
	if next := a.GetBackupStatus(); *next.Result.OmittedImageCount != 0 {
		t.Fatal("DTO aliases retained count", next)
	}
	before = a.backupRuns.snapshot()
	_ = a.GetBackupStatus()
	if !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
		t.Fatal("observation mutated run")
	}
	secondRelease, secondFinish := holdBackupRun(t)
	second, err := a.backupRuns.start(context.Background(), "next-private-path", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-secondRelease
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if next := a.GetBackupStatus(); next.ExecutionID == view.ExecutionID || next.Result != nil || next.ElapsedSeconds != 0 {
		t.Fatal("next generation mixed", next)
	}
	if !a.backupRuns.beginPublication(second.id) {
		t.Fatal("publication refused")
	}
	if next := a.GetBackupStatus(); next.State != "publishing" || next.CanCancel {
		t.Fatal(next)
	}
	secondFinish()
	waitBackupRun(t, second.done)
	a.backupRuns.close()
	if !reflect.DeepEqual(idle, a.GetBackupStatus()) {
		t.Fatal("closed owner retained status")
	}
}

func TestBackupStatusAPIResultObservations(t *testing.T) {
	for _, state := range []platform.BackupPublicationState{platform.BackupPublishNotAttempted, platform.BackupPublishCollision, platform.BackupPublishConfirmed, platform.BackupPublishUnknown, platform.BackupPublicationState(255)} {
		var a App
		r := backupDetailsFixture(1, 1)
		r.Save.Publication.State = state
		r.Save.Publication.TemporaryPath = "private-path"
		r.CreationError = errors.New("private-diagnostic")
		id := retainBackupAPIResult(t, &a, r)
		got := a.GetBackupStatus()
		want := map[platform.BackupPublicationState]string{platform.BackupPublishNotAttempted: "not_attempted", platform.BackupPublishCollision: "collision", platform.BackupPublishConfirmed: "confirmed"}[state]
		if want == "" {
			want = "unknown"
		}
		if got.ExecutionID != id || got.Result == nil || got.Result.Publication != want || !got.Result.HasWarnings || *got.Result.OmittedImageCount != 1 || *got.Result.WorkCount != 1 {
			t.Fatal(got)
		}
		data, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		// No fields carry diagnostic values or approved destination paths.
		if contains := string(data); strings.Contains(contains, "private-path") || strings.Contains(contains, "private-diagnostic") {
			t.Fatal(contains)
		}
	}
	for _, availability := range []application.BackupWorkNamesState{application.BackupWorkNamesUnobserved, application.BackupWorkNamesUnavailable, application.BackupWorkNamesAvailable} {
		var a App
		r := backupSaveRunResult{}
		r.Omissions.WorkNamesState = availability
		_ = retainBackupAPIResult(t, &a, r)
		got := a.GetBackupStatus().Result
		if got.OmittedImageCount != nil || (got.WorkCount != nil) != (availability == application.BackupWorkNamesAvailable) {
			t.Fatal(got)
		}
		data, err := json.Marshal(got)
		if err != nil || !strings.Contains(string(data), `"omittedImageCount":null`) {
			t.Fatal(string(data), err)
		}
	}
}

func TestBackupResultAPIClassification(t *testing.T) {
	for _, mode := range []string{"saved", "omitted", "postprocess", "not-saved", "cancel-and-error", "collision", "unknown", "future", "unconfirmed", "finish-error", "details", "cleanup"} {
		t.Run(mode, func(t *testing.T) {
			var a App
			r := backupDetailsFixture(0, 0)
			r.RetrySafetyConfirmed = true
			r.Save.Publication.State = platform.BackupPublishConfirmed
			cause := errors.New("private-diagnostic")
			want, retry, notice := "saved", true, ""
			switch mode {
			case "omitted":
				r.Omissions = backupDetailsFixture(1, 1).Omissions
				want, notice = "saved_with_warnings", "images_omitted"
			case "postprocess":
				want, notice = "saved_with_warnings", "postprocess_warning"
			case "not-saved":
				r.Save.Publication.State = platform.BackupPublishNotAttempted
				want, notice = "not_saved", "processing_incomplete"
			case "cancel-and-error":
				r.Save.Publication.State = platform.BackupPublishNotAttempted
				r.FinishError = errors.Join(cause, context.Canceled)
				want, retry, notice = "not_saved", false, "cancellation_observed"
			case "collision":
				r.Save.Publication.State = platform.BackupPublishCollision
				want = "collision"
			case "unknown":
				r.Save.Publication.State = platform.BackupPublishUnknown
				want, retry = "unknown", false
			case "future":
				r.Save.Publication.State = platform.BackupPublicationState(255)
				want, retry = "unknown", false
			case "unconfirmed":
				r.RetrySafetyConfirmed = false
				want, retry = "saved_with_warnings", false
			case "finish-error":
				r.FinishError = errBackupReleaseUnverified
				want, retry = "saved_with_warnings", false
			case "details":
				r.Omissions.WorkNamesState = application.BackupWorkNamesUnavailable
				r.Omissions.DetailError = cause
				want, notice = "saved_with_warnings", "work_names_unavailable"
			case "cleanup":
				r.Database.CleanupError = cause
				r.Save.Cleanup = &platform.BackupDiscardResult{TemporaryPath: "private-path"}
				r.Warnings = []CoverWarningDTO{{Code: "private-code", Message: "private-warning"}}
				want, notice = "saved_with_warnings", "cleanup_warning"
			}
			resultErr := r.FinishError
			if mode == "postprocess" {
				resultErr = cause
			}
			run, err := a.backupRuns.start(context.Background(), "private-path", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) { return r, resultErr })
			if err != nil {
				t.Fatal(err)
			}
			waitBackupRun(t, run.done)
			id := strconv.FormatUint(uint64(run.id), 10)
			before := a.backupRuns.snapshot()
			got, err := a.GetBackupResult(id)
			if err != nil || got.ExecutionID != id || got.Outcome != want || got.RetryAllowed != retry || got.Notices == nil {
				t.Fatal(got, err)
			}
			if got.CancellationObserved != (mode == "cancel-and-error") {
				t.Fatal(got)
			}
			found := notice == ""
			for _, n := range got.Notices {
				if n.Code == notice {
					found = true
				}
			}
			if !found {
				t.Fatal("missing notice", notice, got)
			}
			data, err := json.Marshal(got)
			if err != nil || strings.Contains(string(data), "private-") {
				t.Fatal("private data leaked", string(data), err)
			}
			if len(got.Notices) > 0 {
				got.Notices[0].Message = "mutated"
			}
			if !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
				t.Fatal("result read changed state")
			}
		})
	}
}

func TestBackupResultAPIErrorsAndSafetyObservation(t *testing.T) {
	var a App
	if _, err := a.GetBackupResult("01"); errorCode(t, err) != "invalid_input" {
		t.Fatal(err)
	}
	if _, err := a.GetBackupResult("1"); errorCode(t, err) != "backup_result_expired" {
		t.Fatal(err)
	}
	release, finish := holdBackupRun(t)
	run, err := a.backupRuns.start(context.Background(), "private", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetBackupResult("1"); errorCode(t, err) != "backup_result_pending" {
		t.Fatal(err)
	}
	finish()
	waitBackupRun(t, run.done)
	got, err := a.GetBackupResult("1")
	if err != nil || got.RetryAllowed {
		t.Fatal("missing safety observation allowed retry", got, err)
	}
	_ = retainBackupAPIResult(t, &a, backupSaveRunResult{})
	if _, err := a.GetBackupResult("1"); errorCode(t, err) != "backup_result_expired" {
		t.Fatal(err)
	}
}

func TestAppBackupResultRecordsFinalSafety(t *testing.T) {
	for _, released := range []bool{true, false} {
		a := testApp(t, t.TempDir())
		run, err := a.startBackupRun("synthetic", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error) {
			return backupSaveRunResult{}, released, context.Canceled
		})
		if err != nil {
			t.Fatal(err)
		}
		waitBackupRun(t, run.done)
		got := a.backupRuns.snapshot().result
		if got == nil || got.save.RetrySafetyConfirmed != released {
			t.Fatal("safety not retained", got)
		}
		api, err := a.GetBackupResult("1")
		if err != nil || api.RetryAllowed != released || !api.CancellationObserved {
			t.Fatal(api, err)
		}
		if !released && !errors.Is(got.err, errBackupReleaseUnverified) {
			t.Fatal(got.err)
		}
	}
}

func TestBackupResultPreflightSafety(t *testing.T) {
	for _, mode := range []string{"request-cancel", "preparation-warning", "app-cancel"} {
		a := testApp(t, t.TempDir())
		appContext, cancelApp := context.WithCancel(context.Background())
		defer cancelApp()
		a.mu.Lock()
		a.ctx = appContext
		a.mu.Unlock()
		if _, err := a.LoadCoverWarnings(); err != nil {
			t.Fatal(err)
		}
		if mode == "preparation-warning" {
			a.mu.Lock()
			a.coverCleanupWarnings = []CoverWarningDTO{{Code: "synthetic", Message: "private-warning"}}
			a.mu.Unlock()
		}
		end, err := a.operationGate.BeginNormal()
		if err != nil {
			t.Fatal(err)
		}
		defer end()
		run, err := a.startBackupRun("synthetic", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, bool, error) {
			t.Error("worker passed preflight refusal/cancellation")
			return backupSaveRunResult{}, true, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if mode == "app-cancel" {
			cancelApp()
		}
		if mode == "request-cancel" && a.backupRuns.cancel(run.id) != application.BackupCancelAccepted {
			t.Fatal("cancel refused")
		}
		waitBackupRun(t, run.done)
		got, err := a.GetBackupResult(strconv.FormatUint(uint64(run.id), 10))
		if err != nil || got.RetryAllowed != (mode == "request-cancel") || got.Outcome != "not_saved" {
			t.Fatal(got, err)
		}
		if mode == "preparation-warning" {
			data, _ := json.Marshal(got)
			if strings.Contains(string(data), "private-warning") {
				t.Fatal("warning leaked", string(data))
			}
		}
	}
}

func TestBackupLocationsObservations(t *testing.T) {
	for _, mode := range []string{"confirmed", "unknown", "future", "collision", "absent", "residue", "creation"} {
		t.Run(mode, func(t *testing.T) {
			var a App
			r := backupSaveRunResult{}
			r.Save.Publication = platform.BackupPublication{TemporaryPath: "zip.partial", FinalPath: "target.zip"}
			r.Database.Cleanup.File.Path = "copy.sqlite"
			r.Database.Cleanup.Directory.Path = "work"
			want := []BackupLocationDTO{{"temporary_zip", "zip.partial"}, {"database_copy", "copy.sqlite"}, {"work_directory", "work"}}
			publication, confirmed := "not_attempted", ""
			switch mode {
			case "confirmed":
				r.Save.Publication.State = platform.BackupPublishConfirmed
				publication, confirmed = "confirmed", "target.zip"
				want = want[1:]
			case "unknown", "future":
				r.Save.Publication.State = platform.BackupPublishUnknown
				if mode == "future" {
					r.Save.Publication.State = 255
				}
				publication = "unknown"
				want = append(want[:1:1], append([]BackupLocationDTO{{"publication_target", "private-destination"}, {"publication_target", "target.zip"}}, want[1:]...)...)
			case "collision":
				r.Save.Publication.State = platform.BackupPublishCollision
				publication = "collision"
			case "absent":
				r.Save.Cleanup = &platform.BackupDiscardResult{TemporaryPath: "zip.partial", Absent: true}
				r.Database.Cleanup.File.Absent = true
				r.Database.Cleanup.Directory.Absent = true
				want = []BackupLocationDTO{}
			case "residue":
				r.Save.Cleanup = &platform.BackupDiscardResult{TemporaryPath: "zip.partial", MarkedForDeletion: true}
			case "creation":
				r = backupSaveRunResult{}
				r.OutputCreationError = &platform.BackupTempError{Path: "zip.partial", Err: errors.New("private-diagnostic")}
				r.CreationError = &platform.BackupDatabaseWorkError{OutputPath: "copy.sqlite", WorkPath: "work", Err: &platform.BackupWorkDirectoryError{Path: "work", Err: errors.New("private-diagnostic")}}
			}
			r.FinishError = errors.New("private-diagnostic")
			id := retainBackupAPIResult(t, &a, r)
			before := a.backupRuns.snapshot()
			got, err := a.GetBackupLocations(id)
			if err != nil || got.ExecutionID != id || got.Destination != "private-destination" || got.Publication != publication || got.ConfirmedPath != confirmed || !reflect.DeepEqual(got.Candidates, want) {
				t.Fatal(got, want, err)
			}
			data, _ := json.Marshal(got)
			if strings.Contains(string(data), "private-diagnostic") {
				t.Fatal("diagnostic leaked")
			}
			if len(got.Candidates) > 0 {
				got.Candidates[0].Path = "changed"
			}
			if !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
				t.Fatal("read mutated result")
			}
		})
	}
}

func TestBackupLocationsErrors(t *testing.T) {
	var a App
	if _, err := a.GetBackupLocations("01"); errorCode(t, err) != "invalid_input" {
		t.Fatal(err)
	}
	if _, err := a.GetBackupLocations("1"); errorCode(t, err) != "backup_result_expired" {
		t.Fatal(err)
	}
	release, finish := holdBackupRun(t)
	run, err := a.backupRuns.start(context.Background(), "destination", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release
		return backupSaveRunResult{}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.GetBackupLocations("1"); errorCode(t, err) != "backup_result_pending" {
		t.Fatal(err)
	}
	finish()
	waitBackupRun(t, run.done)
	retainBackupAPIResult(t, &a, backupSaveRunResult{})
	if _, err := a.GetBackupLocations("1"); errorCode(t, err) != "backup_result_expired" {
		t.Fatal(err)
	}
}
