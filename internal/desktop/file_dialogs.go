package desktop

import (
	"context"

	"github.com/wailsapp/wails/v2/pkg/runtime"
)

func ChooseCover(ctx context.Context) (string, error) {
	return runtime.OpenFileDialog(ctx, runtime.OpenDialogOptions{Title: "作品の画像を選択", Filters: []runtime.FileFilter{{DisplayName: "画像（JPEG・PNG・WebP）", Pattern: "*.jpg;*.jpeg;*.png;*.webp"}}})
}

func ChooseBackupDestination(ctx context.Context, name string) (string, error) {
	return runtime.SaveFileDialog(ctx, runtime.SaveDialogOptions{
		Title: "バックアップの保存先（既存ファイルには保存できません）", DefaultFilename: name,
		Filters: []runtime.FileFilter{{DisplayName: "バックアップ（ZIP）", Pattern: "*.zip"}},
	})
}

func ChooseRestoreArchive(ctx context.Context) (string, error) {
	return runtime.OpenFileDialog(ctx, runtime.OpenDialogOptions{
		Title:   "復元するバックアップを選択",
		Filters: []runtime.FileFilter{{DisplayName: "バックアップZIP", Pattern: "*.zip"}},
	})
}
