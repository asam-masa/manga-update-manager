package platform

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/sys/windows"
)

var errRestoreDatabaseJournal = errors.New("restored database cannot be verified without journal recovery")

// checkCompletedRestoreDatabaseStandalone borrows the verified database and
// its parent under the storage lock. The SQL owner must run the check before
// and after reading. One check cannot exclude concurrent external changes.
func checkCompletedRestoreDatabaseStandalone(ctx context.Context, parent windows.Handle, database *HeldCompletedRestoreDatabase) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	reader, _ := database.ReaderAt()
	var header [100]byte
	n, err := reader.ReadAt(header[:], 0)
	if err != nil || n != len(header) || string(header[:16]) != "SQLite format 3\x00" ||
		header[18] != 1 || header[19] != 1 {
		return errors.Join(errRestoreDatabaseJournal, err, ctx.Err())
	}
	return checkRestoreDatabaseSidecars(ctx, parent)
}

func checkRestoreDatabaseSidecars(ctx context.Context, parent windows.Handle) error {
	names := [...]string{"manga.sqlite-wal", "manga.sqlite-shm", "manga.sqlite-journal"}
	var found string
	err := walkRestoreRecordDirectory(ctx, parent, func(entry restoreRecordDirectoryEntry) {
		for _, name := range names {
			if strings.EqualFold(entry.Name, name) {
				found = entry.Name
				return
			}
		}
	})
	if err != nil {
		return errors.Join(errRestoreDatabaseJournal, err)
	}
	if found != "" {
		return fmt.Errorf("%s: %w", found, errRestoreDatabaseJournal)
	}
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return err
		}
		handle, missing, err := openHeldDirectoryChild(parent, name, false)
		if err != nil {
			return fmt.Errorf("check %s: %w", name, errors.Join(errRestoreDatabaseJournal, err))
		}
		if !missing {
			return fmt.Errorf("check %s: %w", name, errors.Join(errRestoreDatabaseJournal, closeRestorePlacementChild(handle)))
		}
	}
	return ctx.Err()
}
