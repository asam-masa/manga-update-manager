package main

import (
	"context"
	"crypto/rand"
	"errors"
	"path/filepath"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/wailsapp/wails/v2/pkg/runtime"
)

type restoreArchiveChoice struct {
	id          string
	path        string
	observation application.RestoreArchiveSelection
}

type restoreSelectionPreview struct {
	ID, FileName, CreatedAt string
	Included, Omitted       int
}

// selectRestoreArchive returns a zero preview on selection cancellation.
func (a *App) selectRestoreArchive(ctx context.Context) (restoreSelectionPreview, error) {
	return a.selectRestoreArchiveUsing(ctx, chooseRestoreArchive, application.InspectRestoreArchive)
}

func chooseRestoreArchive(ctx context.Context) (string, error) {
	return runtime.OpenFileDialog(ctx, runtime.OpenDialogOptions{
		Title:   "復元するバックアップを選択",
		Filters: []runtime.FileFilter{{DisplayName: "バックアップZIP", Pattern: "*.zip"}},
	})
}

func (a *App) selectRestoreArchiveUsing(ctx context.Context, choose func(context.Context) (string, error),
	inspect func(context.Context, string) (application.RestoreArchiveSelection, error)) (restoreSelectionPreview, error) {
	var preview restoreSelectionPreview
	op, err := a.operationGate.ReserveBackup(ctx)
	if err != nil {
		return preview, err
	}
	resume := true
	defer func() { op.EndWithResume(resume) }()
	a.mu.Lock()
	ready := !a.stopped && a.store != nil
	a.restoreSelection = nil
	a.mu.Unlock()
	if !ready {
		return preview, unavailableError()
	}
	path, err := a.fileSelections.choose(ctx, choose)
	if err = errors.Join(err, ctx.Err()); err != nil || path == "" {
		return preview, err
	}
	observation, err := inspect(ctx, path)
	if application.RestoreArchiveReleaseUnconfirmed(err) {
		a.mu.Lock()
		a.restoreSelectionErr = err
		a.mu.Unlock()
		resume = false
	}
	if err = errors.Join(err, ctx.Err()); err != nil {
		return preview, err
	}
	choice := &restoreArchiveChoice{id: rand.Text(), path: path, observation: observation}
	m := choice.observation.Manifest
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return preview, err
	}
	a.restoreSelection = choice
	return restoreSelectionPreview{choice.id, filepath.Base(choice.path), m.CreatedAt, len(m.Images), len(m.OmittedImages)}, nil
}

// cancelRestoreSelection only clears the selection the caller observed.
func (a *App) cancelRestoreSelection(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.restoreSelection == nil || a.restoreSelection.id != id {
		return false
	}
	a.restoreSelection = nil
	return true
}
