package platform

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	_ "modernc.org/sqlite"
)

func TestCheckCompletedRestoreDatabaseStandalone(t *testing.T) {
	for _, variant := range []string{"standalone", "wal format", "manga.sqlite-wal", "Manga.sqlite-SHM", "manga.sqlite-journal", "canceled"} {
		t.Run(variant, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dir := t.TempDir()
			path := filepath.Join(dir, "manga.sqlite")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			if variant == "wal format" {
				if _, err := db.Exec("PRAGMA journal_mode=WAL"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := db.Exec("CREATE TABLE fixture (id INTEGER)"); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			parent := openRestoreTestDirectory(t, dir)
			observation := observeRestorePlacement(ctx, parent, "manga.sqlite", restore.PlacementFile)
			if observation.Err != nil || observation.State != restore.Present {
				t.Fatalf("observe database: %+v", observation)
			}
			plan := &restore.Plan{NewDatabase: restore.StagedFile{Identity: observation.Identity}}
			owner, err := holdCompletedRestoreDatabase(ctx, parent, restore.CompleteCandidate, plan)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := owner.Close(); err != nil {
					t.Error(err)
				}
			})
			var want error
			switch variant {
			case "standalone":
			case "wal format":
				want = errRestoreDatabaseJournal
			case "canceled":
				cancel()
				want = context.Canceled
			default:
				if err := os.WriteFile(filepath.Join(dir, variant), nil, 0600); err != nil {
					t.Fatal(err)
				}
				want = errRestoreDatabaseJournal
			}
			if err := checkCompletedRestoreDatabaseStandalone(ctx, parent, owner); !errors.Is(err, want) {
				t.Fatalf("check error=%v want=%v", err, want)
			}
		})
	}
}
