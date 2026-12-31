package main

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/manga"
)

type progressRepository struct {
	application.CoverRepository
	beforeUpdate func() error
}

func (r progressRepository) SetWorkCover(ctx context.Context, workID int64, id string, now time.Time) (manga.Work, string, error) {
	if err := r.beforeUpdate(); err != nil {
		return manga.Work{}, "", err
	}
	return r.CoverRepository.SetWorkCover(ctx, workID, id, now)
}

func (r progressRepository) RemoveWorkCover(ctx context.Context, workID int64, now time.Time) (manga.Work, string, error) {
	if err := r.beforeUpdate(); err != nil {
		return manga.Work{}, "", err
	}
	return r.CoverRepository.RemoveWorkCover(ctx, workID, now)
}

func TestCoverProgressDuringRealReferenceUpdate(t *testing.T) {
	for _, kind := range []string{"select", "remove", "failure"} {
		t.Run(kind, func(t *testing.T) {
			a, dir, _, work := coverStopFixture(t)
			id := strings.Repeat("c", 32)
			calls := 0
			repository := progressRepository{a.store, func() error {
				calls++
				got := a.LoadCoverProgress()
				if len(got) != 1 || got[0].OperationID != id || got[0].WorkID != work.ID || !got[0].Timed || got[0].Stage != "updating" {
					t.Error(got)
				}
				data, err := json.Marshal(got)
				if err != nil || strings.Contains(string(data), dir) || strings.Contains(string(data), "source.png") {
					t.Error(string(data), err)
				}
				if kind == "failure" {
					return io.EOF
				}
				return nil
			}}
			a.covers = application.NewCoverImporter(repository, &a.coverOperations, dir, func(context.Context) (string, error) { return filepath.Join(dir, "source.png"), nil }, time.Now)
			a.coverSelectionFinished = func(context.Context, int64, string) {}
			var err error
			if kind == "remove" {
				_, err = a.RemoveWorkCoverWithOperation(work.ID, id)
			} else {
				_, err = a.SelectWorkCoverWithOperation(work.ID, id)
			}
			if (kind == "failure") != (err != nil) || calls != 1 || len(a.LoadCoverProgress()) != 0 {
				t.Fatal(calls, err, a.LoadCoverProgress())
			}
		})
	}
}

func TestBeforeCloseKeepsRunningCoverAPIAndDatabase(t *testing.T) {
	for _, kind := range []string{"select", "remove", "failure"} {
		t.Run(kind, func(t *testing.T) {
			a, dir, _, work := coverStopFixture(t)
			notices := 0
			a.coverBusyNotice = func(context.Context) { notices++ }
			a.coverSelectionFinished = func(context.Context, int64, string) {}
			repository := progressRepository{a.store, func() error {
				for range 2 {
					if !a.beforeClose(context.Background()) {
						t.Error("running update allowed close")
					}
				}
				if _, err := a.ListWorks(); err != nil {
					t.Error("close attempt stopped database", err)
				}
				if kind == "failure" {
					return io.EOF
				}
				return nil
			}}
			a.covers = application.NewCoverImporter(repository, &a.coverOperations, dir, func(context.Context) (string, error) { return filepath.Join(dir, "source.png"), nil }, time.Now)
			id := strings.Repeat("d", 32)
			var err error
			if kind == "remove" {
				_, err = a.RemoveWorkCoverWithOperation(work.ID, id)
			} else {
				_, err = a.SelectWorkCoverWithOperation(work.ID, id)
			}
			if (kind == "failure") != (err != nil) || notices != 2 {
				t.Fatal(err, notices)
			}
			if len(a.LoadCoverProgress()) != 0 {
				t.Fatal("finished operation retained")
			}
			if _, err := a.ListWorks(); err != nil {
				t.Fatal("result did not preserve database", err)
			}
			if a.beforeClose(context.Background()) || notices != 2 {
				t.Fatal("completed operation still refuses close", notices)
			}
		})
	}
}

func TestCoverProgressReadDoesNotWaitForAppLifetime(t *testing.T) {
	a := NewApp()
	a.mu.Lock()
	done := make(chan []CoverProgressDTO, 1)
	go func() { done <- a.LoadCoverProgress() }()
	select {
	case got := <-done:
		encoded, err := json.Marshal(got)
		if err != nil || string(encoded) != "[]" {
			t.Error(string(encoded), err)
		}
	case <-time.After(5 * time.Second):
		t.Error("progress waited for App lifetime lock")
	}
	a.mu.Unlock()
}

func TestCoverProgressAPICancelRejectAndLegacy(t *testing.T) {
	a := NewApp()
	a.dataDirectory = func() (string, error) { return t.TempDir(), nil }
	var id string
	a.chooseCover = func(context.Context) (string, error) {
		if id != "" {
			got := a.LoadCoverProgress()
			if len(got) != 1 || got[0].OperationID != id || got[0].Stage != "choosing" || got[0].Timed {
				t.Error(got)
			}
			if _, err := a.RemoveWorkCoverWithOperation(2, id); errorCode(t, err) != "cover_busy" {
				t.Error(err)
			}
			if len(a.LoadCoverProgress()) != 1 {
				t.Error("duplicate retired first request")
			}
		} else if len(a.LoadCoverProgress()) != 0 {
			t.Error("legacy API published progress")
		}
		return "", nil
	}
	a.coverSelectionFinished = func(context.Context, int64, string) {}
	a.startup(context.Background())
	defer a.shutdown(context.Background())
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	work, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/progress", Title: "Synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"", "path/private", strings.Repeat("A", 32)} {
		if _, err := a.RemoveWorkCoverWithOperation(work.ID, invalid); errorCode(t, err) != "invalid_input" {
			t.Fatal(err)
		}
	}
	id = strings.Repeat("a", 32)
	result, err := a.SelectWorkCoverWithOperation(work.ID, id)
	if err != nil || !result.Cancelled || len(a.LoadCoverProgress()) != 0 {
		t.Fatal(result, err)
	}
	if _, err := a.SelectWorkCoverWithOperation(work.ID+99, id); errorCode(t, err) != "work_not_found" || len(a.LoadCoverProgress()) != 0 {
		t.Fatal(err)
	}
	id = ""
	if _, err := a.SelectWorkCover(work.ID); err != nil {
		t.Fatal(err)
	}
	removed, err := a.RemoveWorkCoverWithOperation(work.ID, strings.Repeat("b", 32))
	if err != nil || removed.Work.ID != work.ID || len(a.LoadCoverProgress()) != 0 {
		t.Fatal(removed, err)
	}
}
