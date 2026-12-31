package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/manga"
)

func TestAppStatus(t *testing.T) {
	app := NewApp()
	if got := app.Status(); got != "ready" {
		t.Fatalf("Status() = %q, want %q", got, "ready")
	}
}

func testApp(t *testing.T, directory string) *App {
	t.Helper()
	app := NewApp()
	app.dataDirectory = func() (string, error) { return directory, nil }
	app.startup(context.Background())
	t.Cleanup(func() { app.shutdown(context.Background()) })
	return app
}

func errorCode(t *testing.T, err error) string {
	t.Helper()
	var apiError *APIError
	if !errors.As(err, &apiError) {
		t.Fatalf("expected APIError: %v", err)
	}
	return apiError.Code
}

func TestWorkAPILifecycle(t *testing.T) {
	directory := t.TempDir()
	app := testApp(t, directory)
	list, err := app.ListWorks()
	encoded, _ := json.Marshal(list)
	if err != nil || string(encoded) != "[]" {
		t.Fatalf("empty list = %s, %v", encoded, err)
	}
	for _, url := range []string{"https://example.com/z", "https://example.com/a"} {
		work, err := app.CreateWork(CreateWorkInput{URL: url, Title: " 作品 ", Notes: " メモ "})
		if err != nil || work.Title != "作品" || work.Notes != "メモ" || !strings.HasSuffix(work.CreatedAt, "+09:00") {
			t.Fatalf("create = %#v, %v", work, err)
		}
		if _, err := time.Parse(time.RFC3339Nano, work.CreatedAt); err != nil {
			t.Fatal(err)
		}
	}
	list, err = app.ListWorks()
	if err != nil || len(list) != 2 || list[0].ID >= list[1].ID || list[0].URL != "https://example.com/z" {
		t.Fatalf("list = %#v, %v", list, err)
	}
	_, err = app.CreateWork(CreateWorkInput{URL: list[0].URL, Title: "重複"})
	if errorCode(t, err) != "duplicate_url" {
		t.Fatal(err)
	}
	_, err = app.CreateWork(CreateWorkInput{})
	if errorCode(t, err) != "invalid_input" {
		t.Fatal(err)
	}
	app.shutdown(context.Background())
	if _, err := app.ListWorks(); errorCode(t, err) != "database_unavailable" {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(directory, "manga.sqlite")); err != nil {
		t.Fatal(err)
	}
	reopened := testApp(t, directory)
	list, err = reopened.ListWorks()
	if err != nil || len(list) != 2 {
		t.Fatalf("reopen = %#v, %v", list, err)
	}
}

func TestWorkDTOKeepsInstantAndNanoseconds(t *testing.T) {
	now := time.Date(2026, 10, 5, 18, 30, 0, 123, time.UTC)
	dto := workDTO(manga.Work{CreatedAt: now, UpdatedAt: now})
	if dto.CreatedAt != "2026-10-06T03:30:00.000000123+09:00" || dto.UpdatedAt != dto.CreatedAt {
		t.Fatalf("Japan DTO = %#v", dto)
	}
}

func TestAccessAPI(t *testing.T) {
	directory := t.TempDir()
	app := NewApp()
	app.dataDirectory = func() (string, error) { return directory, nil }
	app.openURL = func(string) error { return nil }
	app.startup(context.Background())
	defer app.shutdown(context.Background())
	work, err := app.CreateWork(CreateWorkInput{URL: "https://example.com", Title: "作品"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(work)
	if !strings.Contains(string(raw), `"lastAccessedAt":null`) {
		t.Fatal(string(raw))
	}
	at := time.Date(2026, 10, 9, 3, 0, 0, 123, time.UTC)
	app.opener = application.NewWorkOpener(app.store, app.openURL, func() time.Time { return at })
	opened, err := app.OpenWork(work.ID)
	if err != nil || opened.LastAccessedAt == nil || *opened.LastAccessedAt != "2026-10-09T12:00:00.000000123+09:00" {
		t.Fatal(opened, err)
	}
	app.opener = application.NewWorkOpener(app.store, func(string) error { return errors.New("private diagnostic") }, time.Now)
	if _, err = app.OpenWork(work.ID); errorCode(t, err) != "browser_open_failed" {
		t.Fatal(err)
	}
	list, err := app.ListWorks()
	if err != nil || *list[0].LastAccessedAt != *opened.LastAccessedAt {
		t.Fatal(list, err)
	}
	app.opener = application.NewWorkOpener(app.store, func(string) error { return app.store.Close() }, time.Now)
	if _, err = app.OpenWork(work.ID); errorCode(t, err) != "access_save_failed" {
		t.Fatal(err)
	}
	if !strings.Contains(err.Error(), "ページを開きました") || !strings.Contains(err.Error(), "再起動して状態を確認") {
		t.Fatal("lost partial success or stop notice", err)
	}
	if _, err := app.OpenWork(work.ID); errorCode(t, err) != "database_stopped" {
		t.Fatal("launch after stop", err)
	}
	app.shutdown(context.Background())
	// A restart creates a fresh App; a stopped App cannot reopen its database.
	app = testApp(t, directory)
	app.openURL = func(string) error { return nil }
	list, err = app.ListWorks()
	if err != nil || *list[0].LastAccessedAt != *opened.LastAccessedAt {
		t.Fatal(list, err)
	}
	if _, err = app.OpenWork(999); errorCode(t, err) != "work_not_found" {
		t.Fatal(err)
	}
	app.shutdown(context.Background())
	if _, err = app.OpenWork(work.ID); errorCode(t, err) != "database_unavailable" {
		t.Fatal(err)
	}
}
