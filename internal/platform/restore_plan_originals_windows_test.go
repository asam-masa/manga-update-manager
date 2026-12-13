package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestObserveRestorePlanOriginals(t *testing.T) {
	ctx := context.Background()
	root, storage := holdRestoreArchiveTestStorage(t)
	check := func(withCovers bool) {
		t.Helper()
		got, err := observeRestorePlanOriginals(ctx, storage)
		if err != nil || (got.covers != nil) != withCovers {
			t.Fatalf("originals=%+v err=%v", got, err)
		}
		db := observeRestorePlacement(ctx, storage, "manga.sqlite", restore.PlacementFile)
		if db.State != restore.Present || got.database != db.Identity {
			t.Fatalf("database: originals=%+v observation=%+v", got, db)
		}
		if withCovers {
			covers := observeRestorePlacement(ctx, storage, "covers", restore.PlacementDirectory)
			if covers.State != restore.Present || *got.covers != covers.Identity {
				t.Fatalf("covers: originals=%+v observation=%+v", got, covers)
			}
		}
	}
	if got, err := observeRestorePlanOriginals(ctx, storage); got != (restorePlanOriginals{}) || !errors.Is(err, errRestorePlanOriginals) {
		t.Fatalf("DB absent: originals=%+v err=%v", got, err)
	}
	if err := os.WriteFile(filepath.Join(root, "manga.sqlite"), []byte("old database"), 0600); err != nil {
		t.Fatal(err)
	}
	check(false)
	covers := filepath.Join(root, "covers")
	if err := os.WriteFile(covers, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := observeRestorePlanOriginals(ctx, storage); got != (restorePlanOriginals{}) || !errors.Is(err, errRestorePlanOriginals) {
		t.Fatalf("wrong type: originals=%+v err=%v", got, err)
	}
	if err := os.Remove(covers); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(covers, 0700); err != nil {
		t.Fatal(err)
	}
	check(true)
}

func TestObserveRestorePlanOriginalsRejectsLateFailure(t *testing.T) {
	for _, name := range []string{"changed covers", "release failure", "cancelled"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			want := errRestorePlanOriginals
			observe := func(_ context.Context, _ windows.Handle, _ string, kind restore.PlacementKind) restore.PlacementObservation {
				calls++
				if kind == restore.PlacementFile {
					return restore.PlacementObservation{State: restore.Present, Kind: kind, Identity: restore.FileIdentity{FileID: "database"}}
				}
				if calls == 2 {
					return restore.PlacementObservation{State: restore.Absent}
				}
				switch name {
				case "release failure":
					want = errRestoreRecordRelease
					return restore.PlacementObservation{Err: errRestoreRecordRelease}
				case "cancelled":
					want = context.Canceled
					cancel()
					return restore.PlacementObservation{State: restore.Absent}
				default:
					return restore.PlacementObservation{State: restore.Present, Kind: kind, Identity: restore.FileIdentity{FileID: "covers"}}
				}
			}
			got, err := observeRestorePlanOriginalsWith(ctx, 0, observe)
			if got != (restorePlanOriginals{}) || !errors.Is(err, want) || calls != 4 {
				t.Fatalf("originals=%+v err=%v calls=%d, want %v", got, err, calls, want)
			}
		})
	}
}
