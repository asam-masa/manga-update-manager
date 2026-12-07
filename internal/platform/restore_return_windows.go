package platform

import (
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
)

type restoreReturnKind uint8

const (
	returnOriginalDatabase restoreReturnKind = iota + 1
	returnOriginalCovers
	restoreLiveCoversOccupied
	restoreOriginalsInPlace
)

type restoreReturnCandidate struct {
	kind     restoreReturnKind
	identity restore.FileIdentity
}

// nextRestoreReturn uses the same plan and verified placement as evacuation.
// A result describes the next candidate or current state; callers must
// independently verify any operation and reobserve after it.
func nextRestoreReturn(plan *restore.Plan, placement incompleteRestorePlacement) (restoreReturnCandidate, error) {
	pending, err := nextRestoreEvacuation(plan, placement)
	if err != nil {
		return restoreReturnCandidate{}, err
	}
	if pending.kind != 0 {
		return restoreReturnCandidate{}, fmt.Errorf("new restore data is still live: %w", restore.ErrIncompletePlacement)
	}
	if placement.originals.Covers.LiveOccupied && placement.liveCovers == (restore.FileIdentity{}) {
		return restoreReturnCandidate{}, fmt.Errorf("unidentified live covers: %w", restore.ErrIncompletePlacement)
	}
	if placement.originals.Database.Location == restore.OriginalRetired {
		return restoreReturnCandidate{kind: returnOriginalDatabase, identity: plan.OldDatabase}, nil
	}
	if placement.originals.Covers.LiveOccupied {
		return restoreReturnCandidate{kind: restoreLiveCoversOccupied, identity: placement.liveCovers}, nil
	}
	if placement.originals.Covers.Location == restore.OriginalRetired {
		return restoreReturnCandidate{kind: returnOriginalCovers, identity: *plan.OldCovers}, nil
	}
	return restoreReturnCandidate{kind: restoreOriginalsInPlace}, nil
}
