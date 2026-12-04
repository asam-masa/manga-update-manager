package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ReadRestoreCoverRecords borrows a read-only transaction on the verified
// restored database. The caller owns the transaction and must check its release.
func ReadRestoreCoverRecords(ctx context.Context, tx *sql.Tx, ids []string) ([]ManagedCover, error) {
	if tx == nil {
		return nil, ErrInvalidManagedCover
	}
	seen := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		if _, duplicate := seen[id]; duplicate || !lowerHex(id, 32) {
			return nil, ErrInvalidManagedCover
		}
		seen[id] = struct{}{}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	covers := make([]ManagedCover, 0, len(ids))
	for _, id := range ids {
		record, err := readRestoreCoverRecord(ctx, tx, id)
		if err != nil {
			return nil, fmt.Errorf("read restored cover %q: %w", id, err)
		}
		covers = append(covers, record)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return covers, nil
}

func readRestoreCoverRecord(ctx context.Context, tx *sql.Tx, id string) (record ManagedCover, err error) {
	rows, err := tx.QueryContext(ctx, managedCoverByIDQuery+" LIMIT 2", id)
	if err != nil {
		return record, err
	}
	defer func() { err = errors.Join(err, databaseCopyReleaseError(rows.Close()), ctx.Err()) }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return record, databaseCopyReleaseError(err)
		}
		return record, ErrManagedCoverNotFound
	}
	record, err = scanManagedCoverRecord(rows)
	if err != nil {
		return record, err
	}
	if record.ID != id || rows.Next() {
		return record, ErrInvalidManagedCover
	}
	return record, databaseCopyReleaseError(rows.Err())
}
