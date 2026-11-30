package restore

import (
	"errors"
	"fmt"
)

var ErrCompletedPlacement = errors.New("completed restore placement could not be confirmed")

type PlacementKind uint8

const (
	PlacementFile PlacementKind = iota + 1
	PlacementDirectory
)

// PlacementObservation reports an observation at one expected location.
// Absent requires verified absence and carries no identity or kind.
type PlacementObservation struct {
	State    ObservationState
	Identity FileIdentity
	Kind     PlacementKind
	Err      error
}

// CompletedPlacement contains observations for the locations in a validated
// plan. LiveImages is keyed by image ID; StagedImages is keyed by staged ID.
// Each expected image needs an explicit observation at both locations.
// Observed extra image entries must be included so the check can reject them.
type CompletedPlacement struct {
	LiveDatabase    PlacementObservation
	StagedDatabase  PlacementObservation
	RetiredDatabase PlacementObservation
	RetiredCovers   PlacementObservation
	LiveImages      map[string]PlacementObservation
	StagedImages    map[string]PlacementObservation
}

// CheckCompletedPlacement checks physical placement for a CompleteCandidate
// returned by Classify. The restored database's management records still
// require validation before the caller can permit normal startup.
func CheckCompletedPlacement(decision Decision, plan *Plan, placement CompletedPlacement) error {
	if decision != CompleteCandidate || plan == nil {
		return ErrCompletedPlacement
	}
	for _, item := range []struct {
		name     string
		observed PlacementObservation
		expected *FileIdentity
		kind     PlacementKind
	}{
		{"live database", placement.LiveDatabase, &plan.NewDatabase.Identity, PlacementFile},
		{"staged database", placement.StagedDatabase, nil, 0},
		{"retired database", placement.RetiredDatabase, &plan.OldDatabase, PlacementFile},
		{"retired covers", placement.RetiredCovers, plan.OldCovers, PlacementDirectory},
	} {
		if err := checkPlacementObservation(item.observed, item.expected, item.kind); err != nil {
			return fmt.Errorf("%s: %w", item.name, err)
		}
	}

	if len(placement.LiveImages) != len(plan.NewImages) || len(placement.StagedImages) != len(plan.NewImages) {
		return fmt.Errorf("image observation count: %w", ErrCompletedPlacement)
	}
	for _, image := range plan.NewImages {
		if err := checkPlacementObservation(placement.LiveImages[image.ImageID], &image.Identity, PlacementFile); err != nil {
			return fmt.Errorf("live image %s: %w", image.ImageID, err)
		}
		if err := checkPlacementObservation(placement.StagedImages[image.StagedID], nil, 0); err != nil {
			return fmt.Errorf("staged image %s: %w", image.StagedID, err)
		}
	}
	return nil
}

func checkPlacementObservation(observed PlacementObservation, expected *FileIdentity, kind PlacementKind) error {
	if observed.Err != nil {
		return errors.Join(ErrCompletedPlacement, observed.Err)
	}
	if expected == nil {
		if observed.State == Absent && observed.Identity == (FileIdentity{}) && observed.Kind == 0 {
			return nil
		}
	} else if observed.State == Present && observed.Identity == *expected && observed.Kind == kind {
		return nil
	}
	return ErrCompletedPlacement
}
