package restoreswitch

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/restore"
)

func TestRecoveryStopsWithInterruptedDiskJournal(t *testing.T) {
	root := canonicalRecoveryTestDirectory(t, t.TempDir())
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	write(t, root, recoveryProcessFixture, recoveryProcessFixture)
	write(t, root, "manga.sqlite", "old database fixture")
	write(t, root, "covers/old-image", "old image fixture")
	killRecoveryFixtureAtCheckpoint(t, ctx, root, "interrupted-db-journal", "restore-db-journal-present")

	plan := interruptedRestoreFixturePlan(t, ctx, root)
	workspace := filepath.Join(root, ".manga-update-backup-db-"+plan.WorkspaceID)
	stagedDB := filepath.Join(workspace, ".manga-update-restore-"+plan.NewDatabase.StagedID+".partial")
	journal := stagedDB + "-journal"
	retired := filepath.Join(root, "restore-retired", plan.RestoreID)
	active := filepath.Join(root, restore.ActiveDirectory)
	image := filepath.Join(root, "covers", plan.NewImages[0].ImageID+".png")
	snapshot := make(map[string][]byte)
	for _, path := range []string{stagedDB, journal, filepath.Join(retired, "manga.sqlite"),
		filepath.Join(retired, "covers", "old-image"), image, filepath.Join(active, restore.PlanName)} {
		body, err := os.ReadFile(path)
		if err != nil || len(body) == 0 {
			t.Fatalf("read fixture before recovery %s: bytes=%d, err=%v", path, len(body), err)
		}
		snapshot[path] = body
	}
	command := recoveryProcessCommand(t, ctx, root, "recover-interrupted-db-journal")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("startup recovery: %v\n%s", err, output)
	}
	for path, before := range snapshot {
		if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
			t.Fatalf("recovery changed preserved fixture %s: %v", path, err)
		}
	}
	for _, path := range []string{filepath.Join(root, "manga.sqlite"), filepath.Join(root, "covers", "old-image"),
		filepath.Join(workspace, ".manga-update-restore-"+plan.NewImages[0].StagedID+".partial"),
		filepath.Join(active, restore.CompletionName), filepath.Join(root, "restore-records")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("expected %s to remain absent: %v", path, err)
		}
	}
}

func runInterruptedDiskJournal(t *testing.T, root string) {
	t.Helper()
	runInterruptedRestoreFixture(t, root, func(ctx context.Context, path string, _ []byte) error {
		uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path), RawQuery: "mode=rw"}
		db, err := sql.Open("sqlite", uri.String())
		if err != nil {
			return err
		}
		defer func() { checkHandoffFixtureClose(t, db.Close()) }()
		db.SetMaxOpenConns(1)
		var mode string
		if err := db.QueryRowContext(ctx, "PRAGMA journal_mode=DELETE").Scan(&mode); err != nil || !strings.EqualFold(mode, "delete") {
			return fmt.Errorf("journal mode: %q, %v", mode, err)
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(ctx, "UPDATE fixture SET payload=zeroblob(16000)"); err != nil {
			return err
		}
		journal, err := os.Stat(path + "-journal")
		if err != nil {
			return err
		}
		if journal.Size() == 0 {
			return errors.New("SQLite rollback journal is empty")
		}
		pauseRecoveryFixture(t, "restore-db-journal-present")
		return errors.New("fixture resumed with an open SQLite transaction")
	})
}
