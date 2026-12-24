package application

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net/url"

	"github.com/asam-masa/manga-update-manager/internal/storage"
	"modernc.org/sqlite"
)

// The caller owns the write borrow and holds this session if shutdown cannot
// be confirmed. A connection is usable only after open returns without error.
type restoreWriteSQLSession struct {
	vfs              *restoreWriteVFS
	conn             driver.Conn
	rows             driver.Rows
	shutdown         restoreWriteSQLRelease
	operation        error
	contextErr       error
	ioErr            error
	rowsErr          error
	pendingTx        driver.Tx
	txErr            error
	readback         restoreSQLResult
	retainedReadback *restoreSQLSession
}

// If releaseError is non-nil, the caller preserves the session and the
// original preparation hold. Ending the borrow revokes further I/O.
func updateRestoreWriteSQL(ctx context.Context, db restoreWriteDatabase, limit int64, updates []storage.RestoreCoverIdentityUpdate) (*restoreWriteSQLSession, error) {
	s, err := openRestoreWriteSQL(ctx, db, limit)
	if err != nil {
		return s, err
	}
	s.pendingTx, s.operation, s.txErr = storage.UpdateRestoreCoverIdentitiesOnDriver(ctx, s.conn, updates, s.vfs.Fault)
	releaseErr := s.close()
	s.ioErr = s.vfs.Fault()
	s.contextErr = ctx.Err()
	if err := errors.Join(s.operation, s.ioErr, s.contextErr, releaseErr); err != nil {
		return s, err
	}
	s.readback, s.retainedReadback = readBackUpdatedRestoreSQL(ctx, db, limit, updates, preparedRestoreSQLOps())
	return s, s.readback.err()
}

func (s *restoreWriteSQLSession) releaseError() error {
	return errors.Join(s.shutdown.err, s.readback.ReleaseErr)
}

func openRestoreWriteSQL(ctx context.Context, db restoreWriteDatabase, limit int64) (*restoreWriteSQLSession, error) {
	return openRestoreWriteSQLWith(ctx, db, limit, (&sqlite.Driver{}).Open)
}

func openRestoreWriteSQLWith(ctx context.Context, db restoreWriteDatabase, limit int64, connect func(string) (driver.Conn, error)) (s *restoreWriteSQLSession, err error) {
	s = &restoreWriteSQLSession{}
	s.operation = s.acquire(ctx, db, limit, connect)
	s.contextErr = ctx.Err()
	if s.vfs != nil {
		s.ioErr = s.vfs.Fault()
	}
	if err = errors.Join(s.operation, s.contextErr, s.ioErr, s.rowsErr); err != nil {
		releaseErr := s.close()
		s.contextErr = ctx.Err()
		if s.vfs != nil {
			s.ioErr = s.vfs.Fault()
		}
		err = errors.Join(s.operation, s.contextErr, s.ioErr, s.rowsErr, releaseErr)
	}
	return s, err
}

func (s *restoreWriteSQLSession) acquire(ctx context.Context, db restoreWriteDatabase, limit int64, connect func(string) (driver.Conn, error)) error {
	var err error
	s.vfs, err = newRestoreWriteVFS(ctx, db, limit)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return nil
	}
	s.shutdown.vfsState = restoreSQLUnknown
	s.shutdown.registration, err = registerRestoreWriteVFS(s.vfs)
	if err != nil {
		return err
	}
	s.shutdown.vfsState = restoreSQLAcquired
	if ctx.Err() != nil {
		return nil
	}
	dsn := "file:" + restoreSQLName + "?" + url.Values{
		"mode": {"rw"},
		"vfs":  {s.shutdown.registration.name},
	}.Encode()
	s.shutdown.dbState = restoreSQLUnknown
	s.conn, err = connect(dsn)
	s.shutdown.db = s.conn
	if err != nil || s.conn == nil {
		return errors.Join(errors.New("open restore write SQL connection"), err)
	}
	s.shutdown.dbState = restoreSQLAcquired
	if ctx.Err() != nil || s.vfs.Fault() != nil {
		return nil
	}
	return s.configureJournal(ctx)
}

func (s *restoreWriteSQLSession) configureJournal(ctx context.Context) (err error) {
	query, ok := s.conn.(driver.QueryerContext)
	if !ok {
		return errors.New("restore write driver lacks contextual query support")
	}
	s.rows, err = query.QueryContext(ctx, "PRAGMA journal_mode=MEMORY", nil)
	if s.rows == nil {
		s.rowsErr = errors.New("restore write journal rows release unconfirmed")
		return errors.Join(errors.New("restore write journal query returned no rows handle"), err)
	}
	defer func() {
		if closeErr := s.rows.Close(); closeErr != nil {
			s.rowsErr = fmt.Errorf("close restore write journal rows: %w", closeErr)
			return
		}
		s.rows = nil
	}()
	if err != nil {
		return err
	}
	if ctx.Err() != nil || s.vfs.Fault() != nil {
		return nil
	}
	var value [1]driver.Value
	if err := s.rows.Next(value[:]); err != nil {
		return err
	}
	if value[0] != "memory" {
		return errors.New("restore write connection did not select memory journal mode")
	}
	if ctx.Err() != nil || s.vfs.Fault() != nil {
		return nil
	}
	if err := s.rows.Next(value[:]); err != io.EOF {
		return errors.Join(errors.New("expected one restore write journal mode row"), err)
	}
	return nil
}

func (s *restoreWriteSQLSession) close() error {
	return s.shutdown.release(errors.Join(s.rowsErr, s.txErr))
}
