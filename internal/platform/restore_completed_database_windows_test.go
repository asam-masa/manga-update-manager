package platform

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestHoldCompletedRestoreDatabase(t *testing.T) {
	directory := t.TempDir()
	parent := openRestoreTestDirectory(t, directory)
	path := filepath.Join(directory, "manga.sqlite")
	const body = "restored synthetic database"
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	observation := observeRestorePlacement(context.Background(), parent, "manga.sqlite", restore.PlacementFile)
	if observation.Err != nil || observation.State != restore.Present {
		t.Fatalf("observe: %+v", observation)
	}
	plan := &restore.Plan{NewDatabase: restore.StagedFile{Identity: observation.Identity}}
	owner, err := holdCompletedRestoreDatabase(context.Background(), parent, restore.CompleteCandidate, plan)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	reader, size := owner.ReaderAt()
	if _, exposesClose := reader.(io.Closer); exposesClose {
		t.Fatal("borrowed reader can close the file")
	}
	if _, exposesWrite := reader.(io.WriterAt); exposesWrite {
		t.Fatal("borrowed reader can write the file")
	}
	buf := make([]byte, len(body))
	if n, err := reader.ReadAt(buf, 0); err != nil || n != len(buf) || string(buf) != body || size != int64(len(body)) {
		t.Fatalf("read=%q size=%d err=%v", buf, size, err)
	}
	if err := os.Rename(path, filepath.Join(directory, "displaced.sqlite")); !errors.Is(err, windows.ERROR_SHARING_VIOLATION) &&
		!errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("rename while held: %v", err)
	}
	for range 2 {
		if err := owner.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reader.ReadAt(buf, 0); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("borrow after close: %v", err)
	}
	if err := os.Rename(path, filepath.Join(directory, "displaced.sqlite")); err != nil {
		t.Fatal(err)
	}
	if got, err := holdCompletedRestoreDatabase(context.Background(), parent, restore.CompleteCandidate, plan); got != nil || !errors.Is(err, restore.ErrCompletedPlacement) {
		t.Fatalf("absent: owner=%v err=%v", got, err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := holdCompletedRestoreDatabase(context.Background(), parent, restore.CompleteCandidate, plan); got != nil || !errors.Is(err, restore.ErrCompletedPlacement) {
		t.Fatalf("same bytes under replacement identity: owner=%v err=%v", got, err)
	}
	if err := os.Rename(path, filepath.Join(directory, "replacement.sqlite")); err != nil {
		t.Fatalf("mismatch left the file held: %v", err)
	}
}
