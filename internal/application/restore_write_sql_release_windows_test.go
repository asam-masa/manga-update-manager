package application

import (
	"errors"
	"testing"
)

type restoreWriteSQLCloseFunc func() error

func (f restoreWriteSQLCloseFunc) Close() error { return f() }

func TestRestoreWriteSQLReleaseStopsOnUnconfirmedResources(t *testing.T) {
	fault := errors.New("injected release failure")
	for _, tc := range []struct {
		name        string
		useErr      error
		dbState     restoreSQLResource
		dbErr       error
		viewState   restoreSQLResource
		viewErr     error
		wantDBClose int
		wantCause   error
	}{
		{name: "rows or transaction", useErr: fault, dbState: restoreSQLAcquired, viewState: restoreSQLAcquired, wantCause: fault},
		{name: "unknown connection", dbState: restoreSQLUnknown, viewState: restoreSQLReleased},
		{name: "connection close", dbState: restoreSQLAcquired, dbErr: fault, viewState: restoreSQLReleased, wantDBClose: 1, wantCause: fault},
		{name: "view close", dbState: restoreSQLAcquired, viewState: restoreSQLUnknown, viewErr: fault, wantDBClose: 1, wantCause: fault},
		{name: "deferred connection close", dbState: restoreSQLAcquired, viewState: restoreSQLAcquired, wantDBClose: 1},
		{name: "missing view observation", dbState: restoreSQLAcquired, viewState: restoreSQLNotAcquired, wantDBClose: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closeCalls := 0
			registration := &registeredRestoreWriteVFS{
				vfs: &restoreWriteVFS{abiView: tc.viewState, abiCloseErr: tc.viewErr},
			}
			s := restoreWriteSQLRelease{
				db: restoreWriteSQLCloseFunc(func() error {
					closeCalls++
					return tc.dbErr
				}),
				dbState: tc.dbState, vfsState: restoreSQLAcquired, registration: registration,
			}
			err := s.release(tc.useErr)
			if err == nil || (tc.wantCause != nil && !errors.Is(err, tc.wantCause)) {
				t.Fatalf("release cause=%v, want failure with cause=%v", err, tc.wantCause)
			}
			if again := s.release(nil); again != err || closeCalls != tc.wantDBClose {
				t.Fatalf("repeated release=%v, connection close count=%d", again, closeCalls)
			}
			if s.vfsState != restoreSQLAcquired || s.registration != registration || s.db == nil {
				t.Fatal("lost required references or VFS state")
			}
		})
	}
}

func TestRestoreWriteSQLReleaseWithoutConnection(t *testing.T) {
	vfs := &restoreWriteVFS{}
	registration, err := registerRestoreWriteVFS(vfs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registration.Close() })
	s := restoreWriteSQLRelease{registration: registration, vfsState: restoreSQLAcquired}
	if err := s.release(nil); err != nil || s.vfsState != restoreSQLReleased || registration.address != 0 {
		t.Fatalf("release without connection: state=%v err=%v", s.vfsState, err)
	}
	unknown := restoreWriteSQLRelease{vfsState: restoreSQLUnknown}
	if err := unknown.release(nil); err == nil {
		t.Fatal("missing registration was accepted as confirmed")
	}
}

func TestRestoreWriteSQLReleaseRetainsFailedRegistration(t *testing.T) {
	fault := errors.New("unregister failed")
	registration := &registeredRestoreWriteVFS{vfs: &restoreWriteVFS{}, address: 1, closeErr: fault}
	s := restoreWriteSQLRelease{registration: registration, vfsState: restoreSQLAcquired}
	err := s.release(nil)
	if !errors.Is(err, fault) || s.vfsState != restoreSQLUnknown || s.registration != registration {
		t.Fatalf("failed unregister: state=%v err=%v", s.vfsState, err)
	}
	if again := s.release(nil); again != err {
		t.Fatalf("changed release result: %v", again)
	}
}
