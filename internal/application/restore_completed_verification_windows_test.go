package application

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
)

func TestCheckCompletedRestore(t *testing.T) {
	ctx := context.Background()
	dir := canonicalCompletedSQLTestDirectory(t)
	lock, err := platform.AcquireStorageLock(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	plan := &restore.Plan{
		RestoreID: strings.Repeat("1", 32), WorkspaceID: strings.Repeat("2", 32),
		NewDatabase: restore.StagedFile{StagedID: strings.Repeat("3", 32)},
		NewImages: []restore.StagedImage{{
			ImageID: strings.Repeat("4", 32), StagedFile: restore.StagedFile{StagedID: strings.Repeat("5", 32)},
		}},
	}
	retired := filepath.Join(dir, "restore-retired", plan.RestoreID)
	for _, path := range []string{retired, filepath.Join(dir, "covers"), filepath.Join(dir, ".manga-update-backup-db-"+plan.WorkspaceID)} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	image := &plan.NewImages[0]
	relative := "covers/" + image.ImageID + ".png"
	imagePath := filepath.Join(dir, filepath.FromSlash(relative))
	oldDB := filepath.Join(retired, "manga.sqlite")
	for _, path := range []string{imagePath, oldDB} {
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	image.Identity = completedSQLTestIdentity(t, imagePath)
	plan.OldDatabase = completedSQLTestIdentity(t, oldDB)
	databasePath := filepath.Join(dir, "manga.sqlite")
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE managed_covers (
id TEXT,relative_path TEXT,state TEXT,volume_serial TEXT,file_id TEXT,byte_size INTEGER,sha256 BLOB)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO managed_covers VALUES (?, ?, 'ready', ?, ?, 1, ?)`,
		image.ImageID, relative, image.Identity.VolumeSerial, image.Identity.FileID, make([]byte, 32)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	plan.NewDatabase.Identity = completedSQLTestIdentity(t, databasePath)
	if _, err := checkCompletedRestore(ctx, dir, restore.CompleteCandidate, plan); err != nil {
		t.Fatal(err)
	}
	identity := image.Identity
	image.Identity.FileID = strings.Repeat("0", 32)
	result, err := checkCompletedRestore(ctx, dir, restore.CompleteCandidate, plan)
	if !errors.Is(err, restore.ErrCompletedPlacement) || result.SQL.DB != restoreSQLNotAcquired {
		t.Fatalf("placement mismatch: SQL=%+v err=%v", result.SQL, err)
	}
	image.Identity = identity
	active := filepath.Join(dir, restore.ActiveDirectory)
	if err := os.Mkdir(active, 0700); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"version":1,"restoreId":%q,"workspaceId":%q,"oldDatabase":{"volumeSerial":%q,"fileId":%q},"oldCovers":null,"newDatabase":{"stagedId":%q,"identity":{"volumeSerial":%q,"fileId":%q}},"newImages":[{"imageId":%q,"stagedId":%q,"identity":{"volumeSerial":%q,"fileId":%q}}]}`,
		plan.RestoreID, plan.WorkspaceID, plan.OldDatabase.VolumeSerial, plan.OldDatabase.FileID,
		plan.NewDatabase.StagedID, plan.NewDatabase.Identity.VolumeSerial, plan.NewDatabase.Identity.FileID,
		image.ImageID, image.StagedID, image.Identity.VolumeSerial, image.Identity.FileID)
	completion := fmt.Sprintf(`{"version":1,"restoreId":%q,"planSha256":"%x"}`, plan.RestoreID, sha256.Sum256([]byte(body)))
	for name, text := range map[string]string{restore.PlanName: body, restore.CompletionName: completion} {
		if err := os.WriteFile(filepath.Join(active, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	decision, result, err := processRestoreRecovery(ctx, dir)
	if err != nil || decision != restore.CompleteCandidate || result.SQL.DB != restoreSQLReleased {
		t.Fatalf("completed records: decision=%v SQL=%+v err=%v", decision, result.SQL, err)
	}
	if err := RecoverRestoreOnStartup(ctx, dir); err != nil {
		t.Fatalf("start again after archive: %v", err)
	}
	archive := filepath.Join(dir, "restore-records", "completed", plan.RestoreID)
	if data, err := os.ReadFile(filepath.Join(archive, restore.PlanName)); err != nil || string(data) != body {
		t.Fatalf("archived plan: %q / %v", data, err)
	}
	// Reset the synthetic fixture for the failure cases.
	if err := os.Rename(archive, active); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, statement string }{
		{"duplicate", "INSERT INTO managed_covers SELECT * FROM managed_covers"},
		{"wrong file ID", "DELETE FROM managed_covers WHERE rowid=2; UPDATE managed_covers SET file_id='00000000000000000000000000000000'"},
		{"malformed", "UPDATE managed_covers SET byte_size=0, file_id='" + identity.FileID + "'"},
		{"missing", "DELETE FROM managed_covers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrongDB, err := sql.Open("sqlite", databasePath)
			if err != nil {
				t.Fatal(err)
			}
			_, updateErr := wrongDB.Exec(tc.statement)
			if err := errors.Join(updateErr, wrongDB.Close()); err != nil {
				t.Fatal(err)
			}
			decision, result, err := processRestoreRecovery(ctx, dir)
			if decision != restore.Stop || !errors.Is(err, ErrRestoreCompletedCovers) || result.SQL.DB != restoreSQLReleased {
				t.Fatalf("management mismatch: decision=%v SQL=%+v err=%v", decision, result.SQL, err)
			}
		})
	}
	if err := os.Remove(imagePath); err != nil {
		t.Fatal(err)
	}
	decision, result, err = processRestoreRecovery(ctx, dir)
	if decision != restore.Stop || err == nil || result.SQL.DB != restoreSQLNotAcquired {
		t.Fatalf("physical mismatch: decision=%v SQL=%+v err=%v", decision, result.SQL, err)
	}
}
