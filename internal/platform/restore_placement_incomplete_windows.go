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
	if decision != restore.IncompleteCandidate {
		return result, restore.ErrIncompletePlacement
	}
	observations, err := observeIncompleteRestoreOriginals(ctx, storage, plan)
	if err != nil {
		return result, err
	}
	result, err = restore.LocateIncompleteRestoreOriginals(decision, plan, observations)
	if err = errors.Join(err, ctx.Err()); err != nil {
		return restore.OriginalRestorePlacement{}, err
	}
	return result, nil
}

func observeIncompleteRestoreOriginals(ctx context.Context, storage windows.Handle, plan *restore.Plan) (result restore.IncompletePlacement, err error) {
	if plan == nil || !validRestorePlacementID(plan.RestoreID) {
		return result, restore.ErrIncompletePlacement
	}
	var held []windows.Handle
	defer func() {
		for i := len(held) - 1; i >= 0; i-- {
			err = errors.Join(err, closeRestorePlacementChild(held[i]))
		}
		err = errors.Join(err, ctx.Err())
		if err != nil {
			result = restore.IncompletePlacement{}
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
	return observations, nil
}

// locateIncompleteRestoreNewDatabase borrows the verified storage handle and
// its enumeration cursor under the caller's storage lock.
func locateIncompleteRestoreNewDatabase(ctx context.Context, storage windows.Handle, decision restore.Decision, plan *restore.Plan) (result restore.NewDatabaseLocation, err error) {
	if decision != restore.IncompleteCandidate || plan == nil || !validRestorePlacementID(plan.RestoreID) ||
		!validRestorePlacementID(plan.WorkspaceID) || !validRestorePlacementID(plan.NewDatabase.StagedID) {
		return 0, restore.ErrIncompletePlacement
	}
	workspace, missing, err := matchHeldDirectoryChild(ctx, storage, ".manga-update-backup-db-"+plan.WorkspaceID, true)
	if err != nil || missing {
		return 0, fmt.Errorf("hold restore workspace: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	defer func() {
		err = errors.Join(err, closeRestorePlacementChild(workspace), ctx.Err())
		if err != nil {
			result = 0
		}
	}()

	type observation struct {
		originals restore.IncompletePlacement
		staged    restore.PlacementObservation
	}
	var previous observation
	for pass := 0; pass < 2; pass++ {
		staged := observeRestorePlacement(ctx, workspace, ".manga-update-restore-"+plan.NewDatabase.StagedID+".partial", restore.PlacementFile)
		if staged.Err != nil {
			return 0, fmt.Errorf("observe staged restore database: %w", errors.Join(restore.ErrIncompletePlacement, staged.Err))
		}
		originals, err := observeIncompleteRestoreOriginals(ctx, storage, plan)
		if err != nil {
			return 0, err
		}
		current := observation{originals: originals, staged: staged}
		// Successful observations have nil errors and can be compared directly.
		if pass != 0 && current != previous {
			return 0, fmt.Errorf("restore database placement changed: %w", restore.ErrIncompletePlacement)
		}
		previous = current
	}
	// Holding the workspace prevents its replacement but does not exclude
	// creation of a case variant in a case-sensitive storage directory.
	rechecked, missing, err := matchHeldDirectoryChild(ctx, storage, ".manga-update-backup-db-"+plan.WorkspaceID, true)
	if err != nil || missing {
		return 0, fmt.Errorf("recheck restore workspace: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	if err := closeRestorePlacementChild(rechecked); err != nil {
		return 0, err
	}
	return restore.LocateIncompleteRestoreNewDatabase(decision, plan, previous.originals, previous.staged)
}
