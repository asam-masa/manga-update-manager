package platform

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

func TestPrepareRestoreRecordCandidate(t *testing.T) {
	parentPath := t.TempDir()
	parent := openRestoreTestDirectory(t, parentPath)
	ctx := context.Background()
	body := []byte("synthetic restore plan")
	token := [16]byte{1}
	result, err := prepareRestoreRecordCandidateWithToken(ctx, parent, restore.PlanName, body, token, windows.FlushFileBuffers)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if result.handle != 0 {
			_ = windows.CloseHandle(result.handle)
		}
	}()
	got, err := readRestoreRecordBody(ctx, result.handle, restore.PlanName)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("held candidate = %q, %v", got, err)
	}
	if err := windows.CloseHandle(result.handle); err != nil {
		t.Fatal(err)
	}
	result.handle = 0

	collision, err := prepareRestoreRecordCandidateWithToken(ctx, parent, restore.PlanName, []byte("replacement"), token, windows.FlushFileBuffers)
	if collision.handle != 0 || !errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) {
		t.Fatalf("collision=%+v err=%v", collision, err)
	}
	got, err = os.ReadFile(filepath.Join(parentPath, result.name))
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("preserved candidate = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(parentPath, restore.PlanName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("final name should be absent: %v", err)
	}
}

func TestPrepareRestoreRecordCandidatePreservesFailedWrite(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		path := t.TempDir()
		parent := openRestoreTestDirectory(t, path)
		ctx, stop := context.WithCancel(context.Background())
		body := []byte("unpublished evidence")
		failure := errors.New("injected sync failure")
		result, err := prepareRestoreRecordCandidateWithToken(ctx, parent, restore.CompletionName, body, [16]byte{}, func(windows.Handle) error {
			if cancel {
				stop()
				return nil
			}
			return failure
		})
		stop()
		want := error(failure)
		if cancel {
			want = context.Canceled
		}
		if result.handle != 0 || !errors.Is(err, want) {
			t.Fatalf("cancel=%v result=%+v err=%v", cancel, result, err)
		}
		entries, err := os.ReadDir(path)
		if err != nil || len(entries) != 1 || entries[0].Name() == restore.CompletionName {
			t.Fatalf("entries=%v err=%v", entries, err)
		}
		got, err := os.ReadFile(filepath.Join(path, entries[0].Name()))
		if err != nil || !bytes.Equal(got, body) {
			t.Fatalf("preserved candidate = %q, %v", got, err)
		}
	}
}
