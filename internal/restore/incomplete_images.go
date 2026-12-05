package restore

import (
	"errors"
	"fmt"
)

type NewImageLocation uint8

const (
	NewImageLive NewImageLocation = iota + 1
	NewImageStaged
)

// IncompleteImagePlacement contains observations from completely enumerated
// directories. LiveImages is keyed by image ID and is nil when there is no
// separate live covers directory for the new images. StagedImages is keyed by
// staged ID and must be non-nil, even if there are no images. Non-nil maps
// contain explicit observations for all expected names and include any extras.
// StagedImages excludes the recorded database name, which is checked separately.
type IncompleteImagePlacement struct {
	LiveImages   map[string]PlacementObservation
	StagedImages map[string]PlacementObservation
}

// LocateIncompleteRestoreNewImages requires a plan returned by Classify and
// image observations belonging to the directory observations in originals.
// The result is keyed by image ID and does not authorize any moves.
func LocateIncompleteRestoreNewImages(decision Decision, plan *Plan, originals IncompletePlacement, images IncompleteImagePlacement) (map[string]NewImageLocation, error) {
	old, err := LocateIncompleteRestoreOriginals(decision, plan, originals)
	if err != nil {
		return nil, err
	}
	count := len(plan.NewImages)
	if images.StagedImages == nil || len(images.StagedImages) != count {
		return nil, fmt.Errorf("staged image observations: %w", ErrIncompletePlacement)
	}
	if old.Covers.LiveOccupied {
		if images.LiveImages == nil || len(images.LiveImages) != count {
			return nil, fmt.Errorf("live image observations: %w", ErrIncompletePlacement)
		}
	} else if images.LiveImages != nil {
		return nil, fmt.Errorf("unexpected live image observations: %w", ErrIncompletePlacement)
	}

	locations := make(map[string]NewImageLocation, count)
	for _, image := range plan.NewImages {
		staged := images.StagedImages[image.StagedID]
		live := PlacementObservation{State: Absent}
		if old.Covers.LiveOccupied {
			live = images.LiveImages[image.ImageID]
			if originals.LiveCovers.Identity == image.Identity {
				return nil, fmt.Errorf("live covers shares image %s identity: %w", image.ImageID, ErrIncompletePlacement)
			}
		}
		if !usableOriginalObservation(live, PlacementFile) || !usableOriginalObservation(staged, PlacementFile) {
			return nil, fmt.Errorf("observe new image %s: %w", image.ImageID, errors.Join(ErrIncompletePlacement, live.Err, staged.Err))
		}
		switch {
		case live.State == Present && live.Identity == image.Identity && staged.State == Absent:
			locations[image.ImageID] = NewImageLive
		case staged.State == Present && staged.Identity == image.Identity && live.State == Absent:
			locations[image.ImageID] = NewImageStaged
		default:
			return nil, fmt.Errorf("new image %s: %w", image.ImageID, ErrIncompletePlacement)
		}
	}
	return locations, nil
}
