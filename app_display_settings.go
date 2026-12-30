package main

import (
	"errors"

	"github.com/asam-masa/manga-update-manager/internal/settings"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

type DisplaySettingsDTO struct {
	RegistrationFormVisible bool `json:"registrationFormVisible"`
}

func (a *App) LoadDisplaySettings() (DisplaySettingsDTO, error) {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return DisplaySettingsDTO{}, err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.display == nil {
		return DisplaySettingsDTO{}, displaySettingsReadError()
	}
	value, err := a.display.Load(a.ctx)
	if err != nil {
		a.coverOperations.ObserveError(err)
		if errors.Is(err, storage.ErrDBStopped) {
			return DisplaySettingsDTO{}, databaseStoppedError()
		}
		return DisplaySettingsDTO{}, displaySettingsReadError()
	}
	return DisplaySettingsDTO{RegistrationFormVisible: value.RegistrationFormVisible}, nil
}

func displaySettingsReadError() error {
	return &APIError{Code: "settings_read_failed", Message: "表示設定を読み込めませんでした。登録フォームを表示して続行します。保存先を確認し、必要に応じてアプリを再起動してください。"}
}

func (a *App) SetRegistrationFormVisible(visible bool) error {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.display == nil {
		return displaySettingsSaveError()
	}
	if err := a.display.SetRegistrationFormVisible(a.ctx, visible); err != nil {
		a.coverOperations.ObserveError(err)
		if errors.Is(err, storage.ErrDBStopped) {
			return databaseStoppedError()
		}
		return displaySettingsSaveError()
	}
	return nil
}

func displaySettingsSaveError() error {
	return &APIError{Code: "settings_save_failed", Message: "表示設定を保存できませんでした。再起動すると以前の状態に戻る場合があります。保存先の空き容量とアクセス権限を確認してください。"}
}

func (a *App) LoadShowFutureSchedules() (bool, error) {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return false, err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.display == nil {
		return false, futureSchedulesReadError()
	}
	visible, err := a.display.LoadShowFutureSchedules(a.ctx)
	if err != nil {
		a.coverOperations.ObserveError(err)
		if errors.Is(err, storage.ErrDBStopped) {
			return false, databaseStoppedError()
		}
		return false, futureSchedulesReadError()
	}
	return visible, nil
}

func futureSchedulesReadError() error {
	return &APIError{Code: "settings_read_failed", Message: "未来の予定の表示設定を読み込めませんでした。未来の予定を表示して続行します。保存先を確認し、必要に応じてアプリを再起動してください。"}
}

func (a *App) SetShowFutureSchedules(visible bool) error {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.display == nil {
		return displaySettingsSaveError()
	}
	if err := a.display.SetShowFutureSchedules(a.ctx, visible); err != nil {
		a.coverOperations.ObserveError(err)
		if errors.Is(err, storage.ErrDBStopped) {
			return databaseStoppedError()
		}
		return displaySettingsSaveError()
	}
	return nil
}

// Separate reads keep an unknown mode from breaking the existing form preference.
func (a *App) LoadWorkListMode() (string, error) {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return "", err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.display == nil {
		return "", workListModeReadError()
	}
	mode, err := a.display.LoadWorkListMode(a.ctx)
	if err != nil {
		a.coverOperations.ObserveError(err)
		if errors.Is(err, storage.ErrDBStopped) {
			return "", databaseStoppedError()
		}
		return "", workListModeReadError()
	}
	return string(mode), nil
}

func workListModeReadError() error {
	return &APIError{Code: "settings_read_failed", Message: "一覧の表示形式を読み込めませんでした。メモなしカードで続行します。保存先を確認し、必要に応じてアプリを再起動してください。"}
}

func (a *App) SetWorkListMode(mode string) error {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.display == nil {
		return displaySettingsSaveError()
	}
	if err := a.display.SetWorkListMode(a.ctx, settings.WorkListMode(mode)); err != nil {
		a.coverOperations.ObserveError(err)
		if errors.Is(err, storage.ErrDBStopped) {
			return databaseStoppedError()
		}
		if errors.Is(err, settings.ErrWorkListMode) {
			return &APIError{Code: "invalid_input", Message: "一覧の表示形式を選択し直してください。"}
		}
		return displaySettingsSaveError()
	}
	return nil
}

func (a *App) LoadWorkSort() (string, error) {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return "", err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.display == nil {
		return "", workSortReadError()
	}
	order, err := a.display.LoadWorkSort(a.ctx)
	if err != nil {
		a.coverOperations.ObserveError(err)
		if errors.Is(err, storage.ErrDBStopped) {
			return "", databaseStoppedError()
		}
		return "", workSortReadError()
	}
	return string(order), nil
}

func workSortReadError() error {
	return &APIError{Code: "settings_read_failed", Message: "一覧の並び順を読み込めませんでした。登録の古い順で続行します。保存先を確認し、必要に応じてアプリを再起動してください。"}
}

func (a *App) SetWorkSort(order string) error {
	finish, err := a.beginNormalOperation()
	if err != nil {
		return err
	}
	defer finish()
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.display == nil {
		return displaySettingsSaveError()
	}
	if err := a.display.SetWorkSort(a.ctx, settings.WorkSort(order)); err != nil {
		a.coverOperations.ObserveError(err)
		if errors.Is(err, storage.ErrDBStopped) {
			return databaseStoppedError()
		}
		if errors.Is(err, settings.ErrWorkSort) {
			return &APIError{Code: "invalid_input", Message: "一覧の並び順を選択し直してください。"}
		}
		return displaySettingsSaveError()
	}
	return nil
}
