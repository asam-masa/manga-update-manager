package application

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"unsafe"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/storage"
	"golang.org/x/sys/windows"
)

// Run each size in a fresh process. Windows reports lifetime peaks.
func BenchmarkRestoreWriteManyPages(b *testing.B) {
	for _, fixture := range []struct {
		name                     string
		count, pageSize, padding int
		targetBytes              int64
		exact                    bool
	}{
		{"rows-1000", 1000, 4096, 3300, 0, false},
		{"rows-10000", backup.MaxImages, 4096, 3300, 0, false},
		{"near-limit-4KiB", backup.MaxImages, 4096, 3300, backup.MaxDatabaseBytes, false},
		{"near-limit-16KiB", backup.MaxImages, 16384, 15000, backup.MaxDatabaseBytes, false},
		{"candidate-64MiB-4KiB", backup.MaxImages, 4096, 3300, 64 << 20, false},
		{"candidate-64MiB-16KiB", 4000, 16384, 15000, 64 << 20, false},
		{"exact-64MiB-16KiB", 4000, 16384, 15000, 64 << 20, true},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			ctx := b.Context()
			count := fixture.count
			path := filepath.Join(b.TempDir(), "fixture.sqlite")
			uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path), RawQuery: "mode=rwc"}
			seed, err := sql.Open("sqlite", uri.String())
			if err != nil {
				b.Fatal(err)
			}
			_, seedErr := seed.ExecContext(ctx, fmt.Sprintf("PRAGMA page_size=%d", fixture.pageSize))
			if seedErr == nil {
				_, seedErr = seed.ExecContext(ctx, `CREATE TABLE managed_covers(id TEXT PRIMARY KEY, relative_path TEXT, state TEXT,
volume_serial TEXT, file_id TEXT, byte_size INTEGER, sha256 BLOB, padding BLOB);
WITH RECURSIVE fixture(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM fixture WHERE n<?)
INSERT INTO managed_covers
SELECT printf('%032x',n),printf('covers/%032x.png',n),'ready',
'0000000000000000','00000000000000000000000000000000',1,zeroblob(32),zeroblob(?) FROM fixture`, count, fixture.padding)
			}
			if seedErr == nil && fixture.targetBytes != 0 {
				seedErr = padRestoreWriteFixture(b, seed, int64(fixture.pageSize), fixture.targetBytes, fixture.exact)
			}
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
			if fixture.targetBytes != 0 && (size > fixture.targetBytes || size < fixture.targetBytes-(1<<20)) {
				b.Fatalf("fixture size %d is outside the near-limit range", size)
			}
			if fixture.exact && size != fixture.targetBytes {
				b.Fatalf("fixture size %d, expected exactly %d", size, fixture.targetBytes)
			}
			writeLimit := int64(backup.MaxDatabaseBytes)
			if fixture.targetBytes != 0 {
				writeLimit = fixture.targetBytes
			}
			updates := make([]storage.RestoreCoverIdentityUpdate, count)
			for i := range updates {
				updates[i] = storage.RestoreCoverIdentityUpdate{
					ID: fmt.Sprintf("%032x", i+1), Expected: storage.ManagedCoverInfo{ByteSize: 1},
					VolumeSerial: 1, FileID: [16]byte{1},
				}
			}
			before := restoreWriteProcessMemory(b)
			if limit := os.Getenv("RESTORE_TEST_PROCESS_COMMIT_MIB"); limit != "" {
				limitRestoreWriteMeasurement(b, limit)
			}
			for b.Loop() {
				session, err := updateRestoreWriteSQL(ctx, db, writeLimit, updates)
				if err != nil {
					b.Fatalf("update: %v (release: %v, written_bytes: %d, write VFS state: %d, read VFS state: %d)",
						err, session.releaseError(), db.writes, session.shutdown.vfsState, session.readback.VFS)
				}
				for i := range updates {
					u := &updates[i]
					u.Expected.VolumeSerial, u.VolumeSerial = u.VolumeSerial, u.Expected.VolumeSerial
					u.Expected.FileID, u.FileID = u.FileID, u.Expected.FileID
				}
			}
			if db.writes/int64(b.N) < int64(count)*int64(fixture.pageSize) {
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

// Apply only to this opt-in benchmark process after fixture setup.
func limitRestoreWriteMeasurement(b *testing.B, value string) {
	b.Helper()
	mib, err := strconv.ParseUint(value, 10, strconv.IntSize-20)
	if err != nil || mib == 0 {
		b.Fatalf("invalid process commit limit %q", value)
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() {
		if err := windows.CloseHandle(job); err != nil {
			b.Error(err)
		}
	})
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_PROCESS_MEMORY
	limits.ProcessMemoryLimit = uintptr(mib) << 20
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		b.Fatal(err)
	}
	if err := windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		b.Fatal(err)
	}
}

func padRestoreWriteFixture(b *testing.B, seed *sql.DB, pageSize, targetBytes int64, exact bool) error {
	b.Helper()
	ctx := b.Context()
	if _, err := seed.ExecContext(ctx, "CREATE TABLE filler(payload BLOB)"); err != nil {
		return err
	}
	var pages int64
	if err := seed.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pages); err != nil {
		return err
	}
	remaining := targetBytes/pageSize - pages
	if !exact {
		remaining -= 4
	}
	if remaining <= 0 {
		return fmt.Errorf("no room for filler after %d pages", pages)
	}
	// The four-byte link occupies space in each overflow page.
	_, err := seed.ExecContext(ctx, "INSERT INTO filler VALUES (zeroblob(?))", remaining*(pageSize-4))
	return err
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
