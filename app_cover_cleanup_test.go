package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

type cleanupListBlock struct {
	application.CoverRepository
	entered chan struct{}
	release chan struct{}
}

func (r cleanupListBlock) ListManagedCovers(ctx context.Context) ([]storage.ManagedCover, error) {
	close(r.entered)
	select {
	case <-r.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return r.CoverRepository.ListManagedCovers(ctx)
}

func TestStartupCleanupWaitsJoinsAndKeepsDatabaseUntilRelease(t *testing.T) {
	app := NewApp()
	dir := t.TempDir()
	app.dataDirectory = func() (string, error) { return dir, nil }
	app.startup(context.Background())
	defer app.shutdown(context.Background())
	if _, err := app.SelectWorkCover(1); errorCode(t, err) != "cover_busy" {
		t.Fatal(err)
	}
	app.coverBusyNotice = func(context.Context) {}
	if err := app.store.ReserveManagedCover(context.Background(), strings.Repeat("a", 32)); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	app.covers = application.NewCoverImporter(cleanupListBlock{app.store, entered, release}, &app.coverOperations, dir, nil, time.Now)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		warnings, err := app.LoadCoverWarnings()
		if err != nil || len(warnings) != 1 || warnings[0].Code != "cover_cleanup_unverified" {
			t.Error(warnings, err)
		}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("cleanup not started")
	}
	progress := app.LoadCoverProgress()
	if len(progress) != 1 || progress[0].OperationID != "startup-cleanup" || progress[0].Kind != "cleanup" || progress[0].Stage != "checking" || !progress[0].Timed {
		t.Error("running cleanup not observable", progress)
	}
	if !app.beforeClose(context.Background()) {
		t.Fatal("running cleanup allowed close")
	}
	if _, err := app.ListWorks(); err != nil {
		t.Fatal("cleanup prevented normal DB read", err)
	}
	closed := make(chan struct{})
	go func() { app.shutdown(context.Background()); close(closed) }()
	select {
	case <-closed:
		t.Fatal("DB closed during cleanup")
	default:
	}
	close(release)
	wg.Wait()
	if len(app.LoadCoverProgress()) != 0 {
		t.Error("finished cleanup retained")
	}
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("shutdown deadlock")
	}
	app.startup(context.Background())
	if app.store != nil {
		t.Fatal("delayed startup reopened DB")
	}
}

func TestStartupCleanupWarningsAreRetainedCopiesAndSafe(t *testing.T) {
	app := testApp(t, t.TempDir())
	if err := app.store.ReserveManagedCover(context.Background(), strings.Repeat("b", 32)); err != nil {
		t.Fatal(err)
	}
	got, err := app.LoadCoverWarnings()
	if err != nil || len(got) != 1 {
		t.Fatal(got, err)
	}
	got[0].Message = "caller mutation"
	again, err := app.LoadCoverWarnings()
	if err != nil || len(again) != 1 || again[0].Message == "caller mutation" {
		t.Fatal(again, err)
	}
	data, _ := json.Marshal(again)
	if strings.Contains(string(data), "records.sqlite") || strings.Contains(string(data), strings.Repeat("b", 32)) {
		t.Fatal(string(data))
	}
	if app.beforeClose(context.Background()) {
		t.Fatal("completed cleanup prevents close")
	}
}

func TestStartupCleanupConcurrentCallsJoin(t *testing.T) {
	app := testApp(t, t.TempDir())
	entered, release := make(chan struct{}), make(chan struct{})
	app.covers = application.NewCoverImporter(cleanupListBlock{app.store, entered, release}, &app.coverOperations, t.TempDir(), nil, time.Now)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			warnings, err := app.LoadCoverWarnings()
			if err != nil || warnings == nil || len(warnings) != 0 {
				t.Error(warnings, err)
			}
		}()
	}
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("not started")
	}
	close(release)
	wg.Wait()
	warnings, err := app.LoadCoverWarnings()
	if err != nil || warnings == nil || len(warnings) != 0 {
		t.Fatal(warnings, err)
	}
}

func TestStartupCleanupDatabaseStopWarning(t *testing.T) {
	app := testApp(t, t.TempDir())
	if err := app.store.Close(); err != nil {
		t.Fatal(err)
	}
	warnings, err := app.LoadCoverWarnings()
	if err != nil || len(warnings) != 1 || warnings[0].Code != "database_stopped" {
		t.Fatal(warnings, err)
	}
	if _, err := app.SelectWorkCover(1); errorCode(t, err) != "cover_unavailable" {
		t.Fatal(err)
	}
}

func TestCloseBeforeCleanupStartsDoesNotTrapWindow(t *testing.T) {
	app := testApp(t, t.TempDir())
	app.coverBusyNotice = func(context.Context) { t.Fatal("pending cleanup reported as running") }
	if app.beforeClose(context.Background()) {
		t.Fatal("pending-only cleanup trapped close")
	}
	// A late frontend request must not start cleanup after close was accepted.
	entered, release := make(chan struct{}), make(chan struct{})
	close(release)
	app.covers = application.NewCoverImporter(cleanupListBlock{app.store, entered, release}, &app.coverOperations, t.TempDir(), nil, time.Now)
	if _, err := app.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
		t.Fatal("late request started cleanup after close")
	default:
	}
}

func TestLoadCoverWarningsWaitsForStartupAndShutdown(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		app := NewApp()
		app.dataDirectory = func() (string, error) { return t.TempDir(), nil }
		done := make(chan error, 1)
		go func() { _, err := app.LoadCoverWarnings(); done <- err }()
		select {
		case <-done:
			t.Fatal("load did not wait for startup")
		default:
		}
		if shutdown {
			app.shutdown(context.Background())
		} else {
			app.startup(context.Background())
		}
		select {
		case err := <-done:
			if (err != nil) != shutdown {
				t.Fatal(err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("load stuck")
		}
		app.shutdown(context.Background())
	}
}

func TestCleanupBackupRefusalKeepsFirstExecution(t *testing.T) {
	a := testApp(t, t.TempDir())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.ctx = ctx
	if err := a.store.ReserveManagedCover(ctx, strings.Repeat("a", 32)); err != nil {
		t.Fatal(err)
	}
	op, err := a.operationGate.BeginBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer op.End()
	if _, err := a.LoadCoverWarnings(); errorCode(t, err) != "backup_in_progress" {
		t.Fatal(err)
	}
	if a.coverCleanupPhase.Load() != 0 || len(a.LoadCoverProgress()) != 0 {
		t.Fatal("refused cleanup started")
	}
	op.End()
	warnings, err := a.LoadCoverWarnings()
	if err != nil || len(warnings) != 1 || warnings[0].Code != "cover_cleanup_unverified" {
		t.Fatal("first cleanup consumed by refusal", warnings, err)
	}
	again, err := a.LoadCoverWarnings()
	if err != nil || len(again) != 1 {
		t.Fatal(again, err)
	}
}

func TestBackupWaitsForCleanupAndWarningPublication(t *testing.T) {
	dir := t.TempDir()
	a := testApp(t, dir)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	a.ctx = ctx
	if err := a.store.ReserveManagedCover(ctx, strings.Repeat("b", 32)); err != nil {
		t.Fatal(err)
	}
	entered, release := make(chan struct{}), make(chan struct{})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	a.covers = application.NewCoverImporter(cleanupListBlock{a.store, entered, release}, &a.coverOperations, dir, nil, time.Now)
	type result struct {
		warnings []CoverWarningDTO
		err      error
	}
	done := make(chan result, 1)
	go func() { w, err := a.LoadCoverWarnings(); done <- result{w, err} }()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	type outcome struct {
		op  *application.BackupOperation
		err error
	}
	ready := make(chan outcome, 1)
	go func() { op, err := a.operationGate.BeginBackup(ctx); ready <- outcome{op, err} }()
	waitAppGate(t, a, application.ErrOperationsPaused)
	if _, err := a.LoadCoverWarnings(); errorCode(t, err) != "backup_in_progress" {
		t.Fatal(err)
	}
	if len(a.LoadCoverProgress()) != 1 {
		t.Fatal("cleanup progress unavailable")
	}
	select {
	case <-ready:
		t.Fatal("backup passed running cleanup")
	default:
	}
	close(release)
	select {
	case r := <-done:
		if r.err != nil || len(r.warnings) != 1 {
			t.Fatal(r)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case r := <-ready:
		if r.err != nil || r.op == nil {
			t.Fatalf("backup %#v", r)
		}
		defer r.op.End()
		if !a.mu.TryLock() {
			t.Fatal("App lock retained")
		}
		a.mu.Unlock()
		if len(a.LoadCoverProgress()) != 0 {
			t.Fatal("progress retained")
		}
		cover, err := a.coverOperations.BeginChange(1, true)
		if err != nil {
			t.Fatal("cleanup ticket retained", err)
		}
		if err := cover.End(); err != nil {
			t.Fatal(err)
		}
		r.op.End()
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	warnings, err := a.LoadCoverWarnings()
	if err != nil || len(warnings) != 1 {
		t.Fatal("cached result lost", warnings, err)
	}
}

func TestClosedAdmissionReturnsCachedWarningsOnly(t *testing.T) {
	a := testApp(t, t.TempDir())
	if err := a.store.ReserveManagedCover(context.Background(), strings.Repeat("c", 32)); err != nil {
		t.Fatal(err)
	}
	warnings, err := a.LoadCoverWarnings()
	if err != nil || len(warnings) != 1 {
		t.Fatal(warnings, err)
	}
	if a.beforeClose(context.Background()) {
		t.Fatal("close refused")
	}
	again, err := a.LoadCoverWarnings()
	if err != nil || len(again) != 1 || again[0] != warnings[0] {
		t.Fatal("cached warning lost", again, err)
	}
	again[0].Message = "caller mutation"
	last, err := a.LoadCoverWarnings()
	if err != nil || last[0] != warnings[0] {
		t.Fatal("cached result aliased", last, err)
	}
	a.shutdown(context.Background())
	if _, err := a.LoadCoverWarnings(); errorCode(t, err) != "database_unavailable" {
		t.Fatal(err)
	}
}
