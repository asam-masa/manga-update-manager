package platform

import (
	"context"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// locateIncompleteRestoreOriginals borrows the verified storage handle and
// its enumeration cursor under the caller's storage lock.
func locateIncompleteRestoreOriginals(ctx context.Context, storage windows.Handle, decision restore.Decision, plan *restore.Plan) (result restore.OriginalRestorePlacement, err error) {
	if decision != restore.IncompleteCandidate || plan == nil || !validRestorePlacementID(plan.RestoreID) {
		return result, restore.ErrIncompletePlacement
	}
	var held []windows.Handle
	defer func() {
		for i := len(held) - 1; i >= 0; i-- {
			err = errors.Join(err, closeRestorePlacementChild(held[i]))
		}
		err = errors.Join(err, ctx.Err())
		if err != nil {
			result = restore.OriginalRestorePlacement{}
		}
	}()

	retired := storage
	var missingParent windows.Handle
	var missingName string
	for _, name := range [...]string{"restore-retired", plan.RestoreID} {
		handle, missing, err := matchHeldDirectoryChild(ctx, retired, name, true)
		if err != nil {
			return result, fmt.Errorf("hold restore retirement directory %q: %w", name, errors.Join(restore.ErrIncompletePlacement, err))
		}
		if missing {
			missingParent, missingName = retired, name
			retired = 0
			break
		}
		held = append(held, handle)
		retired = handle
	}
	var observations restore.IncompletePlacement
	for _, item := range [...]struct {
		parent windows.Handle
		name   string
		kind   restore.PlacementKind
		out    *restore.PlacementObservation
	}{
		{storage, "manga.sqlite", restore.PlacementFile, &observations.LiveDatabase},
		{retired, "manga.sqlite", restore.PlacementFile, &observations.RetiredDatabase},
		{storage, "covers", restore.PlacementDirectory, &observations.LiveCovers},
		{retired, "covers", restore.PlacementDirectory, &observations.RetiredCovers},
	} {
		if missingName != "" && item.parent == retired {
			*item.out = restore.PlacementObservation{State: restore.Absent}
			continue
		}
		*item.out = observeRestorePlacement(ctx, item.parent, item.name, item.kind)
		if item.out.Err != nil {
			return result, fmt.Errorf("observe restore original %q: %w", item.name, errors.Join(restore.ErrIncompletePlacement, item.out.Err))
		}
	}
	if missingName != "" {
		handle, missing, err := matchHeldDirectoryChild(ctx, missingParent, missingName, true)
		if err == nil && !missing {
			held = append(held, handle)
		}
		if err != nil || !missing {
			return result, fmt.Errorf("recheck absent restore retirement directory %q: %w", missingName, errors.Join(restore.ErrIncompletePlacement, err))
		}
	}
	return restore.LocateIncompleteRestoreOriginals(decision, plan, observations)
}
