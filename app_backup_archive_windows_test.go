package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/manga"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func backupArchiveApp(t *testing.T) (*App, string) {
	t.Helper()
	root := backupAppRoot(t)
	var body bytes.Buffer
	if err := png.Encode(&body, image.NewNRGBA(image.Rect(0, 0, 3, 4))); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source.png")
	if err := os.WriteFile(source, body.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	a := NewApp()
	a.dataDirectory = func() (string, error) { return root, nil }
	a.chooseCover = func(context.Context) (string, error) { return source, nil }
	a.startup(context.Background())
	t.Cleanup(func() { a.shutdown(context.Background()) })
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/archive", Title: "合成ZIP作品"})
	if err != nil {
		t.Fatal(err)
	}
	if r, err := a.SelectWorkCover(w.ID); err != nil || r.Work == nil {
		t.Fatal(r, err)
	}
	a.dataDirectory = func() (string, error) { t.Error("resolver called again"); return "", errors.New("unexpected resolver") }
	return a, root
}

func TestAppWriteBackupArchive(t *testing.T) {
	a, _ := backupArchiveApp(t)
	var out bytes.Buffer
	r, err := a.writeBackupArchive(context.Background(), &out, time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC), "synthetic-app")
	if err != nil || !r.Database.Consumed || !r.Database.Cleanup.ReleaseConfirmed() {
		t.Fatal(r, err)
	}
	m, err := backup.ValidateArchive(bytes.NewReader(out.Bytes()), int64(out.Len()))
	if err != nil || len(m.Images) != 1 || len(m.Migrations) != 9 || m.AppVersion != "synthetic-app" {
		t.Fatal(m, err)
	}
	if _, err := os.Stat(r.Database.Cleanup.Directory.Path); !os.IsNotExist(err) {
		t.Fatal("work retained", err)
	}
	end, err := a.beginNormalOperation()
	if err != nil {
		t.Fatal(err)
	}
	end()
}

type appArchiveWriter func([]byte) (int, error)

func (w appArchiveWriter) Write(p []byte) (int, error) { return w(p) }

func TestAppBackupArchiveFailuresAndAdmission(t *testing.T) {
	for _, mode := range []string{"success", "load-error", "sql-release", "missing-image", "output-error", "output-release", "cancel", "late-cancel", "stop", "cleanup-warning", "cleanup-unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			a, root := backupArchiveApp(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cause := errors.New("synthetic ZIP stage failure")
			var copyPath string
			create := func(ctx context.Context, directory string) (application.BackupDatabaseWork, error) {
				w, err := platform.CreateBackupDatabaseWork(ctx, directory)
				if err != nil {
					return nil, err
				}
				copyPath = w.Path()
				return &delayedDatabaseWork{BackupDatabaseWork: w, cleanup: func() (platform.BackupDatabaseCleanupResult, error) {
					assertBackupImagesPaused(t, a)
					r, err := w.Cleanup()
					if mode == "late-cancel" {
						cancel()
					}
					if mode == "cleanup-unconfirmed" {
						r.Transition.DataClosed = false
					}
					if mode == "cleanup-warning" || mode == "cleanup-unconfirmed" {
						err = errors.Join(err, cause)
					}
					return r, err
				}}, nil
			}
			load := func(ctx context.Context, path string) ([]storage.ManagedCover, error) {
				assertBackupImagesPaused(t, a)
				if path != copyPath {
					t.Fatal("not the owned copy", path)
				}
				if mode == "load-error" {
					return nil, cause
				}
				if mode == "sql-release" {
					return nil, errors.Join(cause, storage.ErrDatabaseCopyRelease)
				}
				records, err := storage.DatabaseCopyCovers(ctx, path, backup.MaxImages)
				if err == nil && mode == "missing-image" {
					err = os.Remove(filepath.Join(root, filepath.FromSlash(records[0].RelativePath)))
				}
				if mode == "stop" {
					a.coverOperations.Stop()
				}
				return records, err
			}
			var out bytes.Buffer
			writer := appArchiveWriter(func(p []byte) (int, error) {
				assertBackupImagesPaused(t, a)
				if mode == "output-error" {
					return 0, cause
				}
				if mode == "output-release" {
					return 0, errors.Join(cause, platform.ErrCoverRelease)
				}
				if mode == "cancel" {
					cancel()
				}
				return out.Write(p)
			})
			r, err := a.runBackupArchive(ctx, writer, time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC), "synthetic", create, load)
			if mode == "success" {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := backup.ValidateArchive(bytes.NewReader(out.Bytes()), int64(out.Len())); err != nil {
					t.Fatal(err)
				}
			} else if err == nil || r.Manifest != nil || r.Covers.Images != nil || r.Covers.OmittedImages != nil {
				t.Fatal("partial result escaped", r, err)
			}
			if (mode == "load-error" || mode == "sql-release" || mode == "output-error" || mode == "output-release" || mode == "cleanup-warning" || mode == "cleanup-unconfirmed") && !errors.Is(err, cause) {
				t.Fatal("cause lost", err)
			}
			if (mode == "cancel" || mode == "late-cancel") && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation lost", err)
			}
			end, admissionErr := a.operationGate.BeginNormal()
			if mode == "sql-release" || mode == "output-release" || mode == "stop" || mode == "cleanup-unconfirmed" {
				if end != nil || !errors.Is(admissionErr, application.ErrOperationsStopped) || r.FinishError == nil {
					t.Fatal("unsafe resume", r, admissionErr)
				}
			} else {
				if admissionErr != nil || r.FinishError != nil {
					t.Fatal("confirmed release did not resume", r, admissionErr)
				}
				end()
			}
		})
	}
}

// writeBackupArchive borrows dst; no save target, Sync, Close or publication is
// performed. Any error (including cleanup/finish) invalidates all partial output.
func (a *App) writeBackupArchive(ctx context.Context, dst io.Writer, createdAt time.Time, appVersion string) (backupManifestRunResult, error) {
	return a.runBackupArchive(ctx, dst, createdAt, appVersion,
		func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
			return platform.CreateBackupDatabaseWork(ctx, root)
		}, func(ctx context.Context, copyPath string) ([]storage.ManagedCover, error) {
			return storage.DatabaseCopyCovers(ctx, copyPath, backup.MaxImages)
		})
}

func (a *App) runBackupArchive(ctx context.Context, dst io.Writer, createdAt time.Time, appVersion string,
	create func(context.Context, string) (application.BackupDatabaseWork, error),
	load func(context.Context, string) ([]storage.ManagedCover, error),
) (backupManifestRunResult, error) {
	return a.useBackupArchive(ctx, createdAt, appVersion, create, load,
		func(ctx context.Context, manifest []byte, reader io.ReaderAt, root string, records []storage.ManagedCover) error {
			return application.WriteBackupArchiveWithOperations(ctx, dst, manifest, reader, root, records, &a.coverOperations)
		}, nil)
}

// use is synchronous and runs before DB rechecks, cleanup and admission finish.
// It may prepare output, but must not publish or retain the borrowed DB reader.
func (a *App) useBackupArchive(ctx context.Context, createdAt time.Time, appVersion string,
	create func(context.Context, string) (application.BackupDatabaseWork, error),
	load func(context.Context, string) ([]storage.ManagedCover, error),
	use func(context.Context, []byte, io.ReaderAt, string, []storage.ManagedCover) error,
	finalize backupDatabaseFinalizer,
) (backupManifestRunResult, error) {
	return a.useBackupArchiveObserved(ctx, createdAt, appVersion, create, load, use, finalize, nil, nil, a.runBackupDatabaseFinalized)
}

type appPrepareProbe struct {
	*platform.BackupTemp
	a        *App
	t        *testing.T
	mode     string
	cause    error
	cancel   context.CancelFunc
	verified int
	synced   bool
	read     bool
}

func (p *appPrepareProbe) VerifyIdentity() error {
	assertBackupImagesPaused(p.t, p.a)
	p.verified++
	if p.mode == "identity" && p.verified == 2 {
		return p.cause
	}
	return p.BackupTemp.VerifyIdentity()
}

func (p *appPrepareProbe) Sync() error {
	assertBackupImagesPaused(p.t, p.a)
	p.synced = true
	if p.mode == "sync" {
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

func (p *appPrepareProbe) ReadAt(b []byte, offset int64) (int, error) {
	assertBackupImagesPaused(p.t, p.a)
	p.read = true
	if !p.synced {
		p.t.Fatal("read before Sync")
	}
	if p.mode == "read" {
		return 0, p.cause
	}
	return p.BackupTemp.ReadAt(b, offset)
}

func TestAppPrepareBackupArchiveOnHeldFile(t *testing.T) {
	a, _ := backupArchiveApp(t)
	final := filepath.Join(backupAppRoot(t), "保存.zip")
	f, err := platform.CreateBackupTemp(context.Background(), final)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = f.Discard(); _ = f.Close() })
	r, err := a.prepareBackupArchive(context.Background(), f, time.Now(), "synthetic")
	if err != nil || len(r.Manifest) == 0 || len(r.Covers.Images) != 1 || !r.Database.Consumed {
		t.Fatal(r, err)
	}
	if err := f.VerifyIdentity(); err != nil {
		t.Fatal("file ownership lost", err)
	}
	if _, err := os.Stat(final); !os.IsNotExist(err) {
		t.Fatal("published before final save", err)
	}
	if _, err := os.Stat(r.Database.Cleanup.Directory.Path); !os.IsNotExist(err) {
		t.Fatal("DB work retained", err)
	}
}

func TestAppBackupPrepareFailuresAndReservation(t *testing.T) {
	for _, mode := range []string{"success", "nonempty", "sync", "read", "identity", "cancel", "stop", "cleanup", "late-cancel"} {
		t.Run(mode, func(t *testing.T) {
			a, _ := backupArchiveApp(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			final := filepath.Join(backupAppRoot(t), "backup.zip")
			f, err := platform.CreateBackupTemp(ctx, final)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = f.Discard(); _ = f.Close() })
			cause := errors.New("synthetic retained-file failure")
			probe := &appPrepareProbe{BackupTemp: f, a: a, t: t, mode: mode, cause: cause, cancel: cancel}
			if mode == "nonempty" {
				if _, err := f.Write([]byte("keep")); err != nil {
					t.Fatal(err)
				}
			}
			create := func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
				w, err := platform.CreateBackupDatabaseWork(ctx, root)
				if err != nil {
					return nil, err
				}
				return &delayedDatabaseWork{BackupDatabaseWork: w, cleanup: func() (platform.BackupDatabaseCleanupResult, error) {
					assertBackupImagesPaused(t, a)
					r, err := w.Cleanup()
					if mode == "cleanup" {
						err = errors.Join(err, cause)
					}
					if mode == "late-cancel" {
						cancel()
					}
					return r, err
				}}, nil
			}
			r, err := a.runBackupPrepare(ctx, probe, time.Now(), "synthetic", create)
			if mode == "success" {
				if err != nil || len(r.Manifest) == 0 || probe.verified != 2 || !probe.read {
					t.Fatal(r, err, probe.verified, probe.read)
				}
			} else if err == nil || r.Manifest != nil || r.Covers.Images != nil || r.Covers.OmittedImages != nil {
				t.Fatal("partial preparation escaped", r, err)
			}
			if (mode == "sync" || mode == "read" || mode == "identity" || mode == "cleanup") && !errors.Is(err, cause) {
				t.Fatal("cause lost", err)
			}
			if (mode == "cancel" || mode == "late-cancel") && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation lost", err)
			}
			if mode == "nonempty" {
				var b [4]byte
				if _, e := f.ReadAt(b[:], 0); e != nil || string(b[:]) != "keep" || probe.synced {
					t.Fatal("existing content changed", b, e)
				}
			}
			if (mode == "sync" || mode == "cancel") && probe.read {
				t.Fatal("continued after Sync failure/cancellation")
			}
			if e := f.VerifyIdentity(); e != nil {
				t.Fatal("borrowed file closed", e)
			}
			if _, e := os.Stat(final); !os.IsNotExist(e) {
				t.Fatal("unexpected publication", e)
			}
			end, admissionErr := a.operationGate.BeginNormal()
			if mode == "stop" {
				if end != nil || !errors.Is(admissionErr, application.ErrOperationsStopped) {
					t.Fatal("unsafe resume", admissionErr)
				}
			} else {
				if admissionErr != nil {
					t.Fatal("confirmed release did not resume", admissionErr)
				}
				end()
			}
		})
	}
}

// The caller exclusively owns the held file, including later cleanup, Close and
// publication. Even successful preparation is not permission to publish after
// normal admission resumes; the final save coordinator must retain reservation.
type backupPrepareFile interface {
	io.Writer
	io.ReaderAt
	Sync() error
	Size() (int64, error)
	VerifyIdentity() error
}

func (a *App) prepareBackupArchive(ctx context.Context, file backupPrepareFile, createdAt time.Time, appVersion string) (backupManifestRunResult, error) {
	return a.runBackupPrepare(ctx, file, createdAt, appVersion,
		func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
			return platform.CreateBackupDatabaseWork(ctx, root)
		})
}

func (a *App) runBackupPrepare(ctx context.Context, file backupPrepareFile, createdAt time.Time, appVersion string,
	create func(context.Context, string) (application.BackupDatabaseWork, error),
) (backupManifestRunResult, error) {
	return a.useBackupArchive(ctx, createdAt, appVersion, create,
		func(ctx context.Context, copyPath string) ([]storage.ManagedCover, error) {
			return storage.DatabaseCopyCovers(ctx, copyPath, backup.MaxImages)
		}, func(ctx context.Context, manifest []byte, reader io.ReaderAt, root string, records []storage.ManagedCover) error {
			_, err := application.PrepareBackupArchiveOutput(ctx, file, func(dst io.Writer) error {
				return application.WriteBackupArchiveWithOperations(ctx, dst, manifest, reader, root, records, &a.coverOperations)
			})
			return err
		}, nil)
}

func TestAppBackupOmissionsSurviveLaterMetadataFailure(t *testing.T) {
	a, _ := backupArchiveApp(t)
	var observation application.BackupOmissionObservation
	r, err := a.useBackupArchiveObserved(context.Background(), time.Now(), "synthetic",
		func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
			return platform.CreateBackupDatabaseWork(ctx, root)
		}, func(context.Context, string) ([]storage.ManagedCover, error) {
			return nil, storage.ErrDatabaseCopyRelease
		}, func(context.Context, []byte, io.ReaderAt, string, []storage.ManagedCover) error {
			t.Fatal("archive used after SQL release failure")
			return nil
		}, nil, func(ctx context.Context, path string, manifest []byte) error {
			var err error
			observation, err = application.ObserveBackupOmissions(ctx, path, manifest, storage.DatabaseCopyCoverWorks, a.checkBackupState)
			return err
		}, nil, a.runBackupDatabaseFinalized)
	if !errors.Is(err, storage.ErrDatabaseCopyRelease) || !errors.Is(r.FinishError, errBackupReleaseUnverified) || r.Manifest != nil || r.Covers.Images != nil || !observation.Known || observation.WorkNamesState != application.BackupWorkNamesAvailable {
		t.Fatal("confirmed observation lost with prepared artifacts", r, observation, err)
	}
}

func backupManifestApp(t *testing.T) *App {
	t.Helper()
	root := backupAppRoot(t)
	// Even an empty inventory requires an existing managed-image directory.
	if err := os.Mkdir(filepath.Join(root, "covers"), 0700); err != nil {
		t.Fatal(err)
	}
	return testApp(t, root)
}

func TestPrepareBackupManifest(t *testing.T) {
	a := backupManifestApp(t)
	if _, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/manifest", Title: "合成作品"}); err != nil {
		t.Fatal(err)
	}
	a.dataDirectory = func() (string, error) { t.Error("resolver called again"); return "", errors.New("unexpected resolver") }
	created := time.Date(2026, 11, 8, 22, 0, 0, 0, time.FixedZone("JST", 9*3600))
	r, err := a.prepareBackupManifest(context.Background(), created, "synthetic-app")
	if err != nil || !r.Database.Consumed || !r.Database.Cleanup.ReleaseConfirmed() {
		t.Fatal(r, err)
	}
	m, err := backup.DecodeManifest(bytes.NewReader(r.Manifest))
	if err != nil || m.CreatedAt != "2026-11-08T13:00:00Z" || m.AppVersion != "synthetic-app" || len(m.Migrations) != 9 || m.Migrations[8] != "009_tags.sql" || len(m.Database.SHA256) != 64 || m.Images == nil || m.OmittedImages == nil {
		t.Fatal(m, err)
	}
	if _, err := os.Stat(r.Database.Cleanup.Directory.Path); !os.IsNotExist(err) {
		t.Fatal("work retained", err)
	}
	end, err := a.beginNormalOperation()
	if err != nil {
		t.Fatal(err)
	}
	end()
}

func TestBackupManifestAdmissionAndFailures(t *testing.T) {
	for _, mode := range []string{"success", "load-error", "sql-release", "invalid-metadata", "cancel", "late-cancel", "cleanup-warning", "cleanup-unconfirmed", "image-stopped"} {
		t.Run(mode, func(t *testing.T) {
			a := backupManifestApp(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cause := errors.New("synthetic manifest stage failure")
			var copyPath, digest string
			create := func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
				if root != a.dataDirectoryPath {
					t.Fatal("wrong root", root)
				}
				w, err := platform.CreateBackupDatabaseWork(ctx, root)
				if err != nil {
					return nil, err
				}
				copyPath = w.Path()
				return &delayedDatabaseWork{BackupDatabaseWork: w, cleanup: func() (platform.BackupDatabaseCleanupResult, error) {
					assertBackupImagesPaused(t, a)
					r, err := w.Cleanup()
					if mode == "late-cancel" {
						cancel()
					}
					if mode == "cleanup-unconfirmed" {
						r.Transition.DataClosed = false // Model unconfirmed release after real cleanup.
					}
					if mode == "cleanup-warning" || mode == "cleanup-unconfirmed" {
						err = errors.Join(err, cause)
					}
					return r, err
				}}, nil
			}
			called := false
			load := func(ctx context.Context, path string) ([]string, error) {
				called = true
				assertBackupImagesPaused(t, a)
				if path != copyPath {
					t.Fatal("not the owned copy", path)
				}
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal("copy released before history/hash", err)
				}
				h := sha256.Sum256(b)
				digest = hex.EncodeToString(h[:])
				switch mode {
				case "load-error":
					return nil, cause
				case "sql-release":
					return nil, errors.Join(cause, storage.ErrDatabaseCopyRelease)
				case "invalid-metadata":
					return []string{"unknown.sql"}, nil
				case "cancel":
					cancel()
					return nil, ctx.Err()
				case "image-stopped":
					a.coverOperations.Stop()
				}
				return storage.DatabaseCopyMigrations(ctx, path)
			}
			r, err := a.runBackupManifest(ctx, time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC), "synthetic", create, load)
			if !called || !r.Database.Validated {
				t.Fatal("manifest stage not reached", r, err)
			}
			if mode == "success" {
				m, decodeErr := backup.DecodeManifest(bytes.NewReader(r.Manifest))
				if err != nil || decodeErr != nil || m.Database.SHA256 != digest || !r.Database.Consumed {
					t.Fatal(m, err, decodeErr)
				}
			} else if err == nil || r.Manifest != nil || r.Covers.Images != nil || r.Covers.OmittedImages != nil {
				t.Fatal("partial preparation escaped", r, err)
			}
			if mode == "load-error" || mode == "sql-release" || mode == "cleanup-warning" || mode == "cleanup-unconfirmed" {
				if !errors.Is(err, cause) {
					t.Fatal("cause lost", err)
				}
			}
			if (mode == "cancel" || mode == "late-cancel") && !errors.Is(err, context.Canceled) {
				t.Fatal("cancellation lost", err)
			}
			end, admissionErr := a.operationGate.BeginNormal()
			if mode == "sql-release" || mode == "cleanup-unconfirmed" || mode == "image-stopped" {
				if end != nil || !errors.Is(admissionErr, application.ErrOperationsStopped) || r.FinishError == nil {
					t.Fatal("unsafe resume", r, admissionErr)
				}
			} else {
				if admissionErr != nil || r.FinishError != nil {
					t.Fatal("failed to resume confirmed release", r, admissionErr)
				}
				end()
			}
		})
	}
}

// prepareBackupManifest is internal preparation, not a saved backup. On return
// the owned DB work has been cleaned up; no reader escapes for later ZIP use.
func (a *App) prepareBackupManifest(ctx context.Context, createdAt time.Time, appVersion string) (backupManifestRunResult, error) {
	return a.runBackupManifest(ctx, createdAt, appVersion,
		func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
			return platform.CreateBackupDatabaseWork(ctx, root)
		}, storage.DatabaseCopyMigrations)
}

func (a *App) runBackupManifest(ctx context.Context, createdAt time.Time, appVersion string,
	create func(context.Context, string) (application.BackupDatabaseWork, error),
	load func(context.Context, string) ([]string, error),
) (backupManifestRunResult, error) {
	return a.useBackupManifest(ctx, createdAt, appVersion, create, load, func(context.Context, io.ReaderAt, string, []byte) error { return nil }, nil, nil, a.runBackupDatabaseFinalized)
}

func TestBackupImagesUsesManagedCopy(t *testing.T) {
	ctx := context.Background()
	root := backupAppRoot(t)
	a := testApp(t, root)
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	a.dataDirectory = func() (string, error) { t.Error("resolver called again"); return "", errors.New("unexpected resolver") }
	var data bytes.Buffer
	if err := png.Encode(&data, image.NewNRGBA(image.Rect(0, 0, 3, 4))); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("%032x", i)
		info, err := platform.WriteNewCover(ctx, root, id, data.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if err := a.store.ReserveManagedCover(ctx, id); err != nil {
			t.Fatal(err)
		}
		if err := a.store.ConfirmManagedCover(ctx, id, storage.ManagedCoverInfo{VolumeSerial: info.VolumeSerial, FileID: info.FileID, ByteSize: info.ByteSize, SHA256: info.SHA256}); err != nil {
			t.Fatal(err)
		}
		w, err := manga.NewWork(manga.NewWorkInput{URL: fmt.Sprintf("https://example.com/backup/%d", i), Title: "合成作品", ThumbnailPath: "covers/" + id + ".png"}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.store.CreateWork(ctx, w); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(root, "covers", fmt.Sprintf("%032x.png", 2))); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "covers", fmt.Sprintf("%032x.png", 3)), []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	r, err := a.inspectBackupImages(ctx)
	if err != nil || !r.Database.Consumed || !r.Database.Cleanup.ReleaseConfirmed() || len(r.Covers.Images) != 1 || len(r.Covers.OmittedImages) != 2 {
		t.Fatal(r, err)
	}
	if r.Covers.Images[0].ID != fmt.Sprintf("%032x", 1) || r.Covers.OmittedImages[0].Reason != "missing" || r.Covers.OmittedImages[1].Reason != "corrupt" {
		t.Fatal(r.Covers)
	}
	if _, err := os.Stat(r.Database.Cleanup.Directory.Path); !os.IsNotExist(err) {
		t.Fatal("work directory retained", err)
	}
	end, err := a.beginNormalOperation()
	if err != nil {
		t.Fatal("normal admission not resumed", err)
	}
	end()
}

func TestBackupImagesFailureAndCleanup(t *testing.T) {
	for _, mode := range []string{"success", "inspect-error", "sql-release", "image-release", "image-stopped", "cancel", "cleanup-warning", "cleanup-unconfirmed", "late-cancel"} {
		t.Run(mode, func(t *testing.T) {
			a := testApp(t, backupAppRoot(t))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			cause := errors.New("synthetic failure")
			var path string
			create := func(ctx context.Context, root string) (application.BackupDatabaseWork, error) {
				w, err := platform.CreateBackupDatabaseWork(ctx, root)
				if err != nil {
					return nil, err
				}
				path = w.Path()
				return &delayedDatabaseWork{BackupDatabaseWork: w, cleanup: func() (platform.BackupDatabaseCleanupResult, error) {
					assertBackupImagesPaused(t, a)
					r, err := w.Cleanup()
					if mode == "late-cancel" {
						cancel()
					}
					if mode == "cleanup-unconfirmed" {
						r.Transition.DataClosed = false // Model unconfirmed release after real cleanup.
					}
					if mode == "cleanup-warning" || mode == "cleanup-unconfirmed" {
						err = errors.Join(err, cause)
					}
					return r, err
				}}, nil
			}
			called := false
			inspect := func(ctx context.Context, copyPath, root string, ops *application.CoverOperations) (application.BackupCoverInventory, error) {
				called = true
				assertBackupImagesPaused(t, a)
				if copyPath != path || root != a.dataDirectoryPath || ops != &a.coverOperations {
					t.Fatal("wrong pinned source", copyPath, root)
				}
				if err := storage.ValidateDatabaseCopy(ctx, copyPath); err != nil {
					t.Fatal("copy not readable during inspection", err)
				}
				var err error
				switch mode {
				case "inspect-error":
					err = cause
				case "sql-release":
					err = errors.Join(cause, storage.ErrDatabaseCopyRelease)
				case "image-release":
					err = errors.Join(cause, platform.ErrCoverRelease)
					ops.ObserveError(err) // Same notification contract as the real inspector.
				case "image-stopped":
					ops.Stop() // Successful observation followed by a stopped source.
				case "cancel":
					cancel()
					err = ctx.Err()
				}
				return application.BackupCoverInventory{Images: []backup.Image{{ID: "synthetic"}}}, err
			}
			r, err := a.runBackupImages(ctx, create, inspect)
			if !called || !r.Database.Copied || !r.Database.Validated {
				t.Fatal("inspection not reached", r, err)
			}
			if mode == "success" {
				if err != nil || len(r.Covers.Images) != 1 {
					t.Fatal(r, err)
				}
			} else if err == nil || r.Covers.Images != nil || r.Covers.OmittedImages != nil {
				t.Fatal("partial inventory escaped", r, err)
			}
			if mode == "cancel" || mode == "late-cancel" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal("cancellation lost", err)
				}
			} else if mode != "success" && mode != "image-stopped" && !errors.Is(err, cause) {
				t.Fatal("original cause lost", err)
			}
			end, admissionErr := a.operationGate.BeginNormal()
			if mode == "sql-release" || mode == "image-release" || mode == "image-stopped" || mode == "cleanup-unconfirmed" {
				if end != nil || !errors.Is(admissionErr, application.ErrOperationsStopped) || r.FinishError == nil {
					t.Fatal("unsafe admission resumed", r, admissionErr)
				}
			} else {
				if admissionErr != nil || r.FinishError != nil {
					t.Fatal("confirmed release did not resume", r, admissionErr)
				}
				end()
			}
			if a.beforeClose(context.Background()) {
				t.Fatal("finished operation blocked exit")
			}
		})
	}
}

func TestBackupImagesDoesNotInspectAfterEarlyFailure(t *testing.T) {
	for _, earlyCancel := range []bool{false, true} {
		t.Run(fmt.Sprint(earlyCancel), func(t *testing.T) {
			a := testApp(t, backupAppRoot(t))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if earlyCancel {
				cancel()
			}
			cause := errors.New("creation failed")
			created := false
			r, err := a.runBackupImages(ctx, func(context.Context, string) (application.BackupDatabaseWork, error) {
				created = true
				return nil, cause
			}, func(context.Context, string, string, *application.CoverOperations) (application.BackupCoverInventory, error) {
				t.Error("inspection after early failure")
				return application.BackupCoverInventory{}, nil
			})
			want := cause
			if earlyCancel {
				want = context.Canceled
			}
			if created == earlyCancel || !errors.Is(err, want) || r.Covers.Images != nil || r.Database.Consumed {
				t.Fatal(r, err, created)
			}
		})
	}
}

func assertBackupImagesPaused(t *testing.T, a *App) {
	t.Helper()
	if end, err := a.operationGate.BeginNormal(); end != nil || !errors.Is(err, application.ErrOperationsPaused) {
		if end != nil {
			end()
		}
		t.Fatal("normal operation admitted", err)
	}
	if op, err := a.operationGate.BeginBackup(context.Background()); op != nil || !errors.Is(err, application.ErrBackupBusy) {
		if op != nil {
			op.End()
		}
		t.Fatal("second backup admitted", err)
	}
	a.backupBusyNotice = func(context.Context) {}
	if !a.beforeClose(context.Background()) {
		t.Fatal("exit allowed during image inspection/DB cleanup")
	}
}

// inspectBackupImages prepares metadata only. No public Wails API exposes it.
// The copy reader and inventory are not a saved or publishable backup.
func (a *App) inspectBackupImages(ctx context.Context) (backupImagesRunResult, error) {
	return a.runBackupImages(ctx, func(ctx context.Context, directory string) (application.BackupDatabaseWork, error) {
		return platform.CreateBackupDatabaseWork(ctx, directory)
	}, application.InspectBackupCopyCovers)
}

func (a *App) runBackupImages(ctx context.Context,
	create func(context.Context, string) (application.BackupDatabaseWork, error),
	inspect func(context.Context, string, string, *application.CoverOperations) (application.BackupCoverInventory, error),
) (backupImagesRunResult, error) {
	return a.useBackupImages(ctx, create, inspect, func(context.Context, io.ReaderAt, int64, string, application.BackupCoverInventory) error { return nil }, nil, nil, a.runBackupDatabaseFinalized)
}
