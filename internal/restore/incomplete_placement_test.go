package restore

import (
	"errors"
	"strings"
	"testing"
)

func TestLocateIncompleteRestoreNewDatabase(t *testing.T) {
	database := func(digit string) PlacementObservation {
		return PlacementObservation{
			State: Present, Kind: PlacementFile,
			Identity: FileIdentity{VolumeSerial: strings.Repeat("1", 16), FileID: strings.Repeat(digit, 32)},
		}
	}
	absent := PlacementObservation{State: Absent}
	oldDB, newDB, otherDB := database("2"), database("3"), database("4")
	plan := &Plan{OldDatabase: oldDB.Identity, NewDatabase: StagedFile{Identity: newDB.Identity}}
	cause := errors.New("synthetic access failure")
	for _, tc := range []struct {
		name                  string
		live, retired, staged PlacementObservation
		want                  NewDatabaseLocation
	}{
		{"before retirement", oldDB, absent, newDB, NewDatabaseStaged},
		{"after retirement", absent, oldDB, newDB, NewDatabaseStaged},
		{"after new database placement", newDB, oldDB, absent, NewDatabaseLive},
		{"new database duplicated", newDB, oldDB, newDB, 0},
		{"live new database and unrelated staged file", newDB, oldDB, otherDB, 0},
		{"new database missing", absent, oldDB, absent, 0},
		{"different staged database", oldDB, absent, otherDB, 0},
		{"different live database", otherDB, oldDB, newDB, 0},
		{"old database missing", newDB, absent, absent, 0},
		{"staged wrong kind", oldDB, absent, PlacementObservation{State: Present, Kind: PlacementDirectory, Identity: newDB.Identity}, 0},
		{"staged unobserved", newDB, oldDB, PlacementObservation{}, 0},
		{"staged absence with error", newDB, oldDB, PlacementObservation{State: Absent, Err: cause}, 0},
		{"staged absence with identity", newDB, oldDB, PlacementObservation{State: Absent, Identity: newDB.Identity}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			originals := IncompletePlacement{LiveDatabase: tc.live, RetiredDatabase: tc.retired, LiveCovers: absent, RetiredCovers: absent}
			got, err := LocateIncompleteRestoreNewDatabase(IncompleteCandidate, plan, originals, tc.staged)
			if got != tc.want || tc.want == 0 && !errors.Is(err, ErrIncompletePlacement) || tc.want != 0 && err != nil {
				t.Fatalf("got=%v err=%v want=%v", got, err, tc.want)
			}
			if tc.staged.Err != nil && !errors.Is(err, cause) {
				t.Fatalf("lost observation cause: %v", err)
			}
		})
	}

	t.Run("live covers shares staged database identity", func(t *testing.T) {
		originals := IncompletePlacement{
			LiveDatabase: oldDB, RetiredDatabase: absent, RetiredCovers: absent,
			LiveCovers: PlacementObservation{State: Present, Kind: PlacementDirectory, Identity: newDB.Identity},
		}
		got, err := LocateIncompleteRestoreNewDatabase(IncompleteCandidate, plan, originals, newDB)
		if got != 0 || !errors.Is(err, ErrIncompletePlacement) {
			t.Fatalf("got=%v err=%v", got, err)
		}
	})
}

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
