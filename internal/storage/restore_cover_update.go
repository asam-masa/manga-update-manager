package storage

import (
	"context"
	"database/sql"
	"database/sql/driver"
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
	if err := validateRestoreCoverUpdates(updates); err != nil {
		return err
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
	if err := applyRestoreCoverUpdates(updates, func(query string, args ...any) (sql.Result, error) {
		return tx.ExecContext(ctx, query, args...)
	}); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit restore cover update: %w", err)
	}
	return nil
}

// UpdateRestoreCoverIdentitiesOnDriver uses an already acquired physical
// SQLite connection. check stops further SQL after the first VFS failure.
// A pending transaction and release error must be retained by the caller.
func UpdateRestoreCoverIdentitiesOnDriver(ctx context.Context, conn driver.Conn, updates []RestoreCoverIdentityUpdate, check func() error) (pending driver.Tx, operationErr, releaseErr error) {
	if err := errors.Join(ctx.Err(), check()); err != nil || len(updates) == 0 {
		return nil, err, nil
	}
	if err := validateRestoreCoverUpdates(updates); err != nil {
		return nil, err, nil
	}
	begin, canBegin := conn.(driver.ConnBeginTx)
	exec, canExec := conn.(driver.ExecerContext)
	if !canBegin || !canExec {
		return nil, errors.New("restore write driver lacks transaction support"), nil
	}
	tx, err := begin.BeginTx(ctx, driver.TxOptions{})
	if err != nil || tx == nil {
		return tx, errors.Join(errors.New("begin restore cover update"), err),
			errors.New("restore cover transaction acquisition unconfirmed")
	}
	operationErr = applyRestoreCoverUpdates(updates, func(query string, args ...any) (sql.Result, error) {
		if err := errors.Join(ctx.Err(), check()); err != nil {
			return nil, err
		}
		values := make([]driver.NamedValue, len(args))
		for i, arg := range args {
			values[i] = driver.NamedValue{Ordinal: i + 1, Value: arg}
		}
		return exec.ExecContext(ctx, query, values)
	})
	operationErr = errors.Join(operationErr, ctx.Err(), check())
	if operationErr != nil {
		if err := tx.Rollback(); err != nil {
			return tx, operationErr, fmt.Errorf("roll back restore cover update: %w", err)
		}
		return nil, operationErr, nil
	}
	if err := tx.Commit(); err != nil {
		// The SQLite driver may already have attempted rollback internally.
		return tx, fmt.Errorf("commit restore cover update: %w", err),
			errors.New("restore cover transaction release unconfirmed after commit failure")
	}
	return nil, nil, nil
}

func validateRestoreCoverUpdates(updates []RestoreCoverIdentityUpdate) error {
	seen := make(map[string]struct{}, len(updates))
	for _, update := range updates {
		if _, duplicate := seen[update.ID]; duplicate || !lowerHex(update.ID, 32) || update.Expected.ByteSize <= 0 {
			return ErrInvalidManagedCover
		}
		seen[update.ID] = struct{}{}
	}
	return nil
}

func applyRestoreCoverUpdates(updates []RestoreCoverIdentityUpdate, exec func(string, ...any) (sql.Result, error)) error {
	for _, update := range updates {
		result, err := exec(`UPDATE managed_covers SET volume_serial=?,file_id=?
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
	return nil
}
