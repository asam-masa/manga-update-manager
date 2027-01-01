package desktop

import (
	"context"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

func BackupBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "バックアップの操作中です", Message: "保存先を選択中の場合は、選択画面を閉じてから終了してください。開始待ち・処理中の場合は、保存または取消の結果を確認してから、もう一度閉じてください。"})
}

func WorkBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "作品情報を保存中です", Message: "作品情報の保存中は終了できません。処理結果を確認してから、もう一度閉じてください。"})
}

func TagBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "タグを変更中です", Message: "タグの名前変更・削除中は終了できません。処理結果を確認してから、もう一度閉じてください。"})
}

func DeleteBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "作品を削除中です", Message: "作品の削除・画像の後処理中は終了できません。処理結果を確認してから、もう一度閉じてください。"})
}

func CoverBusyNotice(ctx context.Context) {
	_, _ = runtime.MessageDialog(ctx, runtime.MessageDialogOptions{Type: runtime.InfoDialog, Title: "画像を処理中です", Message: "画像の処理中は終了できません。処理結果を確認してから、もう一度閉じてください。"})
}

func EmitCoverSelectionFinished(ctx context.Context, workID int64, operationID string) {
	runtime.EventsEmit(ctx, "cover-selection-finished", struct {
		WorkID      int64  `json:"workID"`
		OperationID string `json:"operationID"`
	}{workID, operationID})
}
