package main

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/platform"
)

type BackupStatusDTO struct {
	ExecutionID    string                   `json:"executionId"`
	State          string                   `json:"state"`
	Stage          string                   `json:"stage"`
	ElapsedSeconds int64                    `json:"elapsedSeconds"`
	CanCancel      bool                     `json:"canCancel"`
	Result         *BackupObservedResultDTO `json:"result"`
}

// These are observations, not permission to retry/resume or a success verdict.
// Unknown counts are null. No raw diagnostics, artifact bytes or paths escape.
type BackupObservedResultDTO struct {
	Publication       string `json:"publication"`
	HasWarnings       bool   `json:"hasWarnings"`
	OmittedImageCount *int   `json:"omittedImageCount"`
	WorkNamesState    string `json:"workNamesState"`
	WorkCount         *int   `json:"workCount"`
}

// GetBackupStatus never takes normal admission or performs DB/file I/O. The
// owner captures one immutable generation; a caller must compare response IDs.
func (a *App) GetBackupStatus() BackupStatusDTO {
	v := a.backupRuns.overview()
	out := BackupStatusDTO{State: "unknown", Stage: "unobserved", ElapsedSeconds: max(0, int64(v.progress.Elapsed/time.Second))}
	if v.execution.ID != 0 {
		out.ExecutionID = strconv.FormatUint(uint64(v.execution.ID), 10)
	}
	switch v.execution.State {
	case application.BackupExecutionIdle:
		out.State = "idle"
	case application.BackupExecutionRunning, application.BackupExecutionCancelling, application.BackupExecutionPublishing, application.BackupExecutionFinished:
		out.State = string(v.execution.State)
	}
	switch v.progress.Stage {
	case backupStageWaiting, backupStagePreparing, backupStageDatabase, backupStageDatabaseCheck, backupStageImages, backupStageMetadata, backupStageZIP, backupStagePublishing, backupStageCleanup:
		out.Stage = string(v.progress.Stage)
	}
	out.CanCancel = v.execution.State == application.BackupExecutionRunning && v.execution.CanCancel
	if v.result == nil {
		return out
	}
	r := v.result
	result := &BackupObservedResultDTO{Publication: "unknown", WorkNamesState: "unavailable",
		OmittedImageCount: r.OmittedImageCount, WorkCount: r.WorkCount}
	switch r.Save.Publication.State {
	case platform.BackupPublishNotAttempted:
		result.Publication = "not_attempted"
	case platform.BackupPublishCollision:
		result.Publication = "collision"
	case platform.BackupPublishConfirmed:
		result.Publication = "confirmed"
	}
	switch r.WorkNamesState {
	case application.BackupWorkNamesUnobserved:
		result.WorkNamesState = "unobserved"
	case application.BackupWorkNamesAvailable:
		result.WorkNamesState = "available"
	}
	result.HasWarnings = hasBackupResultWarnings(r)
	out.Result = result
	return out
}

func hasBackupResultWarnings(r *backupResultOverview) bool {
	return r.Err != nil || r.DetailError != nil || r.CreationError != nil ||
		r.FinishError != nil || r.OutputCreationError != nil || len(r.Warnings) != 0 ||
		(r.Save.Publication.State != platform.BackupPublishNotAttempted && r.Save.Publication.State != platform.BackupPublishCollision && r.Save.Publication.State != platform.BackupPublishConfirmed) ||
		(r.WorkNamesState != application.BackupWorkNamesUnobserved && r.WorkNamesState != application.BackupWorkNamesAvailable) ||
		(r.OmittedImageCount != nil && *r.OmittedImageCount > 0)
}

type BackupNoticeDTO struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type BackupResultDTO struct {
	ExecutionID          string            `json:"executionId"`
	Outcome              string            `json:"outcome"`
	Message              string            `json:"message"`
	CancellationObserved bool              `json:"cancellationObserved"`
	RetryAllowed         bool              `json:"retryAllowed"`
	Notices              []BackupNoticeDTO `json:"notices"`
}

// RetryAllowed describes only this retained result, not current start authority.
// Start must still check App lifetime, admission, destination and storage safety.
func (a *App) GetBackupResult(executionID string) (BackupResultDTO, error) {
	id, err := parseBackupExecutionID(executionID)
	if err != nil {
		return BackupResultDTO{}, backupDetailAPIError(err)
	}
	v := a.backupRuns.overview()
	if v.execution.ID != id {
		return BackupResultDTO{}, backupDetailAPIError(errBackupDetailStale)
	}
	if v.result == nil {
		return BackupResultDTO{}, backupDetailAPIError(errBackupDetailPending)
	}
	return backupResultDTO(strconv.FormatUint(uint64(v.execution.ID), 10), v.result), nil
}

func backupResultDTO(id string, r *backupResultOverview) BackupResultDTO {
	out := BackupResultDTO{ExecutionID: id, Outcome: "unknown", Notices: []BackupNoticeDTO{},
		Message: "保存の成否を確認できません。候補ファイルを保全し、再保存せず確認してください。再起動だけで成否は確定しません。"}
	known := true
	switch r.Save.Publication.State {
	case platform.BackupPublishConfirmed:
		out.Outcome, out.Message = "saved", "バックアップを保存しました。"
		if hasBackupResultWarnings(r) || !r.RetrySafetyConfirmed {
			out.Outcome, out.Message = "saved_with_warnings", "バックアップは保存されています。除外画像や後処理の警告を確認してください。"
		}
	case platform.BackupPublishCollision:
		out.Outcome, out.Message = "collision", "同じ名前のファイルがあり、上書きせず保存を中止しました。"
	case platform.BackupPublishNotAttempted:
		out.Outcome, out.Message = "not_saved", "バックアップは保存されていません。取消や処理の警告を確認してください。"
	default:
		known = false
	}
	out.RetryAllowed = known && r.RetrySafetyConfirmed && r.FinishError == nil
	out.CancellationObserved = errors.Is(r.Err, context.Canceled) || errors.Is(r.Database.OperationError, context.Canceled) || errors.Is(r.Database.CleanupError, context.Canceled)
	add := func(code, message string) {
		out.Notices = append(out.Notices, BackupNoticeDTO{Code: code, Message: message})
	}
	if out.Outcome == "not_saved" {
		add("processing_incomplete", "処理は完了していません。取消の有無と、保存先・画像・作業領域の状態を確認してください。")
	}
	if r.Save.Publication.State == platform.BackupPublishConfirmed && r.Err != nil {
		add("postprocess_warning", "保存は確認できていますが、後処理に警告があります。保存先と状態を確認してください。")
	}
	if out.CancellationObserved {
		add("cancellation_observed", "取消を検出しました。ほかの処理や片付けの警告も確認してください。")
	}
	if len(r.Warnings) != 0 {
		add("preparation_warning", "開始前の確認に警告があります。保存先と状態を確認してください。")
	}
	if r.OmittedImageCount != nil && *r.OmittedImageCount > 0 {
		add("images_omitted", "一部の画像を除外しています。対象作品と理由を確認してください。")
	}
	if r.DetailError != nil || (r.WorkNamesState != application.BackupWorkNamesAvailable && r.WorkNamesState != application.BackupWorkNamesUnobserved) {
		add("work_names_unavailable", "対象作品名の詳細を取得できませんでした。除外件数と理由を確認してください。")
	}
	if r.Database.CleanupError != nil || (r.Save.Cleanup != nil && !r.Save.Cleanup.Absent) || errors.Is(r.Err, platform.ErrBackupTempRelease) || errors.Is(r.Err, platform.ErrBackupDirectoryRelease) {
		add("cleanup_warning", "片付けや資源の解放に警告があります。作業物が残っている可能性があります。")
	}
	if !out.RetryAllowed {
		add("backup_retry_blocked", "再保存せず、保全対象や保存先を確認してください。再起動後も状態を確認してから操作してください。")
	}
	return out
}

type BackupLocationDTO struct {
	Kind string `json:"kind"`
	Path string `json:"path"`
}

type BackupLocationsDTO struct {
	ExecutionID   string              `json:"executionId"`
	Destination   string              `json:"destination"`
	Publication   string              `json:"publication"`
	ConfirmedPath string              `json:"confirmedPath"`
	Candidates    []BackupLocationDTO `json:"candidates"`
}

// Locations are retained observations, never authority to reopen or delete.
func (a *App) GetBackupLocations(executionID string) (BackupLocationsDTO, error) {
	id, err := parseBackupExecutionID(executionID)
	if err != nil {
		return BackupLocationsDTO{}, backupDetailAPIError(err)
	}
	v := a.backupRuns.overview()
	if v.execution.ID != id {
		return BackupLocationsDTO{}, backupDetailAPIError(errBackupDetailStale)
	}
	if v.result == nil {
		return BackupLocationsDTO{}, backupDetailAPIError(errBackupDetailPending)
	}
	return backupLocationsDTO(strconv.FormatUint(uint64(id), 10), v.destination, v.result), nil
}

func backupLocationsDTO(id, destination string, r *backupResultOverview) BackupLocationsDTO {
	out := BackupLocationsDTO{ExecutionID: id, Destination: destination, Publication: "unknown", Candidates: []BackupLocationDTO{}}
	add := func(kind, path string) {
		if path == "" {
			return
		}
		item := BackupLocationDTO{Kind: kind, Path: path}
		for _, existing := range out.Candidates {
			if existing == item {
				return
			}
		}
		out.Candidates = append(out.Candidates, item)
	}
	p := r.Save.Publication
	switch p.State {
	case platform.BackupPublishConfirmed:
		out.Publication = "confirmed"
	case platform.BackupPublishCollision:
		out.Publication = "collision"
	case platform.BackupPublishNotAttempted:
		out.Publication = "not_attempted"
	}
	if p.State == platform.BackupPublishConfirmed {
		out.ConfirmedPath = p.FinalPath
	} else {
		if r.Save.Cleanup == nil || !r.Save.Cleanup.Absent {
			add("temporary_zip", p.TemporaryPath)
			if r.Save.Cleanup != nil {
				add("temporary_zip", r.Save.Cleanup.TemporaryPath)
			}
		}
		if p.State != platform.BackupPublishNotAttempted && p.State != platform.BackupPublishCollision {
			add("publication_target", destination)
			add("publication_target", p.FinalPath)
		}
	}
	var output *platform.BackupTempError
	if errors.As(r.OutputCreationError, &output) {
		add("temporary_zip", output.Path)
	}
	c := r.Database.Cleanup
	if !c.File.Absent {
		add("database_copy", c.File.Path)
	}
	if !c.Directory.Absent {
		add("work_directory", c.Directory.Path)
	}
	var work *platform.BackupDatabaseWorkError
	if errors.As(r.CreationError, &work) {
		add("database_copy", work.OutputPath)
		add("work_directory", work.WorkPath)
	}
	var directory *platform.BackupWorkDirectoryError
	if errors.As(r.CreationError, &directory) {
		add("work_directory", directory.Path)
	}
	return out
}
