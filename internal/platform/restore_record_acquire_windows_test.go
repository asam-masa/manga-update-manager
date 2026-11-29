package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestClassifyRestoreRecords(t *testing.T) {
	dir, err := backupHandlePath(openRestoreTestDirectory(t, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireStorageLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	check := func(want restore.Decision, wantErr error) {
		t.Helper()
		got, plan, err := ClassifyRestoreRecords(context.Background(), dir)
		if got != want || !errors.Is(err, wantErr) || (plan != nil) != (want == restore.IncompleteCandidate) {
			t.Fatalf("decision=%v plan=%v err=%v", got, plan, err)
		}
	}
	check(restore.NoRecords, nil)
	active := filepath.Join(dir, restore.ActiveDirectory)
	if err := os.Mkdir(active, 0700); err != nil {
		t.Fatal(err)
	}
	check(restore.NoRecords, nil)
	const plan = `{"version":1,"restoreId":"11111111111111111111111111111111","workspaceId":"22222222222222222222222222222222","oldDatabase":{"volumeSerial":"0011223344556677","fileId":"33333333333333333333333333333333"},"oldCovers":null,"newDatabase":{"stagedId":"44444444444444444444444444444444","identity":{"volumeSerial":"0011223344556677","fileId":"55555555555555555555555555555555"}},"newImages":[]}`
	if err := os.WriteFile(filepath.Join(active, restore.PlanName), []byte(plan), 0600); err != nil {
		t.Fatal(err)
	}
	check(restore.IncompleteCandidate, nil)
	if err := os.WriteFile(filepath.Join(active, "unpublished.tmp"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	check(restore.Stop, restore.ErrRecordsUncertain)
}

func TestAcquireRestoreRecordsRejectsChangedObservationAndCloseFailure(t *testing.T) {
	closeFailure := errors.New("synthetic restore record close failure")
	var handles []windows.Handle
	ops := restoreRecordAcquisitionOps{
		match: func(_ context.Context, parent windows.Handle, name string) (windows.Handle, bool, error) {
			switch {
			case name == restore.ActiveDirectory && len(handles) == 0:
				return 2, false, nil
			case name == restore.ActiveDirectory:
				return 3, false, nil
			default:
				return 0, true, nil
			}
		},
		walk: func(_ context.Context, handle windows.Handle, _ func(restoreRecordDirectoryEntry)) error {
			handles = append(handles, handle)
			return nil
		},
		identify: func(handle windows.Handle) (BackupWorkDirectoryIdentity, error) {
			return BackupWorkDirectoryIdentity{FileID: [16]byte{byte(handle)}}, nil
		},
	}
	var closed []windows.Handle
	ops.close = func(handle windows.Handle) error {
		closed = append(closed, handle)
		if handle == 3 {
			return closeFailure
		}
		return nil
	}
	observations, err := acquireRestoreRecords(context.Background(), 1, ops)
	if !errors.Is(err, errRestoreRecordMismatch) || !errors.Is(err, closeFailure) ||
		observations.unpublished != restore.Unknown || observations.files[0].State != restore.Unknown ||
		!slices.Equal(closed, []windows.Handle{3, 2}) {
		t.Fatalf("observations=%+v closed=%v err=%v", observations, closed, err)
	}
}

func TestAcquireRestoreRecordsDiscardsBodyOnLateFailure(t *testing.T) {
	for _, changed := range []bool{false, true} {
		name := "cancel during close"
		wantErr := error(context.Canceled)
		if changed {
			name = "record disappeared"
			wantErr = errRestoreRecordMismatch
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var pass windows.Handle
			var reads int
			var closed []windows.Handle
			ops := restoreRecordAcquisitionOps{
				match: func(_ context.Context, _ windows.Handle, name string) (windows.Handle, bool, error) {
					if name == restore.ActiveDirectory {
						pass++
						return pass, false, nil
					}
					if name == restore.PlanName && (pass == 1 || !changed) {
						return pass + 2, false, nil
					}
					return 0, true, nil
				},
				walk: func(_ context.Context, _ windows.Handle, visit func(restoreRecordDirectoryEntry)) error {
					if pass == 1 || !changed {
						visit(restoreRecordDirectoryEntry{Name: restore.PlanName, FileID: [16]byte{2}})
					}
					return nil
				},
				read: func(_ context.Context, _ windows.Handle, _ string) ([]byte, error) {
					reads++
					return []byte("provisional body"), nil
				},
				identify: func(handle windows.Handle) (BackupWorkDirectoryIdentity, error) {
					var id BackupWorkDirectoryIdentity
					id.FileID[0] = 1
					if handle > 2 {
						id.FileID[0] = 2
					}
					return id, nil
				},
				close: func(handle windows.Handle) error {
					closed = append(closed, handle)
					if !changed {
						cancel()
					}
					return nil
				},
			}
			got, err := acquireRestoreRecords(ctx, 5, ops)
			wantClosed := []windows.Handle{4, 3, 2, 1}
			if changed {
				wantClosed = wantClosed[1:]
			}
			if reads != 1 || !errors.Is(err, wantErr) || !slices.Equal(closed, wantClosed) ||
				got.files[0].State != restore.Unknown || got.files[0].Bytes != nil {
				t.Fatalf("reads=%d observations=%+v closed=%v err=%v", reads, got, closed, err)
			}
		})
	}
}
