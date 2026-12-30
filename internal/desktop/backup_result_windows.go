package desktop

import "github.com/asam-masa/manga-update-manager/internal/platform"

// BackupResultInput contains observations from one retained execution.
type BackupResultInput struct {
	Publication          platform.BackupPublicationState
	HasWarnings          bool
	RetrySafetyConfirmed bool
	FinishFailed         bool
	ResultError          bool
	CancellationObserved bool
	PreparationWarning   bool
	ImagesOmitted        bool
	WorkNamesUnavailable bool
	CleanupWarning       bool
}

type BackupNotice struct {
	Code    string
	Message string
}

type BackupResult struct {
	Outcome              string
	Message              string
	RetryAllowed         bool
	CancellationObserved bool
	Notices              []BackupNotice
}

// PresentBackupResult converts a retained observation into display text and flags.
func PresentBackupResult(input BackupResultInput) BackupResult {
	out := BackupResult{Outcome: "unknown", Notices: []BackupNotice{},
		Message: "保存の成否を確認できません。候補ファイルを保全し、再保存せず確認してください。再起動だけで成否は確定しません。"}
	known := true
	switch input.Publication {
	case platform.BackupPublishConfirmed:
		out.Outcome, out.Message = "saved", "バックアップを保存しました。"
		if input.HasWarnings || !input.RetrySafetyConfirmed {
			out.Outcome, out.Message = "saved_with_warnings", "バックアップは保存されています。除外画像や後処理の警告を確認してください。"
		}
	case platform.BackupPublishCollision:
		out.Outcome, out.Message = "collision", "同じ名前のファイルがあり、上書きせず保存を中止しました。"
	case platform.BackupPublishNotAttempted:
		out.Outcome, out.Message = "not_saved", "バックアップは保存されていません。取消や処理の警告を確認してください。"
	default:
		known = false
	}
	out.RetryAllowed = known && input.RetrySafetyConfirmed && !input.FinishFailed

	out.CancellationObserved = input.CancellationObserved
	add := func(code, message string) {
		out.Notices = append(out.Notices, BackupNotice{Code: code, Message: message})
	}
	if out.Outcome == "not_saved" {
		add("processing_incomplete", "処理は完了していません。取消の有無と、保存先・画像・作業領域の状態を確認してください。")
	}
	if input.Publication == platform.BackupPublishConfirmed && input.ResultError {
		add("postprocess_warning", "保存は確認できていますが、後処理に警告があります。保存先と状態を確認してください。")
	}
	if out.CancellationObserved {
		add("cancellation_observed", "取消を検出しました。ほかの処理や片付けの警告も確認してください。")
	}
	if input.PreparationWarning {
		add("preparation_warning", "開始前の確認に警告があります。保存先と状態を確認してください。")
	}
	if input.ImagesOmitted {
		add("images_omitted", "一部の画像を除外しています。対象作品と理由を確認してください。")
	}
	if input.WorkNamesUnavailable {
		add("work_names_unavailable", "対象作品名の詳細を取得できませんでした。除外件数と理由を確認してください。")
	}
	if input.CleanupWarning {
		add("cleanup_warning", "片付けや資源の解放に警告があります。作業物が残っている可能性があります。")
	}
	if !out.RetryAllowed {
		add("backup_retry_blocked", "再保存せず、保全対象や保存先を確認してください。再起動後も状態を確認してから操作してください。")
	}
	return out
}
