package restoreswitch

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestRecoveryAfterPartialMemoryWriteback(t *testing.T) {
	root := canonicalRecoveryTestDirectory(t, t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	write(t, root, recoveryProcessFixture, recoveryProcessFixture)
	write(t, root, "manga.sqlite", "old database fixture")
	write(t, root, "covers/old-image", "old image fixture")
	killRecoveryFixtureAtCheckpoint(t, ctx, root, "partial-db-writeback", "new-db-partially-written")

	plan := interruptedRestoreFixturePlan(t, ctx, root)
	workspace := filepath.Join(root, ".manga-update-backup-db-"+plan.WorkspaceID)
	database := filepath.Join(workspace, ".manga-update-restore-"+plan.NewDatabase.StagedID+".partial")
	observed, err := os.ReadFile(database)
	if err != nil {
		t.Fatal(err)
	}
	original := createMemoryWritebackFixture(t, ctx)
	updated := changeMemoryWritebackFixture(t, ctx, original)
	cut := len(updated) / 2
	if len(observed) != len(original) || bytes.Equal(observed, original) || bytes.Equal(observed, updated) ||
		!bytes.Equal(observed[:cut], updated[:cut]) || !bytes.Equal(observed[cut:], original[cut:]) {
		t.Fatal("expected the partially rewritten DB after child termination")
	}
	checkInterruptedRestoreRollback(t, ctx, root, plan, workspace, database, observed)
}

func checkInterruptedRestoreRollback(t *testing.T, ctx context.Context, root string, plan *restore.Plan, workspace, database string, observed []byte) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(root, "manga.sqlite")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("live DB before recovery: %v", err)
	}
	recoverer := recoveryProcessCommand(t, ctx, root, "recover-partial-db-writeback")
	if output, err := recoverer.CombinedOutput(); err != nil {
		t.Fatalf("startup recovery: %v\n%s", err, output)
	}
	content(t, root, "manga.sqlite", "old database fixture")
	content(t, root, "covers/old-image", "old image fixture")
	image := plan.NewImages[0]
	content(t, workspace, ".manga-update-restore-"+image.StagedID+".partial", "new image fixture")
	if after, err := os.ReadFile(database); err != nil || !bytes.Equal(after, observed) {
		t.Fatalf("partially rewritten DB was not preserved: %v", err)
	}
	archive := filepath.Join(root, "restore-records", "rolled-back", plan.RestoreID)
	planBody, _, err := restore.EncodeRecordPair(*plan)
	if err != nil {
		t.Fatal(err)
	}
	content(t, archive, restore.PlanName, string(planBody))
	for _, path := range []string{filepath.Join(root, restore.ActiveDirectory), filepath.Join(archive, restore.CompletionName)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to be absent: %v", path, err)
		}
	}
}

func runPartialMemoryWriteback(t *testing.T, root string) {
	t.Helper()
	runInterruptedRestoreFixture(t, root, func(ctx context.Context, path string, original []byte) error {
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return err
		}
		handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE,
			0, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
		if err != nil {
			return err
		}
		file := os.NewFile(uintptr(handle), path)
		defer func() { checkHandoffFixtureClose(t, file.Close()) }()
		updated := changeMemoryWritebackFixture(t, ctx, original)
		if len(updated) != len(original) {
			t.Fatal("fixture length changed")
		}
		prefix := updated[:len(updated)/2]
		if n, err := file.WriteAt(prefix, 0); err != nil || n != len(prefix) {
			t.Fatalf("write partial fixture: %d, %v", n, err)
		}
		pauseRecoveryFixture(t, "new-db-partially-written")
		return errors.New("fixture resumed after checkpoint")
	})
}

func interruptedRestoreFixturePlan(t *testing.T, ctx context.Context, root string) *restore.Plan {
	t.Helper()
	lock, err := platform.AcquireStorageLock(root)
	if err != nil {
		t.Fatal(err)
	}
	decision, plan, err := platform.ClassifyRestoreRecords(ctx, root)
	err = errors.Join(err, lock.Close())
	if err != nil || decision != restore.IncompleteCandidate || plan == nil || len(plan.NewImages) != 1 {
		t.Fatalf("records after interruption: %v, %v, %v", decision, plan, err)
	}
	return plan
}

func runInterruptedRestoreFixture(t *testing.T, root string, interrupt func(context.Context, string, []byte) error) {
	t.Helper()
	t.Fatal("expected child termination during interrupted restore fixture", runRestoreSwitchFixture(t, root, interrupt))
}

func runRestoreSwitchFixture(t *testing.T, root string, writeDatabase func(context.Context, string, []byte) error) error {
	t.Helper()
	ctx := t.Context()
	lock, err := platform.AcquireStorageLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { checkHandoffFixtureClose(t, lock.Close()) }()
	preparation, err := platform.CreateRestorePreparation(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	database, err := preparation.CreateFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { checkHandoffFixtureClose(t, database.Close()) }()
	original := createMemoryWritebackFixture(t, ctx)
	if _, err := database.Write(original); err != nil {
		t.Fatal(err)
	}
	if err := database.Sync(); err != nil {
		t.Fatal(err)
	}
	image, err := preparation.CreateFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { checkHandoffFixtureClose(t, image.Close()) }()
	if _, err := image.Write([]byte("new image fixture")); err != nil {
		t.Fatal(err)
	}
	if err := image.Sync(); err != nil {
		t.Fatal(err)
	}
	oldDB, oldCovers, err := preparation.ObservePlanOriginals(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	workspace, files, err := preparation.ObservePlanFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan := restore.Plan{RestoreID: strings.Repeat("a", 32), WorkspaceID: workspace, OldDatabase: oldDB,
		OldCovers: oldCovers, NewDatabase: files[0], NewImages: []restore.StagedImage{{ImageID: strings.Repeat("b", 32), StagedFile: files[1]}}}
	_, err = platform.PublishRestoreRecordSequence(ctx, root, plan, func(ctx context.Context) error {
		if err := platform.RetireRestoreOriginals(ctx, root, plan); err != nil {
			return err
		}
		if err := preparation.PlaceRestoreImages(ctx, root, plan); err != nil {
			return err
		}
		// Only the fixture reopens the path. The recovery entry point runs
		// unmodified in a separate process.
		if err := database.Close(); err != nil {
			return err
		}
		return writeDatabase(ctx, database.Path(), original)
	})
	return err
}

func createMemoryWritebackFixture(t *testing.T, ctx context.Context) []byte {
	t.Helper()
	return memoryDBFixture(t, ctx, nil, "CREATE TABLE fixture(payload BLOB); INSERT INTO fixture VALUES (zeroblob(12000))", "")
}

func changeMemoryWritebackFixture(t *testing.T, ctx context.Context, input []byte) []byte {
	t.Helper()
	return memoryDBFixture(t, ctx, input, `UPDATE fixture SET payload=CAST(printf('%.*c', 12000, 'x') AS BLOB)`, "7878")
}
