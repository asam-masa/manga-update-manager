package restore

import (
	"errors"
	"strings"
	"testing"
)

func TestLocateIncompleteRestoreOriginals(t *testing.T) {
	id := func(digit string) FileIdentity {
		return FileIdentity{VolumeSerial: strings.Repeat("1", 16), FileID: strings.Repeat(digit, 32)}
	}
	present := func(digit string, kind PlacementKind) PlacementObservation {
		return PlacementObservation{State: Present, Identity: id(digit), Kind: kind}
	}
	absent := PlacementObservation{State: Absent}
	oldDB, newDB := present("2", PlacementFile), present("3", PlacementFile)
	oldCovers, newCovers := present("4", PlacementDirectory), present("5", PlacementDirectory)
	cause := errors.New("synthetic access failure")
	live := OriginalPlacement{Location: OriginalLive}
	retired := OriginalPlacement{Location: OriginalRetired}
	occupied := OriginalPlacement{Location: OriginalRetired, LiveOccupied: true}
	for _, tc := range []struct {
		name        string
		obs         IncompletePlacement
		noOldCovers bool
		want        OriginalRestorePlacement
		fail        bool
	}{
		{"old in place", IncompletePlacement{oldDB, absent, oldCovers, absent}, false, OriginalRestorePlacement{live, live}, false},
		{"retirement in progress", IncompletePlacement{absent, oldDB, oldCovers, absent}, false, OriginalRestorePlacement{retired, live}, false},
		{"occupied normal locations", IncompletePlacement{newDB, oldDB, newCovers, oldCovers}, false, OriginalRestorePlacement{occupied, occupied}, false},
		{"no original covers", IncompletePlacement{oldDB, absent, newCovers, absent}, true, OriginalRestorePlacement{live, OriginalPlacement{LiveOccupied: true}}, false},
		{"old DB duplicated", IncompletePlacement{oldDB, oldDB, oldCovers, absent}, false, OriginalRestorePlacement{}, true},
		{"wrong live DB", IncompletePlacement{present("6", PlacementFile), oldDB, oldCovers, absent}, false, OriginalRestorePlacement{}, true},
		{"wrong retired covers", IncompletePlacement{oldDB, absent, oldCovers, newCovers}, false, OriginalRestorePlacement{}, true},
		{"retired covers not expected", IncompletePlacement{oldDB, absent, absent, oldCovers}, true, OriginalRestorePlacement{}, true},
		{"unconfirmed retired covers", IncompletePlacement{oldDB, absent, absent, PlacementObservation{Err: cause}}, true, OriginalRestorePlacement{}, true},
		{"contradictory absence", IncompletePlacement{oldDB, PlacementObservation{State: Absent, Identity: oldDB.Identity}, oldCovers, absent}, false, OriginalRestorePlacement{}, true},
		{"wrong kind", IncompletePlacement{oldDB, absent, present("4", PlacementFile), absent}, false, OriginalRestorePlacement{}, true},
		{"occupied covers shares original DB identity", IncompletePlacement{absent, oldDB, present("2", PlacementDirectory), oldCovers}, false, OriginalRestorePlacement{}, true},
		{"occupied covers shares new DB identity", IncompletePlacement{newDB, oldDB, present("3", PlacementDirectory), oldCovers}, false, OriginalRestorePlacement{}, true},
		{"original DB missing", IncompletePlacement{absent, absent, oldCovers, absent}, false, OriginalRestorePlacement{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			covers := oldCovers.Identity
			plan := &Plan{OldDatabase: oldDB.Identity, OldCovers: &covers, NewDatabase: StagedFile{Identity: newDB.Identity}}
			if tc.noOldCovers {
				plan.OldCovers = nil
			}
			got, err := LocateIncompleteRestoreOriginals(IncompleteCandidate, plan, tc.obs)
			if got != tc.want || tc.fail && !errors.Is(err, ErrIncompletePlacement) || !tc.fail && err != nil {
				t.Fatalf("got=%+v err=%v want=%+v fail=%v", got, err, tc.want, tc.fail)
			}
			if tc.obs.RetiredCovers.Err != nil && !errors.Is(err, cause) {
				t.Fatalf("lost observation cause: %v", err)
			}
		})
	}
}
