package restore

import (
	"errors"
	"maps"
	"strings"
	"testing"
)

func TestLocateIncompleteRestoreNewImages(t *testing.T) {
	present := func(digit string, kind PlacementKind) PlacementObservation {
		return PlacementObservation{State: Present, Kind: kind, Identity: FileIdentity{
			VolumeSerial: strings.Repeat("1", 16), FileID: strings.Repeat(digit, 32),
		}}
	}
	absent := PlacementObservation{State: Absent}
	oldDB, oldCovers, liveCovers := present("2", PlacementFile), present("3", PlacementDirectory), present("4", PlacementDirectory)
	first, second := present("5", PlacementFile), present("6", PlacementFile)
	plan := Plan{
		OldDatabase: oldDB.Identity, OldCovers: &oldCovers.Identity,
		NewDatabase: StagedFile{Identity: present("7", PlacementFile).Identity},
		NewImages: []StagedImage{
			{ImageID: "image1", StagedFile: StagedFile{StagedID: "stage1", Identity: first.Identity}},
			{ImageID: "image2", StagedFile: StagedFile{StagedID: "stage2", Identity: second.Identity}},
		},
	}
	originals := IncompletePlacement{oldDB, absent, liveCovers, oldCovers}
	images := IncompleteImagePlacement{
		LiveImages:   map[string]PlacementObservation{"image1": first, "image2": absent},
		StagedImages: map[string]PlacementObservation{"stage1": absent, "stage2": second},
	}
	cause := errors.New("synthetic image observation failure")
	for _, tc := range []struct {
		name   string
		change func(*Plan, *IncompletePlacement, *IncompleteImagePlacement)
		want   map[string]NewImageLocation
		cause  error
	}{
		{name: "partial placement", want: map[string]NewImageLocation{"image1": NewImageLive, "image2": NewImageStaged}},
		{name: "original covers still live", change: func(_ *Plan, old *IncompletePlacement, images *IncompleteImagePlacement) {
			old.LiveCovers, old.RetiredCovers = oldCovers, absent
			images.LiveImages, images.StagedImages["stage1"] = nil, first
		}, want: map[string]NewImageLocation{"image1": NewImageStaged, "image2": NewImageStaged}},
		{name: "no live covers", change: func(_ *Plan, old *IncompletePlacement, images *IncompleteImagePlacement) {
			old.LiveCovers = absent
			images.LiveImages, images.StagedImages["stage1"] = nil, first
		}, want: map[string]NewImageLocation{"image1": NewImageStaged, "image2": NewImageStaged}},
		{name: "zero images with confirmed observations", change: func(plan *Plan, _ *IncompletePlacement, images *IncompleteImagePlacement) {
			plan.NewImages = nil
			*images = IncompleteImagePlacement{map[string]PlacementObservation{}, map[string]PlacementObservation{}}
		}, want: map[string]NewImageLocation{}},
		{name: "zero images with unknown live contents", change: func(plan *Plan, _ *IncompletePlacement, images *IncompleteImagePlacement) {
			plan.NewImages = nil
			*images = IncompleteImagePlacement{StagedImages: map[string]PlacementObservation{}}
		}},
		{name: "unexpected live observation under original covers", change: func(_ *Plan, old *IncompletePlacement, _ *IncompleteImagePlacement) {
			old.LiveCovers, old.RetiredCovers = oldCovers, absent
		}},
		{name: "extra staged entry with missing expected entry", change: func(_ *Plan, _ *IncompletePlacement, images *IncompleteImagePlacement) {
			delete(images.StagedImages, "stage2")
			images.StagedImages["unrelated"] = second
		}},
		{name: "extra live entry", change: func(_ *Plan, _ *IncompletePlacement, images *IncompleteImagePlacement) {
			images.LiveImages["unrelated"] = first
		}},
		{name: "both missing", change: func(_ *Plan, _ *IncompletePlacement, images *IncompleteImagePlacement) {
			images.StagedImages["stage2"] = absent
		}},
		{name: "both present", change: func(_ *Plan, _ *IncompletePlacement, images *IncompleteImagePlacement) {
			images.LiveImages["image2"] = second
		}},
		{name: "wrong identity", change: func(_ *Plan, _ *IncompletePlacement, images *IncompleteImagePlacement) {
			images.StagedImages["stage2"] = first
		}},
		{name: "wrong kind", change: func(_ *Plan, _ *IncompletePlacement, images *IncompleteImagePlacement) {
			images.StagedImages["stage2"] = present("6", PlacementDirectory)
		}},
		{name: "unknown live observation", change: func(_ *Plan, _ *IncompletePlacement, images *IncompleteImagePlacement) {
			images.LiveImages["image2"] = PlacementObservation{State: Absent, Err: cause}
		}, cause: cause},
		{name: "original covers not located", change: func(_ *Plan, old *IncompletePlacement, _ *IncompleteImagePlacement) {
			old.RetiredCovers = absent
		}},
		{name: "live directory identity conflicts with image file", change: func(_ *Plan, old *IncompletePlacement, _ *IncompleteImagePlacement) {
			old.LiveCovers.Identity = second.Identity
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, originals := plan, originals
			images := IncompleteImagePlacement{maps.Clone(images.LiveImages), maps.Clone(images.StagedImages)}
			if tc.change != nil {
				tc.change(&plan, &originals, &images)
			}
			got, err := LocateIncompleteRestoreNewImages(IncompleteCandidate, &plan, originals, images)
			if tc.want == nil {
				if got != nil || !errors.Is(err, ErrIncompletePlacement) || tc.cause != nil && !errors.Is(err, tc.cause) {
					t.Fatalf("expected no partial result, got=%v err=%v", got, err)
				}
			} else if got == nil || !maps.Equal(got, tc.want) || err != nil {
				t.Fatalf("got=%v err=%v want=%v", got, err, tc.want)
			}
		})
	}
}
