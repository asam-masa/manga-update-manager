package restoreswitch

import (
	"database/sql"
	"os"
	"testing"

	"golang.org/x/sys/windows"
)

func BenchmarkRecoveryFixtureWriteVFSPeak(b *testing.B) {
	ctx := b.Context()
	path, size := createMemoryPeakFixture(b)
	before := readFixtureProcessMemory(b)
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		b.Fatal(err)
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE,
		0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		b.Fatal(err)
	}
	file := os.NewFile(uintptr(handle), path)
	b.Cleanup(func() { checkHandoffFixtureClose(b, file.Close()) })
	registerHeldWriteFixture(b, file)
	for b.Loop() {
		db, err := sql.Open("sqlite", "file:"+heldFixtureDBName+"?mode=rw&vfs="+heldFixtureVFSName)
		if err != nil {
			b.Fatal(err)
		}
		func() {
			defer func() { checkHandoffFixtureClose(b, db.Close()) }()
			db.SetMaxOpenConns(1)
			var mode string
			if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=MEMORY").Scan(&mode); err != nil || mode != "memory" {
				b.Fatalf("journal mode = %q, err = %v", mode, err)
			}
			if _, err := db.ExecContext(ctx, "UPDATE fixture SET payload=x'7878'"); err != nil {
				b.Fatal(err)
			}
			var value string
			if err := db.QueryRowContext(ctx, "SELECT hex(payload) FROM fixture").Scan(&value); err != nil || value != "7878" {
				b.Fatalf("updated payload = %q, err = %v", value, err)
			}
		}()
	}
	if heldWriteFixture.open || heldWriteFixture.writes == 0 || heldWriteFixture.syncs == 0 || heldWriteFixture.journalOpen != 0 {
		b.Fatalf("unexpected VFS observation: %+v", heldWriteFixture)
	}
	if info, err := file.Stat(); err != nil || info.Size() != size {
		b.Fatalf("output size changed: %v, %v", info, err)
	}
	reportFixtureProcessMemory(b, size, before)
}
