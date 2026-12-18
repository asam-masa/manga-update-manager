package storage

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
)

// RestoreCoverIdentityUpdate pairs the validated backup record with the
// physical identity confirmed at the image's final location.
type RestoreCoverIdentityUpdate struct {
	ID           string
	Expected     ManagedCoverInfo
	VolumeSerial uint64
	FileID       [16]byte
}

// UpdateRestoreCoverIdentities owns one transaction on the caller's dedicated,
// verified writable preparation connection. The caller owns its release and
// subsequent verification. Any error stops the switch, including cancellation
// observed after commit, when the changes may already be durable.
func UpdateRestoreCoverIdentities(ctx context.Context, conn *sql.Conn, updates []RestoreCoverIdentityUpdate) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(updates) == 0 {
		return nil
	}
	if conn == nil {
		return ErrInvalidManagedCover
	}
	seen := make(map[string]struct{}, len(updates))
	for _, update := range updates {
		if _, duplicate := seen[update.ID]; duplicate || !lowerHex(update.ID, 32) || update.Expected.ByteSize <= 0 {
			return ErrInvalidManagedCover
		}
		seen[update.ID] = struct{}{}
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin restore cover update: %w", err)
	}
	defer func() {
		if rollbackErr := tx.Rollback(); !errors.Is(rollbackErr, sql.ErrTxDone) && rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("roll back restore cover update: %w", rollbackErr))
		}
		err = errors.Join(err, ctx.Err())
	}()
	for _, update := range updates {
		result, err := tx.ExecContext(ctx, `UPDATE managed_covers SET volume_serial=?,file_id=?
WHERE id=? AND relative_path=? AND state='ready' AND volume_serial=? AND file_id=? AND byte_size=? AND sha256=?`,
			fmt.Sprintf("%016x", update.VolumeSerial), hex.EncodeToString(update.FileID[:]),
			update.ID, "covers/"+update.ID+".png", fmt.Sprintf("%016x", update.Expected.VolumeSerial),
			hex.EncodeToString(update.Expected.FileID[:]), update.Expected.ByteSize, update.Expected.SHA256[:])
		if err != nil {
			return fmt.Errorf("update restored cover %q: %w", update.ID, err)
		}
		count, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("count updated restore cover %q: %w", update.ID, err)
		}
		if count != 1 {
			return fmt.Errorf("update restored cover %q matched %d rows: %w", update.ID, count, ErrInvalidManagedCover)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restore cover update: %w", err)
	}
	return nil
}
