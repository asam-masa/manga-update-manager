package restore

import (
	"errors"
	"fmt"
	"strings"
)

var ErrIncompletePlacement = errors.New("incomplete restore placement could not be confirmed")

type OriginalLocation uint8

const (
	OriginalAbsent OriginalLocation = iota
	OriginalLive
	OriginalRetired
)

// OriginalPlacement locates old data without authorizing any move. LiveOccupied
// means the normal location contains a different observed object.
type OriginalPlacement struct {
	Location     OriginalLocation
	LiveOccupied bool
}

type IncompletePlacement struct {
	LiveDatabase, RetiredDatabase PlacementObservation
	LiveCovers, RetiredCovers     PlacementObservation
}

type OriginalRestorePlacement struct {
	Database, Covers OriginalPlacement
}

type NewDatabaseLocation uint8

const (
	NewDatabaseLive NewDatabaseLocation = iota + 1
	NewDatabaseStaged
)

// LocateIncompleteRestoreNewDatabase requires a plan returned by Classify.
// The normal database observation is shared with the original placement check.
// The result does not authorize a move or confirm the database contents.
func LocateIncompleteRestoreNewDatabase(decision Decision, plan *Plan, originals IncompletePlacement, staged PlacementObservation) (NewDatabaseLocation, error) {
	old, err := LocateIncompleteRestoreOriginals(decision, plan, originals)
	if err != nil {
		return 0, err
	}
	if !usableOriginalObservation(staged, PlacementFile) {
		return 0, fmt.Errorf("staged database: %w", errors.Join(ErrIncompletePlacement, staged.Err))
	}
	// The original placement check accepts an occupied normal DB location
	// only when its physical identity matches the recorded new DB.
	if old.Database.LiveOccupied && staged.State == Absent {
		return NewDatabaseLive, nil
	}
	if !old.Database.LiveOccupied && staged.State == Present && staged.Identity == plan.NewDatabase.Identity {
		if old.Covers.LiveOccupied && originals.LiveCovers.Identity == staged.Identity {
			return 0, fmt.Errorf("live covers shares staged database identity: %w", ErrIncompletePlacement)
		}
		return NewDatabaseStaged, nil
	}
	return 0, fmt.Errorf("new database: %w", ErrIncompletePlacement)
}

// LocateIncompleteRestoreOriginals requires a plan returned by Classify.
// It identifies old objects only. A subsequent check must independently
// validate any new objects and the destinations of recovery operations.
func LocateIncompleteRestoreOriginals(decision Decision, plan *Plan, observations IncompletePlacement) (OriginalRestorePlacement, error) {
	if decision != IncompleteCandidate || plan == nil {
		return OriginalRestorePlacement{}, ErrIncompletePlacement
	}
	database, err := locateRestoreOriginal(observations.LiveDatabase, observations.RetiredDatabase, &plan.OldDatabase, PlacementFile)
	if err != nil {
		return OriginalRestorePlacement{}, fmt.Errorf("old database: %w", err)
	}
	if database.LiveOccupied && observations.LiveDatabase.Identity != plan.NewDatabase.Identity {
		return OriginalRestorePlacement{}, fmt.Errorf("unexpected live database: %w", ErrIncompletePlacement)
	}
	covers, err := locateRestoreOriginal(observations.LiveCovers, observations.RetiredCovers, plan.OldCovers, PlacementDirectory)
	if err != nil {
		return OriginalRestorePlacement{}, fmt.Errorf("old covers: %w", err)
	}
	if covers.LiveOccupied {
		id := observations.LiveCovers.Identity
		if id == plan.OldDatabase || (database.LiveOccupied && id == observations.LiveDatabase.Identity) {
			return OriginalRestorePlacement{}, fmt.Errorf("live covers shares database identity: %w", ErrIncompletePlacement)
		}
	}
	return OriginalRestorePlacement{Database: database, Covers: covers}, nil
}

func locateRestoreOriginal(live, retired PlacementObservation, expected *FileIdentity, kind PlacementKind) (OriginalPlacement, error) {
	if !usableOriginalObservation(live, kind) || !usableOriginalObservation(retired, kind) {
		return OriginalPlacement{}, errors.Join(ErrIncompletePlacement, live.Err, retired.Err)
	}
	occupied := live.State == Present
	if retired.State == Absent {
		if expected == nil {
			return OriginalPlacement{Location: OriginalAbsent, LiveOccupied: occupied}, nil
		}
		if occupied && live.Identity == *expected {
			return OriginalPlacement{Location: OriginalLive}, nil
		}
	}
	if retired.State == Present && expected != nil && retired.Identity == *expected &&
		(!occupied || live.Identity != *expected) {
		return OriginalPlacement{Location: OriginalRetired, LiveOccupied: occupied}, nil
	}
	return OriginalPlacement{}, ErrIncompletePlacement
}

func usableOriginalObservation(o PlacementObservation, kind PlacementKind) bool {
	if o.Err != nil {
		return false
	}
	if o.State == Absent {
		return o.Identity == (FileIdentity{}) && o.Kind == 0
	}
	const digits = "0123456789abcdef"
	return o.State == Present && o.Kind == kind &&
		len(o.Identity.VolumeSerial) == 16 && strings.Trim(o.Identity.VolumeSerial, digits) == "" &&
		len(o.Identity.FileID) == 32 && strings.Trim(o.Identity.FileID, digits) == ""
}
