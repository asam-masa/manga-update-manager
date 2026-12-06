package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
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

// holdRestoreEvacuationSource borrows the verified storage root for a DB,
// or the verified live covers directory for an image. The caller holds the
// storage lock and owns the parent's enumeration cursor and returned file.
func holdRestoreEvacuationSource(ctx context.Context, parent windows.Handle, candidate restoreEvacuation) (windows.Handle, error) {
	var name string
	switch candidate.kind {
	case evacuateRestoreDatabase:
		name = "manga.sqlite"
	case evacuateRestoreImage:
		if !validRestorePlacementID(candidate.imageID) {
			return 0, errInvalidRestorePlacementID
		}
		name = candidate.imageID + ".png"
	default:
		return 0, restore.ErrIncompletePlacement
	}
	source, missing, err := matchHeldDirectoryChildWithAccess(ctx, parent, name, false,
		windows.DELETE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, 0)
	if err != nil || missing {
		return 0, fmt.Errorf("hold restore move source %q: %w", name, errors.Join(restore.ErrIncompletePlacement, err))
	}
	id, err := restoreRecordHandleIdentity(source)
	if imagePlacementIdentity(id.VolumeSerial, id.FileID) != candidate.staged.Identity {
		err = errors.Join(err, restore.ErrIncompletePlacement)
	}
	if err := errors.Join(err, ctx.Err()); err != nil {
		return 0, fmt.Errorf("confirm restore move source %q: %w", name, errors.Join(err, closeRestorePlacementChild(source)))
	}
	return source, nil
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
