package platform

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// PlaceRestoreImages creates the live covers directory and places the retained
// images. The caller holds the storage lock, excludes SQL use and cleanup,
// and has confirmed plan publication and retirement of the originals.
func (p *RestorePreparation) PlaceRestoreImages(ctx context.Context, directory string, plan restore.Plan) (err error) {
	if p == nil {
		return os.ErrClosed
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.writeUse != nil || p.writeReleaseErr != nil {
		return errors.Join(ErrRestoreDatabaseWriteInUse, p.writeReleaseErr)
	}
	if p.writeDB != nil || p.writeStarted {
		return ErrRestoreDatabaseWriteUnavailable
	}
	held, err := p.matchPlanFilesLocked(ctx, plan)
	if err != nil {
		return err
	}
	if directory != filepath.Dir(p.work.Path()) {
		return ErrBackupWorkDirectoryIdentity
	}
	verified := false
	defer func() {
		if verified && err == nil {
			p.writeDB = held[plan.NewDatabase]
			p.writeRestoreID = plan.RestoreID
		}
	}()
	guard, err := HoldBackupDirectory(ctx, filepath.Join(directory, restore.ActiveDirectory))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guard.Close(), ctx.Err()) }()
	storage := guard.handles[len(guard.handles)-1]
	if err := verifyRestoreRecordParent(storage, directory); err != nil {
		return err
	}
	covers, err := createRestoreCoversDirectory(ctx, storage)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeRestorePlacementChild(covers)) }()
	if _, err := placeImages(ctx, covers, plan, held); err != nil {
		return err
	}
	if err := p.work.checkPlacedImages(ctx, covers, plan); err != nil {
		return err
	}
	database, err := held[plan.NewDatabase].observePlanFile()
	if err != nil || database != plan.NewDatabase {
		return errors.Join(ErrRestorePreparationFileIdentity, err)
	}
	if err := verifyCreatedRestoreDestinationChild(ctx, storage, covers, "covers"); err != nil {
		return err
	}
	if err := verifyRestoreRecordParent(storage, directory); err != nil {
		return err
	}
	verified = true
	return nil
}

// checkPlacedImages borrows covers and the preparation's workspace while
// both owners are still held. The directory observations are not atomic.
func (w *BackupWorkDirectory) checkPlacedImages(ctx context.Context, covers windows.Handle, plan restore.Plan) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.verifyIdentityLocked(); err != nil {
		return err
	}
	liveNames := make(map[string]string, len(plan.NewImages))
	stagedNames := make(map[string]string, len(plan.NewImages))
	for _, image := range plan.NewImages {
		liveNames[image.ImageID+".png"] = image.ImageID
		stagedNames[".manga-update-restore-"+image.StagedID+".partial"] = image.StagedID
	}
	databaseName := ".manga-update-restore-" + plan.NewDatabase.StagedID + ".partial"
	staged, err := observeIncompleteImageDirectory(ctx, windows.Handle(w.file.Fd()), stagedNames, databaseName)
	if err != nil {
		return err
	}
	live, err := observeIncompleteImageDirectory(ctx, covers, liveNames, "")
	if err != nil {
		return err
	}
	for _, image := range plan.NewImages {
		current := live[image.ImageID]
		if current.State != restore.Present || current.Identity != image.Identity || staged[image.StagedID].State != restore.Absent {
			return fmt.Errorf("check final restore image %s: %w", image.ImageID, restore.ErrIncompletePlacement)
		}
	}
	return errors.Join(w.verifyIdentityLocked(), ctx.Err())
}

func (p *RestorePreparation) matchPlanFilesLocked(ctx context.Context, plan restore.Plan) (map[restore.StagedFile]*RestorePreparationFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if _, _, err := restore.EncodeRecordPair(plan); err != nil {
		return nil, err
	}
	workspaceID, observed, err := p.observePlanFilesLocked(ctx)
	if err != nil {
		return nil, err
	}
	if workspaceID != plan.WorkspaceID || len(observed) != 1+len(plan.NewImages) {
		return nil, ErrRestorePreparationFileIdentity
	}
	held := make(map[restore.StagedFile]*RestorePreparationFile, len(observed))
	for i, staged := range observed {
		held[staged] = p.children[i].file
	}
	if held[plan.NewDatabase] == nil {
		return nil, ErrRestorePreparationFileIdentity
	}
	for _, image := range plan.NewImages {
		if held[image.StagedFile] == nil {
			return nil, ErrRestorePreparationFileIdentity
		}
	}
	return held, nil
}

// placeImages borrows covers and the matched preparation files under the
// storage and preparation locks. The count includes a placement confirmed
// with an error.
func placeImages(ctx context.Context, covers windows.Handle, plan restore.Plan, held map[restore.StagedFile]*RestorePreparationFile) (int, error) {
	confirmed := 0
	for _, image := range plan.NewImages {
		result, err := held[image.StagedFile].placeImage(ctx, covers, image)
		if result.confirmed {
			confirmed++
		}
		if err != nil || !result.confirmed {
			return confirmed, fmt.Errorf("place restore image %s: %w", image.ImageID, errors.Join(restore.ErrIncompletePlacement, err))
		}
	}
	return confirmed, ctx.Err()
}

// placeImage borrows the verified covers handle and its cursor under the
// storage lock. The preparation owner must exclude cleanup and SQL use.
func (f *RestorePreparationFile) placeImage(ctx context.Context, covers windows.Handle, image restore.StagedImage) (restoreFileMoveResult, error) {
	if !validRestorePlacementID(image.StagedID) || !validRestorePlacementID(image.ImageID) {
		return restoreFileMoveResult{}, errInvalidRestorePlacementID
	}
	if err := ctx.Err(); err != nil {
		return restoreFileMoveResult{}, err
	}
	if f == nil || f.work == nil {
		return restoreFileMoveResult{}, os.ErrClosed
	}
	work := f.work
	work.mu.Lock()
	defer work.mu.Unlock()
	if err := work.verifyIdentityLocked(); err != nil {
		return restoreFileMoveResult{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	staged, err := f.observePlanFileLocked()
	if err != nil {
		return restoreFileMoveResult{}, err
	}
	if staged != image.StagedFile {
		return restoreFileMoveResult{}, ErrRestorePreparationFileIdentity
	}
	return moveRestoreObject(ctx, windows.Handle(work.file.Fd()), covers, windows.Handle(f.file.Fd()),
		filepath.Base(f.path), image.ImageID+".png", restore.PlacementFile, image.Identity, f.closeLocked)
}

// createRestoreCoversDirectory borrows the verified storage directory and its
// cursor under the storage lock. The caller closes the returned handle.
func createRestoreCoversDirectory(ctx context.Context, storage windows.Handle) (windows.Handle, error) {
	return prepareRestoreDestinationChild(ctx, storage, "covers", false)
}

// placeRestoreImage borrows verified, held workspace and covers directories
// and their enumeration cursors under the caller's storage lock. The staged
// file must be available for exclusive acquisition by this operation.
func placeRestoreImage(ctx context.Context, workspace, covers windows.Handle, image restore.StagedImage) (restoreFileMoveResult, error) {
	if !validRestorePlacementID(image.StagedID) || !validRestorePlacementID(image.ImageID) {
		return restoreFileMoveResult{}, errInvalidRestorePlacementID
	}
	stagedName := ".manga-update-restore-" + image.StagedID + ".partial"
	object, err := holdRestoreMoveChild(ctx, workspace, stagedName, false, image.Identity)
	if err != nil {
		return restoreFileMoveResult{}, err
	}
	return moveHeldRestoreObject(ctx, workspace, covers, object, stagedName, image.ImageID+".png", restore.PlacementFile, image.Identity)
}
