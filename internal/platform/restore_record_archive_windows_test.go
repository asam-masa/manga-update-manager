package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestArchiveRestoreRecords(t *testing.T) {
	for _, name := range []string{"completed", "rolled-back", "occupied", "record changed", "rename error without move", "rename error after move", "cancel after move", "record changed after move"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			directory, storage := holdRestoreArchiveTestStorage(t)
			active := filepath.Join(directory, restore.ActiveDirectory)
			restoreID := strings.Repeat("1", 32)
			body := fmt.Sprintf(`{"version":1,"restoreId":%q,"workspaceId":%q,"oldDatabase":{"volumeSerial":"1111111111111111","fileId":"11111111111111111111111111111111"},"oldCovers":null,"newDatabase":{"stagedId":%q,"identity":{"volumeSerial":"1111111111111111","fileId":"22222222222222222222222222222222"}},"newImages":[]}`,
				restoreID, strings.Repeat("2", 32), strings.Repeat("3", 32))
			completion := fmt.Sprintf(`{"version":1,"restoreId":%q,"planSha256":"%x"}`, restoreID, sha256.Sum256([]byte(body)))
			mkdir := func(path string) {
				t.Helper()
				if err := os.MkdirAll(path, 0700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path, body string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
			}
			mkdir(active)
			write(filepath.Join(active, restore.PlanName), body)
			decision, outcome := restore.CompleteCandidate, "completed"
			if name == "rolled-back" {
				decision, outcome = restore.IncompleteCandidate, "rolled-back"
			} else {
				write(filepath.Join(active, restore.CompletionName), completion)
			}
			expected, err := acquireHeldRestoreRecords(ctx, storage)
			if err != nil {
				t.Fatal(err)
			}
			destination := filepath.Join(directory, "restore-records", outcome, restoreID)
			want := restoreRecordArchiveResult{attempted: true, confirmed: true}
			var cause error
			if name == "occupied" {
				mkdir(destination)
				write(filepath.Join(destination, restore.PlanName), body)
				write(filepath.Join(destination, restore.CompletionName), completion)
				cause, want = windows.STATUS_OBJECT_NAME_COLLISION, restoreRecordArchiveResult{}
			}
			if name == "record changed" {
				body += "\n"
				write(filepath.Join(active, restore.PlanName), body)
				cause, want = errRestoreRecordMismatch, restoreRecordArchiveResult{}
			}
			var got restoreRecordArchiveResult
			switch name {
			case "rename error without move":
				cause = windows.ERROR_ACCESS_DENIED
				want.confirmed = false
				got, err = archiveRestoreRecordsWithRename(ctx, storage, decision, expected, func(windows.Handle, windows.Handle, string) error {
					return cause
				})
			case "rename error after move":
				cause = errors.New("rename result unavailable")
				got, err = archiveRestoreRecordsWithRename(ctx, storage, decision, expected, func(source, parent windows.Handle, id string) error {
					return errors.Join(renameHeldRestoreObjectNoReplace(source, parent, id), cause)
				})
			case "cancel after move":
				cause = context.Canceled
				got, err = archiveRestoreRecordsWithRename(ctx, storage, decision, expected, func(source, parent windows.Handle, id string) error {
					err := renameHeldRestoreObjectNoReplace(source, parent, id)
					cancel()
					return err
				})
			case "record changed after move":
				cause = errRestoreRecordMismatch
				want.confirmed = false
				got, err = archiveRestoreRecordsWithRename(ctx, storage, decision, expected, func(source, parent windows.Handle, id string) error {
					if err := renameHeldRestoreObjectNoReplace(source, parent, id); err != nil {
						return err
					}
					body += "\n"
					return os.WriteFile(filepath.Join(destination, restore.PlanName), []byte(body), 0600)
				})
			default:
				got, err = archiveRestoreRecords(ctx, storage, decision, expected)
			}
			if got != want || !errors.Is(err, cause) {
				t.Fatalf("result=%+v err=%v, want %+v / %v", got, err, want, cause)
			}
			recordDirectory := active
			if want.confirmed || name == "record changed after move" {
				if _, err := os.Lstat(active); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("active name remains or is unconfirmed: %v", err)
				}
				recordDirectory = destination
			}
			if actual, err := os.ReadFile(filepath.Join(recordDirectory, restore.PlanName)); err != nil || string(actual) != body {
				t.Fatalf("plan in %s: %q / %v", recordDirectory, actual, err)
			}
		})
	}
}
