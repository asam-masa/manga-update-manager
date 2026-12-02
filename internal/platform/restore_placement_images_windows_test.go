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

func TestObserveRestoreImagePlacement(t *testing.T) {
	for _, variant := range []string{"matching", "empty", "missing image", "late missing image", "extra image", "staged image", "staged database rejected", "missing workspace"} {
		t.Run(variant, func(t *testing.T) {
			path := t.TempDir()
			parent := openRestoreTestDirectory(t, path)
			plan := &restore.Plan{
				WorkspaceID: strings.Repeat("1", 32),
				NewDatabase: restore.StagedFile{StagedID: strings.Repeat("2", 32)},
				NewImages: []restore.StagedImage{
					{ImageID: strings.Repeat("3", 32), StagedFile: restore.StagedFile{StagedID: strings.Repeat("4", 32)}},
				},
			}
			covers := filepath.Join(path, "covers")
			workspace := filepath.Join(path, ".manga-update-backup-db-"+plan.WorkspaceID)
			if err := os.Mkdir(covers, 0700); err != nil {
				t.Fatal(err)
			}
			if variant != "missing workspace" {
				if err := os.Mkdir(workspace, 0700); err != nil {
					t.Fatal(err)
				}
			}
			image := plan.NewImages[0]
			write := func(name string) {
				t.Helper()
				if err := os.WriteFile(name, []byte("synthetic"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			switch variant {
			case "empty":
				plan.NewImages = nil
			case "missing image":
			default:
				write(filepath.Join(covers, image.ImageID+".png"))
			}
			switch variant {
			case "matching", "late missing image":
				second := restore.StagedImage{ImageID: strings.Repeat("5", 32), StagedFile: restore.StagedFile{StagedID: strings.Repeat("6", 32)}}
				plan.NewImages = append(plan.NewImages, second)
				if variant == "matching" {
					write(filepath.Join(covers, second.ImageID+".png"))
					write(filepath.Join(workspace, ".manga-update-restore-"+plan.NewDatabase.StagedID+".partial"))
				}
			case "extra image":
				write(filepath.Join(covers, "unexpected.png"))
			case "staged image":
				write(filepath.Join(workspace, ".manga-update-restore-"+image.StagedID+".partial"))
			case "staged database rejected":
				write(filepath.Join(workspace, ".manga-update-restore-"+plan.NewDatabase.StagedID+".partial"))
			}
			got, err := observeRestoreImagePlacement(context.Background(), parent, plan, variant != "staged database rejected")
			switch variant {
			case "matching":
				coversHandle := openRestoreTestDirectory(t, covers)
				want := observeRestorePlacement(context.Background(), coversHandle, image.ImageID+".png", restore.PlacementFile)
				if err != nil || want.State != restore.Present || got.LiveImages[image.ImageID] != want ||
					got.StagedImages[image.StagedID].State != restore.Absent ||
					got.LiveImages[plan.NewImages[1].ImageID].State != restore.Present ||
					got.StagedImages[plan.NewImages[1].StagedID].State != restore.Absent ||
					len(got.LiveImages) != 2 || len(got.StagedImages) != 2 {
					t.Fatalf("got=%+v want image=%+v err=%v", got, want, err)
				}
			case "empty":
				if err != nil || len(got.LiveImages) != 0 || len(got.StagedImages) != 0 {
					t.Fatalf("got=%+v err=%v", got, err)
				}
			default:
				if !errors.Is(err, errRestoreRecordMismatch) || got.LiveImages != nil || got.StagedImages != nil {
					t.Fatalf("got=%+v err=%v", got, err)
				}
			}
		})
	}
}
