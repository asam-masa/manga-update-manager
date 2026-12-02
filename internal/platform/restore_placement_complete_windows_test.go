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

func TestCheckRestoreCompletedPlacement(t *testing.T) {
	ctx := context.Background()
	parent := openRestoreTestDirectory(t, t.TempDir())
	directory, err := backupHandlePath(parent)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := AcquireStorageLock(directory)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lock.Close(); err != nil {
			t.Error(err)
		}
	})
	plan := &restore.Plan{
		RestoreID: strings.Repeat("1", 32), WorkspaceID: strings.Repeat("2", 32),
		NewDatabase: restore.StagedFile{StagedID: strings.Repeat("3", 32)},
		NewImages: []restore.StagedImage{
			{ImageID: strings.Repeat("4", 32), StagedFile: restore.StagedFile{StagedID: strings.Repeat("5", 32)}},
		},
	}
	retired := filepath.Join(directory, "restore-retired", plan.RestoreID)
	covers := filepath.Join(directory, "covers")
	workspace := filepath.Join(directory, ".manga-update-backup-db-"+plan.WorkspaceID)
	for _, dir := range []string{retired, covers, workspace} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	imagePath := filepath.Join(covers, plan.NewImages[0].ImageID+".png")
	for _, name := range []string{filepath.Join(directory, "manga.sqlite"), filepath.Join(retired, "manga.sqlite"), imagePath} {
		if err := os.WriteFile(name, []byte("synthetic"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	placement, err := observeCompletedRestorePlacement(ctx, parent, plan)
	if err != nil {
		t.Fatal(err)
	}
	plan.NewDatabase.Identity = placement.LiveDatabase.Identity
	plan.OldDatabase = placement.RetiredDatabase.Identity
	plan.NewImages[0].Identity = placement.LiveImages[plan.NewImages[0].ImageID].Identity
	if err := CheckRestoreCompletedPlacement(ctx, directory, restore.CompleteCandidate, plan); err != nil {
		t.Fatal(err)
	}
	for _, identity := range []*restore.FileIdentity{&plan.NewImages[0].Identity, &plan.NewDatabase.Identity} {
		original := *identity
		identity.FileID = strings.Repeat("0", 32)
		if err := CheckRestoreCompletedPlacement(ctx, directory, restore.CompleteCandidate, plan); !errors.Is(err, restore.ErrCompletedPlacement) {
			t.Fatalf("mismatch: %v", err)
		}
		*identity = original
	}
}

func TestCheckRestorePlacementTwiceRejectsLateChange(t *testing.T) {
	plan := &restore.Plan{
		OldDatabase: restore.FileIdentity{FileID: "old"},
		NewDatabase: restore.StagedFile{Identity: restore.FileIdentity{FileID: "new"}},
	}
	calls := 0
	err := checkRestorePlacementTwice(context.Background(), restore.CompleteCandidate, plan, func(context.Context) (restore.CompletedPlacement, error) {
		calls++
		p := restore.CompletedPlacement{
			LiveDatabase:    restore.PlacementObservation{State: restore.Present, Kind: restore.PlacementFile, Identity: plan.NewDatabase.Identity},
			StagedDatabase:  restore.PlacementObservation{State: restore.Absent},
			RetiredDatabase: restore.PlacementObservation{State: restore.Present, Kind: restore.PlacementFile, Identity: plan.OldDatabase},
			RetiredCovers:   restore.PlacementObservation{State: restore.Absent},
		}
		if calls == 2 {
			p.LiveDatabase.Identity.FileID = "replacement"
		}
		return p, nil
	})
	if calls != 2 || !errors.Is(err, restore.ErrCompletedPlacement) {
		t.Fatalf("calls=%d err=%v", calls, err)
	}
}
