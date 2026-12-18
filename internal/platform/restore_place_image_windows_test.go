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

func TestCreateRestoreCoversDirectoryRejectsExistingOrCancelled(t *testing.T) {
	for _, mode := range []string{"directory", "file", "junction", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			root, storage := holdRestoreArchiveTestStorage(t)
			path := filepath.Join(root, "covers")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := errRestoreRecordMismatch
			switch mode {
			case "directory":
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				want = windows.STATUS_OBJECT_NAME_COLLISION
			case "file":
				if err := os.WriteFile(path, []byte("occupant"), 0600); err != nil {
					t.Fatal(err)
				}
			case "junction":
				makeRestoreArchiveTestJunction(t, path, root)
			case "cancelled":
				cancel()
				want = context.Canceled
			}
			before, count, err := listRestoreRecordDirectoryName(context.Background(), storage, "covers")
			if err != nil || (mode == "cancelled" && count != 0) || (mode != "cancelled" && count != 1) {
				t.Fatalf("unexpected fixture before creation: count=%d err=%v", count, err)
			}
			handle, err := createRestoreCoversDirectory(ctx, storage)
			if handle != 0 {
				_ = closeRestorePlacementChild(handle)
			}
			if handle != 0 || !errors.Is(err, want) {
				t.Fatalf("covers creation: handle=%v err=%v", handle, err)
			}
			after, afterCount, err := listRestoreRecordDirectoryName(context.Background(), storage, "covers")
			if err != nil || afterCount != count || after != before {
				t.Fatalf("covers entry changed: before=%+v after=%+v count=%d err=%v", before, after, afterCount, err)
			}
		})
	}
}

func TestPlaceRetainedRestoreImage(t *testing.T) {
	ctx := context.Background()
	root, storage := holdRestoreArchiveTestStorage(t)
	work, err := CreateBackupWorkDirectory(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = work.Close() })
	file, err := CreateRestorePreparationFile(ctx, work)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	if _, err := file.Write([]byte("retained cover")); err != nil {
		t.Fatal(err)
	}
	staged, err := file.observePlanFile()
	if err != nil {
		t.Fatal(err)
	}
	image := restore.StagedImage{ImageID: strings.Repeat("b", 32), StagedFile: staged}
	covers, err := createRestoreCoversDirectory(ctx, storage)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closeRestorePlacementChild(covers) })
	target := filepath.Join(root, "covers", image.ImageID+".png")
	if err := os.WriteFile(target, []byte("occupant"), 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := file.placeImage(ctx, covers, image); got.attempted || got.confirmed || !errors.Is(err, restore.ErrIncompletePlacement) {
		t.Fatalf("collision: result=%+v err=%v", got, err)
	}
	if file.ReleaseResult().CloseAttempted {
		t.Fatal("collision released the retained source")
	}
	if body, err := os.ReadFile(target); err != nil || string(body) != "occupant" {
		t.Fatalf("collision changed occupant: %q %v", body, err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if got, err := file.placeImage(ctx, covers, image); !got.attempted || !got.confirmed || err != nil {
		t.Fatalf("placement: result=%+v err=%v", got, err)
	}
	if !file.ReleaseResult().Confirmed() {
		t.Fatal("placement did not release the source through its owner")
	}
	if body, err := os.ReadFile(target); err != nil || string(body) != "retained cover" {
		t.Fatalf("placed image: %q %v", body, err)
	}
	if _, err := os.Lstat(file.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source remains or could not be observed: %v", err)
	}
	if got := observeRestorePlacement(ctx, covers, filepath.Base(target), restore.PlacementFile); got.State != restore.Present || got.Identity != staged.Identity {
		t.Fatalf("placed identity: %+v", got)
	}
}

func TestPlaceRestoreImage(t *testing.T) {
	for _, mode := range []string{"place", "collision", "different identity", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			root, storage := holdRestoreArchiveTestStorage(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			workspaceName := ".manga-update-backup-db-" + strings.Repeat("a", 32)
			workspace, err := prepareRestoreDestinationChild(ctx, storage, workspaceName, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = closeRestorePlacementChild(workspace) })
			covers, err := createRestoreCoversDirectory(ctx, storage)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = closeRestorePlacementChild(covers) })
			image := restore.StagedImage{
				ImageID: strings.Repeat("b", 32), StagedFile: restore.StagedFile{StagedID: strings.Repeat("c", 32)},
			}
			stagedName := ".manga-update-restore-" + image.StagedID + ".partial"
			finalName := image.ImageID + ".png"
			staged, final := filepath.Join(root, workspaceName, stagedName), filepath.Join(root, "covers", finalName)
			if err := os.WriteFile(staged, []byte("synthetic new cover"), 0600); err != nil {
				t.Fatal(err)
			}
			original := observeRestorePlacement(ctx, workspace, stagedName, restore.PlacementFile)
			if original.State != restore.Present || original.Err != nil {
				t.Fatal(original)
			}
			image.Identity = original.Identity
			var cause error
			switch mode {
			case "collision":
				if err := os.WriteFile(final, []byte("occupant"), 0600); err != nil {
					t.Fatal(err)
				}
				cause = restore.ErrIncompletePlacement
			case "different identity":
				image.Identity.FileID = strings.Repeat("0", 32)
				cause = restore.ErrIncompletePlacement
			case "cancelled":
				cancel()
				cause = context.Canceled
			}
			result, err := placeRestoreImage(ctx, workspace, covers, image)
			success := cause == nil
			if result.attempted != success || result.confirmed != success || !errors.Is(err, cause) {
				t.Fatalf("placement: result=%+v err=%v", result, err)
			}
			path := staged
			if success {
				path = final
				if result := observeRestorePlacement(context.Background(), covers, finalName, restore.PlacementFile); result != original {
					t.Fatalf("placed image identity: got %+v want %+v", result, original)
				}
				if _, err := os.Lstat(staged); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("staged name remains or could not be observed: %v", err)
				}
			} else if result := observeRestorePlacement(context.Background(), workspace, stagedName, restore.PlacementFile); result != original {
				t.Fatalf("staged image changed: got %+v want %+v", result, original)
			}
			if body, err := os.ReadFile(path); err != nil || string(body) != "synthetic new cover" {
				t.Fatalf("image contents changed: %q %v", body, err)
			}
			if mode == "collision" {
				if body, err := os.ReadFile(final); err != nil || string(body) != "occupant" {
					t.Fatalf("occupied target changed: %q %v", body, err)
				}
			}
		})
	}
}
