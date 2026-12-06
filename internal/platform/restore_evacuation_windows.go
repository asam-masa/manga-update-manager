package platform

import (
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
)

type restoreEvacuationKind uint8

const (
	evacuateRestoreDatabase restoreEvacuationKind = iota + 1
	evacuateRestoreImage
)

// restoreEvacuation describes one candidate, with its record-bound identity
// and destination ID. The zero value means all new objects are staged.
type restoreEvacuation struct {
	kind    restoreEvacuationKind
	imageID string
	staged  restore.StagedFile
}

// nextRestoreEvacuation takes the plan used for a successful placement check.
// The caller must recheck placement after each operation. A candidate does
// not authorize a move, even if the observed destination was absent.
func nextRestoreEvacuation(plan *restore.Plan, placement incompleteRestorePlacement) (restoreEvacuation, error) {
	if plan == nil || placement.images == nil || len(placement.images) != len(plan.NewImages) {
		return restoreEvacuation{}, restore.ErrIncompletePlacement
	}
	covers := placement.originals.Covers
	switch covers.Location {
	case restore.OriginalAbsent:
		if plan.OldCovers != nil {
			return restoreEvacuation{}, restore.ErrIncompletePlacement
		}
	case restore.OriginalLive, restore.OriginalRetired:
		if plan.OldCovers == nil || covers.Location == restore.OriginalLive && covers.LiveOccupied {
			return restoreEvacuation{}, restore.ErrIncompletePlacement
		}
	default:
		return restoreEvacuation{}, restore.ErrIncompletePlacement
	}
	var next restoreEvacuation
	switch placement.database {
	case restore.NewDatabaseLive:
		if placement.originals.Database.Location != restore.OriginalRetired || !placement.originals.Database.LiveOccupied {
			return next, restore.ErrIncompletePlacement
		}
		next = restoreEvacuation{kind: evacuateRestoreDatabase, staged: plan.NewDatabase}
	case restore.NewDatabaseStaged:
		if placement.originals.Database.LiveOccupied ||
			(placement.originals.Database.Location != restore.OriginalLive && placement.originals.Database.Location != restore.OriginalRetired) {
			return next, restore.ErrIncompletePlacement
		}
	default:
		return next, restore.ErrIncompletePlacement
	}
	for _, image := range plan.NewImages {
		switch placement.images[image.ImageID] {
		case restore.NewImageStaged:
		case restore.NewImageLive:
			if !covers.LiveOccupied {
				return restoreEvacuation{}, fmt.Errorf("image %s outside a confirmed new covers directory: %w", image.ImageID, restore.ErrIncompletePlacement)
			}
			if next.kind == 0 {
				next = restoreEvacuation{kind: evacuateRestoreImage, imageID: image.ImageID, staged: image.StagedFile}
			}
		default:
			return restoreEvacuation{}, fmt.Errorf("unknown location of image %s: %w", image.ImageID, restore.ErrIncompletePlacement)
		}
	}
	return next, nil
}
