package platform

import (
	"fmt"
	"unsafe"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

// renameRestoreRecordNoReplace borrows a validated, synchronous candidate
// handle opened with DELETE access. The candidate's own directory is the
// destination. The caller owns the handle and verifies the publication result.
func renameRestoreRecordNoReplace(candidate windows.Handle, name string) error {
	switch name {
	case restore.PlanName, restore.CompletionName:
	default:
		return fmt.Errorf("invalid restore record publication name %q", name)
	}
	return renameHeldRestoreObjectNoReplace(candidate, 0, name)
}

// moveHeldRestoreFileToStage borrows the verified source with DELETE access
// and the verified destination directory. Open the directory with FILE_TRAVERSE
// and FILE_READ_ATTRIBUTES, sharing read and write but not delete. The caller
// reconciles the result.
func moveHeldRestoreFileToStage(source, workspace windows.Handle, stagedID string) error {
	if workspace == 0 || workspace == windows.InvalidHandle {
		return windows.ERROR_INVALID_HANDLE
	}
	if !validRestorePlacementID(stagedID) {
		return errInvalidRestorePlacementID
	}
	return renameHeldRestoreObjectNoReplace(source, workspace, ".manga-update-restore-"+stagedID+".partial")
}

// renameHeldRestoreObjectNoReplace requires an already validated ASCII name:
// a fixed record name, a fixed-format staged file name, or a fixed live name ("manga.sqlite" or "covers").
func renameHeldRestoreObjectNoReplace(source, destination windows.Handle, name string) error {
	// FILE_RENAME_INFORMATION, with space for the largest allowed name and
	// the trailing structure padding expected by the native call.
	info := struct {
		ReplaceIfExists uint32
		RootDirectory   windows.Handle
		FileNameLength  uint32
		FileName        [len(".manga-update-restore-") + 32 + len(".partial") + 4]uint16
	}{RootDirectory: destination}
	for i := range len(name) {
		info.FileName[i] = uint16(name[i])
	}
	info.FileNameLength = uint32(2 * len(name))
	var status windows.IO_STATUS_BLOCK
	return windows.NtSetInformationFile(source, &status, (*byte)(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)), windows.FileRenameInformation)
}
