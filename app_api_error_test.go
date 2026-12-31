package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/manga"
	"github.com/asam-masa/manga-update-manager/internal/settings"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func TestStoppedAPIErrorPriorityAndSafety(t *testing.T) {
	for _, partial := range []bool{false, true} {
		cause := errors.Join(storage.ErrDBStopped, manga.ErrWorkNotFound, errors.New("private diagnostic"))
		want := "database_stopped"
		if partial {
			cause = errors.Join(cause, application.ErrAccessSave)
			want = "access_save_failed"
		}
		got := workAPIError(cause)
		if errorCode(t, got) != want {
			t.Fatal(got)
		}
		if !strings.Contains(got.Error(), "再起動して状態を確認") || strings.Contains(got.Error(), "ページを開きました") != partial {
			t.Fatal(got)
		}
		encoded, err := json.Marshal(formatAPIError(got))
		if err != nil || strings.Contains(string(encoded), "private") {
			t.Fatalf("unsafe error: %s %v", encoded, err)
		}
	}
}

type failedDisplayRepository struct{ failure error }

func (r failedDisplayRepository) ShowFutureSchedules(context.Context) (bool, error) {
	return true, r.failure
}
func (r failedDisplayRepository) SetShowFutureSchedules(context.Context, bool) error {
	return r.failure
}

func TestSaveCauseDoesNotHidePartialSuccess(t *testing.T) {
	for _, cause := range []error{manga.ErrWorkNotFound, manga.ErrDuplicateURL, errors.New("private diagnostic")} {
		got := workAPIError(errors.Join(application.ErrAccessSave, cause))
		if errorCode(t, got) != "access_save_failed" || !strings.Contains(got.Error(), "ページを開きました") {
			t.Fatal(got)
		}
	}
}

func (r failedDisplayRepository) DisplaySettings(context.Context) (settings.Display, error) {
	return settings.DefaultDisplay(), r.failure
}
func (r failedDisplayRepository) SetRegistrationFormVisible(context.Context, bool) error {
	return r.failure
}
func (r failedDisplayRepository) WorkListMode(context.Context) (settings.WorkListMode, error) {
	return settings.Cards, r.failure
}
func (r failedDisplayRepository) SetWorkListMode(context.Context, settings.WorkListMode) error {
	return r.failure
}

func (r failedDisplayRepository) WorkSort(context.Context) (settings.WorkSort, error) {
	return settings.RegistrationAsc, r.failure
}
func (r failedDisplayRepository) SetWorkSort(context.Context, settings.WorkSort) error {
	return r.failure
}

func TestDisplayFailureCodesDistinguishStop(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		failure := errors.New("private diagnostic")
		var cause error = failure
		if stopped {
			cause = errors.Join(storage.ErrDBStopped, failure)
		}
		app := NewApp()
		app.ctx = context.Background()
		app.display = application.NewDisplaySettings(failedDisplayRepository{cause})
		_, readErr := app.LoadDisplaySettings()
		saveErr := app.SetRegistrationFormVisible(false)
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
}

func decodeFormattedError(t *testing.T, err error) APIError {
	t.Helper()
	// Reproduce the dispatcher's outer JSON transport before Wails' new Error(string).
	outer, marshalErr := json.Marshal(formatAPIError(err))
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	var wire string
	if err := json.Unmarshal(outer, &wire); err != nil {
		t.Fatal("formatter must return a string", err)
	}
	if !strings.HasPrefix(wire, apiErrorWirePrefix) || len(wire) > apiErrorWireLimit {
		t.Fatal("invalid error envelope")
	}
	var result APIError
	if err := json.Unmarshal([]byte(strings.TrimPrefix(wire, apiErrorWirePrefix)), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestAPIErrorTransportKeepsSafeFields(t *testing.T) {
	want := &APIError{Code: "cover_outcome_unknown", Message: "結果を確認できません。\n再起動してください。"}
	got := decodeFormattedError(t, errors.Join(want, errors.New("private source path")))
	if got != *want {
		t.Fatal(got)
	}
	for _, err := range []error{errors.New("private source path"), &APIError{Code: "invalid_input", Message: strings.Repeat("x", apiErrorWireLimit)}} {
		got := decodeFormattedError(t, err)
		if got.Code != "internal_error" || strings.Contains(got.Message, "private") {
			t.Fatal(got)
		}
	}
}

func TestInitializationFailuresAreSafeAPIErrors(t *testing.T) {
	for _, fail := range []string{"directory", "database"} {
		t.Run(fail, func(t *testing.T) {
			app := NewApp()
			directory := t.TempDir()
			if fail == "database" {
				if err := os.Mkdir(filepath.Join(directory, "manga.sqlite"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			app.dataDirectory = func() (string, error) {
				if fail == "directory" {
					return "", errors.New("private path diagnostic")
				}
				return directory, nil
			}
			app.startup(context.Background())
			defer app.shutdown(context.Background())
			_, err := app.ListWorks()
			if errorCode(t, err) != "database_unavailable" {
				t.Fatal(err)
			}
			_, err = app.CreateWork(CreateWorkInput{})
			if errorCode(t, err) != "database_unavailable" {
				t.Fatal(err)
			}
			encoded, _ := json.Marshal(formatAPIError(err))
			if !strings.Contains(string(encoded), "database_unavailable") || strings.Contains(string(encoded), directory) || strings.Contains(string(encoded), "private") {
				t.Fatalf("unsafe formatted error: %s", encoded)
			}
		})
	}
	if got := decodeFormattedError(t, errors.New("private diagnostic")); got.Code != "internal_error" || strings.Contains(got.Message, "private") {
		t.Fatal(got)
	}
}

func TestStorageFailureBecomesSafeError(t *testing.T) {
	app := testApp(t, t.TempDir())
	if err := app.store.Close(); err != nil {
		t.Fatal(err)
	}
	_, err := app.ListWorks()
	if errorCode(t, err) != "database_stopped" {
		t.Fatal(err)
	}
	_, err = app.CreateWork(CreateWorkInput{URL: "https://example.com/1", Title: "作品"})
	if errorCode(t, err) != "database_stopped" {
		t.Fatal(err)
	}
}
