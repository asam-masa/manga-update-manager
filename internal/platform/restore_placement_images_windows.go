package platform

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// observeRestoreImagePlacement borrows the verified storage directory under
// the storage lock and requires exclusive use of that handle's enumeration
// cursor. The caller owns any wider observation and recheck.
func observeRestoreImagePlacement(ctx context.Context, storage windows.Handle, plan *restore.Plan, allowStagedDatabase bool) (placement restore.CompletedPlacement, err error) {
	if plan == nil || !validRestorePlacementID(plan.WorkspaceID) ||
		!validRestorePlacementID(plan.NewDatabase.StagedID) || len(plan.NewImages) > backup.MaxImages {
		return placement, errInvalidRestorePlacementID
	}
	liveNames := make(map[string]restoreRecordDirectoryEntry, len(plan.NewImages))
	staged := make(map[string]restore.PlacementObservation, len(plan.NewImages))
	for _, image := range plan.NewImages {
		if !validRestorePlacementID(image.ImageID) || !validRestorePlacementID(image.StagedID) ||
			image.StagedID == plan.NewDatabase.StagedID {
			return placement, errInvalidRestorePlacementID
		}
		name := image.ImageID + ".png"
		if _, exists := liveNames[name]; exists {
			return placement, errInvalidRestorePlacementID
		}
		if _, exists := staged[image.StagedID]; exists {
			return placement, errInvalidRestorePlacementID
		}
		liveNames[name] = restoreRecordDirectoryEntry{}
		staged[image.StagedID] = restore.PlacementObservation{}
	}

	var covers, workspace windows.Handle
	defer func() {
		for _, handle := range [...]windows.Handle{workspace, covers} {
			if handle != 0 {
				err = errors.Join(err, closeRestorePlacementChild(handle))
			}
		}
		err = errors.Join(err, ctx.Err())
		if err != nil {
			placement = restore.CompletedPlacement{}
		}
	}()
	var missing bool
	covers, missing, err = matchHeldDirectoryChild(ctx, storage, "covers", true)
	if err != nil || missing {
		return placement, fmt.Errorf("hold live covers: %w", errors.Join(errRestoreRecordMismatch, err))
	}
	workspace, missing, err = matchHeldDirectoryChild(ctx, storage, ".manga-update-backup-db-"+plan.WorkspaceID, true)
	if err != nil || missing {
		return placement, fmt.Errorf("hold restore workspace: %w", errors.Join(errRestoreRecordMismatch, err))
	}

	var unexpected bool
	if err := walkRestoreRecordDirectory(ctx, covers, func(entry restoreRecordDirectoryEntry) {
		previous, expected := liveNames[entry.Name]
		if !expected || previous.Name != "" || !matchesHeldDirectoryEntry(entry, entry.Name, false) {
			unexpected = true
			return
		}
		liveNames[entry.Name] = entry
	}); err != nil || unexpected {
		return placement, errors.Join(errRestoreRecordMismatch, err)
	}
	dbName := ".manga-update-restore-" + plan.NewDatabase.StagedID + ".partial"
	if err := walkRestoreRecordDirectory(ctx, workspace, func(entry restoreRecordDirectoryEntry) {
		if !allowStagedDatabase || entry.Name != dbName {
			unexpected = true
		}
	}); err != nil || unexpected {
		return placement, errors.Join(errRestoreRecordMismatch, err)
	}
	parentID, err := restoreRecordHandleIdentity(covers)
	if err != nil {
		return placement, err
	}
	live := make(map[string]restore.PlacementObservation, len(plan.NewImages))
	for _, image := range plan.NewImages {
		if err := ctx.Err(); err != nil {
			return placement, err
		}
		entry := liveNames[image.ImageID+".png"]
		if entry.Name == "" {
			return placement, fmt.Errorf("live image %s: %w", image.ImageID, errRestoreRecordMismatch)
		}
		handle, missing, err := openHeldDirectoryChild(covers, entry.Name, false)
		if err != nil || missing {
			return placement, errors.Join(errRestoreRecordMismatch, err)
		}
		if err := errors.Join(matchOpenRestoreRecordChild(covers, handle, entry), closeRestorePlacementChild(handle)); err != nil {
			return placement, err
		}
		live[image.ImageID] = restore.PlacementObservation{
			State: restore.Present, Kind: restore.PlacementFile,
			Identity: restore.FileIdentity{VolumeSerial: fmt.Sprintf("%016x", parentID.VolumeSerial), FileID: hex.EncodeToString(entry.FileID[:])},
		}
		handle, missing, err = openHeldDirectoryChild(workspace, ".manga-update-restore-"+image.StagedID+".partial", false)
		if err != nil {
			return placement, err
		}
		if !missing {
			return placement, errors.Join(errRestoreRecordMismatch, closeRestorePlacementChild(handle))
		}
		staged[image.StagedID] = restore.PlacementObservation{State: restore.Absent}
	}
	placement.LiveImages, placement.StagedImages = live, staged
	return placement, nil
}

func closeRestorePlacementChild(handle windows.Handle) error {
	if err := windows.CloseHandle(handle); err != nil {
		return errors.Join(errRestoreRecordRelease, err)
	}
	return nil
}
