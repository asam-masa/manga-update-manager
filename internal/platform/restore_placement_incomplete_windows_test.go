package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
)

func TestLocateIncompleteRestoreNewDatabaseWindows(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	parent := openRestoreTestDirectory(t, dir)
	plan := &restore.Plan{
		RestoreID: strings.Repeat("1", 32), WorkspaceID: strings.Repeat("2", 32),
		NewDatabase: restore.StagedFile{StagedID: strings.Repeat("3", 32)},
	}
	live := filepath.Join(dir, "manga.sqlite")
	workspace := filepath.Join(dir, ".manga-update-backup-db-"+plan.WorkspaceID)
	stagedName := ".manga-update-restore-" + plan.NewDatabase.StagedID + ".partial"
	staged := filepath.Join(workspace, stagedName)
	write := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want restore.NewDatabaseLocation) {
		t.Helper()
		got, err := locateIncompleteRestoreNewDatabase(ctx, parent, restore.IncompleteCandidate, plan)
		if got != want || want == 0 && !errors.Is(err, restore.ErrIncompletePlacement) || want != 0 && err != nil {
			t.Fatalf("got=%v err=%v want=%v", got, err, want)
		}
	}
	write(live)
	old := observeRestorePlacement(ctx, parent, "manga.sqlite", restore.PlacementFile)
	if old.State != restore.Present {
		t.Fatalf("old database observation: %+v", old)
	}
	plan.OldDatabase = old.Identity
	check(0)
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	write(staged)
	t.Run("observe fixture database identity", func(t *testing.T) {
		stagedParent := openRestoreTestDirectory(t, workspace)
		newDB := observeRestorePlacement(ctx, stagedParent, stagedName, restore.PlacementFile)
		if newDB.State != restore.Present {
			t.Fatalf("new database observation: %+v", newDB)
		}
		plan.NewDatabase.Identity = newDB.Identity
	})
	check(restore.NewDatabaseStaged)

	retired := filepath.Join(dir, "restore-retired", plan.RestoreID)
	if err := os.MkdirAll(retired, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(live, filepath.Join(retired, "manga.sqlite")); err != nil {
		t.Fatal(err)
	}
	check(restore.NewDatabaseStaged)
	if err := os.Link(staged, live); err != nil {
		t.Fatal(err)
	}
	check(0)
	if err := os.Remove(staged); err != nil {
		t.Fatal(err)
	}
	check(restore.NewDatabaseLive)
	if err := os.Remove(workspace); err != nil {
		t.Fatal(err)
	}
	check(0)
	if err := os.Mkdir(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(staged, 0700); err != nil {
		t.Fatal(err)
	}
	check(0)

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	got, err := locateIncompleteRestoreNewDatabase(cancelled, parent, restore.IncompleteCandidate, plan)
	if got != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled observation got=%v err=%v", got, err)
	}
}

func TestLocateIncompleteRestoreOriginalsWindows(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	parent := openRestoreTestDirectory(t, dir)
	database := filepath.Join(dir, "manga.sqlite")
	covers := filepath.Join(dir, "covers")
	if err := os.WriteFile(database, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(covers, 0700); err != nil {
		t.Fatal(err)
	}
	db := observeRestorePlacement(ctx, parent, "manga.sqlite", restore.PlacementFile)
	images := observeRestorePlacement(ctx, parent, "covers", restore.PlacementDirectory)
	if db.State != restore.Present || images.State != restore.Present {
		t.Fatalf("fixture observations: DB=%+v covers=%+v", db, images)
	}
	plan := &restore.Plan{RestoreID: strings.Repeat("1", 32), OldDatabase: db.Identity, OldCovers: &images.Identity}
	check := func(db, covers restore.OriginalLocation, failure bool) {
		t.Helper()
		got, err := locateIncompleteRestoreOriginals(ctx, parent, restore.IncompleteCandidate, plan)
		if failure {
			if !errors.Is(err, restore.ErrIncompletePlacement) || got != (restore.OriginalRestorePlacement{}) {
				t.Fatalf("expected failed placement, got=%+v err=%v", got, err)
			}
			return
		}
		if err != nil || got.Database.Location != db || got.Covers.Location != covers {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	}
	check(restore.OriginalLive, restore.OriginalLive, false)
	retirementRoot := filepath.Join(dir, "restore-retired")
	if err := os.Mkdir(retirementRoot, 0700); err != nil {
		t.Fatal(err)
	}
	check(restore.OriginalLive, restore.OriginalLive, false)
	retired := filepath.Join(retirementRoot, plan.RestoreID)
	if err := os.WriteFile(retired, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(0, 0, true)
	if err := os.Remove(retired); err != nil {
		t.Fatal(err)
	}
	movedAside := filepath.Join(dir, "fixture-db")
	if err := os.Rename(database, movedAside); err != nil {
		t.Fatal(err)
	}
	check(0, 0, true)
	if err := os.Rename(movedAside, database); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(retired, 0700); err != nil {
		t.Fatal(err)
	}
	check(restore.OriginalLive, restore.OriginalLive, false)
	if err := os.Rename(database, filepath.Join(retired, "manga.sqlite")); err != nil {
		t.Fatal(err)
	}
	check(restore.OriginalRetired, restore.OriginalLive, false)
	if err := os.Rename(covers, filepath.Join(retired, "covers")); err != nil {
		t.Fatal(err)
	}
	check(restore.OriginalRetired, restore.OriginalRetired, false)
	if err := os.WriteFile(covers, nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(0, 0, true)
}
