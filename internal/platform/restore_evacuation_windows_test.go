package platform

import (
	"errors"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
)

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
