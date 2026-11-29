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
	// FILE_RENAME_INFORMATION, with space for the longest allowed name and
	// the trailing structure padding expected by the native call.
	info := struct {
		ReplaceIfExists uint32
		RootDirectory   windows.Handle
		FileNameLength  uint32
		FileName        [len(restore.CompletionName) + 4]uint16
	}{}
	for i := range len(name) {
		info.FileName[i] = uint16(name[i]) // Both fixed names are ASCII.
	}
	info.FileNameLength = uint32(2 * len(name))
	var status windows.IO_STATUS_BLOCK
	return windows.NtSetInformationFile(candidate, &status, (*byte)(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)), windows.FileRenameInformation)
}
