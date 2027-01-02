package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

type appSaveProbe struct {
	*platform.BackupTemp
	a                           *App
	t                           *testing.T
	mode                        string
	cause                       error
	cancel                      context.CancelFunc
	dbCleaned                   *bool
	posted                      bool
	publishes, discards, closes int
}

func (p *appSaveProbe) Write(b []byte) (int, error) {
	assertBackupImagesPaused(p.t, p.a)
	if p.mode == "write" || p.mode == "discard-refused" || p.mode == "discard-check" {
		return 0, p.cause
	}
	return p.BackupTemp.Write(b)
}

func (p *appSaveProbe) Sync() error {
	assertBackupImagesPaused(p.t, p.a)
	if p.mode == "sync" || (p.mode == "post-sync" && p.posted) {
		return p.cause
	}
	if p.mode == "cancel" {
		p.cancel()
	}
	if p.mode == "stop" {
		p.a.coverOperations.Stop()
	}
	return p.BackupTemp.Sync()
}

func (p *appSaveProbe) PublishNoReplace(ctx context.Context) (platform.BackupPublication, error) {
	assertBackupImagesPaused(p.t, p.a)
	if !*p.dbCleaned {
		p.t.Fatal("published before DB cleanup")
	}
	p.publishes++
	p.posted = true
	if p.mode == "unknown" {
		return platform.BackupPublication{State: platform.BackupPublishUnknown, TemporaryPath: p.Path()}, p.cause
	}
	r, err := p.BackupTemp.PublishNoReplace(ctx)
	if p.mode == "publish-cancel" {
		p.cancel()
	}
	return r, err
}

func (p *appSaveProbe) Close() error {
	assertBackupImagesPaused(p.t, p.a)
	p.closes++
	err := p.BackupTemp.Close()
	if p.mode == "close" {
		return errors.Join(err, platform.ErrBackupTempRelease, p.cause)
	}
	if p.mode == "parent-release" {
		return errors.Join(err, platform.ErrBackupDirectoryRelease, p.cause)
	}
	return err
}

func (p *appSaveProbe) Discard() (platform.BackupDiscardResult, error) {
	assertBackupImagesPaused(p.t, p.a)
	if !*p.dbCleaned {
		p.t.Fatal("discard before DB cleanup")
	}
	p.discards++
	if p.mode == "discard-refused" {
		return platform.BackupDiscardResult{TemporaryPath: p.Path()}, p.cause
	}
	r, err := p.BackupTemp.Discard()
	if p.mode == "discard-check" {
		r.Absent = false
		err = errors.Join(err, p.cause)
	}
	return r, err
}

func TestAppSaveBackupArchive(t *testing.T) {
	a, _ := backupArchiveApp(t)
	final := filepath.Join(backupAppRoot(t), "保存.zip")
	r, err := a.saveBackupArchive(context.Background(), final, time.Now(), "synthetic-save")
	if err != nil || r.Save.Publication.State != platform.BackupPublishConfirmed || !r.OutputReleaseConfirmed {
		t.Fatal(r, err)
	}
	f, err := os.Open(final)
	if err != nil {
		t.Fatal(err)
	}
	info, statErr := f.Stat()
	if statErr != nil {
		_ = f.Close()
		t.Fatal(statErr)
	}
	m, validationErr := backup.ValidateArchive(f, info.Size())
	closeErr := f.Close()
	if validationErr != nil || closeErr != nil || len(m.Images) != 1 || m.AppVersion != "synthetic-save" {
		t.Fatal(m, validationErr, closeErr)
	}
}

func TestAppBackupSaveOutcomesAndReservation(t *testing.T) {
	for _, mode := range []string{"success", "collision", "write", "sync", "db-cleanup", "db-unconfirmed", "db-create", "stop", "cancel", "late-cancel", "publish-cancel", "unknown", "post-sync", "close", "parent-release", "discard-refused", "discard-check", "create", "create-release"} {
		t.Run(mode, func(t *testing.T) {
			a, _ := backupArchiveApp(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cause := errors.New("synthetic save failure")
			final := filepath.Join(backupAppRoot(t), "backup.zip")
			if mode == "collision" {
				if err := os.WriteFile(final, []byte("keep"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			dbCleaned := false
			createWork := func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
				if mode == "db-create" {
					return nil, cause // Unknown acquisition result must keep admission stopped.
				}
				w, err := platform.CreateBackupDatabaseWork(ctx, root)
				if err != nil {
					return nil, err
				}
				return &delayedDatabaseWork{BackupDatabaseWork: w, cleanup: func() (platform.BackupDatabaseCleanupResult, error) {
					assertBackupImagesPaused(t, a)
					r, err := w.Cleanup()
					dbCleaned = true
					if mode == "db-cleanup" {
						err = errors.Join(err, cause)
					}
					if mode == "db-unconfirmed" {
						r.Transition.DataClosed = false
					}
					if mode == "late-cancel" {
						cancel()
					}
					return r, err
				}}, nil
			}
			var probe *appSaveProbe
			createOutput := func(ctx context.Context, target string) (backupSaveFile, error) {
				assertBackupImagesPaused(t, a)
				if mode == "db-create" {
					t.Fatal("output created after DB failure")
				}
				if mode == "create" {
					return (*platform.BackupTemp)(nil), cause
				}
				if mode == "create-release" {
					return nil, errors.Join(cause, platform.ErrBackupDirectoryRelease)
				}
				f, err := platform.CreateBackupTemp(ctx, target)
				if err != nil {
					return nil, err
				}
				probe = &appSaveProbe{BackupTemp: f, a: a, t: t, mode: mode, cause: cause, cancel: cancel, dbCleaned: &dbCleaned}
				return probe, nil
			}
			r, err := a.runBackupSave(ctx, final, time.Now(), "synthetic", createWork, createOutput)
			confirmed := mode == "success" || mode == "post-sync" || mode == "close" || mode == "parent-release" || mode == "publish-cancel"
			state := platform.BackupPublishNotAttempted
			if confirmed {
				state = platform.BackupPublishConfirmed
			}
			if mode == "collision" {
				state = platform.BackupPublishCollision
			}
			if mode == "unknown" {
				state = platform.BackupPublishUnknown
			}
			if r.Save.Publication.State != state {
				t.Fatal("wrong publication", r, err)
			}
			if mode == "success" {
				if err != nil || len(r.Manifest) == 0 {
					t.Fatal(r, err)
				}
			} else if err == nil || r.Manifest != nil || r.Covers.Images != nil || r.Covers.OmittedImages != nil {
				t.Fatal("failure or partial result lost", r, err)
			}
			if mode != "success" && mode != "collision" && mode != "cancel" && mode != "late-cancel" && mode != "publish-cancel" && mode != "db-unconfirmed" && mode != "stop" && !errors.Is(err, cause) {
				t.Fatal("cause lost", err)
			}
			if (mode == "cancel" || mode == "late-cancel" || mode == "publish-cancel") && !errors.Is(err, context.Canceled) {
				t.Fatal("cancel lost", err)
			}
			if (mode == "create" || mode == "create-release") && !errors.Is(r.OutputCreationError, cause) {
				t.Fatal("creation observation lost", r)
			}
			if confirmed {
				if _, e := os.Stat(final); e != nil || r.Save.Cleanup != nil {
					t.Fatal("confirmed file discarded", r, e)
				}
			} else if mode == "collision" {
				if b, e := os.ReadFile(final); e != nil || string(b) != "keep" {
					t.Fatal("collision modified", e)
				}
			} else if _, e := os.Stat(final); !os.IsNotExist(e) {
				t.Fatal("unexpected publication", e)
			}
			if probe != nil {
				wantPublish, wantDiscard, wantClose := 0, 1, 0
				if confirmed || mode == "collision" || mode == "unknown" {
					wantPublish = 1
				}
				if confirmed || mode == "unknown" {
					wantDiscard, wantClose = 0, 1
				}
				if mode == "discard-refused" {
					wantClose = 1
				}
				if probe.publishes != wantPublish || probe.discards != wantDiscard || probe.closes != wantClose {
					t.Fatal("repeated or missing lifecycle", probe.publishes, probe.discards, probe.closes)
				}
				if _, e := os.Stat(probe.Path()); (mode == "unknown" || mode == "discard-refused") != (e == nil) {
					t.Fatal("wrong preservation", mode, e)
				}
			}
			end, admissionErr := a.operationGate.BeginNormal()
			stopped := mode == "db-unconfirmed" || mode == "db-create" || mode == "stop" || mode == "close" || mode == "parent-release" || mode == "create-release"
			if stopped {
				if end != nil || !errors.Is(admissionErr, application.ErrOperationsStopped) || r.FinishError == nil {
					t.Fatal("unsafe resume", r, admissionErr)
				}
			} else {
				if admissionErr != nil {
					t.Fatal("confirmed release did not resume", admissionErr)
				}
				end()
			}
			if r.OutputReleaseConfirmed == (mode == "close" || mode == "parent-release" || mode == "create-release") {
				t.Fatal("wrong output release", r, err)
			}
		})
	}
}

func TestAppBackupStageNotifications(t *testing.T) {
	for _, mode := range []string{"success", "create-work", "write", "cancel", "db-cleanup", "post-sync", "unknown", "delay-cancel"} {
		t.Run(mode, func(t *testing.T) {
			a, root := backupArchiveApp(t)
			var owner backupRunState // Synthetic owner; App worker wiring is #547.
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			cleanupEntered := make(chan struct{})
			release, finish := holdBackupRun(t)
			cause := errors.New("synthetic stage failure")
			dbCleaned := false
			createWork := func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
				if mode == "create-work" {
					return nil, cause
				}
				w, err := platform.CreateBackupDatabaseWork(ctx, root)
				if err != nil {
					return nil, err
				}
				return &delayedDatabaseWork{BackupDatabaseWork: w, cleanup: func() (platform.BackupDatabaseCleanupResult, error) {
					if mode == "delay-cancel" {
						close(cleanupEntered)
						<-release
					}
					r, err := w.Cleanup()
					dbCleaned = true
					if mode == "db-cleanup" {
						err = errors.Join(err, cause)
					}
					return r, err
				}}, nil
			}
			createOutput := func(ctx context.Context, target string) (backupSaveFile, error) {
				f, err := platform.CreateBackupTemp(ctx, target)
				if err != nil {
					return nil, err
				}
				return &appSaveProbe{BackupTemp: f, a: a, t: t, mode: mode, cause: cause, cancel: cancel, dbCleaned: &dbCleaned}, nil
			}
			var stages []backupStage // Only the synchronous worker writes this.
			run, err := owner.start(parent, "synthetic.zip", func(ctx context.Context, id application.BackupExecutionID) (backupSaveRunResult, error) {
				return a.runBackupSaveObserved(ctx, filepath.Join(root, "stages.zip"), time.Now(), "synthetic", createWork, createOutput, storage.DatabaseCopyCoverWorks,
					func(stage application.BackupStage) {
						if !owner.reportStage(id, stage) {
							t.Error("live notification rejected", stage)
						}
						// Reading progress here must not reenter a held owner lock.
						view := owner.snapshot()
						if view.execution.ID != id || view.progress.Stage != stage || view.result != nil {
							t.Error("notification not tied to execution", view)
						}
						stages = append(stages, stage)
					})
			})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "delay-cancel" {
				waitBackupRun(t, cleanupEntered)
				if owner.cancel(run.id) != application.BackupCancelAccepted {
					t.Fatal("cancel not accepted during DB cleanup")
				}
				if got := owner.snapshot(); got.progress.Stage != backupStageCleanup || got.result != nil || got.execution.CanCancel {
					t.Fatal("delayed cleanup became completion", got)
				}
				finish()
			}
			waitBackupRun(t, run.done)
			want := []backupStage{backupStageWaiting, backupStagePreparing}
			if mode != "create-work" {
				want = append(want, backupStageDatabase, backupStageDatabaseCheck, backupStageImages, backupStageMetadata, backupStageZIP)
				if mode != "write" && mode != "cancel" {
					want = append(want, backupStageDatabaseCheck)
				}
				want = append(want, backupStageCleanup)
				if mode == "success" || mode == "post-sync" || mode == "unknown" {
					want = append(want, backupStagePublishing)
				}
				want = append(want, backupStageCleanup)
			}
			view := owner.snapshot()
			if !reflect.DeepEqual(stages, want) || view.result == nil || view.progress.Stage != want[len(want)-1] {
				t.Fatal("stage order changed or unentered stage reported", stages, want, view)
			}
			if mode == "success" {
				if view.result.err != nil || view.result.save.Save.Publication.State != platform.BackupPublishConfirmed {
					t.Fatal(view.result)
				}
			} else if view.result.err == nil {
				t.Fatal("notification erased failure")
			}
			if (mode == "cancel" || mode == "delay-cancel") && !errors.Is(view.result.err, context.Canceled) {
				t.Fatal("cancellation lost", view.result.err)
			}
		})
	}
}

func TestAppBackupOmissionOutcomes(t *testing.T) {
	for _, mode := range []string{"success", "detail", "limit", "unexpected", "sql-release", "cancel", "cancel-cause", "deadline", "stop", "db-stop", "post-sync", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			a, root := backupArchiveApp(t)
			works, err := a.store.ListWorks(context.Background())
			if err != nil || len(works) != 1 {
				t.Fatal(works, err)
			}
			// Only the synthetic fixture's managed image is removed.
			if err := os.Remove(filepath.Join(root, filepath.FromSlash(works[0].ThumbnailPath))); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cause := errors.New("synthetic detail or postprocessing failure")
			var copyPath string
			createWork := func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
				w, err := platform.CreateBackupDatabaseWork(ctx, root)
				if err == nil {
					copyPath = w.Path()
				}
				return w, err
			}
			loaded, outputCreated := false, false
			load := func(ctx context.Context, path string, ids []string) ([]storage.CopyCoverWork, error) {
				assertBackupImagesPaused(t, a)
				if path == "" || path != copyPath || len(ids) != 1 {
					t.Fatal("details not read from the owned copy", path, ids)
				}
				got, err := storage.DatabaseCopyCoverWorks(ctx, path, ids)
				if err != nil || len(got) != 1 || got[0].WorkID != works[0].ID || got[0].Title != works[0].Title {
					t.Fatal(got, err)
				}
				loaded = true
				switch mode {
				case "detail":
					err = errors.Join(storage.ErrDatabaseCopyCoverWorks, cause)
				case "limit":
					err = errors.Join(storage.ErrDatabaseCopyCoverWorks, storage.ErrCopyCoverWorkLimit)
				case "unexpected":
					err = cause
				case "sql-release":
					err = errors.Join(storage.ErrDatabaseCopyCoverWorks, storage.ErrDatabaseCopyRelease, cause)
				case "cancel":
					cancel()
				case "cancel-cause":
					err = errors.Join(storage.ErrDatabaseCopyCoverWorks, context.Canceled)
				case "deadline":
					err = errors.Join(storage.ErrDatabaseCopyCoverWorks, context.DeadlineExceeded)
				case "stop":
					a.coverOperations.Stop()
				case "db-stop":
					err = a.store.Close()
				}
				return got, err // Faults may return partial data: never retain it.
			}
			createOutput := func(ctx context.Context, target string) (backupSaveFile, error) {
				outputCreated = true
				f, err := platform.CreateBackupTemp(ctx, target)
				if err != nil {
					return nil, err
				}
				cleaned := true
				return &appSaveProbe{BackupTemp: f, a: a, t: t, mode: mode, cause: cause, cancel: cancel, dbCleaned: &cleaned}, nil
			}
			r, err := a.runBackupSaveObserved(ctx, filepath.Join(root, "result.zip"), time.Now(), "synthetic", createWork, createOutput, load, nil)
			canSave := mode == "success" || mode == "detail" || mode == "limit" || mode == "post-sync" || mode == "unknown"
			if !loaded || outputCreated != canSave || !r.Omissions.Known || len(r.Omissions.Images) != 1 || r.Omissions.Images[0].Reason != "missing" {
				t.Fatal("omission observation lost", r.Omissions, outputCreated, err)
			}
			available := mode == "success" || mode == "post-sync" || mode == "unknown"
			if available {
				if r.Omissions.WorkNamesState != application.BackupWorkNamesAvailable || len(r.Omissions.Works) != 1 || r.Omissions.DetailError != nil {
					t.Fatal(r.Omissions)
				}
			} else if r.Omissions.WorkNamesState != application.BackupWorkNamesUnavailable || r.Omissions.Works != nil || r.Omissions.DetailError == nil {
				t.Fatal("partial or unknown details became available", r.Omissions)
			}
			if mode == "success" || mode == "detail" || mode == "limit" {
				if err != nil || r.Save.Publication.State != platform.BackupPublishConfirmed {
					t.Fatal(r.Save, err)
				}
			} else if err == nil || r.Manifest != nil || r.Covers.OmittedImages != nil {
				t.Fatal("preparation artifacts survived failure", r, err)
			}
			if mode == "post-sync" && (r.Save.Publication.State != platform.BackupPublishConfirmed || !errors.Is(err, cause)) {
				t.Fatal("confirmed warning lost", r.Save, err)
			}
			if mode == "unknown" && r.Save.Publication.State != platform.BackupPublishUnknown {
				t.Fatal("unknown publication rewritten", r.Save, err)
			}
			if mode == "sql-release" && (!errors.Is(err, storage.ErrDatabaseCopyRelease) || !errors.Is(r.FinishError, errBackupReleaseUnverified)) {
				t.Fatal("SQL release mark lost", err, r.FinishError)
			}
			if (mode == "detail" && !errors.Is(r.Omissions.DetailError, cause)) || (mode == "limit" && !errors.Is(r.Omissions.DetailError, storage.ErrCopyCoverWorkLimit)) {
				t.Fatal("optional detail warning lost", r.Omissions)
			}
		})
	}
}

func TestAppBackupOmissionUnknownAndEmpty(t *testing.T) {
	a, root := backupArchiveApp(t)
	var before application.BackupOmissionObservation
	if before.Known || before.WorkNamesState != application.BackupWorkNamesUnobserved {
		t.Fatal(before)
	}
	r, err := a.saveBackupArchive(context.Background(), filepath.Join(root, "empty.zip"), time.Now(), "synthetic")
	if err != nil || !r.Omissions.Known || r.Omissions.Images == nil || len(r.Omissions.Images) != 0 || r.Omissions.WorkNamesState != application.BackupWorkNamesAvailable || len(r.Omissions.Works) != 0 {
		t.Fatal("known empty and unobserved confused", r.Omissions, err)
	}
}

// saveBackupArchive is internal; callers must provide an approved destination.
// Publication observations survive postprocessing/finish errors and cancellation.
func (a *App) saveBackupArchive(ctx context.Context, destination string, createdAt time.Time, appVersion string) (backupSaveRunResult, error) {
	return a.saveBackupArchiveWithProgress(ctx, destination, createdAt, appVersion, nil)
}

// report is bound to one run by the caller; no global current run is inferred.
// The synchronous entry owns admission; managed execution selects a borrowing
// runner through runBackupSaveWithDatabase and gates the actual publication.
func (a *App) saveBackupArchiveWithProgress(ctx context.Context, destination string, createdAt time.Time, appVersion string, report application.BackupProgress) (backupSaveRunResult, error) {
	return a.runBackupSaveObserved(ctx, destination, createdAt, appVersion,
		func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
			return platform.CreateBackupDatabaseWork(ctx, root)
		}, func(ctx context.Context, target string) (backupSaveFile, error) {
			return platform.CreateBackupTemp(ctx, target)
		}, storage.DatabaseCopyCoverWorks, report)
}

func (a *App) runBackupSave(ctx context.Context, destination string, createdAt time.Time, appVersion string,
	createWork func(context.Context, string) (application.BackupDatabaseWork, error),
	createOutput func(context.Context, string) (backupSaveFile, error),
) (result backupSaveRunResult, err error) {
	return a.runBackupSaveObserved(ctx, destination, createdAt, appVersion, createWork, createOutput, storage.DatabaseCopyCoverWorks, nil)
}

func (a *App) runBackupSaveObserved(ctx context.Context, destination string, createdAt time.Time, appVersion string,
	createWork func(context.Context, string) (application.BackupDatabaseWork, error),
	createOutput func(context.Context, string) (backupSaveFile, error),
	loadDetails func(context.Context, string, []string) ([]storage.CopyCoverWork, error),
	report application.BackupProgress,
) (result backupSaveRunResult, err error) {
	return a.runBackupSaveWithDatabase(ctx, destination, createdAt, appVersion, createWork, createOutput, loadDetails, report, a.runBackupDatabaseFinalized)
}
