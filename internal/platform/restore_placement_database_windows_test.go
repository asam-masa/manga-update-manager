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

func TestObserveRestoreDatabasePlacement(t *testing.T) {
	for _, missingParent := range []string{"", "retired", "workspace"} {
		t.Run("missing parent "+missingParent, func(t *testing.T) {
			root := t.TempDir()
			parent := openRestoreTestDirectory(t, root)
			plan := &restore.Plan{
				RestoreID:   strings.Repeat("1", 32),
				WorkspaceID: strings.Repeat("2", 32),
				NewDatabase: restore.StagedFile{StagedID: strings.Repeat("3", 32)},
			}
			retired := filepath.Join(root, "restore-retired", plan.RestoreID)
			if err := os.MkdirAll(filepath.Dir(retired), 0700); err != nil {
				t.Fatal(err)
			}
			if missingParent != "retired" {
				if err := os.MkdirAll(filepath.Join(retired, "covers"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(retired, "manga.sqlite"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if missingParent != "workspace" {
				if err := os.Mkdir(filepath.Join(root, ".manga-update-backup-db-"+plan.WorkspaceID), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(root, "manga.sqlite"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			got, err := observeRestoreDatabasePlacement(context.Background(), parent, plan)
			if missingParent != "" {
				if err == nil || got.LiveDatabase.State != restore.Unknown || got.StagedDatabase.State != restore.Unknown {
					t.Fatalf("missing parent: placement=%+v err=%v", got, err)
				}
				return
			}
			if err != nil || got.LiveDatabase.State != restore.Present || got.RetiredDatabase.State != restore.Present ||
				got.RetiredCovers.Kind != restore.PlacementDirectory || got.StagedDatabase.State != restore.Absent ||
				got.LiveDatabase.Identity == got.RetiredDatabase.Identity {
				t.Fatalf("placement=%+v err=%v", got, err)
			}
			workspace := filepath.Join(root, ".manga-update-backup-db-"+plan.WorkspaceID)
			if err := os.WriteFile(filepath.Join(workspace, ".manga-update-restore-"+plan.NewDatabase.StagedID+".partial"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			got, err = observeRestoreDatabasePlacement(context.Background(), parent, plan)
			if err != nil || got.StagedDatabase.State != restore.Present {
				t.Fatalf("staged database remains: placement=%+v err=%v", got, err)
			}
			if err := os.Rename(filepath.Join(retired, "covers"), filepath.Join(retired, "saved-covers")); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(retired, "covers"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			got, err = observeRestoreDatabasePlacement(context.Background(), parent, plan)
			if !errors.Is(err, errRestoreRecordMismatch) || got.LiveDatabase.State != restore.Unknown ||
				got.StagedDatabase.State != restore.Unknown || got.RetiredDatabase.State != restore.Unknown ||
				got.RetiredCovers.State != restore.Unknown {
				t.Fatalf("late leaf mismatch: placement=%+v err=%v", got, err)
			}
		})
	}
}

func TestObserveRestoreDatabasePlacementRejectsInvalidIDs(t *testing.T) {
	for _, invalid := range []string{"../retired", strings.Repeat("A", 32), strings.Repeat("a", 31)} {
		for i := range 3 {
			ids := [3]string{strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)}
			ids[i] = invalid
			plan := &restore.Plan{RestoreID: ids[0], WorkspaceID: ids[1], NewDatabase: restore.StagedFile{StagedID: ids[2]}}
			got, err := observeRestoreDatabasePlacement(context.Background(), 0, plan)
			if !errors.Is(err, errInvalidRestorePlacementID) || got.LiveDatabase.State != restore.Unknown {
				t.Fatalf("IDs %v: placement=%+v err=%v", ids, got, err)
			}
		}
	}
}
