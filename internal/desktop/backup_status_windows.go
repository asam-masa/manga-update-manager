package desktop

import (
	"strconv"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/platform"
)

type BackupProgress struct {
	ExecutionID    string
	State          string
	Stage          string
	ElapsedSeconds int64
	CanCancel      bool
}

// PresentBackupProgress describes a snapshot from one backup execution.
func PresentBackupProgress(execution application.BackupExecutionSnapshot, stage application.BackupStage, elapsed time.Duration) BackupProgress {
	out := BackupProgress{State: "unknown", Stage: "unobserved", ElapsedSeconds: max(0, int64(elapsed/time.Second))}
	if execution.ID != 0 {
		out.ExecutionID = strconv.FormatUint(uint64(execution.ID), 10)
	}
	switch execution.State {
	case application.BackupExecutionIdle:
		out.State = "idle"
	case application.BackupExecutionRunning, application.BackupExecutionCancelling, application.BackupExecutionPublishing, application.BackupExecutionFinished:
		out.State = string(execution.State)
	}
	switch stage {
	case application.BackupStageWaiting, application.BackupStagePreparing, application.BackupStageDatabase,
		application.BackupStageDatabaseCheck, application.BackupStageImages, application.BackupStageMetadata,
		application.BackupStageZIP, application.BackupStagePublishing, application.BackupStageCleanup:
		out.Stage = string(stage)
	}
	out.CanCancel = execution.State == application.BackupExecutionRunning && execution.CanCancel
	return out
}

// BackupPublicationLabel maps a publication observation to its public label.
func BackupPublicationLabel(state platform.BackupPublicationState) string {
	switch state {
	case platform.BackupPublishNotAttempted:
		return "not_attempted"
	case platform.BackupPublishCollision:
		return "collision"
	case platform.BackupPublishConfirmed:
		return "confirmed"
	default:
		return "unknown"
	}
}
