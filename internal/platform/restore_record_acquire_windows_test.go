package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestProcessRestoreRecords(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	path := filepath.Join(base, "storage")
	restoreID, workspaceID, stagedID := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)
	retired := filepath.Join(path, "restore-retired", restoreID)
	workspace := filepath.Join(path, ".manga-update-backup-db-"+workspaceID)
	active := filepath.Join(path, restore.ActiveDirectory)
	for _, dir := range []string{retired, workspace, active} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	storage, missing, err := matchHeldDirectoryChildWithAccess(ctx, openRestoreTestDirectory(t, base), "storage", true,
		windows.FILE_LIST_DIRECTORY|windows.FILE_TRAVERSE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE)
	if err != nil || missing {
		t.Fatalf("hold storage: missing=%v err=%v", missing, err)
	}
	t.Cleanup(func() {
		if err := closeRestorePlacementChild(storage); err != nil {
			t.Error(err)
		}
	})
	canonicalPath, err := backupHandlePath(storage)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireStorageLock(canonicalPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	check := func(want restore.Decision, cause error) {
		t.Helper()
		got, plan, _, err := processRestoreRecords(ctx, storage)
		if got != want || (plan != nil) != (want == restore.CompleteCandidate) || !errors.Is(err, cause) {
			t.Fatalf("decision=%v plan=%v err=%v, want %v / %v", got, plan, err, want, cause)
		}
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	oldPath := filepath.Join(retired, "manga.sqlite")
	newName := ".manga-update-restore-" + stagedID + ".partial"
	write(oldPath, "old DB")
	write(filepath.Join(workspace, newName), "new DB")
	check(restore.NoRecords, nil)
	recordPath := filepath.Join(active, restore.PlanName)
	write(recordPath, "{}")
	check(restore.Stop, restore.ErrInvalidRecord)
	if data, err := os.ReadFile(oldPath); err != nil || string(data) != "old DB" {
		t.Fatalf("old DB changed on uncertain records: %q / %v", data, err)
	}
	old := observeRestorePlacement(ctx, openRestoreTestDirectory(t, retired), "manga.sqlite", restore.PlacementFile)
	newDB := observeRestorePlacement(ctx, openRestoreTestDirectory(t, workspace), newName, restore.PlacementFile)
	body := fmt.Sprintf(`{"version":1,"restoreId":%q,"workspaceId":%q,"oldDatabase":{"volumeSerial":%q,"fileId":%q},"oldCovers":null,"newDatabase":{"stagedId":%q,"identity":{"volumeSerial":%q,"fileId":%q}},"newImages":[]}`,
		restoreID, workspaceID, old.Identity.VolumeSerial, old.Identity.FileID, stagedID, newDB.Identity.VolumeSerial, newDB.Identity.FileID)
	write(recordPath, body)
	completionPath := filepath.Join(active, restore.CompletionName)
	write(completionPath, fmt.Sprintf(`{"version":1,"restoreId":%q,"planSha256":"%x"}`, restoreID, sha256.Sum256([]byte(body))))
	check(restore.Stop, errRestoreRecordMismatch)
	liveDB := filepath.Join(path, "manga.sqlite")
	stagedDB := filepath.Join(workspace, newName)
	liveCovers := filepath.Join(path, "covers")
	if err := os.Rename(stagedDB, liveDB); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(liveCovers, 0700); err != nil {
		t.Fatal(err)
	}
	check(restore.CompleteCandidate, nil)
	checkAfterVerification := func(t *testing.T, verify func() error, want restore.Decision, cause error) {
		t.Helper()
		called := false
		got, err := ProcessRestoreRecords(ctx, canonicalPath, func(context.Context, *restore.Plan) error {
			called = true
			return verify()
		})
		if !called || got != want || !errors.Is(err, cause) {
			t.Fatalf("called=%v decision=%v err=%v, want %v / %v", called, got, err, want, cause)
		}
	}
	t.Run("body changed on the same file", func(t *testing.T) {
		checkAfterVerification(t, func() error {
			return os.WriteFile(recordPath, []byte(body+"\n"), 0600)
		}, restore.Stop, errRestoreRecordMismatch)
		write(recordPath, body)
	})
	t.Run("same bytes in a different file", func(t *testing.T) {
		previous := filepath.Join(path, "previous-plan")
		checkAfterVerification(t, func() error {
			if err := os.Rename(recordPath, previous); err != nil {
				return err
			}
			return os.WriteFile(recordPath, []byte(body), 0600)
		}, restore.Stop, errRestoreRecordMismatch)
		if err := os.Remove(recordPath); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(previous, recordPath); err != nil {
			t.Fatal(err)
		}
	})
	if data, err := os.ReadFile(oldPath); err != nil || string(data) != "old DB" {
		t.Fatalf("complete candidate changed old DB: %q / %v", data, err)
	}
	if err := os.Remove(completionPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(liveDB, stagedDB); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(liveCovers); err != nil {
		t.Fatal(err)
	}
	decision, err := ProcessRestoreRecords(ctx, canonicalPath, nil)
	if decision != restore.IncompleteCandidate || err != nil {
		t.Fatalf("incomplete candidate: decision=%v err=%v", decision, err)
	}
	if got := observeRestorePlacement(ctx, storage, "manga.sqlite", restore.PlacementFile); got != old {
		t.Fatalf("old DB was not restored: got %+v want %+v", got, old)
	}
	archivedPlan := filepath.Join(path, "restore-records", "rolled-back", restoreID, restore.PlanName)
	if data, err := os.ReadFile(archivedPlan); err != nil || string(data) != body {
		t.Fatalf("plan was not preserved: %q / %v", data, err)
	}
	if decision, err := ProcessRestoreRecords(ctx, canonicalPath, nil); decision != restore.NoRecords || err != nil {
		t.Fatalf("after rollback archive: decision=%v err=%v", decision, err)
	}
}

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
	observations, err := acquireRestoreRecords(context.Background(), 1, restore.ActiveDirectory, ops)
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
			got, err := acquireRestoreRecords(ctx, 5, restore.ActiveDirectory, ops)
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
