package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

type RestoreRecordSequenceResult struct {
	plan       restoreRecordPublication
	completion restoreRecordPublication
}

// MayHavePublishedPlan reports when the prepared objects referenced by a
// possibly published plan must be preserved for recovery.
func (r RestoreRecordSequenceResult) MayHavePublishedPlan() bool {
	return r.plan == restoreRecordPublished || r.plan == restoreRecordPublicationUnknown
}

type restoreRecordSequenceOps struct {
	create   func(context.Context, string) (*restoreRecordDirectory, error)
	publish  func(context.Context, windows.Handle, string, []byte) (restoreRecordPublication, error)
	holdPlan func(context.Context, windows.Handle, []byte) (windows.Handle, error)
	close    func(windows.Handle) error
}

// PublishRestoreRecordSequence requires the caller to retain the storage
// instance lock. switchAndVerify returns success only after switch and
// placement verification are complete. The record region is preserved on
// every outcome; the caller must check the returned error as well as states.
func PublishRestoreRecordSequence(ctx context.Context, directory string, plan restore.Plan,
	switchAndVerify func(context.Context) error) (RestoreRecordSequenceResult, error) {
	if err := ctx.Err(); err != nil {
		return RestoreRecordSequenceResult{}, err
	}
	planBytes, completion, err := restore.EncodeRecordPair(plan)
	if err != nil {
		return RestoreRecordSequenceResult{}, err
	}
	return publishRestoreRecordSequenceWithOps(ctx, directory, planBytes, completion, switchAndVerify,
		restoreRecordSequenceOps{createRestoreRecordDirectory, publishRestoreRecord, holdPublishedRestorePlan, windows.CloseHandle})
}

func publishRestoreRecordSequenceWithOps(ctx context.Context, directory string, plan, completion []byte,
	switchAndVerify func(context.Context) error, ops restoreRecordSequenceOps) (result RestoreRecordSequenceResult, err error) {
	if switchAndVerify == nil {
		return result, errors.New("missing restore switch and verification operation")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if len(plan) > restore.MaxPlanBytes || len(completion) > restore.MaxCompletionBytes {
		return result, errRestoreRecordTooLarge
	}
	plan, completion = bytes.Clone(plan), bytes.Clone(completion)
	decision, _, err := restore.Classify(restore.Observation{State: restore.Present, Bytes: plan},
		restore.Observation{State: restore.Present, Bytes: completion}, restore.Absent)
	if err != nil || decision != restore.CompleteCandidate {
		return result, errors.Join(errRestoreRecordMismatch, err)
	}
	owner, err := ops.create(ctx, directory)
	if err != nil {
		return result, err
	}
	defer func() { err = errors.Join(err, owner.Close(), ctx.Err()) }()
	result.plan, err = ops.publish(ctx, owner.handle, restore.PlanName, plan)
	if err != nil {
		return result, err
	}
	if result.plan != restoreRecordPublished {
		return result, errRestoreRecordMismatch
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if err := switchAndVerify(ctx); err != nil {
		return result, fmt.Errorf("switch and verify restored data: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	held, err := ops.holdPlan(ctx, owner.handle, plan)
	if err != nil {
		return result, err
	}
	defer func() {
		if closeErr := ops.close(held); closeErr != nil {
			err = errors.Join(err, errRestoreRecordRelease, closeErr)
		}
	}()
	result.completion, err = ops.publish(ctx, owner.handle, restore.CompletionName, completion)
	if err != nil {
		return result, err
	}
	if result.completion != restoreRecordPublished {
		return result, errRestoreRecordMismatch
	}
	return result, nil
}

func holdPublishedRestorePlan(ctx context.Context, directory windows.Handle, expected []byte) (windows.Handle, error) {
	handle, missing, err := matchRestoreRecordChild(ctx, directory, restore.PlanName)
	if err != nil {
		return 0, err
	}
	if missing {
		return 0, errRestoreRecordMismatch
	}
	body, err := readRestoreRecordBody(ctx, handle, restore.PlanName)
	if err == nil && !bytes.Equal(body, expected) {
		err = errRestoreRecordMismatch
	}
	if err != nil {
		if closeErr := windows.CloseHandle(handle); closeErr != nil {
			err = errors.Join(err, errRestoreRecordRelease, closeErr)
		}
		return 0, err
	}
	return handle, nil
}
