package application

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

type restoreWriteFixture struct{ *os.File }

func (f restoreWriteFixture) Size() (int64, error) {
	info, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func TestRestoreWriteVFSViewAndBounds(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "fixture.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if _, err := f.Write([]byte("DB")); err != nil {
		t.Fatal(err)
	}
	v, err := newRestoreWriteVFS(t.Context(), restoreWriteFixture{f}, 8)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../prepared.sqlite", restoreSQLName + "-journal", restoreSQLName + "-wal"} {
		if _, err := v.Open(bad); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("unexpected open for %q: %v", bad, err)
		}
	}
	view, err := v.Open(restoreSQLName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.Open(restoreSQLName); !errors.Is(err, errRestoreWriteVFSInUse) {
		t.Fatalf("second view: %v", err)
	}
	if err := v.Close(); !errors.Is(err, errRestoreWriteVFSInUse) {
		t.Fatalf("close with live view: %v", err)
	}
	if _, err := view.WriteAt([]byte("new"), 2); err != nil {
		t.Fatal(err)
	}
	if err := view.Truncate(4); err != nil {
		t.Fatal(err)
	}
	if err := view.Sync(); err != nil {
		t.Fatal(err)
	}
	if size, err := view.Size(); err != nil || size != 4 {
		t.Fatalf("size %d: %v", size, err)
	}
	var buf [6]byte
	if n, err := view.ReadAt(buf[:], 0); n != 4 || err != io.EOF || string(buf[:n]) != "DBne" || v.Fault() != nil {
		t.Fatalf("read %d, %q: %v fault=%v", n, buf, err, v.Fault())
	}
	if _, err := view.WriteAt([]byte("X"), 8); !errors.Is(err, errRestoreWriteVFSBounds) {
		t.Fatalf("out-of-bounds write: %v", err)
	}
	if err := view.Truncate(0); !errors.Is(err, errRestoreWriteVFSBounds) {
		t.Fatalf("I/O after fault: %v", err)
	}
	if err := errors.Join(view.Close(), v.Close()); err != nil {
		t.Fatal(err)
	}
	if _, err := view.ReadAt(buf[:], 0); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("ended view: %v", err)
	}
	if _, err := f.ReadAt(buf[:4], 0); err != nil || string(buf[:4]) != "DBne" {
		t.Fatalf("retained file: %q, %v", buf[:4], err)
	}
}

type restoreWriteFaultFixture struct {
	readErr error
	syncErr error
	writes  int
}

func (*restoreWriteFaultFixture) Size() (int64, error)                 { return 4, nil }
func (f *restoreWriteFaultFixture) ReadAt([]byte, int64) (int, error)  { return 1, f.readErr }
func (f *restoreWriteFaultFixture) WriteAt([]byte, int64) (int, error) { f.writes++; return 1, nil }
func (*restoreWriteFaultFixture) Truncate(int64) error                 { return nil }
func (f *restoreWriteFaultFixture) Sync() error                        { return f.syncErr }

func TestRestoreWriteVFSRetainsFirstIOFault(t *testing.T) {
	fault := errors.New("underlying I/O fault")
	for _, tc := range []struct {
		name                   string
		readErr, syncErr, want error
	}{
		{name: "joined EOF", readErr: errors.Join(io.EOF, fault), want: fault},
		{name: "premature EOF", readErr: io.EOF, want: io.ErrUnexpectedEOF},
		{name: "short write", want: io.ErrShortWrite},
		{name: "sync error", syncErr: fault, want: fault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &restoreWriteFaultFixture{readErr: tc.readErr, syncErr: tc.syncErr}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			v, err := newRestoreWriteVFS(ctx, db, 8)
			if err != nil {
				t.Fatal(err)
			}
			view, err := v.Open(restoreSQLName)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.readErr != nil:
				_, err = view.ReadAt(make([]byte, 4), 0)
			case tc.syncErr != nil:
				err = view.Sync()
			default:
				_, err = view.WriteAt([]byte("DB"), 0)
			}
			if !errors.Is(err, tc.want) || !errors.Is(v.Fault(), tc.want) {
				t.Fatalf("I/O: %v, retained: %v, want %v", err, v.Fault(), tc.want)
			}
			cancel()
			writes := db.writes
			if _, err := view.WriteAt([]byte("X"), 0); !errors.Is(err, tc.want) || db.writes != writes {
				t.Fatalf("later I/O reached the file: %v, writes=%d", err, db.writes)
			}
			if err := errors.Join(view.Close(), v.Close()); err != nil || !errors.Is(v.Fault(), tc.want) {
				t.Fatalf("close=%v retained=%v", err, v.Fault())
			}
		})
	}
}
