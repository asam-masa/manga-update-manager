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
