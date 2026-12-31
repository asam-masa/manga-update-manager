package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/manga"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func TestSelectWorkCoverAPI(t *testing.T) {
	dir := t.TempDir()
	var source bytes.Buffer
	if err := png.Encode(&source, image.NewNRGBA(image.Rect(0, 0, 3, 4))); err != nil {
		t.Fatal(err)
	}
	sourcePath := filepath.Join(dir, "source.png")
	if err := os.WriteFile(sourcePath, source.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	app := NewApp()
	app.dataDirectory = func() (string, error) { return dir, nil }
	selected := sourcePath
	app.chooseCover = func(context.Context) (string, error) { return selected, nil }
	app.startup(context.Background())
	if _, err := app.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	defer app.shutdown(context.Background())
	work, err := app.CreateWork(CreateWorkInput{URL: "https://example.com/synthetic", Title: "Synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	selected = ""
	cancelled, err := app.SelectWorkCover(work.ID)
	if err != nil || !cancelled.Cancelled || cancelled.Work != nil || len(cancelled.Warnings) != 0 {
		t.Fatal(cancelled, err)
	}
	encoded, _ := json.Marshal(cancelled)
	if !strings.Contains(string(encoded), `"warnings":[]`) || !strings.Contains(string(encoded), `"work":null`) {
		t.Fatal(string(encoded))
	}
	selected = sourcePath
	first, err := app.SelectWorkCover(work.ID)
	if err != nil || first.Work == nil || first.Cancelled || len(first.Warnings) != 0 {
		t.Fatal(first, err)
	}
	second, err := app.SelectWorkCover(work.ID)
	if err != nil || second.Work == nil || first.Work.ThumbnailPath == second.Work.ThumbnailPath || len(second.Warnings) != 0 {
		t.Fatal(second, err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(first.Work.ThumbnailPath))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old unreferenced managed image remains", err)
	}
	after, err := os.ReadFile(sourcePath)
	if err != nil || !bytes.Equal(after, source.Bytes()) {
		t.Fatal("source changed", err)
	}
	encoded, _ = json.Marshal(second)
	if strings.Contains(string(encoded), sourcePath) {
		t.Fatal("source path exposed")
	}
	removed, err := app.RemoveWorkCover(work.ID)
	if err != nil || removed.Work.ThumbnailPath != "" || len(removed.Warnings) != 0 {
		t.Fatal(removed, err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(second.Work.ThumbnailPath))); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("removed image remains", err)
	}
	encoded, _ = json.Marshal(removed)
	if !strings.Contains(string(encoded), `"warnings":[]`) || strings.Contains(string(encoded), `"cancelled"`) || strings.Contains(string(encoded), sourcePath) {
		t.Fatal(string(encoded))
	}
	again, err := app.RemoveWorkCover(work.ID)
	if err != nil || again.Work.UpdatedAt != removed.Work.UpdatedAt || len(again.Warnings) != 0 {
		t.Fatal("no-op removal changed result", again, err)
	}
	after, err = os.ReadFile(sourcePath)
	if err != nil || !bytes.Equal(after, source.Bytes()) {
		t.Fatal("removal changed source", err)
	}
	if _, err := app.RemoveWorkCover(0); errorCode(t, err) != "invalid_input" {
		t.Fatal(err)
	}
	if _, err := app.RemoveWorkCover(work.ID + 1); errorCode(t, err) != "work_not_found" {
		t.Fatal(err)
	}
	if err := app.store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ListWorks(); errorCode(t, err) != "database_stopped" {
		t.Fatal(err)
	}
	if _, err := app.SelectWorkCover(work.ID); errorCode(t, err) != "cover_unavailable" {
		t.Fatal("DB error not observed by image gate", err)
	}
	if _, err := app.RemoveWorkCover(work.ID); errorCode(t, err) != "cover_unavailable" {
		t.Fatal(err)
	}
}

func TestSelectWorkCoverOperationNotification(t *testing.T) {
	app := NewApp()
	app.dataDirectory = func() (string, error) { return t.TempDir(), nil }
	choices := 0
	app.chooseCover = func(context.Context) (string, error) { choices++; return "", nil }
	var received []string
	var receivedWork []int64
	app.coverSelectionFinished = func(_ context.Context, id int64, operation string) {
		received = append(received, operation)
		receivedWork = append(receivedWork, id)
	}
	app.startup(context.Background())
	defer app.shutdown(context.Background())
	if _, err := app.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	work, err := app.CreateWork(CreateWorkInput{URL: "https://example.com/notification", Title: "Synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "secret/path", "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", "0000000000000000000000000000000g"} {
		if _, err := app.SelectWorkCoverWithOperation(work.ID, id); err == nil {
			t.Fatal("invalid ID accepted")
		}
	}
	if choices != 0 || len(received) != 0 {
		t.Fatal("invalid ID opened chooser or emitted event")
	}
	for _, id := range []string{"00000000000000000000000000000001", "00000000000000000000000000000002"} {
		result, err := app.SelectWorkCoverWithOperation(work.ID, id)
		if err != nil || !result.Cancelled || result.Work != nil {
			t.Fatal(result, err)
		}
	}
	if len(received) != 2 || received[0] != "00000000000000000000000000000001" || received[1] != "00000000000000000000000000000002" || receivedWork[0] != work.ID || receivedWork[1] != work.ID {
		t.Fatal(received, receivedWork)
	}
	if _, err := app.SelectWorkCover(work.ID); err != nil {
		t.Fatal(err)
	}
	if len(received) != 2 {
		t.Fatal("legacy API emitted notification")
	}
}

func TestBeforeCloseWithImageOperation(t *testing.T) {
	app := NewApp()
	notices := 0
	app.coverBusyNotice = func(context.Context) { notices++ }
	op, err := app.coverOperations.BeginChange(1, true)
	if err != nil {
		t.Fatal(err)
	}
	if !app.beforeClose(context.Background()) || notices != 1 {
		t.Fatal("close not refused")
	}
	if err := op.End(); err != nil {
		t.Fatal(err)
	}
	if app.beforeClose(context.Background()) || notices != 1 {
		t.Fatal("close still refused")
	}
	if _, err := app.coverOperations.BeginChange(1, true); !errors.Is(err, application.ErrCoverClosing) {
		t.Fatal(err)
	}
}

func TestRemoveWorkCoverWarningsAndErrorSafety(t *testing.T) {
	dir := t.TempDir()
	app := NewApp()
	app.dataDirectory = func() (string, error) { return dir, nil }
	app.startup(context.Background())
	if _, err := app.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	defer app.shutdown(context.Background())
	work, err := app.CreateWork(CreateWorkInput{URL: "https://example.com/legacy", Title: "Legacy", ThumbnailPath: "legacy/original.png"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := app.RemoveWorkCover(work.ID)
	if err != nil || result.Work.ThumbnailPath != "" || len(result.Warnings) != 1 || result.Warnings[0].Code != "cover_cleanup_failed" || !strings.HasPrefix(result.Warnings[0].Message, "画像を解除しましたが、") {
		t.Fatal(result, err)
	}
	encoded, err := json.Marshal(result)
	if err != nil || strings.Contains(string(encoded), dir) || strings.Contains(string(encoded), "legacy/original.png") {
		t.Fatal(string(encoded), err)
	}
	// A zero injected clock reaches an ordinary Store rejection, not a commit.
	app.covers = application.NewCoverImporter(app.store, &app.coverOperations, dir, nil, func() time.Time { return time.Time{} })
	if _, err := app.RemoveWorkCover(work.ID); errorCode(t, err) != "cover_remove_failed" || strings.Contains(err.Error(), dir) {
		t.Fatal(err)
	}
	if _, err := NewApp().RemoveWorkCover(work.ID); errorCode(t, err) != "database_unavailable" {
		t.Fatal(err)
	}
}

func TestCoverAPIErrorSafety(t *testing.T) {
	for _, tc := range []struct {
		failure error
		code    string
	}{
		{errors.Join(storage.ErrWorkCoverOutcomeUnknown, storage.ErrDBStopped), "cover_outcome_unknown"},
		{platform.ErrCoverRelease, "cover_unavailable"},
		{application.ErrCoverBusy, "cover_busy"},
		{errors.New("private source path"), "cover_import_failed"},
	} {
		got := coverAPIError(errors.Join(tc.failure, errors.New("private source path")))
		if errorCode(t, got) != tc.code || strings.Contains(got.Error(), "private") {
			t.Fatal(got)
		}
	}
}

type referenceWaitContext struct {
	context.Context
	checked chan struct{}
	once    sync.Once
}

func (c *referenceWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.checked) })
	return c.Context.Done()
}

type referenceCreateRepository struct {
	application.WorkRepository
	entered chan struct{}
}

func (r referenceCreateRepository) CreateWork(ctx context.Context, work manga.Work) (manga.Work, error) {
	r.entered <- struct{}{}
	return r.WorkRepository.CreateWork(ctx, work)
}

func TestCreateWorkJoinsImageReferenceGate(t *testing.T) {
	app := NewApp()
	app.dataDirectory = func() (string, error) { return t.TempDir(), nil }
	app.startup(context.Background())
	defer app.shutdown(context.Background())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	wait := &referenceWaitContext{Context: ctx, checked: make(chan struct{})}
	app.ctx = wait
	entered := make(chan struct{}, 1)
	app.works = application.NewWorks(referenceCreateRepository{app.store, entered}, time.Now)
	unlock, err := app.coverOperations.LockReferences(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	done := make(chan error, 1)
	go func() {
		_, err := app.CreateWork(CreateWorkInput{URL: "https://example.com/ref", Title: "Synthetic", ThumbnailPath: "covers/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.png"})
		done <- err
	}()
	select {
	case <-wait.checked:
	case <-time.After(10 * time.Second):
		t.Fatal("registration did not reach reference wait")
	}
	select {
	case <-entered:
		t.Fatal("registration repository started inside another reference section")
	default:
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("cancelled registration succeeded")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("reference wait ignored cancellation")
	}
	unlock()
	app.ctx = context.Background()
	app.coverOperations.Stop()
	if _, err := app.CreateWork(CreateWorkInput{URL: "https://example.com/ref", Title: "Synthetic"}); err != nil {
		t.Fatal("image-only stop prevented registration", err)
	}
}

type coverStopRepository struct {
	application.CoverRepository
	afterConfirm func(context.Context) error
}

func (r coverStopRepository) ConfirmManagedCover(ctx context.Context, id string, info storage.ManagedCoverInfo) error {
	if err := r.CoverRepository.ConfirmManagedCover(ctx, id, info); err != nil {
		return err
	}
	return r.afterConfirm(ctx)
}

func coverStopFixture(t *testing.T) (*App, string, []byte, WorkDTO) {
	t.Helper()
	app, dir := coverHTTPFixture(t)
	var source bytes.Buffer
	if err := png.Encode(&source, image.NewNRGBA(image.Rect(0, 0, 3, 4))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "source.png"), source.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	work, err := app.CreateWork(CreateWorkInput{URL: "https://example.com/stop-probe", Title: "Synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	result, err := app.SelectWorkCover(work.ID)
	if err != nil || result.Work == nil {
		t.Fatal(result, err)
	}
	return app, dir, source.Bytes(), *result.Work
}

func TestCoverAPIRealCommitBusyPreservesBothImages(t *testing.T) {
	app, dir, source, before := coverStopFixture(t)
	oldPath := filepath.Join(dir, filepath.FromSlash(before.ThumbnailPath))
	old, err := os.ReadFile(oldPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	observer, err := sql.Open("sqlite", filepath.Join(dir, "manga.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer observer.Close()
	var read *sql.Tx
	defer func() {
		if read != nil {
			_ = read.Rollback()
		}
	}()
	repository := coverStopRepository{CoverRepository: app.store, afterConfirm: func(ctx context.Context) error {
		var err error
		read, err = observer.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		var title string
		return read.QueryRowContext(ctx, "SELECT title FROM works WHERE id=?", before.ID).Scan(&title)
	}}
	app.ctx = ctx
	app.coverSelectionFinished = func(context.Context, int64, string) {} // No Wails event loop in this API test.
	app.covers = application.NewCoverImporter(repository, &app.coverOperations, dir, app.chooseCover, time.Now)
	result, err := app.SelectWorkCoverWithOperation(before.ID, strings.Repeat("a", 32))
	if errorCode(t, err) != "cover_outcome_unknown" || result.Work != nil || result.Cancelled {
		t.Fatal(result, err)
	}
	if safe := decodeFormattedError(t, err); safe.Code != "cover_outcome_unknown" || safe.Message != err.Error() {
		t.Fatal("outcome lost during error formatting", safe)
	}
	if !strings.Contains(err.Error(), "再起動") || strings.Contains(err.Error(), dir) {
		t.Fatal("unsafe outcome message", err)
	}
	if err := read.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.ListWorks(); errorCode(t, err) != "database_stopped" {
		t.Fatal(err)
	}
	if _, err := app.CreateWork(CreateWorkInput{URL: "https://example.com/rejected", Title: "Rejected"}); errorCode(t, err) != "database_stopped" {
		t.Fatal(err)
	}
	if _, err := app.SelectWorkCover(before.ID); errorCode(t, err) != "cover_unavailable" {
		t.Fatal(err)
	}
	if _, err := app.RemoveWorkCover(before.ID); errorCode(t, err) != "cover_unavailable" {
		t.Fatal(err)
	}
	files, err := os.ReadDir(filepath.Join(dir, "covers"))
	if err != nil || len(files) != 2 {
		t.Fatal("new/old output not retained", files, err)
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(dir, "covers", file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := png.Decode(bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
	}
	if after, err := os.ReadFile(oldPath); err != nil || !bytes.Equal(after, old) {
		t.Fatal("old image changed", err)
	}
	if after, err := os.ReadFile(filepath.Join(dir, "source.png")); err != nil || !bytes.Equal(after, source) {
		t.Fatal("source changed", err)
	}
	// Reopen without startup cleanup: inspect the real stored outcome, not an API retry.
	app.shutdown(ctx)
	reopened, err := storage.Open(ctx, filepath.Join(dir, "manga.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	stored, err := reopened.WorkByID(ctx, before.ID)
	if err != nil || !reflect.DeepEqual(workDTO(stored), before) {
		t.Fatal("stored work changed", stored, err)
	}
	records, err := reopened.ListManagedCovers(ctx)
	if err != nil || len(records) != 2 {
		t.Fatal("management records lost", records, err)
	}
}

func TestCoverAPIImageOnlyStopKeepsDatabaseUsable(t *testing.T) {
	app, dir, source, before := coverStopFixture(t)
	// A synthetic release marker at the chooser boundary, not a real Close fault.
	choose := func(context.Context) (string, error) {
		return "", errors.Join(platform.ErrCoverRelease, errors.New("private source path"))
	}
	app.covers = application.NewCoverImporter(app.store, &app.coverOperations, dir, choose, time.Now)
	result, err := app.SelectWorkCover(before.ID)
	if errorCode(t, err) != "cover_unavailable" || result.Work != nil {
		t.Fatal(result, err)
	}
	if safe := decodeFormattedError(t, err); safe.Code != "cover_unavailable" || safe.Message != err.Error() {
		t.Fatal("image stop lost during error formatting", safe)
	}
	if strings.Contains(err.Error(), "private") {
		t.Fatal("internal error exposed", err)
	}
	if _, err := app.RemoveWorkCover(before.ID); errorCode(t, err) != "cover_unavailable" {
		t.Fatal(err)
	}
	works, err := app.ListWorks()
	if err != nil || len(works) != 1 || !reflect.DeepEqual(works[0], before) {
		t.Fatal(works, err)
	}
	if _, err := app.CreateWork(CreateWorkInput{URL: "https://example.com/still-usable", Title: "Still usable"}); err != nil {
		t.Fatal(err)
	}
	if after, err := os.ReadFile(filepath.Join(dir, "source.png")); err != nil || !bytes.Equal(after, source) {
		t.Fatal("source changed", err)
	}
	files, err := os.ReadDir(filepath.Join(dir, "covers"))
	if err != nil || len(files) != 1 {
		t.Fatal("image files changed", files, err)
	}
	encoded, err := json.Marshal(result)
	if err != nil || strings.Contains(string(encoded), dir) {
		t.Fatal(string(encoded), err)
	}
}

func TestAppWorkReservationReleaseAndImageOnlyStop(t *testing.T) {
	directory := t.TempDir()
	a := testApp(t, directory)
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/failure", Title: "Failure"})
	if err != nil {
		t.Fatal(err)
	}
	a.covers = application.NewCoverImporter(a.store, &a.coverOperations, directory, func(context.Context) (string, error) {
		return "", errors.New("synthetic selection failure")
	}, time.Now)
	if _, err := a.SelectWorkCover(w.ID); err == nil {
		t.Fatal("expected failure")
	}
	end, err := a.workOperations.BeginEdit(w.ID)
	if err != nil {
		t.Fatal("failure leaked reservation", err)
	}
	end()
	a.coverOperations.Stop()
	if _, err := a.SelectWorkCover(w.ID); errorCode(t, err) != "cover_unavailable" {
		t.Fatal(err)
	}
	end, err = a.workOperations.BeginEdit(w.ID)
	if err != nil {
		t.Fatal("image-only stop disabled work admission", err)
	}
	end()
	if _, err := a.ListWorks(); err != nil {
		t.Fatal("image-only stop disabled DB", err)
	}
}
