package application

import (
	"errors"
	"slices"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

const backupDetailPageSize = 50

var (
	ErrBackupDetailRequest     = errors.New("invalid backup detail request")
	ErrBackupDetailImage       = errors.New("omitted backup image not found")
	ErrBackupDetailUnobserved  = errors.New("backup detail not observed")
	ErrBackupDetailUnavailable = errors.New("backup work name details unavailable")
)

type BackupPageInfo struct {
	ID                           BackupExecutionID
	Page, PageSize, Pages, Total int
}

type BackupImagePage struct {
	BackupPageInfo
	Items []backup.OmittedImage
}

type BackupWorkPage struct {
	BackupPageInfo
	ImageID string
	Items   []storage.CopyCoverWork
}

// Page validation precedes offset multiplication, including for huge integers.
// An observed empty list has one empty page, numbered 1.
func backupPage(id BackupExecutionID, page, total int) (BackupPageInfo, int, int, error) {
	pages := 1
	if total > 0 {
		pages = 1 + (total-1)/backupDetailPageSize
	}
	if page < 1 || page > pages {
		return BackupPageInfo{}, 0, 0, ErrBackupDetailRequest
	}
	first := (page - 1) * backupDetailPageSize
	last := first + min(backupDetailPageSize, total-first)
	return BackupPageInfo{ID: id, Page: page, PageSize: backupDetailPageSize, Pages: pages, Total: total}, first, last, nil
}

func (o BackupOmissionObservation) ImagePage(id BackupExecutionID, page int) (BackupImagePage, error) {
	images := o.Images
	info, first, last, err := backupPage(id, page, len(images))
	if err != nil {
		return BackupImagePage{}, err
	}
	return BackupImagePage{BackupPageInfo: info, Items: append([]backup.OmittedImage{}, images[first:last]...)}, nil
}

func (o BackupOmissionObservation) WorkPage(id BackupExecutionID, imageID string, page int) (BackupWorkPage, error) {
	if !slices.ContainsFunc(o.Images, func(image backup.OmittedImage) bool { return image.ID == imageID }) {
		return BackupWorkPage{}, ErrBackupDetailImage
	}
	if o.WorkNamesState == BackupWorkNamesUnobserved {
		return BackupWorkPage{}, ErrBackupDetailUnobserved
	}
	if o.WorkNamesState != BackupWorkNamesAvailable {
		return BackupWorkPage{}, ErrBackupDetailUnavailable
	}
	total := 0
	for _, work := range o.Works {
		if work.CoverID == imageID {
			total++
		}
	}
	info, first, last, err := backupPage(id, page, total)
	if err != nil {
		return BackupWorkPage{}, err
	}
	items := make([]storage.CopyCoverWork, 0, last-first)
	index := 0
	for _, work := range o.Works {
		if work.CoverID == imageID {
			if index >= first && index < last {
				items = append(items, work)
			}
			index++
		}
	}
	return BackupWorkPage{BackupPageInfo: info, ImageID: imageID, Items: items}, nil
}
