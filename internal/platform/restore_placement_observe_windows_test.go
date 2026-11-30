package platform

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestObserveRestorePlacement(t *testing.T) {
	path := t.TempDir()
	if err := os.WriteFile(filepath.Join(path, "catalog.db"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(path, "covers"), 0700); err != nil {
		t.Fatal(err)
	}
	parent := openRestoreTestDirectory(t, path)
	for _, item := range []struct {
		name string
		kind restore.PlacementKind
	}{
		{"catalog.db", restore.PlacementFile},
		{"covers", restore.PlacementDirectory},
	} {
		observed := observeRestorePlacement(context.Background(), parent, item.name, item.kind)
		if observed.State != restore.Present || observed.Kind != item.kind || observed.Err != nil {
			t.Fatalf("%s: %+v", item.name, observed)
		}
		file, err := os.Open(filepath.Join(path, item.name))
		if err != nil {
			t.Fatal(err)
		}
		id, err := restoreRecordHandleIdentity(windows.Handle(file.Fd()))
		if err := errors.Join(err, file.Close()); err != nil {
			t.Fatal(err)
		}
		want := restore.FileIdentity{VolumeSerial: fmt.Sprintf("%016x", id.VolumeSerial), FileID: hex.EncodeToString(id.FileID[:])}
		if observed.Identity != want {
			t.Fatalf("%s: identity=%+v want=%+v", item.name, observed.Identity, want)
		}
	}
	if missing := observeRestorePlacement(context.Background(), parent, "missing.db", restore.PlacementFile); missing != (restore.PlacementObservation{State: restore.Absent}) {
		t.Fatalf("absence: %+v", missing)
	}
	for _, name := range []string{"Catalog.db", "covers", "../catalog.db", "catalog.db:stream", "CON", "catalog.db.", "\xff.db"} {
		got := observeRestorePlacement(context.Background(), parent, name, restore.PlacementFile)
		if got.State != restore.Unknown || got.Err == nil || got.Identity != (restore.FileIdentity{}) {
			t.Errorf("%s: %+v", name, got)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if got := observeRestorePlacement(ctx, parent, "missing.db", restore.PlacementFile); got.State != restore.Unknown || !errors.Is(got.Err, context.Canceled) {
		t.Fatalf("canceled observation: %+v", got)
	}
}
