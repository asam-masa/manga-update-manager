package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
)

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
			covers, err := prepareRestoreDestinationChild(ctx, storage, "covers", false)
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
