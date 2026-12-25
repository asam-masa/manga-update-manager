package application

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/storage"
	"golang.org/x/sys/windows"
)

// Run each size in a fresh process. Windows reports lifetime peaks.
func BenchmarkRestoreWriteManyPages(b *testing.B) {
	for _, count := range []int{1000, backup.MaxImages} {
		b.Run(fmt.Sprintf("rows-%d", count), func(b *testing.B) {
			ctx := b.Context()
			path := filepath.Join(b.TempDir(), "fixture.sqlite")
			uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path), RawQuery: "mode=rwc"}
			seed, err := sql.Open("sqlite", uri.String())
			if err != nil {
				b.Fatal(err)
			}
			_, seedErr := seed.ExecContext(ctx, `PRAGMA page_size=4096;
CREATE TABLE managed_covers(id TEXT PRIMARY KEY, relative_path TEXT, state TEXT,
volume_serial TEXT, file_id TEXT, byte_size INTEGER, sha256 BLOB, padding BLOB);
WITH RECURSIVE fixture(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM fixture WHERE n<?)
INSERT INTO managed_covers
SELECT printf('%032x',n),printf('covers/%032x.png',n),'ready',
'0000000000000000','00000000000000000000000000000000',1,zeroblob(32),zeroblob(3300) FROM fixture`, count)
			if err := errors.Join(seedErr, seed.Close()); err != nil {
				b.Fatal(err)
			}
			name, err := windows.UTF16PtrFromString(path)
			if err != nil {
				b.Fatal(err)
			}
			handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, 0, nil,
				windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
			if err != nil {
				b.Fatal(err)
			}
			file := os.NewFile(uintptr(handle), path)
			b.Cleanup(func() {
				if err := file.Close(); err != nil {
					b.Error(err)
				}
			})
			db := &restoreWriteMeasuredFile{restoreWriteFixture: restoreWriteFixture{file}}
			size, err := db.Size()
			if err != nil {
				b.Fatal(err)
			}
			updates := make([]storage.RestoreCoverIdentityUpdate, count)
			for i := range updates {
				updates[i] = storage.RestoreCoverIdentityUpdate{
					ID: fmt.Sprintf("%032x", i+1), Expected: storage.ManagedCoverInfo{ByteSize: 1},
					VolumeSerial: 1, FileID: [16]byte{1},
				}
			}
			before := restoreWriteProcessMemory(b)
			for b.Loop() {
				session, err := updateRestoreWriteSQL(ctx, db, backup.MaxDatabaseBytes, updates)
				if err != nil {
					b.Fatalf("update: %v (release: %v)", err, session.releaseError())
				}
				for i := range updates {
					u := &updates[i]
					u.Expected.VolumeSerial, u.VolumeSerial = u.VolumeSerial, u.Expected.VolumeSerial
					u.Expected.FileID, u.FileID = u.FileID, u.Expected.FileID
				}
			}
			if db.writes < int64(count)*4096 {
				b.Fatalf("fixture wrote only %d bytes for %d rows", db.writes, count)
			}
			after := restoreWriteProcessMemory(b)
			b.ReportMetric(float64(size), "input_bytes")
			b.ReportMetric(float64(db.writes)/float64(b.N), "written_bytes/op")
			const mib = 1 << 20
			b.ReportMetric(float64(before.peakCommit)/mib, "setup_peak_commit_MiB")
			b.ReportMetric(float64(after.peakCommit)/mib, "process_peak_commit_MiB")
			b.ReportMetric(float64(after.peakWorkingSet)/mib, "process_peak_ws_MiB")
		})
	}
}

type restoreWriteMeasuredFile struct {
	restoreWriteFixture
	writes int64
}

func (f *restoreWriteMeasuredFile) WriteAt(data []byte, offset int64) (int, error) {
	n, err := f.restoreWriteFixture.WriteAt(data, offset)
	f.writes += int64(n)
	return n, err
}

// Windows PROCESS_MEMORY_COUNTERS, with pointer-sized SIZE_T fields.
type restoreWriteMemoryCounters struct {
	size, pageFaults                         uint32
	peakWorkingSet, workingSet               uintptr
	peakPaged, paged, peakNonPaged, nonPaged uintptr
	commit, peakCommit                       uintptr
}

func restoreWriteProcessMemory(b *testing.B) restoreWriteMemoryCounters {
	b.Helper()
	var counters restoreWriteMemoryCounters
	counters.size = uint32(unsafe.Sizeof(counters))
	read := windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")
	result, _, err := read.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&counters)), uintptr(counters.size))
	if result == 0 {
		b.Fatalf("read process memory counters: %v", err)
	}
	return counters
}
