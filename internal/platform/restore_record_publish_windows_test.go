package platform

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestPublishRestoreRecord(t *testing.T) {
	path := t.TempDir()
	parent := openRestoreTestDirectory(t, path)
	for _, name := range []string{restore.PlanName, restore.CompletionName} {
		state, err := publishRestoreRecord(context.Background(), parent, name, []byte(name))
		if state != restoreRecordPublished || err != nil {
			t.Fatalf("publish %s: state=%v err=%v", name, state, err)
		}
	}
	state, err := publishRestoreRecord(context.Background(), parent, restore.PlanName, []byte("replacement"))
	if state != restoreRecordCollision || !errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) {
		t.Fatalf("collision: state=%v err=%v", state, err)
	}
	entries, err := os.ReadDir(path)
	if err != nil || len(entries) != 3 {
		t.Fatalf("entries=%v err=%v", entries, err)
	}
	for _, entry := range entries {
		want := entry.Name()
		if want != restore.PlanName && want != restore.CompletionName {
			want = "replacement"
		}
		got, err := os.ReadFile(filepath.Join(path, entry.Name()))
		if err != nil || string(got) != want {
			t.Fatalf("%s: body=%q err=%v", entry.Name(), got, err)
		}
	}
}

func TestVerifyPublishedRestoreRecordRejectsMismatch(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir()
	parent := openRestoreTestDirectory(t, path)
	candidate, err := prepareRestoreRecordCandidate(ctx, parent, restore.PlanName, []byte("plan"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := windows.CloseHandle(candidate.handle); err != nil {
			t.Error(err)
		}
	})
	if err := renameRestoreRecordNoReplace(candidate.handle, restore.PlanName); err != nil {
		t.Fatal(err)
	}
	wrongID := candidate
	wrongID.identity.FileID[0] ^= 1
	if err := verifyPublishedRestoreRecord(ctx, parent, wrongID, restore.PlanName); !errors.Is(err, errRestoreRecordMismatch) {
		t.Fatalf("changed identity: %v", err)
	}
	if err := os.WriteFile(filepath.Join(path, "other.partial"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := verifyPublishedRestoreRecord(ctx, parent, candidate, restore.PlanName); !errors.Is(err, errRestoreRecordMismatch) {
		t.Fatalf("unexpected unpublished candidate: %v", err)
	}
}

func TestPublishRestoreRecordObservations(t *testing.T) {
	fault := errors.New("synthetic publication failure")
	closeFault := errors.New("synthetic close failure")
	for _, tc := range []struct {
		name  string
		state restoreRecordPublication
		steps []string
		err   error
	}{
		{"cancel before rename", restoreRecordNotAttempted, []string{"prepare", "close"}, context.Canceled},
		{"cancel during rename", restoreRecordPublished, []string{"prepare", "rename", "verify", "sync", "close"}, context.Canceled},
		{"rename failure", restoreRecordPublicationUnknown, []string{"prepare", "rename", "close"}, fault},
		{"verify and close failure", restoreRecordPublicationUnknown, []string{"prepare", "rename", "verify", "close"}, fault},
		{"sync failure", restoreRecordPublicationUnknown, []string{"prepare", "rename", "verify", "sync", "close"}, fault},
		{"close failure", restoreRecordPublicationUnknown, []string{"prepare", "rename", "verify", "sync", "close"}, closeFault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var steps []string
			ops := restoreRecordPublicationOps{
				prepare: func(context.Context, windows.Handle, string, []byte) (restoreRecordCandidate, error) {
					steps = append(steps, "prepare")
					if tc.name == "cancel before rename" {
						cancel()
					}
					return restoreRecordCandidate{handle: 1}, nil
				},
				rename: func(windows.Handle, string) error {
					steps = append(steps, "rename")
					if tc.name == "rename failure" {
						return fault
					}
					if tc.name == "cancel during rename" {
						cancel()
					}
					return nil
				},
				verify: func(ctx context.Context, _ windows.Handle, _ restoreRecordCandidate, _ string) error {
					steps = append(steps, "verify")
					if tc.name == "verify and close failure" {
						return fault
					}
					return ctx.Err()
				},
				sync: func(windows.Handle) error {
					steps = append(steps, "sync")
					if tc.name == "sync failure" {
						return fault
					}
					return nil
				},
				close: func(windows.Handle) error {
					steps = append(steps, "close")
					if tc.name == "verify and close failure" || tc.name == "close failure" {
						return closeFault
					}
					return nil
				},
			}
			state, err := publishRestoreRecordWithOps(ctx, 2, restore.PlanName, nil, ops)
			if state != tc.state || !errors.Is(err, tc.err) || !slices.Equal(steps, tc.steps) ||
				tc.name == "verify and close failure" && !errors.Is(err, closeFault) {
				t.Fatalf("state=%v steps=%v err=%v", state, steps, err)
			}
		})
	}
}
