package platform

import (
	"context"
	"errors"

	"github.com/asam-masa/manga-update-manager/internal/restore"
	"golang.org/x/sys/windows"
)

var errRestorePlanOriginals = errors.New("restore plan originals could not be confirmed")

type restorePlanOriginals struct {
	database restore.FileIdentity
	covers   *restore.FileIdentity
}

// observeRestorePlanOriginals borrows the verified storage handle and its
// enumeration cursor under the storage lock. The observations do not grant
// permission to move either object.
func observeRestorePlanOriginals(ctx context.Context, storage windows.Handle) (restorePlanOriginals, error) {
	return observeRestorePlanOriginalsWith(ctx, storage, observeRestorePlacement)
}

func observeRestorePlanOriginalsWith(ctx context.Context, storage windows.Handle,
	observe func(context.Context, windows.Handle, string, restore.PlacementKind) restore.PlacementObservation) (restorePlanOriginals, error) {
	type observations struct {
		database, covers restore.PlacementObservation
	}
	var first observations
	for pass := range 2 {
		if err := ctx.Err(); err != nil {
			return restorePlanOriginals{}, err
		}
		database := observe(ctx, storage, "manga.sqlite", restore.PlacementFile)
		if database.Err != nil || database.State != restore.Present || database.Kind != restore.PlacementFile {
			return restorePlanOriginals{}, errors.Join(errRestorePlanOriginals, database.Err, ctx.Err())
		}
		covers := observe(ctx, storage, "covers", restore.PlacementDirectory)
		if covers.Err != nil || (covers.State != restore.Absent && (covers.State != restore.Present || covers.Kind != restore.PlacementDirectory)) {
			return restorePlanOriginals{}, errors.Join(errRestorePlanOriginals, covers.Err, ctx.Err())
		}
		current := observations{database, covers}
		if pass == 0 {
			first = current
		} else if current != first {
			return restorePlanOriginals{}, errors.Join(errRestorePlanOriginals, ctx.Err())
		}
	}
	if err := ctx.Err(); err != nil {
		return restorePlanOriginals{}, err
	}
	result := restorePlanOriginals{database: first.database.Identity}
	if first.covers.State == restore.Present {
		result.covers = &first.covers.Identity
	}
	return result, nil
}
