package restore

import (
	"errors"
	"testing"
)

func TestCheckCompletedPlacement(t *testing.T) {
	readErr := errors.New("synthetic placement acquisition failure")
	for _, tc := range []struct {
		name   string
		change func(*Plan, *CompletedPlacement)
		want   error
	}{
		{name: "matches"},
		{name: "old covers originally absent", change: func(plan *Plan, p *CompletedPlacement) {
			plan.OldCovers = nil
			p.RetiredCovers = PlacementObservation{State: Absent}
		}},
		{name: "no images", change: func(plan *Plan, p *CompletedPlacement) {
			plan.NewImages = nil
			p.LiveImages, p.StagedImages = nil, nil
		}},
		{name: "same name different file", change: func(_ *Plan, p *CompletedPlacement) {
			observation := p.LiveImages["image"]
			observation.Identity.FileID = "different"
			p.LiveImages["image"] = observation
		}, want: ErrCompletedPlacement},
		{name: "retired covers wrong kind", change: func(_ *Plan, p *CompletedPlacement) {
			p.RetiredCovers.Kind = PlacementFile
		}, want: ErrCompletedPlacement},
		{name: "unexpected retired covers", change: func(plan *Plan, _ *CompletedPlacement) {
			plan.OldCovers = nil
		}, want: ErrCompletedPlacement},
		{name: "staged database remains", change: func(_ *Plan, p *CompletedPlacement) {
			p.StagedDatabase = p.LiveDatabase
		}, want: ErrCompletedPlacement},
		{name: "staged image remains", change: func(_ *Plan, p *CompletedPlacement) {
			p.StagedImages["staged"] = p.LiveImages["image"]
		}, want: ErrCompletedPlacement},
		{name: "missing image observation", change: func(_ *Plan, p *CompletedPlacement) {
			delete(p.LiveImages, "image")
		}, want: ErrCompletedPlacement},
		{name: "wrong staged key", change: func(_ *Plan, p *CompletedPlacement) {
			p.StagedImages = map[string]PlacementObservation{"image": {State: Absent}}
		}, want: ErrCompletedPlacement},
		{name: "extra live entry", change: func(_ *Plan, p *CompletedPlacement) {
			p.LiveImages["extra"] = p.LiveImages["image"]
		}, want: ErrCompletedPlacement},
		{name: "unknown absence", change: func(_ *Plan, p *CompletedPlacement) {
			p.StagedDatabase = PlacementObservation{}
		}, want: ErrCompletedPlacement},
		{name: "absence contradicts identity", change: func(_ *Plan, p *CompletedPlacement) {
			p.StagedDatabase.Identity = p.LiveDatabase.Identity
		}, want: ErrCompletedPlacement},
		{name: "observation with error", change: func(_ *Plan, p *CompletedPlacement) {
			p.RetiredDatabase.Err = readErr
		}, want: readErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			identity := func(id string) FileIdentity { return FileIdentity{VolumeSerial: "volume", FileID: id} }
			covers := identity("old-covers")
			plan := &Plan{
				OldDatabase: identity("old-db"),
				OldCovers:   &covers,
				NewDatabase: StagedFile{StagedID: "new-db-staged", Identity: identity("new-db")},
				NewImages:   []StagedImage{{ImageID: "image", StagedFile: StagedFile{StagedID: "staged", Identity: identity("new-image")}}},
			}
			placement := CompletedPlacement{
				LiveDatabase:    PlacementObservation{State: Present, Kind: PlacementFile, Identity: plan.NewDatabase.Identity},
				StagedDatabase:  PlacementObservation{State: Absent},
				RetiredDatabase: PlacementObservation{State: Present, Kind: PlacementFile, Identity: plan.OldDatabase},
				RetiredCovers:   PlacementObservation{State: Present, Kind: PlacementDirectory, Identity: covers},
				LiveImages:      map[string]PlacementObservation{"image": {State: Present, Kind: PlacementFile, Identity: plan.NewImages[0].Identity}},
				StagedImages:    map[string]PlacementObservation{"staged": {State: Absent}},
			}
			if tc.change != nil {
				tc.change(plan, &placement)
			}
			err := CheckCompletedPlacement(CompleteCandidate, plan, placement)
			if !errors.Is(err, tc.want) || tc.want != nil && !errors.Is(err, ErrCompletedPlacement) {
				t.Fatalf("placement check error=%v, want %v", err, tc.want)
			}
		})
	}
}

func TestCheckCompletedPlacementRequiresCompletedRecordPair(t *testing.T) {
	for _, decision := range []Decision{Stop, NoRecords, IncompleteCandidate} {
		if err := CheckCompletedPlacement(decision, &Plan{}, CompletedPlacement{}); !errors.Is(err, ErrCompletedPlacement) {
			t.Fatalf("decision=%v err=%v", decision, err)
		}
	}
	if err := CheckCompletedPlacement(CompleteCandidate, nil, CompletedPlacement{}); !errors.Is(err, ErrCompletedPlacement) {
		t.Fatalf("missing plan: %v", err)
	}
}
