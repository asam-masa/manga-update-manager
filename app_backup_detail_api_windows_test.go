package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func retainBackupAPIResult(t *testing.T, a *App, result backupSaveRunResult) string {
	t.Helper()
	run, err := a.backupRuns.start(context.Background(), "private-destination", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) { return result, nil })
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, run.done)
	return strconv.FormatUint(uint64(run.id), 10)
}

func TestBackupAPIExecutionID(t *testing.T) {
	for _, value := range []string{"1", "9007199254740993", "18446744073709551615"} {
		id, err := parseBackupExecutionID(value)
		if err != nil || strconv.FormatUint(uint64(id), 10) != value {
			t.Fatal(value, id, err)
		}
		data, err := json.Marshal(BackupCancelDTO{ExecutionID: value})
		if err != nil || !strings.Contains(string(data), `"executionId":"`+value+`"`) {
			t.Fatal(string(data), err)
		}
	}
	var a App
	before := a.backupRuns.snapshot()
	for _, value := range []string{"", "0", "-1", "+1", "01", " 1", "1 ", "１", "1e3", "1.0", "18446744073709551616", strings.Repeat("9", 100)} {
		if _, err := a.CancelBackup(value); errorCode(t, err) != "invalid_input" {
			t.Fatal(value, err)
		}
		if _, err := a.GetBackupOmittedImages(value, 1); errorCode(t, err) != "invalid_input" {
			t.Fatal(value, err)
		}
		if _, err := a.GetBackupOmittedImageWorks(value, strings.Repeat("a", 32), 1); errorCode(t, err) != "invalid_input" {
			t.Fatal(value, err)
		}
	}
	if !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
		t.Fatal("invalid input mutated execution")
	}
}

func TestBackupAPICancelWithoutNormalAdmission(t *testing.T) {
	for _, publishing := range []bool{false, true} {
		t.Run(fmt.Sprint(publishing), func(t *testing.T) {
			var a App
			op, err := a.operationGate.BeginBackup(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer op.End()
			release, finish := holdBackupRun(t)
			run, err := a.backupRuns.start(context.Background(), "private", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
				<-release
				return backupDetailsFixture(1, 1), nil
			})
			if err != nil {
				t.Fatal(err)
			}
			id := strconv.FormatUint(uint64(run.id), 10)
			if publishing && !a.backupRuns.beginPublication(run.id) {
				t.Fatal("publication refused")
			}
			want := "accepted"
			if publishing {
				want = "publication_started"
			}
			result, err := a.CancelBackup(id)
			if err != nil || result.ExecutionID != id || result.Decision != want {
				t.Fatal(result, err)
			}
			if !publishing {
				if repeated, err := a.CancelBackup(id); err != nil || repeated.Decision != "already_accepted" {
					t.Fatal(repeated, err)
				}
			}
			if _, err := a.GetBackupOmittedImages(id, 1); errorCode(t, err) != "backup_result_pending" {
				t.Fatal(err)
			}
			finish()
			waitBackupRun(t, run.done)
			if result, err := a.CancelBackup(id); err != nil || result.Decision != "finished" {
				t.Fatal(result, err)
			}
			op.EndWithResume(false) // Observation/control must also survive a safety stop.
			if _, err := a.GetBackupOmittedImages(id, 1); err != nil {
				t.Fatal(err)
			}
			_ = retainBackupAPIResult(t, &a, backupDetailsFixture(1, 1))
			before := a.backupRuns.snapshot()
			if _, err := a.CancelBackup(id); errorCode(t, err) != "backup_result_expired" {
				t.Fatal(err)
			}
			if _, err := a.GetBackupOmittedImages(id, 1); errorCode(t, err) != "backup_result_expired" {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
				t.Fatal("old request affected next run")
			}
		})
	}
}

func TestBackupAPIDetailDTOs(t *testing.T) {
	var a App
	r := backupDetailsFixture(51, 51)
	const private = "private-diagnostic-or-path"
	r.Omissions.Images[0].Path = private
	r.Omissions.Images[0].Reason = private
	r.Omissions.DetailError = errors.New(private)
	r.CreationError = errors.New(private)
	r.Omissions.Works[0].WorkID = 9223372036854775807
	id := retainBackupAPIResult(t, &a, r)
	before := a.backupRuns.snapshot()
	first, err := a.GetBackupOmittedImages(id, 1)
	if err != nil || first.ExecutionID != id || first.PageSize != 50 || first.Pages != 2 || first.Total != 51 || len(first.Items) != 50 || first.Items[0].Reason != "unavailable" {
		t.Fatal(first, err)
	}
	last, err := a.GetBackupOmittedImages(id, 2)
	if err != nil || len(last.Items) != 1 {
		t.Fatal(last, err)
	}
	works, err := a.GetBackupOmittedImageWorks(id, first.Items[0].ImageID, 1)
	if err != nil || works.ExecutionID != id || works.ImageID != first.Items[0].ImageID || works.PageSize != 50 || works.Total != 51 || len(works.Items) != 50 || works.Items[0].WorkID != "9223372036854775807" {
		t.Fatal(works, err)
	}
	for _, dto := range []any{first, last, works} {
		data, err := json.Marshal(dto)
		if err != nil || strings.Contains(string(data), private) || strings.Contains(string(data), `"path"`) || strings.Contains(string(data), `"err"`) {
			t.Fatal("private fields leaked", string(data), err)
		}
	}
	first.Items[0].Reason = "mutated"
	works.Items[0].Title = "mutated"
	if again, _ := a.GetBackupOmittedImageWorks(id, works.ImageID, 1); again.Items[0].Title == "mutated" {
		t.Fatal("DTO aliases retained result")
	}
	for _, page := range []int{-1, 0, 3, int(^uint(0) >> 1)} {
		if _, err := a.GetBackupOmittedImages(id, page); errorCode(t, err) != "invalid_input" {
			t.Fatal(page, err)
		}
	}
	if _, err := a.GetBackupOmittedImageWorks(id, "invalid", 1); errorCode(t, err) != "invalid_input" {
		t.Fatal(err)
	}
	if _, err := a.GetBackupOmittedImageWorks(id, strings.Repeat("f", 32), 1); errorCode(t, err) != "backup_image_not_found" {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, a.backupRuns.snapshot()) {
		t.Fatal("observation changed retained state")
	}
}

func TestBackupAPIDetailAvailability(t *testing.T) {
	for _, state := range []application.BackupWorkNamesState{application.BackupWorkNamesUnobserved, application.BackupWorkNamesUnavailable, application.BackupWorkNamesAvailable} {
		var a App
		r := backupDetailsFixture(1, 0)
		r.Omissions.WorkNamesState = state
		id := retainBackupAPIResult(t, &a, r)
		got, err := a.GetBackupOmittedImageWorks(id, r.Omissions.Images[0].ID, 1)
		if state == application.BackupWorkNamesAvailable {
			data, jsonErr := json.Marshal(got)
			if err != nil || jsonErr != nil || got.Items == nil || !strings.Contains(string(data), `"items":[]`) {
				t.Fatal(got, err, jsonErr)
			}
		} else {
			want := "backup_details_unobserved"
			if state == application.BackupWorkNamesUnavailable {
				want = "backup_work_names_unavailable"
			}
			if errorCode(t, err) != want {
				t.Fatal(err)
			}
		}
	}
	var a App
	id := retainBackupAPIResult(t, &a, backupSaveRunResult{})
	if _, err := a.GetBackupOmittedImages(id, 1); errorCode(t, err) != "backup_details_unobserved" {
		t.Fatal(err)
	}
	for _, cause := range []error{errBackupDetailRequest, errBackupDetailStale, errBackupDetailPending, errBackupDetailUnobserved, errBackupDetailUnavailable, errBackupDetailImage, errors.New("unknown")} {
		err := backupDetailAPIError(errors.Join(cause, errors.New("private-diagnostic")))
		wire, _ := formatAPIError(err).(string)
		if strings.Contains(wire, "private-diagnostic") {
			t.Fatal("diagnostic leaked", wire)
		}
	}
}

func backupDetailsFixture(images, works int) backupSaveRunResult {
	r := backupSaveRunResult{Omissions: application.BackupOmissionObservation{Known: true, WorkNamesState: application.BackupWorkNamesAvailable}}
	for i := range images {
		id := fmt.Sprintf("%032x", i+1)
		r.Omissions.Images = append(r.Omissions.Images, backup.OmittedImage{ID: id, Path: "covers/" + id + ".png", Reason: "missing"})
	}
	for i := range works {
		r.Omissions.Works = append(r.Omissions.Works, storage.CopyCoverWork{CoverID: r.Omissions.Images[0].ID, WorkID: int64(i + 1), Title: fmt.Sprintf("保存時%d", i+1)})
	}
	return r
}

func retainedBackupDetails(t *testing.T, result backupSaveRunResult) (*backupRunState, application.BackupExecutionID) {
	t.Helper()
	s := &backupRunState{}
	run, err := s.start(context.Background(), "synthetic.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		return result, result.FinishError
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, run.done)
	return s, run.id
}

func TestBackupDetailPageBoundaries(t *testing.T) {
	for _, count := range []int{0, 1, 49, 50, 51, 100, 101} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			s, id := retainedBackupDetails(t, backupDetailsFixture(count, count))
			seenImages, seenWorks := 0, 0
			pages := max(1, (count+49)/50)
			for page := 1; page <= pages; page++ {
				got, err := s.imagePage(id, page)
				if err != nil || got.ID != id || got.Page != page || got.Total != count || got.Pages != pages || got.PageSize != 50 || got.Items == nil || len(got.Items) > 50 {
					t.Fatal(got, err)
				}
				for _, image := range got.Items {
					seenImages++
					if image.ID != fmt.Sprintf("%032x", seenImages) {
						t.Fatal("image missing/duplicated", got)
					}
				}
				if count == 0 {
					continue
				}
				works, err := s.workPage(id, fmt.Sprintf("%032x", 1), page)
				if err != nil || works.ID != id || works.Total != count || works.Pages != pages || works.PageSize != 50 || len(works.Items) > 50 {
					t.Fatal(works, err)
				}
				for _, work := range works.Items {
					seenWorks++
					if work.WorkID != int64(seenWorks) {
						t.Fatal("shared-image work missing/duplicated", works)
					}
				}
			}
			if seenImages != count || seenWorks != count {
				t.Fatal(seenImages, seenWorks, count)
			}
			for _, page := range []int{-1, 0, pages + 1, int(^uint(0) >> 1)} {
				if _, err := s.imagePage(id, page); !errors.Is(err, errBackupDetailRequest) {
					t.Fatal(page, err)
				}
			}
		})
	}
}

func TestBackupDetailAvailability(t *testing.T) {
	for _, state := range []application.BackupWorkNamesState{application.BackupWorkNamesUnobserved, application.BackupWorkNamesUnavailable, application.BackupWorkNamesAvailable} {
		r := backupDetailsFixture(1, 0)
		r.Omissions.WorkNamesState = state
		r.Omissions.DetailError = storage.ErrCopyCoverWorkLimit
		r.Save.Publication.State = platform.BackupPublishUnknown
		s, id := retainedBackupDetails(t, r)
		view := s.overview()
		if view.result == nil || *view.result.OmittedImageCount != 1 || view.result.WorkNamesState != state || view.result.Save.Publication.State != platform.BackupPublishUnknown || !errors.Is(view.result.DetailError, storage.ErrCopyCoverWorkLimit) {
			t.Fatal(view)
		}
		page, err := s.workPage(id, r.Omissions.Images[0].ID, 1)
		want := errBackupDetailUnobserved
		if state == application.BackupWorkNamesUnavailable {
			want = errBackupDetailUnavailable
		}
		if state == application.BackupWorkNamesAvailable {
			if err != nil || page.Items == nil || page.Total != 0 || *view.result.WorkCount != 0 {
				t.Fatal(page, err, view)
			}
		} else if !errors.Is(err, want) || view.result.WorkCount != nil {
			t.Fatal(page, err, view)
		}
		if _, err := s.imagePage(id, 1); err != nil {
			t.Fatal("work-name failure erased image reasons", err)
		}
	}
	s, id := retainedBackupDetails(t, backupSaveRunResult{})
	if got := s.overview(); got.result.OmittedImageCount != nil || got.result.WorkCount != nil {
		t.Fatal("unobserved count became zero", got)
	}
	if _, err := s.imagePage(id, 1); !errors.Is(err, errBackupDetailUnobserved) {
		t.Fatal(err)
	}
}

func TestBackupDetailsLargeAndOwned(t *testing.T) {
	r := backupDetailsFixture(10_000, 50_000)
	r.Warnings = []CoverWarningDTO{{Message: "保持警告"}}
	r.Save.Cleanup = &platform.BackupDiscardResult{}
	r.FinishError = errors.New("synthetic finish error")
	s, id := retainedBackupDetails(t, r)
	view := s.overview()
	if view.execution.ID != id || *view.result.OmittedImageCount != 10_000 || *view.result.WorkCount != 50_000 || !errors.Is(view.result.Err, r.FinishError) || !errors.Is(view.result.FinishError, r.FinishError) {
		t.Fatal(view)
	}
	images, err := s.imagePage(id, 200)
	if err != nil || len(images.Items) != 50 || images.Items[49].ID != fmt.Sprintf("%032x", 10_000) {
		t.Fatal(images, err)
	}
	works, err := s.workPage(id, r.Omissions.Images[0].ID, 1000)
	if err != nil || len(works.Items) != 50 || works.Total != 50_000 || works.Items[49].WorkID != 50_000 {
		t.Fatal(works, err)
	}
	images.Items[0].Reason, works.Items[0].Title = "changed", "changed"
	view.result.Warnings[0].Message, view.result.Save.Cleanup.Absent, *view.result.WorkCount = "changed", true, -1
	again, _ := s.workPage(id, r.Omissions.Images[0].ID, 1000)
	imageAgain, _ := s.imagePage(id, 200)
	if again.Items[0].Title == "changed" || imageAgain.Items[0].Reason != "missing" || s.overview().result.Warnings[0].Message != "保持警告" || s.overview().result.Save.Cleanup.Absent || *s.overview().result.WorkCount != 50_000 {
		t.Fatal("observable view aliased retained result")
	}
	for _, imageID := range []string{"", "bad", "FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF"} {
		if _, err := s.workPage(id, imageID, 1); !errors.Is(err, errBackupDetailRequest) {
			t.Fatal(imageID, err)
		}
	}
	if _, err := s.workPage(id, fmt.Sprintf("%032x", 10_001), 1); !errors.Is(err, errBackupDetailImage) {
		t.Fatal(err)
	}
	if _, err := s.imagePage(0, 1); !errors.Is(err, errBackupDetailRequest) {
		t.Fatal(err)
	}
}

func TestBackupDetailLifetimeAndRace(t *testing.T) {
	var s backupRunState
	release, finish := holdBackupRun(t)
	run, err := s.start(context.Background(), "one.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		<-release
		return backupDetailsFixture(1, 1), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.overview(); got.result != nil || !got.execution.CanCancel {
		t.Fatal(got)
	}
	if _, err := s.imagePage(run.id, 1); !errors.Is(err, errBackupDetailPending) {
		t.Fatal(err)
	}
	finish()
	waitBackupRun(t, run.done)
	before := s.snapshot()
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 20 {
				page, err := s.imagePage(run.id, 1)
				if err == nil && (page.ID != run.id || page.Total != 1) || err != nil && !errors.Is(err, errBackupDetailStale) {
					t.Error(page, err)
				}
				got := s.overview()
				if (got.execution.State == application.BackupExecutionFinished) != (got.result != nil) {
					t.Error("state/result mismatch", got)
				}
			}
		})
	}
	if !reflect.DeepEqual(before, s.snapshot()) {
		t.Fatal("observation altered retained result")
	}
	next, err := s.start(context.Background(), "two.zip", func(context.Context, application.BackupExecutionID) (backupSaveRunResult, error) {
		return backupDetailsFixture(2, 2), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitBackupRun(t, next.done)
	wg.Wait()
	if _, err := s.imagePage(run.id, 1); !errors.Is(err, errBackupDetailStale) {
		t.Fatal("old ID replaced by current", err)
	}
	s.close()
	if _, err := s.imagePage(next.id, 1); !errors.Is(err, errBackupDetailStale) || s.overview().execution.ID != 0 {
		t.Fatal("shutdown did not expire detail", err)
	}
}
