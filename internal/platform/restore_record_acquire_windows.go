package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

var errRestoreRecordRelease = errors.New("release restore record acquisition")

// ProcessRestoreRecords requires the caller's storage lock. It retains the
// verified directory through record processing and the completed DB check.
// A successful decision does not authorize normal startup.
func ProcessRestoreRecords(ctx context.Context, directory string, checkComplete func(context.Context, *restore.Plan) error) (decision restore.Decision, err error) {
	if _, err := coverDirectoryPrefixes(directory); err != nil {
		return restore.Stop, err
	}
	guard, err := holdBackupDirectoryWithParentAccess(ctx, filepath.Join(directory, restore.ActiveDirectory), windows.FILE_TRAVERSE)
	if err != nil {
		return restore.Stop, err
	}
	defer func() {
		err = errors.Join(err, guard.Close(), ctx.Err())
		if err != nil {
			decision = restore.Stop
		}
	}()
	parent := guard.handles[len(guard.handles)-1]
	if err := verifyRestoreRecordParent(parent, directory); err != nil {
		return restore.Stop, err
	}
	decision, plan, records, err := processRestoreRecords(ctx, parent)
	if err != nil {
		return restore.Stop, err
	}
	if decision == restore.CompleteCandidate {
		if checkComplete == nil {
			return restore.Stop, restore.ErrCompletedPlacement
		}
		if err := checkComplete(ctx, plan); err != nil {
			return restore.Stop, err
		}
	}
	if decision == restore.CompleteCandidate || decision == restore.IncompleteCandidate {
		if err := recheckHeldRestoreRecords(ctx, parent, records); err != nil {
			return restore.Stop, err
		}
	}
	return decision, verifyRestoreRecordParent(parent, directory)
}

// ClassifyRestoreRecords requires the caller to hold the storage instance
// lock throughout acquisition and subsequent use of the classification.
func ClassifyRestoreRecords(ctx context.Context, directory string) (restore.Decision, *restore.Plan, error) {
	if _, err := coverDirectoryPrefixes(directory); err != nil {
		return restore.Stop, nil, err
	}
	guard, err := HoldBackupDirectory(ctx, filepath.Join(directory, restore.ActiveDirectory))
	if err != nil {
		return restore.Stop, nil, err
	}
	parent := guard.handles[len(guard.handles)-1]
	var records restoreRecordObservations
	if err = verifyRestoreRecordParent(parent, directory); err == nil {
		records, err = acquireHeldRestoreRecords(ctx, parent)
		if err == nil {
			err = verifyRestoreRecordParent(parent, directory)
		}
	}
	err = errors.Join(err, guard.Close(), ctx.Err())
	if err != nil {
		return restore.Stop, nil, err
	}
	return classifyAcquiredRestoreRecords(ctx, records)
}

func acquireHeldRestoreRecords(ctx context.Context, parent windows.Handle) (restoreRecordObservations, error) {
	return acquireHeldRestoreRecordsAt(ctx, parent, restore.ActiveDirectory, windows.FILE_SHARE_READ)
}

func acquireHeldRestoreRecordsAt(ctx context.Context, parent windows.Handle, directoryName string, share uint32) (restoreRecordObservations, error) {
	match := func(ctx context.Context, heldParent windows.Handle, name string) (windows.Handle, bool, error) {
		if name == directoryName {
			return matchHeldDirectoryChildWithAccess(ctx, heldParent, name, true,
				windows.FILE_LIST_DIRECTORY|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE, share)
		}
		return matchRestoreRecordChild(ctx, heldParent, name)
	}
	return acquireRestoreRecords(ctx, parent, directoryName, restoreRecordAcquisitionOps{
		match, walkRestoreRecordDirectory, readRestoreRecordBody,
		restoreRecordHandleIdentity, windows.CloseHandle,
	})
}

func classifyAcquiredRestoreRecords(ctx context.Context, records restoreRecordObservations) (restore.Decision, *restore.Plan, error) {
	decision, plan, err := restore.Classify(records.files[0], records.files[1], records.unpublished)
	if err = errors.Join(err, ctx.Err()); err != nil {
		return restore.Stop, nil, err
	}
	return decision, plan, nil
}

// processRestoreRecords borrows verified move-compatible storage
// and its cursor under the caller's storage lock. It returns a plan only for
// a complete candidate whose physical placement has been verified.
func processRestoreRecords(ctx context.Context, storage windows.Handle) (restore.Decision, *restore.Plan, restoreRecordObservations, error) {
	records, err := acquireHeldRestoreRecords(ctx, storage)
	if err != nil {
		return restore.Stop, nil, restoreRecordObservations{}, err
	}
	decision, plan, err := classifyAcquiredRestoreRecords(ctx, records)
	if err != nil {
		return restore.Stop, nil, restoreRecordObservations{}, err
	}
	switch decision {
	case restore.IncompleteCandidate:
		_, err = recoverIncompleteRestore(ctx, storage, decision, plan)
		plan = nil
	case restore.CompleteCandidate:
		err = checkHeldCompletedRestorePlacement(ctx, storage, decision, plan)
	}
	if err = errors.Join(err, ctx.Err()); err != nil {
		return restore.Stop, nil, restoreRecordObservations{}, err
	}
	return decision, plan, records, nil
}

func recheckHeldRestoreRecords(ctx context.Context, parent windows.Handle, expected restoreRecordObservations) error {
	observed, err := acquireHeldRestoreRecords(ctx, parent)
	if err != nil {
		return err
	}
	return errors.Join(compareRestoreRecordObservations(expected, observed), ctx.Err())
}

func compareRestoreRecordObservations(expected, observed restoreRecordObservations) error {
	if expected.identities != observed.identities || expected.unpublished != observed.unpublished {
		return errRestoreRecordMismatch
	}
	for i, file := range expected.files {
		other := observed.files[i]
		if file.State != other.State || !bytes.Equal(file.Bytes, other.Bytes) {
			return errRestoreRecordMismatch
		}
	}
	return nil
}

func verifyRestoreRecordParent(parent windows.Handle, directory string) error {
	if err := checkBackupDirectory(parent); err != nil {
		return err
	}
	path, err := backupHandlePath(parent)
	if err != nil {
		return err
	}
	if !strings.EqualFold(path, directory) {
		return errRestoreRecordMismatch
	}
	return nil
}

type restoreRecordAcquisitionOps struct {
	match    func(context.Context, windows.Handle, string) (windows.Handle, bool, error)
	walk     func(context.Context, windows.Handle, func(restoreRecordDirectoryEntry)) error
	read     func(context.Context, windows.Handle, string) ([]byte, error)
	identify func(windows.Handle) (BackupWorkDirectoryIdentity, error)
	close    func(windows.Handle) error
}

type restoreRecordObservations struct {
	files       [2]restore.Observation
	unpublished restore.ObservationState
	identities  restoreRecordIdentities
}

type restoreRecordIdentities struct {
	active BackupWorkDirectoryIdentity
	files  [2]BackupWorkDirectoryIdentity
}

type restoreRecordPass struct {
	active      windows.Handle
	files       [2]windows.Handle
	unpublished bool
}

var restoreRecordNames = [...]string{restore.PlanName, restore.CompletionName}

func acquireRestoreRecords(ctx context.Context, parent windows.Handle, directoryName string, ops restoreRecordAcquisitionOps) (result restoreRecordObservations, err error) {
	var first, second restoreRecordPass
	defer func() {
		// Keep both directory references until all record handles are released.
		for _, handle := range [...]windows.Handle{second.files[1], second.files[0], first.files[1], first.files[0], second.active, first.active} {
			if handle != 0 {
				if closeErr := ops.close(handle); closeErr != nil {
					err = errors.Join(err, errRestoreRecordRelease, closeErr)
				}
			}
		}
		err = errors.Join(err, ctx.Err())
		if err != nil {
			result = restoreRecordObservations{}
		}
	}()
	if err := first.observe(ctx, parent, directoryName, ops); err != nil {
		return result, err
	}
	for i, handle := range first.files {
		if handle == 0 {
			result.files[i].State = restore.Absent
			continue
		}
		data, err := ops.read(ctx, handle, restoreRecordNames[i])
		if err != nil {
			return result, err
		}
		result.files[i] = restore.Observation{State: restore.Present, Bytes: data}
	}
	if err := second.observe(ctx, parent, directoryName, ops); err != nil {
		return result, err
	}
	if first.unpublished != second.unpublished {
		return result, errRestoreRecordMismatch
	}
	result.identities.active, err = compareRestoreRecordHandles(first.active, second.active, ops)
	if err != nil {
		return result, err
	}
	for i, handle := range first.files {
		result.identities.files[i], err = compareRestoreRecordHandles(handle, second.files[i], ops)
		if err != nil {
			return result, err
		}
	}
	result.unpublished = restore.Absent
	if first.unpublished {
		result.unpublished = restore.Present
	}
	return result, nil
}

func (p *restoreRecordPass) observe(ctx context.Context, parent windows.Handle, directoryName string, ops restoreRecordAcquisitionOps) error {
	var missing bool
	var err error
	p.active, missing, err = ops.match(ctx, parent, directoryName)
	if err != nil || missing {
		return err
	}
	for i, name := range restoreRecordNames {
		p.files[i], _, err = ops.match(ctx, p.active, name)
		if err != nil {
			return err
		}
	}
	var entries [2]restoreRecordDirectoryEntry
	var seen [2]int
	if err := ops.walk(ctx, p.active, func(entry restoreRecordDirectoryEntry) {
		for i, name := range restoreRecordNames {
			if strings.EqualFold(entry.Name, name) {
				entries[i] = entry
				seen[i]++
				return
			}
		}
		p.unpublished = true
	}); err != nil {
		return err
	}
	for i, handle := range p.files {
		if seen[i] == 0 && handle == 0 {
			continue
		}
		if seen[i] != 1 || handle == 0 || !matchesRestoreRecordName(entries[i], restoreRecordNames[i]) {
			return errRestoreRecordMismatch
		}
		id, err := ops.identify(handle)
		if err != nil {
			return err
		}
		if id.FileID != entries[i].FileID {
			return errRestoreRecordMismatch
		}
	}
	return nil
}

func compareRestoreRecordHandles(first, second windows.Handle, ops restoreRecordAcquisitionOps) (BackupWorkDirectoryIdentity, error) {
	if first == 0 && second == 0 {
		return BackupWorkDirectoryIdentity{}, nil
	}
	if first == 0 || second == 0 {
		return BackupWorkDirectoryIdentity{}, errRestoreRecordMismatch
	}
	a, err := ops.identify(first)
	if err != nil {
		return BackupWorkDirectoryIdentity{}, err
	}
	b, err := ops.identify(second)
	if err != nil {
		return BackupWorkDirectoryIdentity{}, err
	}
	if a != b {
		return BackupWorkDirectoryIdentity{}, fmt.Errorf("restore record changed: %w", errRestoreRecordMismatch)
	}
	return a, nil
}
