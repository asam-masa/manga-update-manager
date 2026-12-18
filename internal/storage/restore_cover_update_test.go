package storage

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestUpdateRestoreCoverIdentities(t *testing.T) {
	for _, mode := range []string{"commit", "second row differs", "duplicate", "cancelled", "no images", "write refused"} {
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			store, _ := managedRecordStore(t)
			ids := []string{strings.Repeat("1", 32), strings.Repeat("2", 32), strings.Repeat("3", 32)}
			original := testManagedInfo()
			for _, id := range ids {
				if err := store.ReserveManagedCover(ctx, id); err != nil {
					t.Fatal(err)
				}
				if err := store.ConfirmManagedCover(ctx, id, original); err != nil {
					t.Fatal(err)
				}
			}
			workPath := "covers/" + ids[0] + ".png"
			if _, err := store.db.ExecContext(ctx, `INSERT INTO works(url,title,thumbnail_path,created_at,updated_at)
VALUES ('https://example.test/work','Synthetic work',?,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, workPath); err != nil {
				t.Fatal(err)
			}
			updates := []RestoreCoverIdentityUpdate{
				{ID: ids[0], Expected: original, VolumeSerial: 1, FileID: [16]byte{1}},
				{ID: ids[1], Expected: original, VolumeSerial: 1, FileID: [16]byte{2}},
			}
			conn, err := store.db.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			updateCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			var wantErr error
			switch mode {
			case "second row differs":
				updates[1].Expected.SHA256[0] ^= 1
				wantErr = ErrInvalidManagedCover
			case "duplicate":
				updates[1].ID = updates[0].ID
				wantErr = ErrInvalidManagedCover
			case "cancelled":
				cancel()
				wantErr = context.Canceled
			case "no images":
				updates = nil
			case "write refused":
				if _, err := conn.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
					t.Fatal(err)
				}
			}
			updateErr := UpdateRestoreCoverIdentities(updateCtx, conn, updates)
			if mode == "write refused" {
				if updateErr == nil {
					t.Fatal("read-only connection allowed the update")
				}
			} else if !errors.Is(updateErr, wantErr) {
				t.Fatalf("update error = %v, want %v", updateErr, wantErr)
			}
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
			for i, id := range ids {
				want := original
				if mode == "commit" && i < len(updates) {
					want.VolumeSerial, want.FileID = updates[i].VolumeSerial, updates[i].FileID
				}
				got, err := store.ManagedCoverByID(ctx, id)
				if err != nil || got.Info == nil || *got.Info != want || got.State != "ready" || got.RelativePath != "covers/"+id+".png" {
					t.Fatalf("cover %s = %+v, %v", id, got, err)
				}
			}
			var actualPath string
			if err := store.db.QueryRowContext(ctx, "SELECT thumbnail_path FROM works").Scan(&actualPath); err != nil || actualPath != workPath {
				t.Fatalf("work reference = %q, %v", actualPath, err)
			}
		})
	}
}
