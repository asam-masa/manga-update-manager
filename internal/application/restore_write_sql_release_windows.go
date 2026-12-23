package application

import (
	"errors"
	"fmt"
	"io"
)

// restoreWriteSQLRelease belongs to a single session owner. The owner keeps
// it and the write borrow if release cannot be confirmed.
type restoreWriteSQLRelease struct {
	db           io.Closer
	registration *registeredRestoreWriteVFS
	dbState      restoreSQLResource
	vfsState     restoreSQLResource
	viewState    restoreSQLResource
	attempted    bool
	err          error
}

// release takes the outcome of ending Rows and transaction use. A non-nil
// useErr means their release could not be confirmed. db must close the
// physical SQLite connection, including reporting its close error.
func (s *restoreWriteSQLRelease) release(useErr error) error {
	if !s.attempted {
		s.attempted = true
		s.viewState = restoreSQLUnknown
		s.err = s.releaseOnce(useErr)
	}
	return s.err
}

func (s *restoreWriteSQLRelease) releaseOnce(useErr error) error {
	if useErr != nil {
		return fmt.Errorf("restore write SQL use release unconfirmed: %w", useErr)
	}
	switch {
	case s.dbState == restoreSQLAcquired && s.db != nil:
		if err := s.db.Close(); err != nil {
			s.dbState = restoreSQLUnknown
			return fmt.Errorf("close restore write SQL connection: %w", err)
		}
		s.dbState = restoreSQLReleased
	case s.dbState != restoreSQLNotAcquired || s.db != nil:
		s.dbState = restoreSQLUnknown
		return errors.New("restore write SQL connection release unconfirmed")
	}

	if s.vfsState == restoreSQLNotAcquired && s.registration == nil && s.dbState == restoreSQLNotAcquired {
		s.viewState = restoreSQLNotAcquired
		return nil
	}
	if s.vfsState != restoreSQLAcquired || s.registration == nil {
		s.vfsState = restoreSQLUnknown
		return errors.New("restore write VFS registration state unconfirmed")
	}
	var viewErr error
	s.viewState, viewErr = s.registration.viewRelease()
	if viewErr != nil {
		return fmt.Errorf("restore write VFS view release unconfirmed: %w", viewErr)
	}
	if s.viewState != restoreSQLReleased &&
		(s.viewState != restoreSQLNotAcquired || s.dbState != restoreSQLNotAcquired) {
		return fmt.Errorf("restore write VFS view release unconfirmed (state %d)", s.viewState)
	}
	if err := s.registration.Close(); err != nil {
		s.vfsState = restoreSQLUnknown
		return fmt.Errorf("unregister restore write VFS: %w", err)
	}
	s.vfsState = restoreSQLReleased
	return nil
}
