package platform

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

type incompleteRestorePlacement struct {
	originals  restore.OriginalRestorePlacement
	database   restore.NewDatabaseLocation
	images     map[string]restore.NewImageLocation
	workspace  BackupWorkDirectoryIdentity
	liveCovers restore.FileIdentity
}

// locateIncompleteRestorePlacement borrows the verified storage handle and
// its enumeration cursor under the caller's storage lock.
func locateIncompleteRestorePlacement(ctx context.Context, storage windows.Handle, decision restore.Decision, plan *restore.Plan) (result incompleteRestorePlacement, err error) {
	if decision != restore.IncompleteCandidate || plan == nil || !validRestorePlacementID(plan.WorkspaceID) ||
		!validRestorePlacementID(plan.NewDatabase.StagedID) || len(plan.NewImages) > backup.MaxImages {
		return incompleteRestorePlacement{}, restore.ErrIncompletePlacement
	}
	liveNames := make(map[string]string, len(plan.NewImages))
	stagedNames := make(map[string]string, len(plan.NewImages))
	for _, img := range plan.NewImages {
		if !validRestorePlacementID(img.ImageID) || !validRestorePlacementID(img.StagedID) || img.StagedID == plan.NewDatabase.StagedID {
			return incompleteRestorePlacement{}, restore.ErrIncompletePlacement
		}
		liveNames[img.ImageID+".png"] = img.ImageID
		stagedNames[".manga-update-restore-"+img.StagedID+".partial"] = img.StagedID
	}
	if len(liveNames) != len(plan.NewImages) || len(stagedNames) != len(plan.NewImages) {
		return incompleteRestorePlacement{}, restore.ErrIncompletePlacement
	}

	originals, err := observeIncompleteRestoreOriginals(ctx, storage, plan)
	if err != nil {
		return incompleteRestorePlacement{}, err
	}
	old, err := restore.LocateIncompleteRestoreOriginals(decision, plan, originals)
	if err != nil {
		return incompleteRestorePlacement{}, err
	}
	workspaceName := ".manga-update-backup-db-" + plan.WorkspaceID
	workspace, missing, err := matchHeldDirectoryChild(ctx, storage, workspaceName, true)
	if err != nil || missing {
		return incompleteRestorePlacement{}, fmt.Errorf("hold image workspace: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	var covers windows.Handle
	defer func() {
		if covers != 0 {
			err = errors.Join(err, closeRestorePlacementChild(covers))
		}
		err = errors.Join(err, closeRestorePlacementChild(workspace), ctx.Err())
		if err != nil {
			result = incompleteRestorePlacement{}
		}
	}()
	workspaceID, err := restoreRecordHandleIdentity(workspace)
	if err != nil {
		return incompleteRestorePlacement{}, err
	}
	dbName := ".manga-update-restore-" + plan.NewDatabase.StagedID + ".partial"
	stagedDB := observeRestorePlacement(ctx, workspace, dbName, restore.PlacementFile)
	database, err := restore.LocateIncompleteRestoreNewDatabase(decision, plan, originals, stagedDB)
	if err != nil {
		return incompleteRestorePlacement{}, err
	}
	var images restore.IncompleteImagePlacement
	if old.Covers.LiveOccupied {
		covers, missing, err = matchHeldDirectoryChild(ctx, storage, "covers", true)
		if err != nil || missing {
			return incompleteRestorePlacement{}, fmt.Errorf("hold live images: %w", errors.Join(restore.ErrIncompletePlacement, err))
		}
		id, err := restoreRecordHandleIdentity(covers)
		if err != nil || imagePlacementIdentity(id.VolumeSerial, id.FileID) != originals.LiveCovers.Identity {
			return incompleteRestorePlacement{}, fmt.Errorf("live images directory changed: %w", errors.Join(restore.ErrIncompletePlacement, err))
		}
		images.LiveImages, err = observeIncompleteImageDirectory(ctx, covers, liveNames, "")
		if err != nil {
			return incompleteRestorePlacement{}, err
		}
	}
	images.StagedImages, err = observeIncompleteImageDirectory(ctx, workspace, stagedNames, dbName)
	if err != nil {
		return incompleteRestorePlacement{}, err
	}
	if covers != 0 {
		liveAgain, err := observeIncompleteImageDirectory(ctx, covers, liveNames, "")
		if err != nil || !maps.Equal(liveAgain, images.LiveImages) {
			return incompleteRestorePlacement{}, fmt.Errorf("live image placement changed during staging observation: %w", errors.Join(restore.ErrIncompletePlacement, err))
		}
	}
	stagedAgain := observeRestorePlacement(ctx, workspace, dbName, restore.PlacementFile)
	if stagedAgain.Err != nil || stagedAgain != stagedDB {
		return incompleteRestorePlacement{}, fmt.Errorf("staged database placement changed: %w", errors.Join(restore.ErrIncompletePlacement, stagedAgain.Err))
	}
	rechecked, err := observeIncompleteRestoreOriginals(ctx, storage, plan)
	if err != nil || rechecked != originals {
		return incompleteRestorePlacement{}, fmt.Errorf("original placement changed: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	checkedWorkspace, missing, err := matchHeldDirectoryChild(ctx, storage, workspaceName, true)
	if err != nil || missing {
		return incompleteRestorePlacement{}, fmt.Errorf("recheck image workspace: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	checkedID, err := restoreRecordHandleIdentity(checkedWorkspace)
	if checkedID != workspaceID {
		err = errors.Join(err, restore.ErrIncompletePlacement)
	}
	if err := errors.Join(err, closeRestorePlacementChild(checkedWorkspace)); err != nil {
		return incompleteRestorePlacement{}, fmt.Errorf("confirm image workspace identity: %w", err)
	}
	locations, err := restore.LocateIncompleteRestoreNewImages(decision, plan, originals, images)
	if err != nil {
		return incompleteRestorePlacement{}, err
	}
	return incompleteRestorePlacement{
		originals: old, database: database, images: locations, workspace: workspaceID, liveCovers: originals.LiveCovers.Identity,
	}, nil
}

func observeIncompleteImageDirectory(ctx context.Context, directory windows.Handle, names map[string]string, databaseName string) (map[string]restore.PlacementObservation, error) {
	enumerate := func() (map[string]restoreRecordDirectoryEntry, error) {
		entries := make(map[string]restoreRecordDirectoryEntry, len(names))
		var unexpected bool
		err := walkRestoreRecordDirectory(ctx, directory, func(entry restoreRecordDirectoryEntry) {
			_, expected := names[entry.Name]
			_, duplicate := entries[entry.Name]
			if (!expected && (databaseName == "" || entry.Name != databaseName)) || duplicate ||
				!matchesHeldDirectoryEntry(entry, entry.Name, false) {
				unexpected = true
				return
			}
			entries[entry.Name] = entry
		})
		if err != nil || unexpected {
			return nil, errors.Join(restore.ErrIncompletePlacement, err)
		}
		return entries, nil
	}
	before, err := enumerate()
	if err != nil {
		return nil, err
	}
	parentID, err := restoreRecordHandleIdentity(directory)
	if err != nil {
		return nil, err
	}
	observations := make(map[string]restore.PlacementObservation, len(names))
	for name, id := range names {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry, listed := before[name]
		handle, missing, err := openHeldDirectoryChild(directory, name, false)
		if err != nil {
			return nil, fmt.Errorf("open image %q: %w", name, errors.Join(restore.ErrIncompletePlacement, err))
		}
		if missing && !listed {
			observations[id] = restore.PlacementObservation{State: restore.Absent}
			continue
		}
		if missing {
			return nil, fmt.Errorf("listed image disappeared %q: %w", name, restore.ErrIncompletePlacement)
		}
		var matchErr error
		if listed {
			matchErr = matchOpenRestoreRecordChild(directory, handle, entry)
		} else {
			matchErr = restore.ErrIncompletePlacement
		}
		if err := errors.Join(matchErr, closeRestorePlacementChild(handle)); err != nil {
			return nil, fmt.Errorf("confirm image %q: %w", name, errors.Join(restore.ErrIncompletePlacement, err))
		}
		observations[id] = restore.PlacementObservation{
			State: restore.Present, Kind: restore.PlacementFile,
			Identity: imagePlacementIdentity(parentID.VolumeSerial, entry.FileID),
		}
	}
	after, err := enumerate()
	if err != nil || !maps.Equal(before, after) {
		return nil, fmt.Errorf("image directory changed: %w", errors.Join(restore.ErrIncompletePlacement, err))
	}
	return observations, nil
}

func imagePlacementIdentity(volume uint64, id [16]byte) restore.FileIdentity {
	return restore.FileIdentity{VolumeSerial: fmt.Sprintf("%016x", volume), FileID: hex.EncodeToString(id[:])}
}
