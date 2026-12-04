package application

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func TestReadAndCheckRestoreCompletedCovers(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "restored.sqlite")
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	if _, err := writer.Exec(`CREATE TABLE managed_covers (
		id TEXT, relative_path TEXT, state TEXT, volume_serial TEXT,
		file_id TEXT, byte_size INTEGER, sha256 BLOB)`); err != nil {
		t.Fatal(err)
	}
	id, duplicate, invalid := strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)
	const volume = "0000000000000002"
	const fileID = "03000000000000000000000000000000"
	for _, row := range []string{id, duplicate, duplicate, invalid} {
		relativePath := "covers/" + row + ".png"
		if row == invalid {
			relativePath = "unexpected.png"
		}
		if _, err := writer.Exec(`INSERT INTO managed_covers VALUES (?, ?, 'ready', ?, ?, 1, ?)`,
			row, relativePath, volume, fileID, make([]byte, 32)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	urlPath := filepath.ToSlash(path)
	if filepath.VolumeName(path) != "" {
		urlPath = "/" + urlPath
	}
	dsn := (&url.URL{Scheme: "file", Path: urlPath, RawQuery: "mode=ro"}).String()
	reader, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := reader.Close(); err != nil {
			t.Error(err)
		}
	})
	tx, err := reader.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(); err != nil {
			t.Error(err)
		}
	})
	plan := &restore.Plan{}
	if err := ReadAndCheckRestoreCompletedCovers(ctx, tx, restore.CompleteCandidate, plan); err != nil {
		t.Fatal(err)
	}
	plan.NewImages = []restore.StagedImage{{ImageID: id, StagedFile: restore.StagedFile{Identity: restore.FileIdentity{VolumeSerial: volume, FileID: fileID}}}}
	if err := ReadAndCheckRestoreCompletedCovers(ctx, tx, restore.CompleteCandidate, plan); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id   string
		want error
	}{
		{duplicate, storage.ErrInvalidManagedCover},
		{invalid, storage.ErrInvalidManagedCover},
		{strings.Repeat("4", 32), storage.ErrManagedCoverNotFound},
	} {
		records, err := storage.ReadRestoreCoverRecords(ctx, tx, []string{id, tc.id})
		if records != nil || !errors.Is(err, tc.want) {
			t.Fatalf("ID=%q records=%v err=%v", tc.id, records, err)
		}
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := ReadAndCheckRestoreCompletedCovers(canceled, tx, restore.CompleteCandidate, plan); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func TestCheckRestoreCompletedCovers(t *testing.T) {
	id := strings.Repeat("1", 32)
	plan := &restore.Plan{NewImages: []restore.StagedImage{{
		ImageID: id,
		StagedFile: restore.StagedFile{Identity: restore.FileIdentity{
			VolumeSerial: "0000000000000002",
			FileID:       "03000000000000000000000000000000",
		}},
	}}}
	for _, name := range []string{"match", "omitted untouched", "missing", "duplicate", "old file ID", "wrong volume", "wrong path", "reserved", "missing info", "wrong decision"} {
		t.Run(name, func(t *testing.T) {
			records := []storage.ManagedCover{{
				ID: id, RelativePath: "covers/" + id + ".png", State: "ready",
				Info: &storage.ManagedCoverInfo{VolumeSerial: 2, FileID: [16]byte{3}},
			}}
			decision := restore.CompleteCandidate
			switch name {
			case "omitted untouched":
				extraID := strings.Repeat("4", 32)
				records = append(records, storage.ManagedCover{ID: extraID, RelativePath: "covers/" + extraID + ".png", State: "ready",
					Info: &storage.ManagedCoverInfo{VolumeSerial: 99, FileID: [16]byte{5}}})
			case "missing":
				records = nil
			case "duplicate":
				records = append(records, records[0])
			case "old file ID":
				records[0].Info.FileID[0] = 9
			case "wrong volume":
				records[0].Info.VolumeSerial = 9
			case "wrong path":
				records[0].RelativePath = id + ".png"
			case "reserved":
				records[0].State = "reserved"
			case "missing info":
				records[0].Info = nil
			case "wrong decision":
				decision = restore.IncompleteCandidate
			}
			err := CheckRestoreCompletedCovers(decision, plan, records)
			if name == "match" || name == "omitted untouched" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrRestoreCompletedCovers) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
