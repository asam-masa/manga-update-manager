package main

import "github.com/asam-masa/manga-update-manager/internal/application"

type CoverProgressDTO struct {
	OperationID         string `json:"operationID"`
	WorkID              int64  `json:"workID"`
	Kind                string `json:"kind"`
	Stage               string `json:"stage"`
	Timed               bool   `json:"timed"`
	ElapsedMilliseconds int64  `json:"elapsedMilliseconds"`
}

// LoadCoverProgress copies observations only. Absence is not a completion result.
// It intentionally does not acquire App.mu or consult a DB/image operation.
func (a *App) LoadCoverProgress() []CoverProgressDTO {
	observations := a.coverProgress.Snapshot()
	result := make([]CoverProgressDTO, len(observations))
	for i, observation := range observations {
		result[i] = CoverProgressDTO(observation)
	}
	return result
}

func validCoverOperationID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (a *App) RemoveWorkCoverWithOperation(workID int64, operationID string) (RemoveWorkCoverResult, error) {
	end, err := a.beginCoverOperation()
	if err != nil {
		return RemoveWorkCoverResult{}, err
	}
	defer end()
	if !validCoverOperationID(operationID) {
		return RemoveWorkCoverResult{}, invalidCoverOperationID()
	}
	progress, finish, ok := a.coverProgress.Begin(operationID, workID, "remove")
	if !ok {
		return RemoveWorkCoverResult{}, coverAPIError(application.ErrCoverBusy)
	}
	defer finish()
	return a.removeWorkCover(workID, progress)
}
