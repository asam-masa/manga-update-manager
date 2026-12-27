package application

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"strconv"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

type preparedRestorePlanFiles struct {
	workspaceID string
	database    restore.StagedFile
	images      []restore.StagedImage
}

// switchPreparedRestore requires the storage lock and quiescent normal use.
func (p *PreparedRestore) switchPreparedRestore(ctx context.Context, directory string) (platform.RestoreRecordSequenceResult, error) {
	return p.validateAndPublishRestorePlan(ctx, directory, restoreDatabaseWriteLimit, func(ctx context.Context, plan restore.Plan) error {
		return p.preparation.PlaceRestoreDatabase(ctx, directory, plan)
	})
}

// validateAndPublishRestorePlan requires the storage lock and quiescent
// normal access throughout validation and the switch.
func (p *PreparedRestore) validateAndPublishRestorePlan(ctx context.Context, directory string, limit int64,
	switchAndVerify func(context.Context, restore.Plan) error) (platform.RestoreRecordSequenceResult, error) {
	expected, _, err := checkPreparedRestoreWithImages(ctx, p, limit)
	if err != nil {
		return platform.RestoreRecordSequenceResult{}, err
	}
	return p.publishPlanWithDatabaseUpdate(ctx, directory, expected, limit, switchAndVerify)
}

// publishPlanWithDatabaseUpdate requires the caller to hold the storage lock,
// stop normal access, and supply the results of prepared DB/image validation.
func (p *PreparedRestore) publishPlanWithDatabaseUpdate(ctx context.Context, directory string,
	expected map[string]storage.ManagedCoverInfo, limit int64,
	switchAndVerify func(context.Context, restore.Plan) error) (platform.RestoreRecordSequenceResult, error) {
	if p.manifest.Database.Size <= 0 || (len(p.manifest.Images) != 0 && p.manifest.Database.Size > limit) {
		return platform.RestoreRecordSequenceResult{}, errRestoreWriteVFSBounds
	}
	if len(expected) != len(p.manifest.Images) {
		return platform.RestoreRecordSequenceResult{}, storage.ErrInvalidManagedCover
	}
	validated := make(map[string]storage.ManagedCoverInfo, len(expected))
	for _, image := range p.manifest.Images {
		info, ok := expected[image.ID]
		if !ok || info.ByteSize != image.Size || hex.EncodeToString(info.SHA256[:]) != image.SHA256 {
			return platform.RestoreRecordSequenceResult{}, storage.ErrInvalidManagedCover
		}
		validated[image.ID] = info
	}
	return p.publishPlanRetireAndSwitch(ctx, directory,
		func(ctx context.Context, plan restore.Plan, borrow platform.RestoreDatabaseWriteIO) (bool, error) {
			if len(plan.NewImages) == 0 {
				result, retained := readBackUpdatedRestoreSQL(ctx, borrow, backup.MaxDatabaseBytes, nil, preparedRestoreSQLOps())
				if retained != nil {
					// The switch callback already runs under p.mu.
					p.retainedSQL = retained
				}
				return result.ReleaseErr == nil, result.err()
			}
			updates := make([]storage.RestoreCoverIdentityUpdate, 0, len(plan.NewImages))
			for _, image := range plan.NewImages {
				info, ok := validated[image.ImageID]
				volume, volumeErr := strconv.ParseUint(image.Identity.VolumeSerial, 16, 64)
				var fileID [16]byte
				if !ok || volumeErr != nil || len(image.Identity.FileID) != hex.EncodedLen(len(fileID)) {
					return true, storage.ErrInvalidManagedCover
				}
				if _, err := hex.Decode(fileID[:], []byte(image.Identity.FileID)); err != nil {
					return true, storage.ErrInvalidManagedCover
				}
				updates = append(updates, storage.RestoreCoverIdentityUpdate{
					ID: image.ImageID, Expected: info, VolumeSerial: volume, FileID: fileID,
				})
			}
			session, err := updateRestoreWriteSQL(ctx, borrow, limit, updates)
			if session.releaseError() != nil {
				// The switch callback already runs under p.mu.
				p.retainedWriteSQL = session
				return false, err
			}
			return true, err
		}, switchAndVerify)
}

// observePlanFiles ties the retained staged files to the validated manifest
// mapping. It neither transfers ownership nor permits a switch.
func (p *PreparedRestore) observePlanFiles(ctx context.Context) (preparedRestorePlanFiles, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.observePlanFilesLocked(ctx)
}

// buildPlan requires the caller to keep the same storage lock and stop normal
// DB/file activity. It returns observations, not permission to move files.
func (p *PreparedRestore) buildPlan(ctx context.Context, directory string) (restore.Plan, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.buildPlanLocked(ctx, directory)
}

// publishPlanAndSwitch requires the same storage lock and quiescent normal
// use as buildPlan. The callback must not re-enter the PreparedRestore owner.
// It may return nil only after verifying the completed switch.
func (p *PreparedRestore) publishPlanAndSwitch(ctx context.Context, directory string,
	switchAndVerify func(context.Context, restore.Plan) error) (platform.RestoreRecordSequenceResult, error) {
	if switchAndVerify == nil {
		return platform.RestoreRecordSequenceResult{}, errors.New("missing restore switch and verification operation")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	plan, err := p.buildPlanLocked(ctx, directory)
	if err != nil {
		return platform.RestoreRecordSequenceResult{}, err
	}
	result, err := platform.PublishRestoreRecordSequence(ctx, directory, plan, func(ctx context.Context) error {
		// Set before invoking the callback so a panic cannot re-enable
		// preparation cleanup after the plan is published.
		p.planMayBePublished = true
		return switchAndVerify(ctx, plan)
	})
	if result.MayHavePublishedPlan() {
		p.planMayBePublished = true
	}
	return result, err
}

// publishPlanRetireAndSwitch retires the originals and places the new images.
// The update runs before database placement and must report whether all
// resources were released, including on failure. Neither callback re-enters p.
func (p *PreparedRestore) publishPlanRetireAndSwitch(ctx context.Context, directory string,
	update func(context.Context, restore.Plan, platform.RestoreDatabaseWriteIO) (bool, error),
	switchAndVerify func(context.Context, restore.Plan) error) (platform.RestoreRecordSequenceResult, error) {
	if switchAndVerify == nil {
		return platform.RestoreRecordSequenceResult{}, errors.New("missing restore switch and verification operation")
	}
	if update == nil {
		return platform.RestoreRecordSequenceResult{}, errors.New("missing restore database update operation")
	}
	return p.publishPlanAndSwitch(ctx, directory, func(ctx context.Context, plan restore.Plan) error {
		if err := platform.RetireRestoreOriginals(ctx, directory, plan); err != nil {
			return err
		}
		if err := p.preparation.PlaceRestoreImages(ctx, directory, plan); err != nil {
			return err
		}
		if err := p.updatePreparedDatabase(ctx, plan, update); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		return switchAndVerify(ctx, plan)
	})
}

func (p *PreparedRestore) updatePreparedDatabase(ctx context.Context, plan restore.Plan,
	update func(context.Context, restore.Plan, platform.RestoreDatabaseWriteIO) (bool, error)) (err error) {
	use, err := p.preparation.BeginDatabaseWrite(ctx, plan.NewDatabase)
	if err != nil {
		return err
	}
	confirmed := false
	defer func() {
		err = errors.Join(err, ctx.Err())
		err = errors.Join(err, use.End(confirmed, err))
	}()
	confirmed, err = update(ctx, plan, use.IO())
	return err
}

func (p *PreparedRestore) buildPlanLocked(ctx context.Context, directory string) (restore.Plan, error) {
	files, err := p.observePlanFilesLocked(ctx)
	if err != nil {
		return restore.Plan{}, err
	}
	oldDatabase, oldCovers, err := p.preparation.ObservePlanOriginals(ctx, directory)
	if err != nil {
		return restore.Plan{}, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return restore.Plan{}, err
	}
	plan := restore.Plan{
		RestoreID: hex.EncodeToString(id[:]), WorkspaceID: files.workspaceID,
		OldDatabase: oldDatabase, OldCovers: oldCovers, NewDatabase: files.database, NewImages: files.images,
	}
	_, _, err = restore.EncodeRecordPair(plan)
	if err := errors.Join(err, ctx.Err()); err != nil {
		return restore.Plan{}, err
	}
	return plan, nil
}

func (p *PreparedRestore) observePlanFilesLocked(ctx context.Context) (preparedRestorePlanFiles, error) {
	if p.planMayBePublished {
		return preparedRestorePlanFiles{}, ErrPreparedRestorePlanMayBePublished
	}
	if p.cleanupStarted {
		return preparedRestorePlanFiles{}, ErrPreparedRestoreCleanupStarted
	}
	if p.preparation == nil {
		return preparedRestorePlanFiles{}, os.ErrClosed
	}
	if p.sqlReleaseErr != nil {
		return preparedRestorePlanFiles{}, errors.Join(ErrPreparedRestoreSQLReleaseUnconfirmed, p.sqlReleaseErr)
	}
	if p.sqlUse != nil {
		return preparedRestorePlanFiles{}, ErrPreparedRestoreSQLInUse
	}
	workspaceID, files, err := p.preparation.ObservePlanFiles(ctx)
	if err != nil {
		return preparedRestorePlanFiles{}, err
	}
	if len(files) != len(p.files) || len(files) != 1+len(p.manifest.Images) {
		return preparedRestorePlanFiles{}, platform.ErrRestorePreparationFileIdentity
	}
	result := preparedRestorePlanFiles{workspaceID: workspaceID}
	for i, prepared := range p.files {
		if prepared.ImageID == "" {
			if result.database.StagedID != "" {
				return preparedRestorePlanFiles{}, platform.ErrRestorePreparationFileIdentity
			}
			result.database = files[i]
		} else {
			result.images = append(result.images, restore.StagedImage{ImageID: prepared.ImageID, StagedFile: files[i]})
		}
	}
	if result.database.StagedID == "" {
		return preparedRestorePlanFiles{}, platform.ErrRestorePreparationFileIdentity
	}
	if err := ctx.Err(); err != nil {
		return preparedRestorePlanFiles{}, err
	}
	return result, nil
}
