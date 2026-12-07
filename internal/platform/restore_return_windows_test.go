package platform

import (
	"errors"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
)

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
