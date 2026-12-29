package application

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
	"github.com/asam-masa/manga-update-manager/internal/storage"
	"golang.org/x/sys/windows"
)

type restoreFixture struct {
	root, source string
	archive      []byte
	manifest     backup.Manifest
	bodies       map[string][]byte
}

func TestInspectRestoreArchiveRequiresSourceRelease(t *testing.T) {
	fixture := newRestoreFixture(t)
	ctx := t.Context()
	result, err := InspectRestoreArchive(ctx, fixture.source)
	if err != nil || result.Identity == (platform.BackupTempIdentity{}) || !reflect.DeepEqual(result.Manifest, fixture.manifest) {
		t.Fatalf("selection: %+v, err=%v", result, err)
	}
	ops := restorePreparationOperations()
	closeSource := ops.close
	fault := errors.New("synthetic source release failure")
	ops.close = func(source *platform.RestoreSource) (platform.RestoreSourceReleaseResult, error) {
		release, err := closeSource(source)
		release.FileClosed = false
		return release, errors.Join(err, fault)
	}
	result, err = inspectRestoreArchive(ctx, fixture.source, ops)
	var detail *RestorePrepareError
	if !errors.Is(err, fault) || !errors.Is(err, platform.ErrRestoreSourceRelease) ||
		!errors.As(err, &detail) || detail.retainedSource == nil || result.Manifest.FormatVersion != 0 {
		t.Fatalf("unconfirmed release returned a selection: %+v, err=%v", result, err)
	}
	validationFault := errors.New("synthetic archive validation failure")
	ops.validate = func(io.ReaderAt, int64) (backup.Manifest, error) {
		return backup.Manifest{}, validationFault
	}
	result, err = inspectRestoreArchive(ctx, fixture.source, ops)
	detail = nil
	if !errors.Is(err, validationFault) || !errors.Is(err, fault) ||
		!errors.As(err, &detail) || detail.retainedSource == nil || !reflect.DeepEqual(result, RestoreArchiveSelection{}) {
		t.Fatalf("combined failures: result=%+v, err=%v", result, err)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ops = restorePreparationOperations()
	ops.close = func(source *platform.RestoreSource) (platform.RestoreSourceReleaseResult, error) {
		cancel()
		return closeSource(source)
	}
	result, err = inspectRestoreArchive(cancelCtx, fixture.source, ops)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(result, RestoreArchiveSelection{}) {
		t.Fatalf("cancellation during close: result=%+v, err=%v", result, err)
	}
}

func TestRestoreSelectedArchiveRejectsManifestMismatch(t *testing.T) {
	fixture := newRestoreFixture(t)
	ctx := t.Context()
	selection, err := InspectRestoreArchive(ctx, fixture.source)
	if err != nil {
		t.Fatal(err)
	}
	selection.Manifest.AppVersion = "different"
	result, err := RestoreSelectedArchive(ctx, fixture.source, fixture.root, selection, func() error {
		t.Fatal("live store close called after manifest mismatch")
		return nil
	})
	if !errors.Is(err, ErrRestoreSelectionChanged) || result.RequiresRestart() {
		t.Fatalf("manifest mismatch: result=%+v, err=%v", result, err)
	}
}

func TestPublishPlanWithDatabaseUpdate(t *testing.T) {
	ctx := t.Context()
	id := strings.Repeat("1", 32)
	image := []byte("synthetic image")
	info := storage.ManagedCoverInfo{ByteSize: int64(len(image)), SHA256: sha256.Sum256(image)}
	path := filepath.Join(t.TempDir(), "seed.sqlite")
	uri := url.URL{Scheme: "file", Path: "/" + filepath.ToSlash(path), RawQuery: "mode=rwc"}
	db, err := sql.Open("sqlite", uri.String())
	if err != nil {
		t.Fatal(err)
	}
	_, schemaErr := db.ExecContext(ctx, `CREATE TABLE managed_covers(
id TEXT PRIMARY KEY, relative_path TEXT, state TEXT, volume_serial TEXT, file_id TEXT, byte_size INTEGER, sha256 BLOB)`)
	if schemaErr == nil {
		_, schemaErr = db.ExecContext(ctx, "INSERT INTO managed_covers VALUES (?, ?, 'ready', ?, ?, ?, ?)",
			id, "covers/"+id+".png", strings.Repeat("0", 16), strings.Repeat("0", 32), info.ByteSize, info.SHA256[:])
	}
	if err := errors.Join(schemaErr, db.Close()); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"verified", "missing input", "stored identity differs", "occupied destination"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newRestoreFixtureWithDB(t, body)
			lock, err := platform.AcquireStorageLock(fixture.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
			liveDB := filepath.Join(fixture.root, "manga.sqlite")
			if err := os.WriteFile(liveDB, []byte("old DB"), 0600); err != nil {
				t.Fatal(err)
			}
			prepared, err := PrepareRestore(ctx, fixture.source, fixture.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = prepared.preparation.Cleanup(nil) })
			expected := map[string]storage.ManagedCoverInfo{id: info}
			want := storage.ErrInvalidManagedCover
			stop := errors.New("stop before database placement")
			switch mode {
			case "verified":
				want = stop
			case "missing input":
				delete(expected, id)
			case "stored identity differs":
				stale := info
				stale.FileID[0] = 1
				expected[id] = stale
			case "occupied destination":
				want = restore.ErrIncompletePlacement
			}
			called := false
			result, err := prepared.publishPlanWithDatabaseUpdate(ctx, fixture.root, expected, 1<<20,
				func(ctx context.Context, plan restore.Plan) error {
					called = true
					if _, err := prepared.preparation.BeginDatabaseWrite(ctx, plan.NewDatabase); !errors.Is(err, platform.ErrRestoreDatabaseWriteUnavailable) {
						t.Fatalf("write reservation still available: %v", err)
					}
					if mode == "occupied destination" {
						if err := os.WriteFile(liveDB, []byte("occupied"), 0600); err != nil {
							t.Fatal(err)
						}
						return prepared.preparation.PlaceRestoreDatabase(ctx, fixture.root, plan)
					}
					return stop
				})
			if !errors.Is(err, want) || called != (mode == "verified" || mode == "occupied destination") || result.MayHavePublishedPlan() != (mode != "missing input") {
				t.Fatalf("switch result=%+v, called=%v, err=%v", result, called, err)
			}
			if _, err := os.Stat(filepath.Join(fixture.root, "restore-active", "complete.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("completion record after stop: %v", err)
			}
			if mode == "missing input" {
				got, err := os.ReadFile(liveDB)
				if err != nil || string(got) != "old DB" {
					t.Fatalf("preflight changed the live database: %v", err)
				}
			}
			if mode == "occupied destination" {
				got, err := os.ReadFile(liveDB)
				if err != nil || string(got) != "occupied" {
					t.Fatalf("occupied destination changed: %v", err)
				}
			}
		})
	}
}

func newRestoreFixture(t *testing.T) restoreFixture {
	return newRestoreFixtureWithDB(t, []byte("synthetic database"))
}

func newRestoreFixtureWithDB(t *testing.T, db []byte) restoreFixture {
	return newRestoreFixtureWithMigrations(t, db, []string{"001_create_works.sql"})
}

func newRestoreFixtureWithMigrations(t *testing.T, db []byte, migrations []string) restoreFixture {
	return newRestoreFixtureWithImages(t, db, migrations, []byte("synthetic image"), nil)
}

func newRestoreFixtureWithImages(t *testing.T, db []byte, migrations []string, im []byte, change func(*backup.Manifest)) restoreFixture {
	t.Helper()
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var pathBuf [32768]uint16
	n, nameErr := windows.GetFinalPathNameByHandle(windows.Handle(dir.Fd()), &pathBuf[0], uint32(len(pathBuf)), 0)
	if err := errors.Join(nameErr, dir.Close()); err != nil || n == 0 || n >= uint32(len(pathBuf)) {
		t.Fatal(n, err)
	}
	root := strings.TrimPrefix(windows.UTF16ToString(pathBuf[:n]), `\\?\`)
	hash := func(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }
	id := strings.Repeat("1", 32)
	omitted := strings.Repeat("2", 32)
	m := backup.Manifest{FormatVersion: 1, CreatedAt: "2026-11-22T00:00:00Z", AppVersion: "fixture", Migrations: []string{"001_create_works.sql"}, Database: backup.File{Path: "database.sqlite", Size: int64(len(db)), SHA256: hash(db)}, Images: []backup.Image{{ID: id, Path: "covers/" + id + ".png", Size: int64(len(im)), SHA256: hash(im)}}, OmittedImages: []backup.OmittedImage{{ID: omitted, Path: "covers/" + omitted + ".png", Reason: "missing"}}}
	bodies := map[string][]byte{m.Database.Path: db, m.Images[0].Path: im}
	m.Migrations = migrations
	if change != nil {
		change(&m)
	}
	metadata, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := backup.WriteArchive(context.Background(), &archive, metadata, func(name string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(bodies[name])), nil }); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source.zip")
	if err := os.WriteFile(source, archive.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"current.sqlite", "retired.sqlite"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return restoreFixture{root, source, archive.Bytes(), m, bodies}
}
func (f restoreFixture) assertProtected(t *testing.T) {
	t.Helper()
	if got, err := os.ReadFile(f.source); err != nil || !bytes.Equal(got, f.archive) {
		t.Fatal("source changed", err)
	}
	for _, name := range []string{"current.sqlite", "retired.sqlite"} {
		if got, err := os.ReadFile(filepath.Join(f.root, name)); err != nil || string(got) != name {
			t.Fatal("protected file changed", name, err)
		}
	}
}

func TestPrepareRestoreNativeOwnership(t *testing.T) {
	f := newRestoreFixture(t)
	p, err := PrepareRestore(context.Background(), f.source, f.root)
	if err != nil {
		t.Fatal(err)
	}
	files := p.Files()
	if len(files) != 2 || !reflect.DeepEqual(p.Manifest(), f.manifest) {
		t.Fatal(files, p.Manifest())
	}
	for i, file := range files {
		got, err := io.ReadAll(io.NewSectionReader(file.Reader, 0, file.Metadata.Size+1))
		if err != nil || !bytes.Equal(got, f.bodies[file.Metadata.Path]) {
			t.Fatal(file.Metadata, err)
		}
		if _, ok := file.Reader.(io.Closer); ok {
			t.Fatal("borrow exposed Close")
		}
		if i == 0 && file.ImageID != "" || i == 1 && file.ImageID != f.manifest.Images[0].ID {
			t.Fatal(file)
		}
	}
	// Public snapshots cannot change the retained manifest or mapping.
	m := p.Manifest()
	m.Migrations[0] = "other"
	m.Images[0].ID = "other"
	m.OmittedImages[0].Reason = "other"
	files[0].Metadata.Path = "other"
	if !reflect.DeepEqual(p.Manifest(), f.manifest) || p.Files()[0].Metadata.Path != "database.sqlite" {
		t.Fatal("snapshot aliases owner")
	}
	// Source is released before output ownership is returned.
	w, err := os.OpenFile(f.source, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal("source still held", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	observed, err := p.observePlanFiles(context.Background())
	if err != nil || len(observed.images) != 1 || observed.images[0].ImageID != f.manifest.Images[0].ID {
		t.Fatalf("plan files: %+v, %v", observed, err)
	}
	for i, staged := range []struct{ name, volume, id string }{
		{observed.database.StagedID, observed.database.Identity.VolumeSerial, observed.database.Identity.FileID},
		{observed.images[0].StagedID, observed.images[0].Identity.VolumeSerial, observed.images[0].Identity.FileID},
	} {
		retained := files[i].Reader.(restorePreparedReader).file
		identity := retained.Identity()
		if filepath.Base(retained.Path()) != ".manga-update-restore-"+staged.name+".partial" ||
			filepath.Base(filepath.Dir(retained.Path())) != ".manga-update-backup-db-"+observed.workspaceID ||
			staged.volume != fmt.Sprintf("%016x", identity.VolumeSerial) || staged.id != fmt.Sprintf("%x", identity.FileID) {
			t.Fatalf("wrong retained file for plan entry %d: %+v", i, staged)
		}
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := p.observePlanFiles(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled observation: %v", err)
	}
	sqlUse, err := p.BeginSQLUse()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Cleanup(nil); !errors.Is(err, ErrPreparedRestoreSQLInUse) {
		t.Fatal(err)
	}
	if _, err := p.observePlanFiles(context.Background()); !errors.Is(err, ErrPreparedRestoreSQLInUse) {
		t.Fatalf("observation during SQL use: %v", err)
	}
	got := make([]byte, len(f.bodies[f.manifest.Database.Path]))
	if _, err := p.Files()[0].Reader.ReadAt(got, 0); err != nil || !bytes.Equal(got, f.bodies[f.manifest.Database.Path]) {
		t.Fatal("SQL-use rejection changed retained database", err)
	}
	if err := sqlUse.End(true, nil); err != nil {
		t.Fatal(err)
	}
	cleanup, err := p.Cleanup(nil)
	if err != nil || !cleanup.Parent.Absent || !cleanup.ParentRelease.Confirmed() || len(cleanup.Children) != 2 {
		t.Fatal(cleanup, err)
	}
	for _, c := range cleanup.Children {
		if !c.Discard.Absent || !c.Release.Confirmed() {
			t.Fatal(c)
		}
	}
	if _, err := p.Files()[0].Reader.ReadAt(make([]byte, 1), 0); !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := p.observePlanFiles(context.Background()); !errors.Is(err, ErrPreparedRestoreCleanupStarted) {
		t.Fatalf("observation after cleanup: %v", err)
	}
	again, err := p.Cleanup(nil)
	if !errors.Is(err, platform.ErrRestorePreparationCleanupAttempted) || !reflect.DeepEqual(again, cleanup) {
		t.Fatal(err)
	}
	f.assertProtected(t)
}

func TestBuildRestorePlanUsesPreparedStorage(t *testing.T) {
	ctx := context.Background()
	fixture := newRestoreFixture(t)
	lock, err := platform.AcquireStorageLock(fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	oldDB := filepath.Join(fixture.root, "manga.sqlite")
	if err := os.WriteFile(oldDB, []byte("synthetic old database"), 0600); err != nil {
		t.Fatal(err)
	}
	covers := filepath.Join(fixture.root, "covers")
	if err := os.Mkdir(covers, 0700); err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareRestore(ctx, fixture.source, fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := prepared.Cleanup(nil); err != nil {
			t.Error(err)
		}
	})
	staged, err := prepared.observePlanFiles(ctx)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := prepared.buildPlan(ctx, fixture.root)
	if err != nil || plan.OldDatabase != completedSQLTestIdentity(t, oldDB) ||
		plan.OldCovers == nil || *plan.OldCovers != completedSQLTestIdentity(t, covers) ||
		plan.WorkspaceID != staged.workspaceID || plan.NewDatabase != staged.database || !reflect.DeepEqual(plan.NewImages, staged.images) {
		t.Fatalf("plan=%+v err=%v", plan, err)
	}
	other := canonicalCompletedSQLTestDirectory(t)
	otherLock, err := platform.AcquireStorageLock(other)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = otherLock.Close() })
	if got, err := prepared.buildPlan(ctx, other); !reflect.DeepEqual(got, restore.Plan{}) || !errors.Is(err, platform.ErrBackupWorkDirectoryIdentity) {
		t.Fatalf("other storage: plan=%+v err=%v", got, err)
	}
}

func TestPublishPreparedRestorePlanStopsAfterSwitchFailure(t *testing.T) {
	ctx := context.Background()
	fixture := newRestoreFixture(t)
	lock, err := platform.AcquireStorageLock(fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if err := os.WriteFile(filepath.Join(fixture.root, "manga.sqlite"), []byte("synthetic database"), 0600); err != nil {
		t.Fatal(err)
	}
	prepared, err := PrepareRestore(ctx, fixture.source, fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	// Release the isolated fixture after checking that ordinary cleanup refuses.
	t.Cleanup(func() {
		if _, err := prepared.preparation.Cleanup(nil); err != nil {
			t.Error(err)
		}
	})
	active := filepath.Join(fixture.root, restore.ActiveDirectory)
	if err := os.Mkdir(active, 0700); err != nil {
		t.Fatal(err)
	}
	result, err := prepared.publishPlanAndSwitch(ctx, fixture.root, func(context.Context, restore.Plan) error {
		t.Fatal("record directory collision reached switch callback")
		return nil
	})
	if !errors.Is(err, windows.STATUS_OBJECT_NAME_COLLISION) || result.MayHavePublishedPlan() {
		t.Fatalf("record directory collision: result=%+v err=%v", result, err)
	}
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	failure := errors.New("synthetic switch failure")
	calls := 0
	result, err = prepared.publishPlanAndSwitch(ctx, fixture.root, func(ctx context.Context, planned restore.Plan) error {
		calls++
		decision, published, err := platform.ClassifyRestoreRecords(ctx, fixture.root)
		if err != nil || decision != restore.IncompleteCandidate || !reflect.DeepEqual(published, &planned) {
			t.Fatalf("records before switch: decision=%v plan=%+v err=%v", decision, published, err)
		}
		return failure
	})
	if calls != 1 || !result.MayHavePublishedPlan() || !errors.Is(err, failure) {
		t.Fatalf("switch failure: calls=%d result=%+v err=%v", calls, result, err)
	}
	if decision, _, err := platform.ClassifyRestoreRecords(ctx, fixture.root); err != nil || decision != restore.IncompleteCandidate {
		t.Fatalf("records after switch failure: decision=%v err=%v", decision, err)
	}
	if _, err := prepared.Cleanup(nil); !errors.Is(err, ErrPreparedRestorePlanMayBePublished) {
		t.Fatalf("cleanup after plan publication: %v", err)
	}
	if _, err := prepared.BeginSQLUse(); !errors.Is(err, ErrPreparedRestorePlanMayBePublished) {
		t.Fatalf("SQL use after plan publication: %v", err)
	}
}

func TestPublishPreparedRestoreRetiresOriginalsAndPlacesImages(t *testing.T) {
	for _, withCovers := range []bool{false, true} {
		name := "database only"
		if withCovers {
			name = "with covers"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			var fixture restoreFixture
			if withCovers {
				fixture = newRestoreFixture(t)
			} else {
				fixture = newRestoreFixtureWithImages(t, []byte("new DB"), []string{"001_create_works.sql"}, nil, func(manifest *backup.Manifest) {
					manifest.Images = []backup.Image{}
				})
			}
			lock, err := platform.AcquireStorageLock(fixture.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
			db := filepath.Join(fixture.root, "manga.sqlite")
			if err := os.WriteFile(db, []byte("old DB"), 0600); err != nil {
				t.Fatal(err)
			}
			oldDB := completedSQLTestIdentity(t, db)
			covers := filepath.Join(fixture.root, "covers")
			var oldCovers restore.FileIdentity
			if withCovers {
				if err := os.Mkdir(covers, 0700); err != nil {
					t.Fatal(err)
				}
				oldCovers = completedSQLTestIdentity(t, covers)
			}
			prepared, err := PrepareRestore(ctx, fixture.source, fixture.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = prepared.preparation.Cleanup(nil) })
			plan, err := prepared.buildPlan(ctx, fixture.root)
			if err != nil {
				t.Fatal(err)
			}
			if err := platform.RetireRestoreOriginals(ctx, fixture.root, plan); err == nil {
				t.Fatal("retirement without a published plan succeeded")
			}
			if _, err := prepared.preparation.BeginDatabaseWrite(ctx, plan.NewDatabase); !errors.Is(err, platform.ErrRestoreDatabaseWriteUnavailable) {
				t.Fatalf("write before placement: %v", err)
			}
			if got := completedSQLTestIdentity(t, db); got != oldDB {
				t.Fatalf("unpublished plan replaced old DB: %v", got)
			}
			stop := errors.New("stop before placing the prepared DB")
			var borrow platform.RestoreDatabaseWriteIO
			result, err := prepared.publishPlanRetireAndSwitch(ctx, fixture.root, func(ctx context.Context, plan restore.Plan, use platform.RestoreDatabaseWriteIO) (bool, error) {
				borrow = use
				reserveResult := make(chan error, 1)
				go func() {
					_, err := prepared.preparation.BeginDatabaseWrite(ctx, plan.NewDatabase)
					reserveResult <- err
				}()
				cleanupResult := make(chan error, 1)
				go func() {
					_, err := prepared.preparation.Cleanup(nil)
					cleanupResult <- err
				}()
				if err := <-reserveResult; !errors.Is(err, platform.ErrRestoreDatabaseWriteInUse) {
					t.Fatalf("second write reservation: %v", err)
				}
				if err := <-cleanupResult; !errors.Is(err, platform.ErrRestoreDatabaseWriteInUse) {
					t.Fatalf("cleanup while borrowed: %v", err)
				}
				v, err := newRestoreWriteVFS(ctx, use, 1<<20)
				if err != nil {
					return true, err
				}
				view, err := v.Open(restoreSQLName)
				if err != nil {
					return true, errors.Join(err, v.Close())
				}
				_, err = view.WriteAt([]byte("X"), 0)
				if err == nil {
					err = view.Sync()
				}
				closeErr := errors.Join(view.Close(), v.Close())
				return closeErr == nil, errors.Join(err, closeErr)
			}, func(ctx context.Context, plan restore.Plan) error {
				if _, err := borrow.Size(); !errors.Is(err, os.ErrClosed) {
					t.Fatalf("write reservation outlived update: %v", err)
				}
				if _, err := prepared.preparation.BeginDatabaseWrite(ctx, plan.NewDatabase); !errors.Is(err, platform.ErrRestoreDatabaseWriteUnavailable) {
					t.Fatalf("reused write permit: %v", err)
				}
				retired := filepath.Join(fixture.root, "restore-retired", plan.RestoreID)
				if got := completedSQLTestIdentity(t, filepath.Join(retired, "manga.sqlite")); got != oldDB {
					t.Fatalf("retired DB identity: %v", got)
				}
				target := filepath.Join(retired, "covers")
				if withCovers {
					if got := completedSQLTestIdentity(t, target); got != oldCovers {
						t.Fatalf("retired covers identity: %v", got)
					}
				} else if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("unexpected retired covers: %v", err)
				}
				if _, err := os.Lstat(db); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("live DB remains or could not be observed: %v", err)
				}
				entries, err := os.ReadDir(covers)
				if err != nil || len(entries) != len(fixture.manifest.Images) {
					t.Fatalf("live covers: %v, %v", entries, err)
				}
				for _, image := range plan.NewImages {
					if got := completedSQLTestIdentity(t, filepath.Join(covers, image.ImageID+".png")); got != image.Identity {
						t.Fatalf("placed image identity: %v", got)
					}
				}
				wantDB := bytes.Clone(fixture.bodies[fixture.manifest.Database.Path])
				wantDB[0] = 'X'
				gotDB := make([]byte, len(wantDB))
				if n, err := prepared.files[0].Reader.ReadAt(gotDB, 0); err != nil || n != len(wantDB) || !bytes.Equal(gotDB, wantDB) {
					t.Fatalf("retained DB: read %d bytes, %v", n, err)
				}
				return stop
			})
			if !errors.Is(err, stop) || !result.MayHavePublishedPlan() {
				t.Fatalf("retirement did not reach the placement callback: result=%+v err=%v", result, err)
			}
			if decision, _, err := platform.ClassifyRestoreRecords(ctx, fixture.root); err != nil || decision != restore.IncompleteCandidate {
				t.Fatalf("records after retirement: %v %v", decision, err)
			}
		})
	}
}

type shortRestoreWriter struct{ io.Writer }

func (w shortRestoreWriter) Write(b []byte) (int, error) { return w.Writer.Write(b[:len(b)-1]) }

type failedRestoreSync struct {
	*platform.RestorePreparationFile
	fault error
}

func (f failedRestoreSync) Sync() error { return f.fault }

type failedRestoreRead struct {
	*platform.RestorePreparationFile
	fault error
}

func (f failedRestoreRead) ReadAt(b []byte, off int64) (int, error) {
	n, _ := f.RestorePreparationFile.ReadAt(b, off)
	return n, f.fault
}

func TestPrepareRestoreFailuresAndCancellation(t *testing.T) {
	for _, mode := range []string{"verify-before", "validate", "verify-extract", "create", "partial-create", "late-crc", "short-write", "sync", "readback", "verify-final", "source-close", "source-unconfirmed", "cancel-validate", "cancel-create", "cancel-extract", "cancel-readback", "cancel-close", "cleanup-error", "cleanup-unconfirmed"} {
		t.Run(mode, func(t *testing.T) {
			f := newRestoreFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fault := errors.New("pipeline fault")
			cleanupFault := errors.New("cleanup fault")
			ops := restorePreparationOperations()
			base := ops
			creates, checks, closes, cleanups := 0, 0, 0, 0
			ops.verify = func(ctx context.Context, s *platform.RestoreSource) error {
				checks++
				if mode == "verify-before" && checks == 1 || mode == "verify-extract" && checks == 2 || mode == "verify-final" && checks == 3 {
					return fault
				}
				return base.verify(ctx, s)
			}
			ops.create = func(ctx context.Context, dir string) (*platform.RestorePreparation, error) {
				creates++
				if mode == "create" {
					return nil, fault
				}
				p, err := base.create(ctx, dir)
				if mode == "cancel-create" {
					cancel()
				}
				if err == nil && mode == "partial-create" {
					return p, fault
				}
				return p, err
			}
			if mode == "validate" {
				ops.validate = func(io.ReaderAt, int64) (backup.Manifest, error) { return backup.Manifest{}, fault }
			}
			if mode == "cancel-validate" {
				ops.validate = func(r io.ReaderAt, size int64) (backup.Manifest, error) {
					m, err := base.validate(r, size)
					cancel()
					return m, err
				}
			}
			ops.extract = func(ctx context.Context, r io.ReaderAt, size int64, m backup.Manifest, open func(backup.File) (io.Writer, error)) error {
				if mode == "late-crc" {
					b := bytes.Clone(f.archive)
					pos := bytes.Index(b, []byte("synthetic image"))
					if pos < 0 {
						t.Fatal("payload missing")
					}
					b[pos] ^= 1
					r = bytes.NewReader(b)
				}
				if mode == "short-write" {
					original := open
					open = func(meta backup.File) (io.Writer, error) {
						w, err := original(meta)
						if err != nil {
							return nil, err
						}
						return shortRestoreWriter{w}, nil
					}
				}
				err := base.extract(ctx, r, size, m, open)
				if mode == "cancel-extract" {
					cancel()
				}
				return err
			}
			ops.readback = func(ctx context.Context, file *platform.RestorePreparationFile, meta backup.File) error {
				digest, _ := hex.DecodeString(meta.SHA256)
				if mode == "sync" {
					return VerifyRestorePreparationFile(ctx, failedRestoreSync{file, fault}, meta.Size, [32]byte(digest))
				}
				if mode == "readback" {
					return VerifyRestorePreparationFile(ctx, failedRestoreRead{file, fault}, meta.Size, [32]byte(digest))
				}
				err := base.readback(ctx, file, meta)
				if mode == "cancel-readback" {
					cancel()
				}
				return err
			}
			ops.close = func(s *platform.RestoreSource) (platform.RestoreSourceReleaseResult, error) {
				closes++
				r, err := base.close(s)
				if mode == "source-close" {
					err = errors.Join(err, fault)
				}
				if mode == "source-unconfirmed" {
					r.FileClosed = false
				}
				if mode == "cancel-close" {
					cancel()
				}
				return r, err
			}
			ops.cleanup = func(p *platform.RestorePreparation, err error) (platform.RestorePreparationCleanupResult, error) {
				cleanups++
				r, e := base.cleanup(p, err)
				if mode == "cleanup-error" {
					e = errors.Join(e, cleanupFault)
				}
				if mode == "cleanup-unconfirmed" {
					r.ParentRelease.HandleClosed = false
				}
				return r, e
			}
			if mode == "cleanup-error" || mode == "cleanup-unconfirmed" {
				ops.readback = func(context.Context, *platform.RestorePreparationFile, backup.File) error { return fault }
			}
			p, err := prepareRestore(ctx, f.source, f.root, ops)
			var detail *RestorePrepareError
			if p != nil || !errors.Is(err, ErrRestorePrepare) || !errors.As(err, &detail) || closes != 1 {
				t.Fatal(p, err, closes)
			}
			if strings.HasPrefix(mode, "cancel-") && !errors.Is(err, context.Canceled) {
				t.Fatal("cancel lost", err)
			}
			if mode == "short-write" && !errors.Is(err, io.ErrShortWrite) {
				t.Fatal(err)
			}
			if mode == "source-unconfirmed" && !errors.Is(err, platform.ErrRestoreSourceRelease) {
				t.Fatal(err)
			}
			if mode == "cleanup-error" && (!errors.Is(err, fault) || !errors.Is(err, cleanupFault) || !errors.Is(detail.OriginalErr, fault)) {
				t.Fatal(detail)
			}
			if mode == "cleanup-unconfirmed" && !errors.Is(err, platform.ErrRestorePreparationCleanup) {
				t.Fatal(err)
			}
			switch mode {
			case "verify-before", "validate", "verify-extract", "create", "partial-create", "sync", "readback", "verify-final", "source-close":
				if !errors.Is(err, fault) {
					t.Fatal("stage cause lost", err)
				}
			}
			noOutput := mode == "verify-before" || mode == "validate" || mode == "verify-extract" || mode == "create" || mode == "cancel-validate"
			if noOutput {
				if detail.Cleanup != nil || cleanups != 0 {
					t.Fatal(detail)
				}
			} else if detail.Cleanup == nil || cleanups != 1 || !detail.Cleanup.Parent.Absent {
				t.Fatal(detail, cleanups)
			}
			if mode != "source-unconfirmed" && !detail.SourceRelease.Confirmed() {
				t.Fatal(detail)
			}
			if mode == "verify-before" || mode == "validate" || mode == "verify-extract" || mode == "cancel-validate" {
				if creates != 0 {
					t.Fatal("prepared before validation", creates)
				}
			}
			f.assertProtected(t)
			entries, e := os.ReadDir(f.root)
			if e != nil || len(entries) != 3 {
				t.Fatal("temporary output left", entries, e)
			}
		})
	}
}

func TestPrepareRestoreEarlyFailures(t *testing.T) {
	f := newRestoreFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p, err := PrepareRestore(ctx, f.source, f.root)
	var detail *RestorePrepareError
	if p != nil || !errors.Is(err, context.Canceled) || !errors.As(err, &detail) || detail.SourceRelease.CloseAttempted || detail.Cleanup != nil {
		t.Fatal(p, err)
	}
	p, err = PrepareRestore(context.Background(), filepath.Join(f.root, "missing.zip"), f.root)
	if p != nil || !errors.As(err, &detail) || detail.Cleanup != nil || !detail.SourceRelease.Confirmed() {
		t.Fatal(p, err)
	}
	f.assertProtected(t)
}

func TestPrepareRestoreRejectsInvalidWholeArchiveBeforeOutput(t *testing.T) {
	f := newRestoreFixture(t)
	bad := bytes.Clone(f.archive)
	pos := bytes.Index(bad, []byte("synthetic image"))
	if pos < 0 {
		t.Fatal("missing fixture payload")
	}
	bad[pos] ^= 1
	if err := os.WriteFile(f.source, bad, 0600); err != nil {
		t.Fatal(err)
	}
	f.archive = bad
	p, err := PrepareRestore(context.Background(), f.source, f.root)
	var detail *RestorePrepareError
	if p != nil || !errors.Is(err, backup.ErrArchive) || !errors.As(err, &detail) || detail.Cleanup != nil || !detail.SourceRelease.Confirmed() {
		t.Fatal(p, err)
	}
	entries, err := os.ReadDir(f.root)
	if err != nil || len(entries) != 3 {
		t.Fatal(entries, err)
	}
	f.assertProtected(t)
}

func TestPrepareRestoreDatabaseOnly(t *testing.T) {
	f := newRestoreFixture(t)
	f.manifest.Images = []backup.Image{}
	f.manifest.OmittedImages = []backup.OmittedImage{}
	metadata, err := json.Marshal(f.manifest)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	err = backup.WriteArchive(context.Background(), &archive, metadata, func(name string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(f.bodies[name])), nil })
	if err != nil {
		t.Fatal(err)
	}
	f.archive = archive.Bytes()
	if err := os.WriteFile(f.source, f.archive, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := PrepareRestore(context.Background(), f.source, f.root)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Files()) != 1 || p.Files()[0].ImageID != "" || !reflect.DeepEqual(p.Manifest(), f.manifest) {
		t.Fatal(p.Files())
	}
	if _, err := p.Cleanup(nil); err != nil {
		t.Fatal(err)
	}
	f.assertProtected(t)
}
