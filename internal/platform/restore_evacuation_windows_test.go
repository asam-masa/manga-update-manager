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

func TestHoldRestoreEvacuationSource(t *testing.T) {
	for _, kind := range []restoreEvacuationKind{evacuateRestoreDatabase, evacuateRestoreImage} {
		name := "manga.sqlite"
		candidate := restoreEvacuation{kind: kind}
		if kind == evacuateRestoreImage {
			candidate.imageID = strings.Repeat("a", 32)
			name = candidate.imageID + ".png"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			dir := t.TempDir()
			parent := openRestoreTestDirectory(t, dir)
			path := filepath.Join(dir, name)
			refuse := func(ctx context.Context, cause error) {
				t.Helper()
				handle, err := holdRestoreEvacuationSource(ctx, parent, candidate)
				if handle != 0 {
					if closeErr := windows.CloseHandle(handle); closeErr != nil {
						t.Error(closeErr)
					}
				}
				if handle != 0 || !errors.Is(err, cause) {
					t.Fatalf("handle=%v err=%v, expected %v", handle, err, cause)
				}
			}
			refuse(ctx, restore.ErrIncompletePlacement)
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
			refuse(ctx, restore.ErrIncompletePlacement)
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
			refuse(ctx, restore.ErrIncompletePlacement)
			observed := observeRestorePlacement(ctx, parent, name, restore.PlacementFile)
			if observed.State != restore.Present {
				t.Fatalf("source did not reopen after mismatch: %+v", observed)
			}
			candidate.staged.Identity = observed.Identity
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			refuse(cancelled, context.Canceled)
			handle, err := holdRestoreEvacuationSource(ctx, parent, candidate)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := windows.CloseHandle(handle); err != nil {
					t.Error(err)
				}
			}()
			if got := observeRestorePlacement(ctx, parent, name, restore.PlacementFile); !errors.Is(got.Err, windows.STATUS_SHARING_VIOLATION) {
				t.Fatalf("expected exclusive source handle, got %+v", got)
			}
		})
	}
}

func TestNextRestoreEvacuation(t *testing.T) {
	identity := func(digit string) restore.FileIdentity {
		return restore.FileIdentity{VolumeSerial: strings.Repeat("1", 16), FileID: strings.Repeat(digit, 32)}
	}
	oldCovers := identity("2")
	plan := &restore.Plan{
		OldCovers:   &oldCovers,
		NewDatabase: restore.StagedFile{StagedID: "database", Identity: identity("3")},
		NewImages: []restore.StagedImage{
			{ImageID: "second-alphabetically", StagedFile: restore.StagedFile{StagedID: "first-stage", Identity: identity("4")}},
			{ImageID: "first-alphabetically", StagedFile: restore.StagedFile{StagedID: "second-stage", Identity: identity("5")}},
		},
	}
	first, second := plan.NewImages[0], plan.NewImages[1]
	placement := incompleteRestorePlacement{
		originals: restore.OriginalRestorePlacement{
			Database: restore.OriginalPlacement{Location: restore.OriginalRetired, LiveOccupied: true},
			Covers:   restore.OriginalPlacement{Location: restore.OriginalRetired, LiveOccupied: true},
		},
		database: restore.NewDatabaseLive,
		images: map[string]restore.NewImageLocation{
			first.ImageID: restore.NewImageLive, second.ImageID: restore.NewImageLive,
		},
	}
	check := func(want restoreEvacuation, fail bool) {
		t.Helper()
		got, err := nextRestoreEvacuation(plan, placement)
		if got != want || (fail && !errors.Is(err, restore.ErrIncompletePlacement)) || (!fail && err != nil) {
			t.Fatalf("candidate=%+v err=%v want=%+v fail=%v", got, err, want, fail)
		}
	}
	check(restoreEvacuation{kind: evacuateRestoreDatabase, staged: plan.NewDatabase}, false)
	placement.database = restore.NewDatabaseStaged
	placement.originals.Database.LiveOccupied = false
	check(restoreEvacuation{kind: evacuateRestoreImage, imageID: first.ImageID, staged: first.StagedFile}, false)
	placement.images[first.ImageID] = restore.NewImageStaged
	check(restoreEvacuation{kind: evacuateRestoreImage, imageID: second.ImageID, staged: second.StagedFile}, false)
	placement.images[second.ImageID] = restore.NewImageStaged
	check(restoreEvacuation{}, false)
	placement.originals.Covers = restore.OriginalPlacement{Location: restore.OriginalLive, LiveOccupied: true}
	check(restoreEvacuation{}, true)
	placement.originals.Covers = restore.OriginalPlacement{Location: restore.OriginalAbsent}
	check(restoreEvacuation{}, true)
	placement.originals.Covers = restore.OriginalPlacement{Location: restore.OriginalRetired, LiveOccupied: true}

	placement.database = restore.NewDatabaseLive
	placement.originals.Database.LiveOccupied = true
	delete(placement.images, second.ImageID)
	placement.images["unexpected"] = restore.NewImageLive
	check(restoreEvacuation{}, true)
}
