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

func TestPlaceRetainedRestoreImages(t *testing.T) {
	for _, mode := range []string{"complete", "second image occupied", "last identity mismatched", "extra live file", "replaced live image", "staged name reappeared"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			root, storage := holdRestoreArchiveTestStorage(t)
			preparation, err := CreateRestorePreparation(ctx, root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = preparation.work.Close() })
			var files []*RestorePreparationFile
			for _, contents := range []string{"database", "image one", "image two", "image three"} {
				file, err := preparation.CreateFile(ctx)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = file.Close() })
				if _, err := file.Write([]byte(contents)); err != nil {
					t.Fatal(err)
				}
				files = append(files, file)
			}
			workspace, staged, err := preparation.ObservePlanFiles(ctx)
			if err != nil {
				t.Fatal(err)
			}
			plan := restore.Plan{
				RestoreID: strings.Repeat("a", 32), WorkspaceID: workspace, NewDatabase: staged[0],
				OldDatabase: restore.FileIdentity{VolumeSerial: strings.Repeat("f", 16), FileID: strings.Repeat("1", 32)},
				NewImages: []restore.StagedImage{
					{ImageID: strings.Repeat("b", 32), StagedFile: staged[3]},
					{ImageID: strings.Repeat("c", 32), StagedFile: staged[1]},
					{ImageID: strings.Repeat("d", 32), StagedFile: staged[2]},
				},
			}
			covers, err := createRestoreCoversDirectory(ctx, storage)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = closeRestorePlacementChild(covers) })
			wantCount := 3
			var wantErr error
			occupied := filepath.Join(root, "covers", plan.NewImages[1].ImageID+".png")
			switch mode {
			case "second image occupied":
				if err := os.WriteFile(occupied, []byte("occupant"), 0600); err != nil {
					t.Fatal(err)
				}
				wantCount, wantErr = 1, restore.ErrIncompletePlacement
			case "last identity mismatched":
				plan.NewImages[2].Identity.FileID = strings.Repeat("2", 32)
				wantCount, wantErr = 0, ErrRestorePreparationFileIdentity
			}
			preparation.mu.Lock()
			held, err := preparation.matchPlanFilesLocked(ctx, plan)
			count := 0
			if err == nil {
				count, err = placeImages(ctx, covers, plan, held)
			}
			preparation.mu.Unlock()
			if count != wantCount || !errors.Is(err, wantErr) {
				t.Fatalf("placement: count=%d err=%v", count, err)
			}
			if files[0].ReleaseResult().CloseAttempted {
				t.Fatal("image placement released the prepared DB")
			}
			for i, index := range []int{3, 1, 2} {
				observed := observeRestorePlacement(ctx, covers, plan.NewImages[i].ImageID+".png", restore.PlacementFile)
				if i < count {
					if observed.State != restore.Present || observed.Identity != staged[index].Identity ||
						!files[index].ReleaseResult().Confirmed() {
						t.Fatalf("placed image %d: %+v", i, observed)
					}
				} else {
					if files[index].ReleaseResult().CloseAttempted {
						t.Fatalf("unplaced image %d was released", i)
					}
					if mode != "second image occupied" || i != 1 {
						if observed.State != restore.Absent || observed.Err != nil {
							t.Fatalf("unplaced image %d destination: %+v", i, observed)
						}
					}
				}
			}
			if mode == "second image occupied" {
				if body, err := os.ReadFile(occupied); err != nil || string(body) != "occupant" {
					t.Fatalf("collision changed occupant: %q %v", body, err)
				}
			}
			if count != len(plan.NewImages) {
				return
			}
			var checkErr error
			switch mode {
			case "extra live file":
				if err := os.WriteFile(filepath.Join(root, "covers", "extra"), []byte("unexpected"), 0600); err != nil {
					t.Fatal(err)
				}
				checkErr = restore.ErrIncompletePlacement
			case "replaced live image":
				replacement := filepath.Join(root, "replacement")
				if err := os.WriteFile(replacement, []byte("image one"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(occupied, filepath.Join(root, "original-image")); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(replacement, occupied); err != nil {
					t.Fatal(err)
				}
				checkErr = restore.ErrIncompletePlacement
			case "staged name reappeared":
				if err := os.WriteFile(files[1].Path(), []byte("unexpected"), 0600); err != nil {
					t.Fatal(err)
				}
				checkErr = restore.ErrIncompletePlacement
			}
			if err := preparation.work.checkPlacedImages(ctx, covers, plan); !errors.Is(err, checkErr) {
				t.Fatalf("final placement check: got %v, want %v", err, checkErr)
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
