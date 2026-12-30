package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/platform"
)

func TestRestorePublicAPIRejectsMissingOrCancelledSelection(t *testing.T) {
	a := NewApp()
	if _, err := a.SelectRestoreArchive(); err == nil {
		t.Fatal("selection admitted before startup")
	}
	if got := a.StartRestore("unknown"); got.Status != "rejected" {
		t.Fatalf("start before startup: %+v", got)
	}
	a = testApp(t, backupAppRoot(t))
	a.restoreSelection = &restoreArchiveChoice{id: "current"}
	if a.CancelRestoreSelection("previous") || !a.CancelRestoreSelection("current") {
		t.Fatal("confirmation cancellation did not distinguish selection IDs")
	}
	if got := a.StartRestore("current"); got.Status != "rejected" || a.restoreStoreCloseAttempted {
		t.Fatalf("cancelled selection: %+v", got)
	}
}

func TestRestorePublicAPIRequiresRestartWhenStoreIsStopped(t *testing.T) {
	a := testApp(t, backupAppRoot(t))
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	a.restoreSelection = &restoreArchiveChoice{id: "current"}
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	if got := a.StartRestore("current"); got.Status != "restart_required" || a.restoreStoreCloseAttempted {
		t.Fatalf("stopped store: %+v", got)
	}
}

func TestRestoreSelectionExpiresOnReplacementAndCancel(t *testing.T) {
	a, dir := backupArchiveApp(t)
	a.backupBusyNotice = func(context.Context) {}
	ctx := t.Context()
	path := filepath.Join(dir, "restore.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.writeBackupArchive(ctx, file, time.Now().UTC(), "fixture")
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	choose := func(context.Context) (string, error) { return path, nil }
	inspect := func(ctx context.Context, path string) (application.RestoreArchiveSelection, error) {
		if !a.beforeClose(ctx) {
			t.Fatal("close accepted while inspecting the archive")
		}
		end, err := a.operationGate.BeginNormal()
		if err != nil {
			t.Fatal(err)
		}
		end()
		return application.InspectRestoreArchive(ctx, path)
	}
	first, err := a.selectRestoreArchiveUsing(ctx, choose, inspect)
	if err != nil || first.ID == "" || first.FileName != "restore.zip" || first.Included != 1 {
		t.Fatalf("selection: %+v, %v", first, err)
	}
	second, err := a.selectRestoreArchiveUsing(ctx, choose, inspect)
	if err != nil || second.ID == "" || first.ID == second.ID || a.cancelRestoreSelection(first.ID) {
		t.Fatalf("replacement selection: %+v, %v", second, err)
	}
	if !a.cancelRestoreSelection(second.ID) || a.cancelRestoreSelection(second.ID) {
		t.Fatal("confirmation cancellation did not consume the current selection")
	}
	third, err := a.selectRestoreArchiveUsing(ctx, choose, inspect)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, err := a.selectRestoreArchiveUsing(ctx, func(context.Context) (string, error) { return "", nil }, inspect)
	if err != nil || cancelled.ID != "" || a.cancelRestoreSelection(third.ID) {
		t.Fatalf("picker cancellation left a selection: %+v, %v", cancelled, err)
	}
	next, err := a.selectRestoreArchiveUsing(ctx, choose, inspect)
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0600); err != nil {
		t.Fatal(err)
	}
	if got := a.StartRestore(next.ID); got.Status != "selection_changed" {
		t.Fatalf("replacement archive outcome: %+v", got)
	}
	if err := a.startSelectedRestore(ctx, next.ID); !errors.Is(err, errRestoreSelectionExpired) {
		t.Fatalf("consumed selection reused: %v", err)
	}
	if a.restoreStoreCloseAttempted || a.store.CheckAdmission() != nil {
		t.Fatal("rejected archive stopped the live store")
	}
}

func TestRestoreSelectionUnconfirmedReleaseRetainsLock(t *testing.T) {
	a := NewApp()
	dir := backupAppRoot(t)
	a.dataDirectory = func() (string, error) { return dir, nil }
	closed := false
	err := runApplication(a, func(string) (io.Closer, error) {
		return closeFunc(func() error { closed = true; return nil }), nil
	}, noStartupRecovery, func(a *App) error {
		a.startup(t.Context())
		_, err := a.selectRestoreArchiveUsing(t.Context(), func(context.Context) (string, error) {
			return "fixture.zip", nil
		}, func(context.Context, string) (application.RestoreArchiveSelection, error) {
			return application.RestoreArchiveSelection{}, platform.ErrRestoreSourceRelease
		})
		if _, gateErr := a.operationGate.BeginNormal(); !errors.Is(gateErr, application.ErrOperationsStopped) {
			t.Errorf("normal admission after unconfirmed release: %v", gateErr)
		}
		return err
	})
	if !errors.Is(err, platform.ErrRestoreSourceRelease) || !errors.Is(a.restoreSelectionErr, platform.ErrRestoreSourceRelease) ||
		closed || a.retainedRestoreLock == nil {
		t.Fatalf("unconfirmed release: err=%v, lock closed=%v", err, closed)
	}
}

func TestStartSelectedRestoreOrdersCancellationAndDuplicateStart(t *testing.T) {
	a := testApp(t, backupAppRoot(t))
	ctx := t.Context()
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	a.restoreSelection = &restoreArchiveChoice{id: "fixture"}
	end, err := a.operationGate.BeginNormal()
	if err != nil {
		t.Fatal(err)
	}
	defer end()
	done := make(chan error, 1)
	go func() { done <- a.startSelectedRestore(ctx, "fixture") }()
	waitAppGate(t, a, application.ErrOperationsPaused)
	if err := a.startSelectedRestore(ctx, "fixture"); !errors.Is(err, application.ErrBackupBusy) {
		t.Fatalf("competing start: %v", err)
	}
	if !a.cancelRestoreSelection("fixture") {
		t.Fatal("confirmation could not be cancelled before consumption")
	}
	end()
	if err := <-done; !errors.Is(err, errRestoreSelectionExpired) {
		t.Fatalf("cancelled selection started: %v", err)
	}
}
