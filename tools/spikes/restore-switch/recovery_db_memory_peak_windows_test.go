package restoreswitch

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"golang.org/x/sys/windows"
)

func BenchmarkRecoveryFixtureMemoryDBPeak(b *testing.B) {
	ctx := b.Context()
	path, size := createMemoryPeakFixture(b)
	before := readFixtureProcessMemory(b)
	for b.Loop() {
		input, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		output := memoryDBFixture(b, ctx, input, "UPDATE fixture SET payload=x'7878'", "7878")
		if int64(len(output)) != size {
			b.Fatalf("output size %d, expected %d", len(output), size)
		}
	}
	reportFixtureProcessMemory(b, size, before)
}

func createMemoryPeakFixture(b *testing.B) (string, int64) {
	b.Helper()
	ctx := b.Context()
	const pageSize = 4096
	const pages = backup.MaxDatabaseBytes / pageSize
	path := filepath.Join(b.TempDir(), "fixture.sqlite")
	uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path), RawQuery: "mode=rwc"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { checkHandoffFixtureClose(b, db.Close()) })
	if _, err := db.ExecContext(ctx, `PRAGMA page_size=4096;
CREATE TABLE fixture(payload BLOB); INSERT INTO fixture VALUES (x'0000');
CREATE TABLE filler(payload BLOB);`); err != nil {
		b.Fatal(err)
	}
	// Leave room for table pages and the 4-byte next-page links in overflow pages.
	if _, err := db.ExecContext(ctx, "INSERT INTO filler VALUES (zeroblob(?))", (pages-4)*(pageSize-4)); err != nil {
		b.Fatal(err)
	}
	checkHandoffFixtureClose(b, db.Close())
	file, err := os.Stat(path)
	if err != nil {
		b.Fatal(err)
	}
	if file.Size() > backup.MaxDatabaseBytes || file.Size() < backup.MaxDatabaseBytes-pageSize*4 {
		b.Fatalf("unexpected fixture size %d", file.Size())
	}
	return path, file.Size()
}

func reportFixtureProcessMemory(b *testing.B, size int64, before fixtureProcessMemory) {
	b.Helper()
	after := readFixtureProcessMemory(b)
	const mib = 1 << 20
	b.ReportMetric(float64(size), "input_bytes")
	b.ReportMetric(float64(before.peakWorkingSetSize)/mib, "setup_peak_ws_MiB")
	b.ReportMetric(float64(before.peakCommitCharge)/mib, "setup_peak_commit_MiB")
	b.ReportMetric(float64(after.peakWorkingSetSize)/mib, "process_peak_ws_MiB")
	b.ReportMetric(float64(after.peakCommitCharge)/mib, "process_peak_commit_MiB")
}

// PROCESS_MEMORY_COUNTERS. SIZE_T fields follow the host pointer width.
type fixtureProcessMemory struct {
	size, pageFaultCount                 uint32
	peakWorkingSetSize, workingSetSize   uintptr
	quotaPeakPagedPool, quotaPagedPool   uintptr
	quotaPeakNonPaged, quotaNonPagedPool uintptr
	commitCharge, peakCommitCharge       uintptr
}

func readFixtureProcessMemory(b *testing.B) fixtureProcessMemory {
	b.Helper()
	var counters fixtureProcessMemory
	counters.size = uint32(unsafe.Sizeof(counters))
	read := windows.NewLazySystemDLL("kernel32.dll").NewProc("K32GetProcessMemoryInfo")
	result, _, err := read.Call(uintptr(windows.CurrentProcess()), uintptr(unsafe.Pointer(&counters)), uintptr(counters.size))
	if result == 0 {
		b.Fatalf("read process memory counters: %v", err)
	}
	return counters
}
