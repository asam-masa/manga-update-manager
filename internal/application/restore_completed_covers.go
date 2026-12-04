package application

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

var ErrRestoreCompletedCovers = errors.New("restored database image records do not match completed placement")

// ReadAndCheckRestoreCompletedCovers borrows the caller's verified read-only
// transaction. Its success does not cover transaction or connection release.
func ReadAndCheckRestoreCompletedCovers(ctx context.Context, tx *sql.Tx, decision restore.Decision, plan *restore.Plan) error {
	if decision != restore.CompleteCandidate || plan == nil {
		return ErrRestoreCompletedCovers
	}
	ids := make([]string, len(plan.NewImages))
	for i, image := range plan.NewImages {
		ids[i] = image.ImageID
	}
	records, err := storage.ReadRestoreCoverRecords(ctx, tx, ids)
	if err != nil {
		return err
	}
	return errors.Join(CheckRestoreCompletedCovers(decision, plan, records), ctx.Err())
}

// CheckRestoreCompletedCovers checks included images against the management
// records read from the restored database. The caller supplies a classified
// plan whose physical placement was verified separately.
func CheckRestoreCompletedCovers(decision restore.Decision, plan *restore.Plan, records []storage.ManagedCover) error {
	if decision != restore.CompleteCandidate || plan == nil {
		return ErrRestoreCompletedCovers
	}
	byID := make(map[string]storage.ManagedCover, len(records))
	for _, record := range records {
		if _, exists := byID[record.ID]; exists {
			return fmt.Errorf("duplicate image record %q: %w", record.ID, ErrRestoreCompletedCovers)
		}
		byID[record.ID] = record
	}
	for _, image := range plan.NewImages {
		record, exists := byID[image.ImageID]
		if !exists || record.RelativePath != "covers/"+image.ImageID+".png" ||
			record.State != "ready" || record.Info == nil ||
			fmt.Sprintf("%016x", record.Info.VolumeSerial) != image.Identity.VolumeSerial ||
			hex.EncodeToString(record.Info.FileID[:]) != image.Identity.FileID {
			return fmt.Errorf("included image %q: %w", image.ImageID, ErrRestoreCompletedCovers)
		}
	}
	return nil
}
