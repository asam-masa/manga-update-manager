package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestRetireRestoreDatabase(t *testing.T) {
	for _, mode := range []string{"move", "occupied", "wrong identity", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			directory, storage := holdRestoreArchiveTestStorage(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			const dbName = "manga.sqlite"
			live := filepath.Join(directory, dbName)
			if err := os.WriteFile(live, []byte("old database"), 0600); err != nil {
				t.Fatal(err)
			}
			original := observeRestorePlacement(ctx, storage, dbName, restore.PlacementFile)
			if original.State != restore.Present || original.Err != nil {
				t.Fatal(original)
			}
			id := strings.Repeat("a", 32)
			retirement, err := prepareRestoreRetirement(ctx, storage, id)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := retirement.Close(); err != nil {
					t.Error(err)
				}
			})
			target := filepath.Join(directory, "restore-retired", id, dbName)
			expected := original.Identity
			var cause error
			switch mode {
			case "occupied":
				if err := os.WriteFile(target, []byte("unrelated file"), 0600); err != nil {
					t.Fatal(err)
				}
				cause = restore.ErrIncompletePlacement
			case "wrong identity":
				expected.FileID = strings.Repeat("0", 32)
				cause = restore.ErrIncompletePlacement
			case "cancelled":
				cancel()
				cause = context.Canceled
			}
			result, err := retireRestoreDatabase(ctx, storage, retirement.handle, expected)
			if result.attempted != (cause == nil) || result.confirmed != (cause == nil) || !errors.Is(err, cause) {
				t.Fatalf("retirement: result=%+v err=%v", result, err)
			}
			path := live
			if cause == nil {
				path = target
				if got := observeRestorePlacement(context.Background(), retirement.handle, dbName, restore.PlacementFile); got != original {
					t.Fatalf("retired DB identity: got %+v want %+v", got, original)
				}
				if _, err := os.Lstat(live); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("live DB remains or could not be observed: %v", err)
				}
			} else if got := observeRestorePlacement(context.Background(), storage, dbName, restore.PlacementFile); got != original {
				t.Fatalf("live DB identity changed: got %+v want %+v", got, original)
			}
			if body, err := os.ReadFile(path); err != nil || string(body) != "old database" {
				t.Fatalf("old DB contents changed: %q %v", body, err)
			}
			if mode == "occupied" {
				if body, err := os.ReadFile(target); err != nil || string(body) != "unrelated file" {
					t.Fatalf("occupied target changed: %q %v", body, err)
				}
			}
		})
	}
}

func TestRetireRestoreCovers(t *testing.T) {
	for _, occupied := range []bool{false, true} {
		name := "move directory"
		if occupied {
			name = "occupied target"
		}
		t.Run(name, func(t *testing.T) {
			root, storage := holdRestoreArchiveTestStorage(t)
			ctx := context.Background()
			live := filepath.Join(root, "covers")
			if err := os.Mkdir(live, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(live, "old.png"), []byte("old cover"), 0600); err != nil {
				t.Fatal(err)
			}
			original := observeRestorePlacement(ctx, storage, "covers", restore.PlacementDirectory)
			if original.State != restore.Present || original.Err != nil {
				t.Fatal(original)
			}
			id := strings.Repeat("a", 32)
			owner, err := prepareRestoreRetirement(ctx, storage, id)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := owner.Close(); err != nil {
					t.Error(err)
				}
			})
			target := filepath.Join(root, "restore-retired", id, "covers")
			if occupied {
				if err := os.Mkdir(target, 0700); err != nil {
					t.Fatal(err)
				}
			}
			result, err := retireRestoreCovers(ctx, storage, owner.handle, original.Identity)
			path, parent := target, owner.handle
			if occupied {
				path, parent = live, storage
				if result.attempted || result.confirmed || !errors.Is(err, restore.ErrIncompletePlacement) {
					t.Fatalf("collision: result=%+v err=%v", result, err)
				}
				if entries, err := os.ReadDir(target); err != nil || len(entries) != 0 {
					t.Fatalf("occupied directory changed: %v %v", entries, err)
				}
			} else {
				if !result.attempted || !result.confirmed || err != nil {
					t.Fatalf("move: result=%+v err=%v", result, err)
				}
				if _, err := os.Lstat(live); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("live covers remain or cannot be observed: %v", err)
				}
			}
			if got := observeRestorePlacement(ctx, parent, "covers", restore.PlacementDirectory); got != original {
				t.Fatalf("covers identity: got %+v want %+v", got, original)
			}
			if body, err := os.ReadFile(filepath.Join(path, "old.png")); err != nil || string(body) != "old cover" {
				t.Fatalf("child changed: %q %v", body, err)
			}
		})
	}
}

func TestPrepareRestoreRetirementDoesNotReuseRestoreID(t *testing.T) {
	directory, storage := holdRestoreArchiveTestStorage(t)
	ctx := context.Background()
	id := strings.Repeat("a", 32)
	root := filepath.Join(directory, "restore-retired")
	if result, err := prepareRestoreRetirement(ctx, storage, "../other"); result != nil || !errors.Is(err, errInvalidRestorePlacementID) {
		t.Fatalf("invalid ID: result=%v err=%v", result, err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("invalid restore ID changed storage: %v", err)
	}
	owner, err := prepareRestoreRetirement(ctx, storage, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	path, err := backupHandlePath(owner.handle)
	if err != nil || path != filepath.Join(root, id) {
		t.Fatalf("retirement directory: %q %v", path, err)
	}
	if err := owner.Close(); err != nil {
		t.Fatal(err)
	}
	if repeated, err := prepareRestoreRetirement(ctx, storage, id); repeated != nil || !errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) {
		if repeated != nil {
			_ = repeated.Close()
		}
		t.Fatalf("empty retirement directory reused: %v %v", repeated, err)
	}
	oldFile := filepath.Join(path, "manga.sqlite")
	if err := os.WriteFile(oldFile, []byte("previous restore"), 0600); err != nil {
		t.Fatal(err)
	}
	second, err := prepareRestoreRetirement(ctx, storage, strings.Repeat("b", 32))
	if err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(oldFile); err != nil || string(data) != "previous restore" {
		t.Fatalf("existing retirement changed: %q %v", data, err)
	}
}

func TestPrepareRestoreRetirementRejectsUnsafePath(t *testing.T) {
	for _, kind := range []string{"file", "junction", "cancelled"} {
		t.Run(kind, func(t *testing.T) {
			directory, storage := holdRestoreArchiveTestStorage(t)
			root := filepath.Join(directory, "restore-retired")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cause := errRestoreRecordMismatch
			switch kind {
			case "file":
				if err := os.WriteFile(root, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "junction":
				makeRestoreArchiveTestJunction(t, root, directory)
			case "cancelled":
				cancel()
				cause = context.Canceled
			}
			result, err := prepareRestoreRetirement(ctx, storage, strings.Repeat("a", 32))
			if result != nil {
				_ = result.Close()
			}
			if result != nil || !errors.Is(err, cause) {
				t.Fatalf("unsafe retirement: result=%v err=%v", result, err)
			}
		})
	}
}
