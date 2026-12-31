package main

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/desktop"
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
	progress := desktop.PresentBackupProgress(v.execution, v.progress.Stage, v.progress.Elapsed)
	out := BackupStatusDTO{
		ExecutionID: progress.ExecutionID, State: progress.State, Stage: progress.Stage,
		ElapsedSeconds: progress.ElapsedSeconds, CanCancel: progress.CanCancel,
	}
	if v.result == nil {
		return out
	}
	r := v.result
	result := &BackupObservedResultDTO{Publication: desktop.BackupPublicationLabel(r.Save.Publication.State), WorkNamesState: "unavailable",
		OmittedImageCount: r.OmittedImageCount, WorkCount: r.WorkCount}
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
	result := desktop.PresentBackupResult(desktop.BackupResultInput{
		Publication:          r.Save.Publication.State,
		HasWarnings:          hasBackupResultWarnings(r),
		RetrySafetyConfirmed: r.RetrySafetyConfirmed,
		FinishFailed:         r.FinishError != nil,
		ResultError:          r.Err != nil,
		CancellationObserved: errors.Is(r.Err, context.Canceled) || errors.Is(r.Database.OperationError, context.Canceled) || errors.Is(r.Database.CleanupError, context.Canceled),
		PreparationWarning:   len(r.Warnings) != 0,
		ImagesOmitted:        r.OmittedImageCount != nil && *r.OmittedImageCount > 0,
		WorkNamesUnavailable: r.DetailError != nil || (r.WorkNamesState != application.BackupWorkNamesAvailable && r.WorkNamesState != application.BackupWorkNamesUnobserved),
		CleanupWarning:       r.Database.CleanupError != nil || (r.Save.Cleanup != nil && !r.Save.Cleanup.Absent) || errors.Is(r.Err, platform.ErrBackupTempRelease) || errors.Is(r.Err, platform.ErrBackupDirectoryRelease),
	})
	notices := make([]BackupNoticeDTO, len(result.Notices))
	for i, notice := range result.Notices {
		notices[i] = BackupNoticeDTO(notice)
	}
	return BackupResultDTO{
		ExecutionID: id, Outcome: result.Outcome, Message: result.Message,
		RetryAllowed: result.RetryAllowed, CancellationObserved: result.CancellationObserved, Notices: notices,
	}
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
	var cleanupTemporary string
	var temporaryAbsent bool
	if r.Save.Cleanup != nil {
		cleanupTemporary, temporaryAbsent = r.Save.Cleanup.TemporaryPath, r.Save.Cleanup.Absent
	}
	var additional []desktop.BackupLocation
	add := func(kind, path string) {
		additional = append(additional, desktop.BackupLocation{Kind: kind, Path: path})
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
	locations := desktop.PresentBackupLocations(destination, r.Save.Publication, cleanupTemporary, temporaryAbsent, additional)
	candidates := make([]BackupLocationDTO, len(locations.Candidates))
	for i, candidate := range locations.Candidates {
		candidates[i] = BackupLocationDTO(candidate)
	}
	return BackupLocationsDTO{
		ExecutionID: id, Destination: destination, Publication: locations.Publication,
		ConfirmedPath: locations.ConfirmedPath, Candidates: candidates,
	}
}

type BackupCancelDTO struct {
	ExecutionID string `json:"executionId"`
	Decision    string `json:"decision"`
}

type BackupOmittedImageDTO struct {
	ImageID string `json:"imageId"`
	Reason  string `json:"reason"`
}

type BackupOmittedImagesDTO struct {
	ExecutionID string                  `json:"executionId"`
	Page        int                     `json:"page"`
	PageSize    int                     `json:"pageSize"`
	Pages       int                     `json:"pages"`
	Total       int                     `json:"total"`
	Items       []BackupOmittedImageDTO `json:"items"`
}

type BackupOmittedWorkDTO struct {
	WorkID string `json:"workId"`
	Title  string `json:"title"`
}

type BackupOmittedWorksDTO struct {
	ExecutionID string                 `json:"executionId"`
	ImageID     string                 `json:"imageId"`
	Page        int                    `json:"page"`
	PageSize    int                    `json:"pageSize"`
	Pages       int                    `json:"pages"`
	Total       int                    `json:"total"`
	Items       []BackupOmittedWorkDTO `json:"items"`
}

// Canonical decimal strings preserve all uint64 IDs across JavaScript's number
// boundary. No trimming, signs, leading zeros, exponents or implicit coercion.
func parseBackupExecutionID(value string) (application.BackupExecutionID, error) {
	if len(value) == 0 || len(value) > 20 {
		return 0, application.ErrBackupDetailRequest
	}
	id, err := strconv.ParseUint(value, 10, 64)
	if err != nil || id == 0 || strconv.FormatUint(id, 10) != value {
		return 0, application.ErrBackupDetailRequest
	}
	return application.BackupExecutionID(id), nil
}

// Control and observation must not acquire normal-operation tickets: they must
// remain usable while saving has paused normal admission or stopped storage.
func (a *App) CancelBackup(executionID string) (BackupCancelDTO, error) {
	id, err := parseBackupExecutionID(executionID)
	if err != nil {
		return BackupCancelDTO{}, backupDetailAPIError(err)
	}
	decision := a.backupRuns.cancel(id)
	if decision == application.BackupCancelStale {
		return BackupCancelDTO{}, backupDetailAPIError(errBackupDetailStale)
	}
	return BackupCancelDTO{ExecutionID: executionID, Decision: string(decision)}, nil
}

func (a *App) GetBackupOmittedImages(executionID string, page int) (BackupOmittedImagesDTO, error) {
	id, err := parseBackupExecutionID(executionID)
	if err != nil {
		return BackupOmittedImagesDTO{}, backupDetailAPIError(err)
	}
	r, err := a.backupRuns.imagePage(id, page)
	if err != nil {
		return BackupOmittedImagesDTO{}, backupDetailAPIError(err)
	}
	items := make([]BackupOmittedImageDTO, 0, len(r.Items))
	for _, image := range r.Items {
		reason := image.Reason
		if reason != "missing" && reason != "corrupt" {
			reason = "unavailable"
		}
		items = append(items, BackupOmittedImageDTO{ImageID: image.ID, Reason: reason})
	}
	return BackupOmittedImagesDTO{ExecutionID: strconv.FormatUint(uint64(r.ID), 10), Page: r.Page,
		PageSize: r.PageSize, Pages: r.Pages, Total: r.Total, Items: items}, nil
}

func (a *App) GetBackupOmittedImageWorks(executionID, imageID string, page int) (BackupOmittedWorksDTO, error) {
	id, err := parseBackupExecutionID(executionID)
	if err != nil {
		return BackupOmittedWorksDTO{}, backupDetailAPIError(err)
	}
	r, err := a.backupRuns.workPage(id, imageID, page)
	if err != nil {
		return BackupOmittedWorksDTO{}, backupDetailAPIError(err)
	}
	items := make([]BackupOmittedWorkDTO, 0, len(r.Items))
	for _, work := range r.Items {
		items = append(items, BackupOmittedWorkDTO{WorkID: strconv.FormatInt(work.WorkID, 10), Title: work.Title})
	}
	return BackupOmittedWorksDTO{ExecutionID: strconv.FormatUint(uint64(r.ID), 10), ImageID: r.ImageID,
		Page: r.Page, PageSize: r.PageSize, Pages: r.Pages, Total: r.Total, Items: items}, nil
}

func backupDetailAPIError(err error) error {
	switch {
	case errors.Is(err, application.ErrBackupDetailRequest):
		return &APIError{Code: "invalid_input", Message: "バックアップの実行IDとページ指定を確認してください。"}
	case errors.Is(err, errBackupDetailStale):
		return &APIError{Code: "backup_result_expired", Message: "対象のバックアップ結果は保持されていません。現在の状況を取得し直してください。"}
	case errors.Is(err, errBackupDetailPending):
		return &APIError{Code: "backup_result_pending", Message: "バックアップの処理が続いています。結果が確定してから確認してください。"}
	case errors.Is(err, application.ErrBackupDetailUnobserved):
		return &APIError{Code: "backup_details_unobserved", Message: "この処理では除外画像や作品名の情報を確認できていません。結果の案内を確認してください。"}
	case errors.Is(err, application.ErrBackupDetailUnavailable):
		return &APIError{Code: "backup_work_names_unavailable", Message: "対象作品名の詳細を取得できませんでした。結果の警告を確認してください。"}
	case errors.Is(err, application.ErrBackupDetailImage):
		return &APIError{Code: "backup_image_not_found", Message: "対象の除外画像が見つかりません。除外画像の一覧を取得し直してください。"}
	default:
		return &APIError{Code: "backup_details_failed", Message: "バックアップ情報を取得できませんでした。現在の状況を取得し直してください。"}
	}
}

var (
	errBackupDetailStale   = errors.New("backup detail execution expired")
	errBackupDetailPending = errors.New("backup result not yet retained")
)

// The captured result remains immutable if a new run starts after this read.
// Every response carries its original ID; callers must not attach it to a new ID.
func (s *backupRunState) detailSource(id application.BackupExecutionID) (*backupRunResult, error) {
	if id == 0 {
		return nil, application.ErrBackupDetailRequest
	}
	header, stored := s.inspect()
	if header.execution.ID != id {
		return nil, errBackupDetailStale
	}
	if stored == nil {
		return nil, errBackupDetailPending
	}
	if !stored.save.Omissions.Known {
		return nil, application.ErrBackupDetailUnobserved
	}
	return stored, nil
}

func (s *backupRunState) imagePage(id application.BackupExecutionID, page int) (application.BackupImagePage, error) {
	if page < 1 {
		return application.BackupImagePage{}, application.ErrBackupDetailRequest
	}
	stored, err := s.detailSource(id)
	if err != nil {
		return application.BackupImagePage{}, err
	}
	return stored.save.Omissions.ImagePage(id, page)
}

func (s *backupRunState) workPage(id application.BackupExecutionID, imageID string, page int) (application.BackupWorkPage, error) {
	if page < 1 || len(imageID) != 32 || strings.Trim(imageID, "0123456789abcdef") != "" {
		return application.BackupWorkPage{}, application.ErrBackupDetailRequest
	}
	stored, err := s.detailSource(id)
	if err != nil {
		return application.BackupWorkPage{}, err
	}
	return stored.save.Omissions.WorkPage(id, imageID, page)
}
