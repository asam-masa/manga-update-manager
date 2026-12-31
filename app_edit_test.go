package main

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/manga"
	"github.com/asam-masa/manga-update-manager/internal/storage"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

type appEditRepositoryFunc func(context.Context, int64, manga.EditWorkInput, time.Time) (manga.Work, error)

func (f appEditRepositoryFunc) EditWork(ctx context.Context, id int64, input manga.EditWorkInput, at time.Time) (manga.Work, error) {
	return f(ctx, id, input, at)
}

func editCode(t *testing.T, err error, code string) {
	t.Helper()
	var api *APIError
	if !errors.As(err, &api) || api.Code != code {
		t.Fatalf("want %s, got %v", code, err)
	}
}

func TestAppEditWorkPersistence(t *testing.T) {
	directory := t.TempDir()
	a := testApp(t, directory)
	a.opener = application.NewWorkOpener(a.store, func(string) error { return nil }, time.Now)
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/old", Title: "Old", ThumbnailPath: "covers/existing.png"})
	if err != nil {
		t.Fatal(err)
	}
	w, err = a.OpenWork(w.ID)
	if err != nil {
		t.Fatal(err)
	}
	input := EditWorkInput{URL: " https://example.com/new ", Title: " New ", SiteName: " Site ", Notes: " Notes "}
	result, err := a.EditWork(w.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if result.Warnings == nil || len(result.Warnings) != 0 || result.Work.URL != "https://example.com/new" || result.Work.Title != "New" || result.Work.SiteName != "Site" || result.Work.Notes != "Notes" {
		t.Fatalf("result %+v", result)
	}
	got := result.Work
	if got.ID != w.ID || got.CreatedAt != w.CreatedAt || got.ThumbnailPath != w.ThumbnailPath || !reflect.DeepEqual(got.LastAccessedAt, w.LastAccessedAt) || !strings.HasSuffix(got.UpdatedAt, "+09:00") {
		t.Fatalf("lost fields: %+v", got)
	}
	same, err := a.EditWork(w.ID, input)
	if err != nil || !reflect.DeepEqual(same, result) {
		t.Fatalf("no change: %+v %v", same, err)
	}
	_, err = a.CreateWork(CreateWorkInput{URL: "https://example.com/other", Title: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id    int64
		input EditWorkInput
		code  string
	}{
		{w.ID, EditWorkInput{}, "invalid_input"},
		{w.ID, EditWorkInput{URL: "https://example.com/other", Title: "Duplicate"}, "duplicate_url"},
		{999, input, "work_not_found"},
	} {
		_, err := a.EditWork(tc.id, tc.input)
		editCode(t, err, tc.code)
	}
	a.coverOperations.Stop()
	if _, err := a.EditWork(w.ID, input); err != nil {
		t.Fatal("image-only stop affected edit", err)
	}
	a.shutdown(context.Background())
	_, err = a.EditWork(w.ID, input)
	editCode(t, err, "database_unavailable")
	s, err := storage.Open(context.Background(), filepath.Join(directory, "manga.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	stored, err := s.WorkByID(context.Background(), w.ID)
	if err != nil || !reflect.DeepEqual(workDTO(stored), result.Work) {
		t.Fatalf("reopen: %+v %v", stored, err)
	}
}

func TestAppEditWorkOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name      string
		cause     error
		code      string
		committed bool
	}{
		{"unknown", errors.Join(storage.ErrWorkEditOutcomeUnknown, storage.ErrDBStopped), "work_edit_outcome_unknown", false},
		{"committed", errors.Join(storage.ErrWorkEditCommitted, storage.ErrDBStopped), "", true},
		{"stopped", storage.ErrDBStopped, "database_stopped", false},
		{"ordinary", errors.New("private diagnostic"), "storage_error", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := testApp(t, t.TempDir())
			calls := 0
			w, err := manga.NewWork(manga.NewWorkInput{URL: "https://example.com/", Title: "Title"}, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			w.ID = 1
			w.ScheduledDate = "2026-10-30"
			a.editor = application.NewWorkEditor(appEditRepositoryFunc(func(context.Context, int64, manga.EditWorkInput, time.Time) (manga.Work, error) {
				calls++
				return w, tc.cause
			}), time.Now)
			result, err := a.EditWork(1, EditWorkInput{URL: w.URL, Title: w.Title})
			if tc.committed {
				if err != nil || result.Work.ID != 1 || len(result.Warnings) != 1 || result.Warnings[0].Code != "database_stopped_after_commit" {
					t.Fatalf("committed: %+v %v", result, err)
				}
				if result.Work.ScheduledDate == nil || *result.Work.ScheduledDate != "2026-10-30" {
					t.Fatal("committed date missing", result)
				}
			} else {
				editCode(t, err, tc.code)
				wire := formatAPIError(err).(string)
				if strings.Contains(wire, "private diagnostic") || !strings.Contains(wire, tc.code) || result.Work.ID != 0 {
					t.Fatalf("unsafe result %s", wire)
				}
			}
			if calls != 1 {
				t.Fatal("retried")
			}
			end, err := a.workOperations.BeginEdit(1)
			if err != nil {
				t.Fatal(err)
			}
			end()
		})
	}
}

func TestAppEditWorkAdmissionAndClose(t *testing.T) {
	a := testApp(t, t.TempDir())
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	a.ctx = ctx
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	a.editor = application.NewWorkEditor(appEditRepositoryFunc(func(ctx context.Context, id int64, _ manga.EditWorkInput, _ time.Time) (manga.Work, error) {
		if id == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return manga.Work{}, ctx.Err()
			}
		}
		return manga.Work{ID: id}, nil
	}), time.Now)
	input := EditWorkInput{URL: "https://example.com/", Title: "Title"}
	done := make(chan error, 1)
	go func() { _, err := a.EditWork(1, input); done <- err }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	_, err := a.EditWork(1, input)
	editCode(t, err, "work_busy")
	_, err = a.OpenWork(1)
	editCode(t, err, "work_open_in_progress")
	_, err = a.RemoveWorkCover(1)
	editCode(t, err, "cover_busy")
	_, err = a.SelectWorkCover(1)
	editCode(t, err, "cover_busy")
	if _, err := a.EditWork(2, input); err != nil {
		t.Fatal(err)
	}
	notices := 0
	a.workBusyNotice = func(context.Context) { notices++ }
	if !a.beforeClose(ctx) || notices != 1 {
		t.Fatal("close did not refuse")
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if a.beforeClose(ctx) {
		t.Fatal("close after edit refused")
	}
	_, err = a.EditWork(2, input)
	editCode(t, err, "database_unavailable")
}

func TestExistingEditAPIPreservesInternalTags(t *testing.T) {
	a := testApp(t, t.TempDir())
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/tag-compatibility", Title: "作品"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, err = a.store.EditWork(ctx, w.ID, manga.EditWorkInput{URL: w.URL, Title: w.Title, Tags: &manga.TagEdit{NewNames: []string{"既存API保持"}}}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	before, err := a.store.WorkTags(ctx, w.ID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := a.EditWork(w.ID, EditWorkInput{URL: w.URL, Title: "公開APIから編集"})
	if err != nil || result.Work.Title != "公開APIから編集" {
		t.Fatal(result, err)
	}
	after, err := a.store.WorkTags(ctx, w.ID)
	if err != nil || len(after) != 1 || len(before) != 1 || after[0] != before[0] {
		t.Fatal(before, after, err)
	}
}

func scheduleEditInput(w WorkDTO, date *string) EditWorkInput {
	return EditWorkInput{URL: w.URL, Title: w.Title, SiteName: w.SiteName, Notes: w.Notes, ScheduledDate: date}
}

func TestScheduledDateAPIWireAndPersistence(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/schedule-api", Title: "作品"})
	if err != nil || w.ScheduledDate != nil {
		t.Fatal(w, err)
	}
	wire, err := json.Marshal(w)
	if err != nil || !strings.Contains(string(wire), `"scheduledDate":null`) {
		t.Fatal(string(wire), err)
	}
	for _, tc := range []struct{ fragment, want string }{
		{`,"scheduledDate":"2028-02-29"`, "2028-02-29"},
		{"", "2028-02-29"}, {`,"scheduledDate":null`, "2028-02-29"},
		{`,"scheduledDate":""`, ""}, {`,"scheduledDate":"2026-10-30"`, "2026-10-30"},
	} {
		var input EditWorkInput
		if err := json.Unmarshal([]byte(`{"url":"https://example.com/schedule-api","title":"作品"`+tc.fragment+`}`), &input); err != nil {
			t.Fatal(err)
		}
		result, err := a.EditWork(w.ID, input)
		if err != nil || len(result.Warnings) != 0 {
			t.Fatal(result, err)
		}
		w = result.Work
		if tc.want == "" {
			if w.ScheduledDate != nil {
				t.Fatal(w)
			}
		} else if w.ScheduledDate == nil || *w.ScheduledDate != tc.want {
			t.Fatal(w)
		}
	}
	// Browser dispatch is injected: never open a real URL from an API test.
	a.opener = application.NewWorkOpener(a.store, func(string) error { return nil }, time.Now)
	w, err = a.OpenWork(w.ID)
	if err != nil || w.ScheduledDate == nil || *w.ScheduledDate != "2026-10-30" {
		t.Fatal(w, err)
	}
	a.shutdown(context.Background())
	a = testApp(t, dir)
	values, err := a.ListWorks()
	if err != nil || len(values) != 1 || values[0].ScheduledDate == nil || *values[0].ScheduledDate != "2026-10-30" {
		t.Fatal(values, err)
	}
	w = values[0]
	before := w.UpdatedAt
	for _, date := range []string{"2026-02-29", "2026-04-31", "0000-01-01", "2026-1-01", " 2026-10-30", "2026-10-30T00:00:00Z"} {
		result, err := a.EditWork(w.ID, scheduleEditInput(w, &date))
		if errorCode(t, err) != "invalid_input" || result.Work.ID != 0 {
			t.Fatal(result, err)
		}
	}
	values, err = a.ListWorks()
	if err != nil || values[0].UpdatedAt != before || values[0].ScheduledDate == nil || *values[0].ScheduledDate != "2026-10-30" {
		t.Fatal(values, err)
	}
}

func TestScheduledDateStoredErrorIsNotInputError(t *testing.T) {
	a := testApp(t, t.TempDir())
	a.editor = application.NewWorkEditor(appEditRepositoryFunc(func(context.Context, int64, manga.EditWorkInput, time.Time) (manga.Work, error) {
		return manga.Work{}, manga.ErrScheduledDate
	}), time.Now)
	date := "2026-10-30"
	_, err := a.EditWork(1, EditWorkInput{URL: "https://example.com", Title: "作品", ScheduledDate: &date})
	if errorCode(t, err) != "storage_error" {
		t.Fatal(err)
	}
}

func TestAppEditAdmissionClosePolicy(t *testing.T) {
	a := testApp(t, t.TempDir())
	notices := 0
	a.workBusyNotice = func(context.Context) { notices++ }
	end, err := a.workOperations.BeginEdit(1)
	if err != nil {
		t.Fatal(err)
	}
	if !a.beforeClose(context.Background()) || notices != 1 {
		t.Fatal("edit close not rejected", notices)
	}
	if a.coverCleanupPhase.Load() != 0 {
		t.Fatal("refused close discarded pending cleanup")
	}
	other, err := a.workOperations.Begin(2)
	if err != nil {
		t.Fatal("refusal closed gate", err)
	}
	other()
	end()
	if a.beforeClose(context.Background()) {
		t.Fatal("close rejected after result")
	}
	if _, err := a.workOperations.Begin(1); !errors.Is(err, application.ErrWorkClosing) {
		t.Fatal(err)
	}
	if _, err := a.OpenWork(1); errorCode(t, err) != "database_unavailable" {
		t.Fatal(err)
	}
	if _, err := a.SelectWorkCover(1); errorCode(t, err) != "cover_unavailable" {
		t.Fatal(err)
	}
}
