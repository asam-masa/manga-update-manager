package platform

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestLocateIncompleteRestoreNewImagesWindows(t *testing.T) {
	ctx := context.Background()
	basePath := t.TempDir()
	root := filepath.Join(basePath, "storage")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	storage, missing, err := matchHeldDirectoryChildWithAccess(ctx, openRestoreTestDirectory(t, basePath), "storage", true,
		windows.FILE_LIST_DIRECTORY|windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil || missing {
		t.Fatalf("hold storage: missing=%v err=%v", missing, err)
	}
	t.Cleanup(func() {
		if err := closeRestorePlacementChild(storage); err != nil {
			t.Error(err)
		}
	})
	id := func(digit string) string { return strings.Repeat(digit, 32) }
	plan := &restore.Plan{
		RestoreID: id("1"), WorkspaceID: id("2"), NewDatabase: restore.StagedFile{StagedID: id("3")},
		NewImages: []restore.StagedImage{
			{ImageID: id("4"), StagedFile: restore.StagedFile{StagedID: id("5")}},
			{ImageID: id("6"), StagedFile: restore.StagedFile{StagedID: id("7")}},
		},
	}
	workspace := filepath.Join(root, ".manga-update-backup-db-"+plan.WorkspaceID)
	covers := filepath.Join(root, "covers")
	mkdir := func(path string) {
		t.Helper()
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path string) {
		t.Helper()
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	identity := func(parent windows.Handle, name string, kind restore.PlacementKind) restore.FileIdentity {
		t.Helper()
		got := observeRestorePlacement(ctx, parent, name, kind)
		if got.State != restore.Present {
			t.Fatalf("observe %s: %+v", name, got)
		}
		return got.Identity
	}
	stagedName := func(id string) string { return ".manga-update-restore-" + id + ".partial" }
	write(filepath.Join(root, "manga.sqlite"))
	mkdir(covers)
	write(filepath.Join(covers, "legacy-content"))
	mkdir(workspace)
	plan.OldDatabase = identity(storage, "manga.sqlite", restore.PlacementFile)
	oldCovers := identity(storage, "covers", restore.PlacementDirectory)
	plan.OldCovers = &oldCovers
	stagedParent := openRestoreTestDirectory(t, workspace)
	workspaceIdentity, err := restoreRecordHandleIdentity(stagedParent)
	if err != nil {
		t.Fatal(err)
	}
	check := func(wantDB restore.NewDatabaseLocation, want map[string]restore.NewImageLocation) {
		t.Helper()
		got, err := locateIncompleteRestorePlacement(ctx, storage, restore.IncompleteCandidate, plan)
		if want == nil {
			if got.images != nil || got.database != 0 || got.originals != (restore.OriginalRestorePlacement{}) ||
				got.workspace != (BackupWorkDirectoryIdentity{}) ||
				!errors.Is(err, restore.ErrIncompletePlacement) {
				t.Fatalf("got=%v err=%v, expected refusal", got, err)
			}
		} else if got.database != wantDB || !maps.Equal(got.images, want) || got.workspace != workspaceIdentity || err != nil {
			t.Fatalf("got=%v err=%v want=%v", got, err, want)
		}
	}
	newDBName := stagedName(plan.NewDatabase.StagedID)
	newDB := filepath.Join(workspace, newDBName)
	write(newDB)
	plan.NewDatabase.Identity = identity(stagedParent, newDBName, restore.PlacementFile)
	for i := range plan.NewImages {
		image := &plan.NewImages[i]
		name := stagedName(image.StagedID)
		write(filepath.Join(workspace, name))
		image.Identity = identity(stagedParent, name, restore.PlacementFile)
	}
	first, second := plan.NewImages[0], plan.NewImages[1]
	check(restore.NewDatabaseStaged, map[string]restore.NewImageLocation{first.ImageID: restore.NewImageStaged, second.ImageID: restore.NewImageStaged})
	retired := filepath.Join(root, "restore-retired", plan.RestoreID)
	mkdir(retired)
	if err := os.Rename(covers, filepath.Join(retired, "covers")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(root, "manga.sqlite"), filepath.Join(retired, "manga.sqlite")); err != nil {
		t.Fatal(err)
	}
	mkdir(covers)
	if err := os.Rename(filepath.Join(workspace, stagedName(first.StagedID)), filepath.Join(covers, first.ImageID+".png")); err != nil {
		t.Fatal(err)
	}
	partial := map[string]restore.NewImageLocation{first.ImageID: restore.NewImageLive, second.ImageID: restore.NewImageStaged}
	check(restore.NewDatabaseStaged, partial)
	if err := os.Rename(filepath.Join(workspace, stagedName(second.StagedID)), filepath.Join(covers, second.ImageID+".png")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(newDB, filepath.Join(root, "manga.sqlite")); err != nil {
		t.Fatal(err)
	}
	check(restore.NewDatabaseLive, map[string]restore.NewImageLocation{first.ImageID: restore.NewImageLive, second.ImageID: restore.NewImageLive})
	write(newDB)
	check(0, nil)
	if err := os.Remove(newDB); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(covers, "unexpected"))
	check(0, nil)
	if err := os.Remove(filepath.Join(covers, "unexpected")); err != nil {
		t.Fatal(err)
	}
	checkEvacuated := func() {
		t.Helper()
		got, err := evacuateRestoreSet(ctx, storage, restore.IncompleteCandidate, plan)
		if err != nil || got.database != restore.NewDatabaseStaged ||
			got.images[first.ImageID] != restore.NewImageStaged || got.images[second.ImageID] != restore.NewImageStaged ||
			got.originals.Database.Location != restore.OriginalRetired || got.originals.Covers.Location != restore.OriginalRetired {
			t.Fatalf("evacuation result=%+v err=%v", got, err)
		}
	}
	checkEvacuated()
	if err := os.Mkdir(covers, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := evacuateRestoreSet(ctx, storage, restore.IncompleteCandidate, plan); !errors.Is(err, restore.ErrIncompletePlacement) {
		t.Fatalf("untracked empty covers: %v", err)
	}
	if _, err := recoverIncompleteRestore(ctx, storage, restore.IncompleteCandidate, plan); !errors.Is(err, restore.ErrIncompletePlacement) {
		t.Fatalf("occupied return: %v", err)
	}
	if _, err := os.Stat(filepath.Join(retired, "manga.sqlite")); err != nil {
		t.Fatalf("old DB changed despite occupied covers: %v", err)
	}
	if _, err := os.Stat(covers); err != nil {
		t.Fatalf("untracked empty covers not preserved: %v", err)
	}
	coversObservation := observeRestorePlacement(ctx, storage, "covers", restore.PlacementDirectory)
	if coversObservation.State != restore.Present {
		t.Fatalf("observe covers fixture: %+v", coversObservation)
	}
	if err := discardTrackedRestoreCovers(ctx, storage, plan.NewDatabase.Identity); !errors.Is(err, restore.ErrIncompletePlacement) {
		t.Fatalf("unmatched covers identity: %v", err)
	}
	if err := os.Rename(filepath.Join(workspace, stagedName(second.StagedID)), filepath.Join(covers, second.ImageID+".png")); err != nil {
		t.Fatal(err)
	}
	if err := discardTrackedRestoreCovers(ctx, storage, coversObservation.Identity); !errors.Is(err, restore.ErrIncompletePlacement) {
		t.Fatalf("nonempty covers: %v", err)
	}
	checkEvacuated()
	checkEvacuated() // The already staged state needs no further moves.
	staged, err := locateIncompleteRestorePlacement(ctx, storage, restore.IncompleteCandidate, plan)
	if err != nil {
		t.Fatal(err)
	}
	staged.workspace.FileID[0] ^= 1
	if _, err := returnRestoreOriginals(ctx, storage, restore.IncompleteCandidate, plan, staged); !errors.Is(err, restore.ErrIncompletePlacement) {
		t.Fatalf("changed handoff: %v", err)
	}
	if _, err := os.Stat(filepath.Join(retired, "manga.sqlite")); err != nil {
		t.Fatalf("old DB changed despite mismatched handoff: %v", err)
	}
	checkReturned := func() {
		t.Helper()
		got, err := recoverIncompleteRestore(ctx, storage, restore.IncompleteCandidate, plan)
		if err != nil || got.originals.Database.Location != restore.OriginalLive ||
			got.originals.Covers.Location != restore.OriginalLive || got.liveCovers != oldCovers ||
			got.database != restore.NewDatabaseStaged ||
			got.images[first.ImageID] != restore.NewImageStaged || got.images[second.ImageID] != restore.NewImageStaged {
			t.Fatalf("return result=%+v err=%v", got, err)
		}
	}
	checkReturned()
	if err := os.Rename(filepath.Join(root, "manga.sqlite"), filepath.Join(retired, "manga.sqlite")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(covers, filepath.Join(retired, "covers")); err != nil {
		t.Fatal(err)
	}
	mkdir(covers)
	if err := os.Rename(filepath.Join(workspace, stagedName(first.StagedID)), filepath.Join(covers, first.ImageID+".png")); err != nil {
		t.Fatal(err)
	}
	checkReturned() // Evacuate the live image, clear covers, and return both originals.
	if err := os.Rename(covers, filepath.Join(retired, "covers")); err != nil {
		t.Fatal(err)
	}
	checkReturned() // Resume after only the original DB was returned.
	checkReturned()
}
