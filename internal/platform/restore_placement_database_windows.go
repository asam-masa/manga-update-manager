package platform

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

var errInvalidRestorePlacementID = errors.New("invalid restore database placement identifiers")

// observeRestoreDatabasePlacement borrows the verified storage directory and
// requires exclusive use of its enumeration cursor. It fills only the database
// and retired covers observations. The caller retains the storage instance
// lock and owns any wider observation and recheck.
func observeRestoreDatabasePlacement(ctx context.Context, storage windows.Handle, plan *restore.Plan) (placement restore.CompletedPlacement, err error) {
	if plan == nil || !validRestorePlacementID(plan.RestoreID) ||
		!validRestorePlacementID(plan.WorkspaceID) || !validRestorePlacementID(plan.NewDatabase.StagedID) {
		return placement, errInvalidRestorePlacementID
	}
	var held []windows.Handle
	defer func() {
		for i := len(held) - 1; i >= 0; i-- {
			if closeErr := windows.CloseHandle(held[i]); closeErr != nil {
				err = errors.Join(err, errRestoreRecordRelease, closeErr)
			}
		}
		err = errors.Join(err, ctx.Err())
		if err != nil {
			placement = restore.CompletedPlacement{}
		}
	}()
	hold := func(parent windows.Handle, name string) (windows.Handle, error) {
		handle, missing, err := matchHeldDirectoryChild(ctx, parent, name, true)
		if err != nil || missing {
			return 0, fmt.Errorf("hold restore placement directory %q: %w", name, errors.Join(errRestoreRecordMismatch, err))
		}
		held = append(held, handle)
		return handle, nil
	}
	retiredRoot, err := hold(storage, "restore-retired")
	if err != nil {
		return placement, err
	}
	retired, err := hold(retiredRoot, plan.RestoreID)
	if err != nil {
		return placement, err
	}
	staged, err := hold(storage, ".manga-update-backup-db-"+plan.WorkspaceID)
	if err != nil {
		return placement, err
	}
	for _, item := range []struct {
		parent windows.Handle
		name   string
		kind   restore.PlacementKind
		out    *restore.PlacementObservation
	}{
		{storage, "manga.sqlite", restore.PlacementFile, &placement.LiveDatabase},
		{staged, ".manga-update-restore-" + plan.NewDatabase.StagedID + ".partial", restore.PlacementFile, &placement.StagedDatabase},
		{retired, "manga.sqlite", restore.PlacementFile, &placement.RetiredDatabase},
		{retired, "covers", restore.PlacementDirectory, &placement.RetiredCovers},
	} {
		observation := observeRestorePlacement(ctx, item.parent, item.name, item.kind)
		if observation.Err != nil {
			return placement, fmt.Errorf("observe restore placement %q: %w", item.name, observation.Err)
		}
		*item.out = observation
	}
	return placement, nil
}

func validRestorePlacementID(id string) bool {
	return len(id) == 32 && strings.Trim(id, "0123456789abcdef") == ""
}
