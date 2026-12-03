package application

import (
	"errors"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func TestCheckRestoreCompletedCovers(t *testing.T) {
	id := strings.Repeat("1", 32)
	plan := &restore.Plan{NewImages: []restore.StagedImage{{
		ImageID: id,
		StagedFile: restore.StagedFile{Identity: restore.FileIdentity{
			VolumeSerial: "0000000000000002",
			FileID:       "03000000000000000000000000000000",
		}},
	}}}
	for _, name := range []string{"match", "omitted untouched", "missing", "duplicate", "old file ID", "wrong volume", "wrong path", "reserved", "missing info", "wrong decision"} {
		t.Run(name, func(t *testing.T) {
			records := []storage.ManagedCover{{
				ID: id, RelativePath: "covers/" + id + ".png", State: "ready",
				Info: &storage.ManagedCoverInfo{VolumeSerial: 2, FileID: [16]byte{3}},
			}}
			decision := restore.CompleteCandidate
			switch name {
			case "omitted untouched":
				extraID := strings.Repeat("4", 32)
				records = append(records, storage.ManagedCover{ID: extraID, RelativePath: "covers/" + extraID + ".png", State: "ready",
					Info: &storage.ManagedCoverInfo{VolumeSerial: 99, FileID: [16]byte{5}}})
			case "missing":
				records = nil
			case "duplicate":
				records = append(records, records[0])
			case "old file ID":
				records[0].Info.FileID[0] = 9
			case "wrong volume":
				records[0].Info.VolumeSerial = 9
			case "wrong path":
				records[0].RelativePath = id + ".png"
			case "reserved":
				records[0].State = "reserved"
			case "missing info":
				records[0].Info = nil
			case "wrong decision":
				decision = restore.IncompleteCandidate
			}
			err := CheckRestoreCompletedCovers(decision, plan, records)
			if name == "match" || name == "omitted untouched" {
				if err != nil {
					t.Fatal(err)
				}
			} else if !errors.Is(err, ErrRestoreCompletedCovers) {
				t.Fatalf("got %v", err)
			}
		})
	}
}
