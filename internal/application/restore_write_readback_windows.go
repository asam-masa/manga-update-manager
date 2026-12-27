package application

import (
	"bytes"
	"context"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/storage"
)

// The caller invokes this after write-side release or when no update is needed.
func readBackUpdatedRestoreSQL(ctx context.Context, db restoreWriteDatabase, limit int64, updates []storage.RestoreCoverIdentityUpdate, ops restoreSQLOps) (r restoreSQLResult, retained *restoreSQLSession) {
	defer func() { r.ContextErr = ctx.Err() }()
	if ctx.Err() != nil {
		return
	}
	if err := db.Sync(); err != nil {
		r.OperationErr = fmt.Errorf("sync prepared restore database: %w", err)
		return
	}
	if ctx.Err() != nil {
		return
	}
	size, err := db.Size()
	if err != nil {
		r.OperationErr = fmt.Errorf("size prepared restore database: %w", err)
		return
	}
	if size <= 0 || size > limit {
		r.OperationErr = errRestoreWriteVFSBounds
		return
	}

	session := &restoreSQLSession{fs: &restoreSQLFS{ctx: ctx, reader: db, size: size}}
	if len(updates) != 0 {
		ops.check = func(ctx context.Context, session *restoreSQLSession, r *restoreSQLResult) {
			session.checkUpdatedRestoreCovers(ctx, r, updates)
		}
	}
	session.run(ctx, ops, &r)
	session.release(&r)
	if r.ReleaseErr != nil {
		r.ContextErr = ctx.Err()
		session.observation = r
		return r, session
	}
	return r, nil
}

var errUpdatedRestoreCover = errors.New("updated restore cover record does not match")

func (s *restoreSQLSession) checkUpdatedRestoreCovers(ctx context.Context, r *restoreSQLResult, updates []storage.RestoreCoverIdentityUpdate) {
	const query = `SELECT relative_path,state,volume_serial,file_id,byte_size,sha256
FROM main.managed_covers WHERE id=? LIMIT 2`
	for _, update := range updates {
		volume := fmt.Sprintf("%016x", update.VolumeSerial)
		fileID := hex.EncodeToString(update.FileID[:])
		s.compareRows(ctx, r, query, []driver.NamedValue{{Ordinal: 1, Value: update.ID}}, 1, 6,
			fmt.Errorf("restored cover %q: %w", update.ID, errUpdatedRestoreCover), func(_ int, row []driver.Value) bool {
				digest, _ := row[5].([]byte)
				return row[0] == "covers/"+update.ID+".png" && row[1] == "ready" &&
					row[2] == volume && row[3] == fileID &&
					row[4] == update.Expected.ByteSize && bytes.Equal(digest, update.Expected.SHA256[:])
			})
		if r.OperationErr != nil || r.ReleaseErr != nil || s.failure() != nil || ctx.Err() != nil {
			return
		}
	}
}
