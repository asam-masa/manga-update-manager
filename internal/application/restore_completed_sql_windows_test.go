package application

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"

	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestProbeCompletedRestoreSQL(t *testing.T) {
	for _, mode := range []string{"normal", "journal before", "journal after", "SQL release unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			dir := canonicalCompletedSQLTestDirectory(t)
			lock, err := platform.AcquireStorageLock(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
			path := filepath.Join(dir, "manga.sqlite")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			_, createErr := db.Exec("CREATE TABLE fixture (id INTEGER)")
			if err := errors.Join(createErr, db.Close()); err != nil {
				t.Fatal(err)
			}
			plan := &restore.Plan{NewDatabase: restore.StagedFile{Identity: completedSQLTestIdentity(t, path)}}
			ops := preparedRestoreSQLOps()
			journalCreated := false
			if mode == "journal before" {
				if err := os.WriteFile(path+"-journal", nil, 0600); err != nil {
					t.Fatal(err)
				}
				ops.connect = func(string) (driver.Conn, error) {
					t.Fatal("connected despite an existing journal")
					return nil, nil
				}
			}
			if mode == "journal after" {
				ops.check = func(_ context.Context, _ *restoreSQLSession, r *restoreSQLResult) {
					r.OperationErr = os.WriteFile(path+"-journal", nil, 0600)
					journalCreated = r.OperationErr == nil
				}
			}
			if mode == "SQL release unconfirmed" {
				ops.register = func(*restoreSQLFS) (string, io.Closer, error) {
					return "", nil, errors.New("synthetic unknown registration")
				}
			}
			result, err := probeCompletedRestoreSQL(ctx, dir, restore.CompleteCandidate, plan, ops)
			if mode == "normal" {
				if err != nil || result.SQL.DB != restoreSQLReleased || result.SQL.VFS != restoreSQLReleased {
					t.Fatalf("SQL=%+v error=%v", result.SQL, err)
				}
			} else if err == nil {
				t.Fatal("expected failed verification")
			}
			if mode == "journal after" && (!journalCreated || result.SQL.err() != nil ||
				result.SQL.DB != restoreSQLReleased || result.SQL.VFS != restoreSQLReleased) {
				t.Fatalf("failed before final journal check: created=%v SQL=%+v error=%v", journalCreated, result.SQL, err)
			}
			if mode == "SQL release unconfirmed" {
				if result.database == nil || result.session == nil || result.SQL.ReleaseErr == nil {
					t.Fatalf("unconfirmed result: %+v", result)
				}
				// The mock never allocated a native VFS.
				if err := result.database.Close(); err != nil {
					t.Fatal(err)
				}
			} else if result.database != nil || result.session != nil {
				t.Fatal("unexpected retained resources")
			}
		})
	}
}

func completedSQLTestIdentity(t *testing.T, path string) restore.FileIdentity {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var id platform.BackupWorkDirectoryIdentity
	idErr := windows.GetFileInformationByHandleEx(windows.Handle(file.Fd()), windows.FileIdInfo, (*byte)(unsafe.Pointer(&id)), uint32(unsafe.Sizeof(id)))
	if err := errors.Join(idErr, file.Close()); err != nil {
		t.Fatal(err)
	}
	return restore.FileIdentity{VolumeSerial: fmt.Sprintf("%016x", id.VolumeSerial), FileID: fmt.Sprintf("%x", id.FileID[:])}
}

func canonicalCompletedSQLTestDirectory(t *testing.T) string {
	t.Helper()
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var name [32768]uint16
	n, err := windows.GetFinalPathNameByHandle(windows.Handle(dir.Fd()), &name[0], uint32(len(name)), 0)
	if err := errors.Join(err, dir.Close()); err != nil || n == 0 || n >= uint32(len(name)) {
		t.Fatalf("canonical test directory: n=%d err=%v", n, err)
	}
	return strings.TrimPrefix(windows.UTF16ToString(name[:n]), `\\?\`)
}
