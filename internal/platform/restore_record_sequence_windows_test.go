package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func restoreRecordSequenceFixture() ([]byte, []byte) {
	const plan = `{"version":1,"restoreId":"11111111111111111111111111111111","workspaceId":"22222222222222222222222222222222","oldDatabase":{"volumeSerial":"0011223344556677","fileId":"33333333333333333333333333333333"},"oldCovers":null,"newDatabase":{"stagedId":"44444444444444444444444444444444","identity":{"volumeSerial":"0011223344556677","fileId":"55555555555555555555555555555555"}},"newImages":[]}`
	completion := fmt.Sprintf(`{"version":1,"restoreId":"11111111111111111111111111111111","planSha256":"%x"}`, sha256.Sum256([]byte(plan)))
	return []byte(plan), []byte(completion)
}

func TestPublishRestoreRecordSequence(t *testing.T) {
	for _, changePlan := range []bool{false, true} {
		name := "paired records"
		if changePlan {
			name = "changed published plan"
		}
		t.Run(name, func(t *testing.T) {
			directory, err := backupHandlePath(openRestoreTestDirectory(t, t.TempDir()))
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
			plan, _ := restoreRecordSequenceFixture()
			initialDecision, parsed, err := restore.Classify(restore.Observation{State: restore.Present, Bytes: plan},
				restore.Observation{State: restore.Absent}, restore.Absent)
			if initialDecision != restore.IncompleteCandidate || err != nil {
				t.Fatalf("fixture: decision=%v err=%v", initialDecision, err)
			}
			invalid := *parsed
			invalid.NewDatabase.Identity = invalid.OldDatabase
			_, err = PublishRestoreRecordSequence(context.Background(), directory, invalid, func(context.Context) error {
				t.Fatal("invalid plan reached the switch callback")
				return nil
			})
			if !errors.Is(err, restore.ErrInvalidRecord) {
				t.Fatalf("invalid plan: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(directory, restore.ActiveDirectory)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid plan created a record directory or absence is unconfirmed: %v", err)
			}
			result, err := PublishRestoreRecordSequence(context.Background(), directory, *parsed, func(ctx context.Context) error {
				decision, _, err := ClassifyRestoreRecords(ctx, directory)
				if decision != restore.IncompleteCandidate || err != nil {
					t.Fatalf("before switch: decision=%v err=%v", decision, err)
				}
				if changePlan {
					path := filepath.Join(directory, restore.ActiveDirectory, restore.PlanName)
					published, err := os.ReadFile(path)
					if err != nil {
						return err
					}
					return os.WriteFile(path, append(published, ' '), 0600)
				}
				return nil
			})
			if changePlan {
				if result.plan != restoreRecordPublished || result.completion != restoreRecordNotAttempted || !errors.Is(err, errRestoreRecordMismatch) {
					t.Fatalf("changed plan: result=%+v err=%v", result, err)
				}
				return
			}
			if result.plan != restoreRecordPublished || result.completion != restoreRecordPublished || err != nil {
				t.Fatalf("published pair: result=%+v err=%v", result, err)
			}
			decision, _, err := ClassifyRestoreRecords(context.Background(), directory)
			if decision != restore.CompleteCandidate || err != nil {
				t.Fatalf("after switch: decision=%v err=%v", decision, err)
			}
		})
	}
}

func TestPublishRestoreRecordSequenceStopsAtFailure(t *testing.T) {
	failure := errors.New("synthetic sequence failure")
	releaseFailure := errors.New("synthetic region close failure")
	for _, tc := range []struct {
		name       string
		steps      []string
		cause      error
		closeCause error
	}{
		{"bad hash", nil, restore.ErrRecordPairMismatch, nil},
		{"plan unknown", []string{"create", "plan.json", "close region"}, failure, nil},
		{"late plan cancellation", []string{"create", "plan.json", "close region"}, context.Canceled, nil},
		{"cancel with confirmed plan and nil error", []string{"create", "plan.json", "close region"}, context.Canceled, nil},
		{"switch and close failure", []string{"create", "plan.json", "switch", "close region"}, failure, releaseFailure},
		{"completion unknown", []string{"create", "plan.json", "switch", "hold plan", "complete.json", "close plan", "close region"}, failure, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var steps []string
			plan, completion := restoreRecordSequenceFixture()
			if tc.name == "bad hash" {
				plan = append(plan, ' ')
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ops := restoreRecordSequenceOps{
				create: func(context.Context, string) (*restoreRecordDirectory, error) {
					steps = append(steps, "create")
					return &restoreRecordDirectory{closeParents: func() error {
						steps = append(steps, "close region")
						return tc.closeCause
					}}, nil
				},
				publish: func(_ context.Context, _ windows.Handle, name string, _ []byte) (restoreRecordPublication, error) {
					steps = append(steps, name)
					if tc.name == "plan unknown" || tc.name == "completion unknown" && name == restore.CompletionName {
						return restoreRecordPublicationUnknown, failure
					}
					if tc.name == "late plan cancellation" {
						cancel()
						return restoreRecordPublished, ctx.Err()
					}
					if tc.name == "cancel with confirmed plan and nil error" {
						cancel()
					}
					return restoreRecordPublished, nil
				},
				holdPlan: func(context.Context, windows.Handle, []byte) (windows.Handle, error) {
					steps = append(steps, "hold plan")
					return 1, nil
				},
				close: func(windows.Handle) error {
					steps = append(steps, "close plan")
					return nil
				},
			}
			_, err := publishRestoreRecordSequenceWithOps(ctx, "", plan, completion, func(context.Context) error {
				steps = append(steps, "switch")
				if tc.name == "switch and close failure" {
					return failure
				}
				return nil
			}, ops)
			if !errors.Is(err, tc.cause) || tc.closeCause != nil && !errors.Is(err, tc.closeCause) || !slices.Equal(steps, tc.steps) {
				t.Fatalf("steps=%v err=%v", steps, err)
			}
		})
	}
}
