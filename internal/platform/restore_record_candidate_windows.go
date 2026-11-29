package platform

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"unsafe"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

type restoreRecordCandidate struct {
	handle   windows.Handle
	name     string
	identity BackupWorkDirectoryIdentity
}

// prepareRestoreRecordCandidate borrows the verified restore-active directory.
// The caller retains the directory and owns the returned candidate handle.
// Failed preparation preserves any created file under its unpublished name.
func prepareRestoreRecordCandidate(ctx context.Context, parent windows.Handle, finalName string, body []byte) (restoreRecordCandidate, error) {
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return restoreRecordCandidate{}, err
	}
	return prepareRestoreRecordCandidateWithToken(ctx, parent, finalName, body, token, windows.FlushFileBuffers)
}

func prepareRestoreRecordCandidateWithToken(ctx context.Context, parent windows.Handle, finalName string, body []byte,
	token [16]byte, flush func(windows.Handle) error) (result restoreRecordCandidate, err error) {
	var limit int
	switch finalName {
	case restore.PlanName:
		limit = restore.MaxPlanBytes
	case restore.CompletionName:
		limit = restore.MaxCompletionBytes
	default:
		return result, fmt.Errorf("invalid restore record publication name %q", finalName)
	}
	if len(body) > limit {
		return result, errRestoreRecordTooLarge
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if parent == 0 || parent == windows.InvalidHandle {
		return result, windows.ERROR_INVALID_HANDLE
	}
	name := ".restore-record-" + hex.EncodeToString(token[:]) + ".partial"
	objectName, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return result, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{
		Length:        uint32(unsafe.Sizeof(windows.OBJECT_ATTRIBUTES{})),
		RootDirectory: parent,
		ObjectName:    objectName,
		Attributes:    windows.OBJ_DONT_REPARSE | windows.OBJ_CASE_INSENSITIVE,
	}
	var status windows.IO_STATUS_BLOCK
	var handle windows.Handle
	err = windows.NtCreateFile(&handle, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.DELETE|windows.SYNCHRONIZE,
		&attributes, &status, nil, windows.FILE_ATTRIBUTE_NORMAL, 0, windows.FILE_CREATE,
		windows.FILE_NON_DIRECTORY_FILE|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_REPARSE_POINT, 0, 0)
	if err != nil {
		return result, fmt.Errorf("create restore record candidate %q: %w", name, err)
	}
	defer func() {
		if err != nil {
			if closeErr := windows.CloseHandle(handle); closeErr != nil {
				err = errors.Join(err, errRestoreRecordRelease, closeErr)
			}
			err = fmt.Errorf("prepare restore record candidate %q: %w", name, err)
		}
	}()
	if err := checkRestoreRecordChild(handle, false); err != nil {
		return result, err
	}
	identity, err := restoreRecordHandleIdentity(handle)
	if err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if len(body) != 0 {
		var written uint32
		if err := windows.WriteFile(handle, body, &written, nil); err != nil {
			return result, err
		}
		if int(written) != len(body) {
			return result, io.ErrShortWrite
		}
	}
	if err := flush(handle); err != nil {
		return result, errors.Join(err, ctx.Err())
	}
	readback, err := readRestoreRecordBody(ctx, handle, finalName)
	if err != nil {
		return result, err
	}
	after, err := restoreRecordHandleIdentity(handle)
	if err != nil {
		return result, err
	}
	if after != identity || !bytes.Equal(readback, body) {
		return result, errRestoreRecordMismatch
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	return restoreRecordCandidate{handle: handle, name: name, identity: identity}, nil
}
