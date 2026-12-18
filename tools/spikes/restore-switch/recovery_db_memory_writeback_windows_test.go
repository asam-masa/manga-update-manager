package restoreswitch

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/platform"
	"golang.org/x/sys/windows"
)

func TestRecoveryFixtureMemoryDBWriteback(t *testing.T) {
	for _, partial := range []bool{false, true} {
		name := "complete"
		if partial {
			name = "interrupted writeback"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			root := canonicalRecoveryTestDirectory(t, t.TempDir())
			lock, err := platform.AcquireStorageLock(root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { checkHandoffFixtureClose(t, lock.Close()) })
			path := filepath.Join(root, "working.sqlite")
			parents, err := platform.HoldBackupDirectory(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { checkHandoffFixtureClose(t, parents.Close()) })
			filename, err := windows.UTF16PtrFromString(path)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := windows.CreateFile(filename, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE,
				0, nil, windows.CREATE_NEW, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
			if err != nil {
				t.Fatal(err)
			}
			file := os.NewFile(uintptr(handle), path)
			t.Cleanup(func() { checkHandoffFixtureClose(t, file.Close()) })
			originalID := handoffFixtureIdentity(t, handle)

			before := memoryDBFixture(t, ctx, nil, `CREATE TABLE fixture(payload BLOB);
INSERT INTO fixture VALUES (zeroblob(12000))`, "")
			if n, err := file.WriteAt(before, 0); err != nil || n != len(before) {
				t.Fatalf("write fixture: %d, %v", n, err)
			}
			if err := file.Sync(); err != nil {
				t.Fatal(err)
			}
			readBack := make([]byte, len(before))
			if _, err := file.ReadAt(readBack, 0); err != nil || !bytes.Equal(readBack, before) {
				t.Fatalf("read original fixture: %v", err)
			}
			after := memoryDBFixture(t, ctx, readBack,
				`UPDATE fixture SET payload=CAST(printf('%.*c', 12000, 'x') AS BLOB)`, "7878")
			if len(after) != len(before) || bytes.Equal(after, before) {
				t.Fatal("fixture must change contents without changing its length")
			}
			output := after
			if partial {
				output = output[:len(output)/2]
			}
			if n, err := file.WriteAt(output, 0); err != nil || n != len(output) {
				t.Fatalf("write updated bytes: %d, %v", n, err)
			}
			if !partial {
				if err := file.Sync(); err != nil {
					t.Fatal(err)
				}
			}
			writer, err := windows.CreateFile(filename, windows.GENERIC_WRITE,
				windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
				nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
			if err == nil {
				checkHandoffFixtureClose(t, windows.CloseHandle(writer))
			}
			if !errors.Is(err, windows.ERROR_SHARING_VIOLATION) || handoffFixtureIdentity(t, handle) != originalID {
				t.Fatalf("retained writer exclusion or identity changed: %v", err)
			}
			if _, err := file.ReadAt(readBack, 0); err != nil {
				t.Fatal(err)
			}
			if partial {
				cut := len(output)
				if bytes.Equal(readBack, before) || bytes.Equal(readBack, after) ||
					!bytes.Equal(readBack[:cut], after[:cut]) || !bytes.Equal(readBack[cut:], before[cut:]) {
					t.Fatal("expected a mix of original and updated bytes under the original ID")
				}
				return
			}
			if !bytes.Equal(readBack, after) {
				t.Fatal("writeback bytes differ from the serialized database")
			}
			memoryDBFixture(t, ctx, readBack, "", "7878")
		})
	}
}

func memoryDBFixture(t *testing.T, ctx context.Context, input []byte, statement, wantPrefix string) []byte {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { checkHandoffFixtureClose(t, db.Close()) }()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { checkHandoffFixtureClose(t, conn.Close()) }()
	if input != nil {
		if err := conn.Raw(func(driver any) error {
			return driver.(interface{ Deserialize([]byte) error }).Deserialize(input)
		}); err != nil {
			t.Fatal(err)
		}
	}
	if statement != "" {
		if _, err := conn.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if wantPrefix != "" {
		var prefix string
		if err := conn.QueryRowContext(ctx, "SELECT hex(substr(payload, 1, 2)) FROM fixture").Scan(&prefix); err != nil || prefix != wantPrefix {
			t.Fatalf("updated payload prefix = %q, err = %v", prefix, err)
		}
	}
	if statement == "" {
		return nil
	}
	var snapshot []byte
	if err := conn.Raw(func(driver any) error {
		var err error
		snapshot, err = driver.(interface{ Serialize() ([]byte, error) }).Serialize()
		return err
	}); err != nil || len(snapshot) == 0 {
		t.Fatalf("serialize fixture: %d bytes, %v", len(snapshot), err)
	}
	return snapshot
}
