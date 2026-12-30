package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/settings"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func TestDisplaySettingsAPIReopensAndKeepsWorks(t *testing.T) {
	directory := t.TempDir()
	app := testApp(t, directory)
	value, err := app.LoadDisplaySettings()
	if err != nil || !value.RegistrationFormVisible {
		t.Fatalf("default = %#v, %v", value, err)
	}
	work, err := app.CreateWork(CreateWorkInput{URL: "https://example.com/1", Title: "作品"})
	if err != nil {
		t.Fatal(err)
	}
	if err := app.SetRegistrationFormVisible(false); err != nil {
		t.Fatal(err)
	}
	app.shutdown(context.Background())
	if _, err := app.LoadDisplaySettings(); errorCode(t, err) != "settings_read_failed" {
		t.Fatal(err)
	}
	if err := app.SetRegistrationFormVisible(true); errorCode(t, err) != "settings_save_failed" {
		t.Fatal(err)
	}
	reopened := testApp(t, directory)
	value, err = reopened.LoadDisplaySettings()
	if err != nil || value.RegistrationFormVisible {
		t.Fatalf("reopened = %#v, %v", value, err)
	}
	works, err := reopened.ListWorks()
	if err != nil || len(works) != 1 || works[0] != work {
		t.Fatalf("works = %#v, %v", works, err)
	}
}

func TestDisplaySettingsAPIErrorsDoNotExposeDiagnostics(t *testing.T) {
	app := testApp(t, t.TempDir())
	app.store.Close()
	_, readErr := app.LoadDisplaySettings()
	saveErr := app.SetRegistrationFormVisible(false)
	for _, err := range []error{readErr, saveErr} {
		code := errorCode(t, err)
		if code != "database_stopped" {
			t.Fatal(err)
		}
		encoded, _ := json.Marshal(formatAPIError(err))
		if strings.Contains(string(encoded), "database is closed") {
			t.Fatalf("unsafe error: %s", encoded)
		}
	}
}

func TestFutureSchedulesAPILifecycle(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	db, err := sql.Open("sqlite", filepath.Join(dir, "manga.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if got, err := a.LoadShowFutureSchedules(); err != nil || !got {
		t.Fatal(got, err)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM display_settings").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/future", Title: "予定確認"})
	if err != nil {
		t.Fatal(err)
	}
	date := "2028-02-29"
	edit, err := a.EditWork(w.ID, EditWorkInput{URL: w.URL, Title: w.Title, ScheduledDate: &date})
	if err != nil {
		t.Fatal(err)
	}
	w = edit.Work
	if err := a.SetRegistrationFormVisible(false); err != nil {
		t.Fatal(err)
	}
	if err := a.SetWorkListMode("rows"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetWorkSort("scheduled_date"); err != nil {
		t.Fatal(err)
	}
	for _, visible := range []bool{true, false} {
		if err := a.SetShowFutureSchedules(visible); err != nil {
			t.Fatal(err)
		}
		if got, err := a.LoadShowFutureSchedules(); err != nil || got != visible {
			t.Fatal(got, err)
		}
	}
	a.shutdown(context.Background())
	if _, err := a.LoadShowFutureSchedules(); errorCode(t, err) != "settings_read_failed" {
		t.Fatal(err)
	}
	if err := a.SetShowFutureSchedules(true); errorCode(t, err) != "settings_save_failed" {
		t.Fatal(err)
	}
	reopened := testApp(t, dir)
	if got, err := reopened.LoadShowFutureSchedules(); err != nil || got {
		t.Fatal(got, err)
	}
	if form, err := reopened.LoadDisplaySettings(); err != nil || form.RegistrationFormVisible {
		t.Fatal(form, err)
	}
	if mode, err := reopened.LoadWorkListMode(); err != nil || mode != "rows" {
		t.Fatal(mode, err)
	}
	if order, err := reopened.LoadWorkSort(); err != nil || order != "scheduled_date" {
		t.Fatal(order, err)
	}
	if works, err := reopened.ListWorks(); err != nil || len(works) != 1 || !reflect.DeepEqual(works[0], w) {
		t.Fatal(works, err)
	}
}

func TestFutureSchedulesAPIFailureSafety(t *testing.T) {
	for _, cause := range []error{errors.New("private diagnostic"), context.Canceled, errors.Join(storage.ErrDBStopped, errors.New("private diagnostic"))} {
		a := NewApp()
		a.ctx = context.Background()
		a.display = application.NewDisplaySettings(failedDisplayRepository{cause})
		got, readErr := a.LoadShowFutureSchedules()
		saveErr := a.SetShowFutureSchedules(false)
		if got {
			t.Fatal("returned fallback as saved value on error")
		}
		for _, tc := range []struct {
			err  error
			code string
		}{{readErr, "settings_read_failed"}, {saveErr, "settings_save_failed"}} {
			want := tc.code
			if errors.Is(cause, storage.ErrDBStopped) {
				want = "database_stopped"
			}
			if errorCode(t, tc.err) != want || strings.Contains(tc.err.Error(), "private") || strings.Contains(tc.err.Error(), "canceled") {
				t.Fatal(tc.err)
			}
		}
		if errors.Is(cause, storage.ErrDBStopped) {
			if _, err := a.coverOperations.BeginRead(); !errors.Is(err, application.ErrCoverStopped) {
				t.Fatal(err)
			}
		} else {
			op, err := a.coverOperations.BeginRead()
			if err != nil {
				t.Fatal(err)
			}
			_ = op.End()
		}
	}
	a := NewApp()
	if _, err := a.LoadShowFutureSchedules(); errorCode(t, err) != "settings_read_failed" {
		t.Fatal(err)
	}
	if err := a.SetShowFutureSchedules(true); errorCode(t, err) != "settings_save_failed" {
		t.Fatal(err)
	}
	a = testApp(t, t.TempDir())
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.LoadShowFutureSchedules(); errorCode(t, err) != "database_stopped" {
		t.Fatal(err)
	}
	if err := a.SetShowFutureSchedules(false); errorCode(t, err) != "database_stopped" {
		t.Fatal(err)
	}
}

func TestFutureSchedulesAPIUnknownAndWriteFailure(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	if err := a.SetShowFutureSchedules(false); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "manga.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("PRAGMA ignore_check_constraints=ON; UPDATE display_settings SET show_future_schedules=2; PRAGMA ignore_check_constraints=OFF"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.LoadShowFutureSchedules(); errorCode(t, err) != "settings_read_failed" || !strings.Contains(err.Error(), "未来の予定を表示して続行") {
		t.Fatal(err)
	}
	var raw int
	if err := db.QueryRow("SELECT show_future_schedules FROM display_settings").Scan(&raw); err != nil || raw != 2 {
		t.Fatal(raw, err)
	}
	if err := a.SetShowFutureSchedules(false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TRIGGER reject_future BEFORE UPDATE ON display_settings BEGIN SELECT RAISE(ABORT, 'private diagnostic'); END"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetShowFutureSchedules(true); errorCode(t, err) != "settings_save_failed" || strings.Contains(err.Error(), "private") {
		t.Fatal(err)
	}
	if got, err := a.LoadShowFutureSchedules(); err != nil || got {
		t.Fatal(got, err)
	}
}

func TestWorkListModeAPILifecycle(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	if mode, err := a.LoadWorkListMode(); err != nil || mode != "cards" {
		t.Fatal(mode, err)
	}
	if err := a.SetRegistrationFormVisible(false); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"compact", "rows", "cards"} {
		if err := a.SetWorkListMode(mode); err != nil {
			t.Fatal(err)
		}
		if got, err := a.LoadWorkListMode(); err != nil || got != mode {
			t.Fatal(got, err)
		}
		if form, err := a.LoadDisplaySettings(); err != nil || form.RegistrationFormVisible {
			t.Fatal(form, err)
		}
	}
	if err := a.SetWorkListMode("rows"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetWorkListMode("ROWS"); errorCode(t, err) != "invalid_input" {
		t.Fatal(err)
	}
	a.shutdown(context.Background())
	reopened := testApp(t, dir)
	if mode, err := reopened.LoadWorkListMode(); err != nil || mode != "rows" {
		t.Fatal(mode, err)
	}
	if form, err := reopened.LoadDisplaySettings(); err != nil || form.RegistrationFormVisible {
		t.Fatal(form, err)
	}
	if _, err := a.LoadWorkListMode(); errorCode(t, err) != "settings_read_failed" {
		t.Fatal(err)
	}
	if err := a.SetWorkListMode("rows"); errorCode(t, err) != "settings_save_failed" {
		t.Fatal(err)
	}
}

func TestWorkListModeAPIFailureSafety(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		var cause error = errors.New("private diagnostic")
		if stopped {
			cause = errors.Join(cause, storage.ErrDBStopped)
		}
		a := NewApp()
		a.ctx = context.Background()
		a.display = application.NewDisplaySettings(failedDisplayRepository{cause})
		_, readErr := a.LoadWorkListMode()
		saveErr := a.SetWorkListMode("rows")
		for _, tc := range []struct {
			err  error
			code string
		}{{readErr, "settings_read_failed"}, {saveErr, "settings_save_failed"}} {
			want := tc.code
			if stopped {
				want = "database_stopped"
			}
			if errorCode(t, tc.err) != want || strings.Contains(tc.err.Error(), "private") {
				t.Fatal(tc.err)
			}
		}
	}
	// An unknown stored value follows the read-warning contract, not a write retry.
	a := NewApp()
	a.ctx = context.Background()
	a.display = application.NewDisplaySettings(failedDisplayRepository{settings.ErrWorkListMode})
	if _, err := a.LoadWorkListMode(); errorCode(t, err) != "settings_read_failed" || !strings.Contains(err.Error(), "メモなしカード") {
		t.Fatal(err)
	}
}

func TestWorkSortAPILifecycle(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	if got, err := a.LoadWorkSort(); err != nil || got != "registration_asc" {
		t.Fatal(got, err)
	}
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/sort", Title: "並び順確認"})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetRegistrationFormVisible(false); err != nil {
		t.Fatal(err)
	}
	if err := a.SetWorkListMode("rows"); err != nil {
		t.Fatal(err)
	}
	for _, order := range []string{"registration_asc", "registration_desc", "title_asc", "title_desc", "last_access_asc", "last_access_desc", "scheduled_date"} {
		if err := a.SetWorkSort(order); err != nil {
			t.Fatal(err)
		}
		if got, err := a.LoadWorkSort(); err != nil || got != order {
			t.Fatal(got, err)
		}
	}
	if err := a.SetWorkSort("TITLE_ASC"); errorCode(t, err) != "invalid_input" {
		t.Fatal(err)
	}
	a.shutdown(context.Background())
	if _, err := a.LoadWorkSort(); errorCode(t, err) != "settings_read_failed" {
		t.Fatal(err)
	}
	if err := a.SetWorkSort("title_asc"); errorCode(t, err) != "settings_save_failed" {
		t.Fatal(err)
	}
	reopened := testApp(t, dir)
	if got, err := reopened.LoadWorkSort(); err != nil || got != "scheduled_date" {
		t.Fatal(got, err)
	}
	if form, err := reopened.LoadDisplaySettings(); err != nil || form.RegistrationFormVisible {
		t.Fatal(form, err)
	}
	if mode, err := reopened.LoadWorkListMode(); err != nil || mode != "rows" {
		t.Fatal(mode, err)
	}
	if works, err := reopened.ListWorks(); err != nil || len(works) != 1 || works[0] != w {
		t.Fatal(works, err)
	}
}

func TestWorkSortAPIFailureSafety(t *testing.T) {
	for _, cause := range []error{errors.New("private diagnostic"), settings.ErrWorkSort, errors.Join(storage.ErrDBStopped, errors.New("private diagnostic"))} {
		a := NewApp()
		a.ctx = context.Background()
		a.display = application.NewDisplaySettings(failedDisplayRepository{cause})
		got, readErr := a.LoadWorkSort()
		saveErr := a.SetWorkSort("title_asc")
		if got != "" {
			t.Fatal("returned usable value on failure", got)
		}
		for _, tc := range []struct {
			err  error
			code string
		}{{readErr, "settings_read_failed"}, {saveErr, "settings_save_failed"}} {
			want := tc.code
			if errors.Is(cause, storage.ErrDBStopped) {
				want = "database_stopped"
			} else if errors.Is(cause, settings.ErrWorkSort) && tc.err == saveErr {
				want = "invalid_input"
			}
			if errorCode(t, tc.err) != want || strings.Contains(tc.err.Error(), "private") {
				t.Fatal(tc.err)
			}
		}
	}
	a := testApp(t, t.TempDir())
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := a.LoadWorkSort(); errorCode(t, err) != "database_stopped" {
		t.Fatal(err)
	}
	if err := a.SetWorkSort("title_asc"); errorCode(t, err) != "database_stopped" {
		t.Fatal(err)
	}
}
