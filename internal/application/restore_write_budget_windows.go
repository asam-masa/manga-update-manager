package application

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"math"
)

// This limits the prepared DB and its growth during cover identity updates.
const restoreDatabaseWriteLimit int64 = 64 << 20

var errRestoreWritePageGeometry = errors.New("prepared database page geometry does not match the held file")

func (s *restoreSQLSession) checkWritePageBudget(ctx context.Context, r *restoreSQLResult, limit int64) {
	var pageSize, pageCount int64
	const query = `SELECT page_size,page_count FROM pragma_page_size('main'),pragma_page_count('main')`
	s.compareRows(ctx, r, query, nil, 1, 2, errRestoreWritePageGeometry, func(_ int, row []driver.Value) bool {
		var sizeOK, countOK bool
		pageSize, sizeOK = row[0].(int64)
		pageCount, countOK = row[1].(int64)
		return sizeOK && countOK
	})
	if r.OperationErr != nil || r.ReleaseErr != nil || s.failure() != nil || ctx.Err() != nil {
		return
	}
	reader, ok := s.fs.reader.(restorePreparedReader)
	if !ok {
		r.OperationErr = errRestoreWritePageGeometry
		return
	}
	size, err := reader.file.Size()
	if err != nil {
		r.OperationErr = fmt.Errorf("observe held restore database size: %w", err)
		return
	}
	if size != s.fs.size {
		r.OperationErr = errRestoreWritePageGeometry
		return
	}
	r.OperationErr = validateRestoreWritePageBudget(pageSize, pageCount, size, limit)
}

func validateRestoreWritePageBudget(pageSize, pageCount, size, limit int64) error {
	if pageSize < 512 || pageSize > 65536 || pageSize&(pageSize-1) != 0 ||
		pageCount <= 0 || pageCount > math.MaxInt64/pageSize || pageSize*pageCount != size {
		return errRestoreWritePageGeometry
	}
	if size > limit {
		return errRestoreWriteVFSBounds
	}
	return nil
}
