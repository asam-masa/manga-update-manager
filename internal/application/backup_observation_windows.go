package application

import (
	"bytes"
	"context"
	"errors"
	"slices"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

type BackupWorkNamesState uint8

const (
	BackupWorkNamesUnobserved BackupWorkNamesState = iota
	BackupWorkNamesAvailable
	BackupWorkNamesUnavailable
)

// Diagnostic values only: never use these to write an archive or authorize
// publication, deletion, retry or resuming operations. Unknown is not zero.
type BackupOmissionObservation struct {
	Known          bool
	Images         []backup.OmittedImage
	WorkNamesState BackupWorkNamesState
	Works          []storage.CopyCoverWork
	DetailError    error // Immutable internal cause, not a public DTO.
}

// Clone copies the observed lists while retaining the immutable diagnostic cause.
func (o BackupOmissionObservation) Clone() BackupOmissionObservation {
	o.Images = slices.Clone(o.Images)
	o.Works = slices.Clone(o.Works)
	return o
}

// ObserveBackupOmissions reads details for images excluded from a validated backup.
// The caller retains admission and the same validated copy/parents throughout.
// The manifest is already validated and belongs to that copy. Only a detail-read
// failure with confirmed SQL release and healthy App state may become a warning.
// Later source rechecks, cleanup and publication remain mandatory.
func ObserveBackupOmissions(ctx context.Context, path string, manifest []byte,
	load func(context.Context, string, []string) ([]storage.CopyCoverWork, error),
	checkState func(context.Context) error,
) (out BackupOmissionObservation, err error) {
	m, err := backup.DecodeManifest(bytes.NewReader(manifest))
	if err != nil {
		return out, err
	}
	out.Known, out.Images = true, m.OmittedImages
	if err := checkState(ctx); err != nil {
		return out, err
	}
	ids := make([]string, len(out.Images))
	for i, image := range out.Images {
		ids[i] = image.ID
	}
	works, readErr := load(ctx, path, ids)
	stateErr := checkState(ctx)
	err = errors.Join(readErr, stateErr, ctx.Err())
	if err != nil {
		out.WorkNamesState, out.DetailError = BackupWorkNamesUnavailable, err
		// A generic failure is not automatically an optional-detail failure.
		// Preserve cancellation/stop/release causes even when joined to it.
		if stateErr != nil || !errors.Is(readErr, storage.ErrDatabaseCopyCoverWorks) ||
			errors.Is(err, storage.ErrDatabaseCopyRelease) || errors.Is(err, context.Canceled) ||
			errors.Is(err, context.DeadlineExceeded) || errors.Is(err, storage.ErrDBStopped) ||
			errors.Is(err, ErrCoverStopped) || errors.Is(err, ErrCoverClosing) {
			return out, err
		}
		return out, nil // DetailError is a retained warning, not archive failure.
	}
	out.WorkNamesState, out.Works = BackupWorkNamesAvailable, slices.Clone(works)
	return out, nil
}
