package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestHoldRetiredRestoreDatabase(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	storage := openRestoreTestDirectory(t, root)
	restoreID := strings.Repeat("a", 32)
	dir := filepath.Join(root, "restore-retired", restoreID)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manga.sqlite"), []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	var original restore.PlacementObservation
	t.Run("read fixture identity", func(t *testing.T) {
		parent := openRestoreTestDirectory(t, dir)
		original = observeRestorePlacement(ctx, parent, "manga.sqlite", restore.PlacementFile)
		if original.State != restore.Present {
			t.Fatalf("fixture observation: %+v", original)
		}
	})
	candidate := restoreReturnCandidate{kind: returnOriginalDatabase, identity: original.Identity}
	wrong := candidate
	wrong.identity.FileID = strings.Repeat("0", 32)
	held, err := holdRetiredRestoreDatabase(ctx, storage, restoreID, wrong)
	if held != nil || !errors.Is(err, restore.ErrIncompletePlacement) {
		if held != nil {
			_ = held.close()
		}
		t.Fatalf("wrong identity: held=%v err=%v", held, err)
	}
	renamed := dir + "-fixture"
	if err := os.Rename(dir, renamed); err != nil {
		t.Fatalf("retired directory must be released: %v", err)
	}
	if err := os.Rename(renamed, dir); err != nil {
		t.Fatal(err)
	}
	held, err = holdRetiredRestoreDatabase(ctx, storage, restoreID, candidate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := held.close(); err != nil {
			t.Error(err)
		}
	})
	if got := observeRestorePlacement(ctx, held.directory, "manga.sqlite", restore.PlacementFile); !errors.Is(got.Err, windows.STATUS_SHARING_VIOLATION) {
		t.Fatalf("old DB is not held exclusively: %+v", got)
	}
}

func TestNextRestoreReturn(t *testing.T) {
	oldDB := restore.FileIdentity{FileID: "old database"}
	oldCovers := restore.FileIdentity{FileID: "old covers"}
	newCovers := restore.FileIdentity{FileID: "new covers"}
	plan := restore.Plan{OldDatabase: oldDB, OldCovers: &oldCovers,
		NewImages: []restore.StagedImage{{ImageID: "image"}}}
	retired := restore.OriginalPlacement{Location: restore.OriginalRetired}
	live := restore.OriginalPlacement{Location: restore.OriginalLive}
	occupied := restore.OriginalPlacement{Location: restore.OriginalRetired, LiveOccupied: true}
	for _, tc := range []struct {
		name             string
		database, covers restore.OriginalPlacement
		newDB            restore.NewDatabaseLocation
		newImage         restore.NewImageLocation
		liveCovers       restore.FileIdentity
		noOldCovers      bool
		want             restoreReturnCandidate
	}{
		{name: "return DB first", database: retired, covers: occupied, newDB: restore.NewDatabaseStaged, newImage: restore.NewImageStaged, liveCovers: newCovers, want: restoreReturnCandidate{returnOriginalDatabase, oldDB}},
		{name: "covers occupied", database: live, covers: occupied, newDB: restore.NewDatabaseStaged, newImage: restore.NewImageStaged, liveCovers: newCovers, want: restoreReturnCandidate{restoreLiveCoversOccupied, newCovers}},
		{name: "return covers", database: live, covers: retired, newDB: restore.NewDatabaseStaged, newImage: restore.NewImageStaged, want: restoreReturnCandidate{returnOriginalCovers, oldCovers}},
		{name: "originals in place", database: live, covers: live, newDB: restore.NewDatabaseStaged, newImage: restore.NewImageStaged, want: restoreReturnCandidate{kind: restoreOriginalsInPlace}},
		{name: "original covers absent", database: live, noOldCovers: true, newDB: restore.NewDatabaseStaged, newImage: restore.NewImageStaged, want: restoreReturnCandidate{kind: restoreOriginalsInPlace}},
		{name: "new image still live", database: live, covers: occupied, newDB: restore.NewDatabaseStaged, newImage: restore.NewImageLive, liveCovers: newCovers},
		{name: "unobserved image", database: retired, covers: retired, newDB: restore.NewDatabaseStaged},
		{name: "unidentified occupied covers", database: live, covers: occupied, newDB: restore.NewDatabaseStaged, newImage: restore.NewImageStaged},
		{name: "unidentified occupied covers before DB return", database: retired, covers: occupied, newDB: restore.NewDatabaseStaged, newImage: restore.NewImageStaged},
		{name: "old covers contradict record", database: live, covers: retired, noOldCovers: true, newDB: restore.NewDatabaseStaged, newImage: restore.NewImageStaged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			currentPlan := plan
			if tc.noOldCovers {
				currentPlan.OldCovers = nil
			}
			placement := incompleteRestorePlacement{
				originals: restore.OriginalRestorePlacement{Database: tc.database, Covers: tc.covers},
				database:  tc.newDB, images: map[string]restore.NewImageLocation{"image": tc.newImage},
				liveCovers: tc.liveCovers,
			}
			got, err := nextRestoreReturn(&currentPlan, placement)
			if got != tc.want || tc.want.kind == 0 && !errors.Is(err, restore.ErrIncompletePlacement) || tc.want.kind != 0 && err != nil {
				t.Fatalf("got=%+v err=%v want=%+v", got, err, tc.want)
			}
		})
	}
}
