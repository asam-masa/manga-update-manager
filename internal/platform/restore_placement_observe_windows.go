package platform

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// observeRestorePlacement borrows a verified parent and uses its enumeration
// cursor exclusively. The caller supplies one component from the expected
// layout and owns any wider observation/recheck. This function owns and closes
// the opened child before returning a successful observation.
func observeRestorePlacement(ctx context.Context, parent windows.Handle, name string, kind restore.PlacementKind) restore.PlacementObservation {
	if !utf8.ValidString(name) || !filepath.IsLocal(name) || strings.ContainsAny(name, "\\/:\x00<>|\"?*") ||
		strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") ||
		strings.IndexFunc(name, func(r rune) bool { return r < 32 }) >= 0 {
		return restore.PlacementObservation{Err: fmt.Errorf("invalid restore placement name %q", name)}
	}
	if kind != restore.PlacementFile && kind != restore.PlacementDirectory {
		return restore.PlacementObservation{Err: fmt.Errorf("invalid restore placement kind %d", kind)}
	}
	handle, missing, err := matchHeldDirectoryChild(ctx, parent, name, kind == restore.PlacementDirectory)
	if err != nil {
		return restore.PlacementObservation{Err: err}
	}
	if missing {
		if err := ctx.Err(); err != nil {
			return restore.PlacementObservation{Err: err}
		}
		return restore.PlacementObservation{State: restore.Absent}
	}
	id, err := restoreRecordHandleIdentity(handle)
	closeErr := windows.CloseHandle(handle)
	if closeErr != nil {
		closeErr = errors.Join(errRestoreRecordRelease, closeErr)
	}
	if err = errors.Join(err, closeErr, ctx.Err()); err != nil {
		return restore.PlacementObservation{Err: err}
	}
	return restore.PlacementObservation{
		State:    restore.Present,
		Kind:     kind,
		Identity: restore.FileIdentity{VolumeSerial: fmt.Sprintf("%016x", id.VolumeSerial), FileID: hex.EncodeToString(id.FileID[:])},
	}
}
