package application

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/asam-masa/manga-update-manager/internal/backup"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func TestRestoreWritePageBudget(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		pageSize, count, size, cap int64
		want                       error
	}{
		{"at limit", 4096, 16384, 67108864, restoreDatabaseWriteLimit, nil},
		{"below limit", 4096, 16383, 67104768, restoreDatabaseWriteLimit, nil},
		{"above limit", 4096, 16385, 67112960, restoreDatabaseWriteLimit, errRestoreWriteVFSBounds},
		{"size mismatch", 4096, 2, 8193, 8193, errRestoreWritePageGeometry},
		{"overflow", 4096, math.MaxInt64, 8192, 8192, errRestoreWritePageGeometry},
		{"invalid page size", 1000, 2, 2000, 2000, errRestoreWritePageGeometry},
		{"empty", 4096, 0, 0, 8192, errRestoreWritePageGeometry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := validateRestoreWritePageBudget(tc.pageSize, tc.count, tc.size, tc.cap); !errors.Is(got, tc.want) {
				t.Fatalf("page budget: got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSwitchPreparedRestoreWithoutIncludedImages(t *testing.T) {
	ctx := t.Context()
	versions, _, err := storage.CurrentRestoreSchema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "empty-library.sqlite")
	store, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f := newRestoreFixtureWithImages(t, body, versions, nil, func(m *backup.Manifest) {
		m.Images, m.OmittedImages = []backup.Image{}, []backup.OmittedImage{}
	})
	lock, err := platform.AcquireStorageLock(f.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	live := filepath.Join(f.root, "manga.sqlite")
	if err := os.WriteFile(live, []byte("old DB"), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := PrepareRestore(ctx, f.source, f.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = p.preparation.Cleanup(nil) })
	// A one-byte write budget cannot admit this database through the write VFS.
	result, err := p.validateAndPublishRestorePlan(ctx, f.root, 1, func(ctx context.Context, plan restore.Plan) error {
		return p.preparation.PlaceRestoreDatabase(ctx, f.root, plan)
	})
	if err != nil || !result.MayHavePublishedPlan() {
		t.Fatalf("restore without included images: %v, %v", result, err)
	}
	if got, err := os.ReadFile(live); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("placed database differs from prepared bytes: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.root, "restore-active", "complete.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreArchiveRunsSwitchAfterValidation(t *testing.T) {
	ctx := t.Context()
	versions, _, err := storage.CurrentRestoreSchema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "input.sqlite")
	store, err := storage.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	f := newRestoreFixtureWithImages(t, body, versions, nil, func(m *backup.Manifest) {
		m.Images, m.OmittedImages = []backup.Image{}, []backup.OmittedImage{}
	})
	lock, err := platform.AcquireStorageLock(f.root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	live := filepath.Join(f.root, "manga.sqlite")
	if err := os.WriteFile(live, []byte("old DB"), 0600); err != nil {
		t.Fatal(err)
	}
	closed := false
	selection, err := InspectRestoreArchive(ctx, f.source)
	if err != nil {
		t.Fatal(err)
	}
	result, err := RestoreSelectedArchive(ctx, f.source, f.root, selection, func() error {
		closed = true
		if _, err := os.Stat(filepath.Join(f.root, "restore-active")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("plan published before live close: %v", err)
		}
		return nil
	})
	if result.retained != nil {
		t.Cleanup(func() { _, _ = result.retained.preparation.Cleanup(nil) })
	}
	if err != nil || !result.RequiresRestart() || !closed {
		t.Fatalf("restore archive: closed=%v, err=%v", closed, err)
	}
	if got, err := os.ReadFile(live); err != nil || !bytes.Equal(got, body) {
		t.Fatalf("placed database: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.root, "restore-active", "complete.json")); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreArchiveReleaseObservations(t *testing.T) {
	fault := errors.New("synthetic acquisition failure")
	work := &platform.BackupWorkDirectoryError{Err: fault}
	if !RestoreArchiveReleaseUnconfirmed(work) {
		t.Fatal("missing work-directory release was accepted")
	}
	work.Release.CloseAttempted = true
	work.Release.Parents.CloseAttempted = true
	if RestoreArchiveReleaseUnconfirmed(work) {
		t.Fatal("confirmed work-directory release was rejected")
	}
	if !RestoreArchiveReleaseUnconfirmed(errors.Join(context.Canceled, platform.ErrBackupDirectoryRelease)) {
		t.Fatal("cancellation hid the parent release failure")
	}
}

func TestPreparedRestoreWithImages(t *testing.T) {
	ctx := context.Background()
	versions, _, err := storage.CurrentRestoreSchema(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		want error
	}{
		{"shared and omitted", nil},
		{"above product limit", nil},
		{"unlisted reference", errRestoreCoverReference},
		{"unreferenced manifest entry", errRestoreCoverReference},
		{"missing managed record", errRestoreCoverReference},
		{"different DB digest", errRestoreCoverReference},
		{"broken PNG", errRestoreCoverContent},
		{"oversized PNG", errRestoreCoverContent},
		{"cancelled", context.Canceled},
		{"cancelled during image read", context.Canceled},
		{"prepared bytes changed", errRestoreCoverContent},
		{"prepared bytes extended", errRestoreCoverContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			width := 2
			if tc.name == "oversized PNG" {
				width = 601
			}
			if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, 2))); err != nil {
				t.Fatal(err)
			}
			data := buf.Bytes()
			if tc.name == "broken PNG" {
				data = data[:len(data)-5]
			}
			path := filepath.Join(t.TempDir(), "fixture.sqlite")
			store, err := storage.Open(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			func() {
				defer func() {
					if err := db.Close(); err != nil {
						t.Error(err)
					}
				}()
				for i, digit := range []string{"1", "1", "2"} {
					if tc.name == "unreferenced manifest entry" && digit == "2" {
						continue
					}
					id := strings.Repeat(digit, 32)
					hash := sha256.Sum256(data)
					if tc.name == "different DB digest" {
						hash[0] ^= 1
					}
					if tc.name != "missing managed record" || digit != "1" {
						_, err := db.Exec(`INSERT OR IGNORE INTO managed_covers(id,state,volume_serial,file_id,byte_size,sha256) VALUES (?,'ready',?,?,?,?)`,
							id, strings.Repeat("a", 16), strings.Repeat("b", 32), len(data), hash[:])
						if err != nil {
							t.Fatal(err)
						}
					}
					_, err := db.Exec(`INSERT INTO works(url,title,thumbnail_path,created_at,updated_at) VALUES (?,'Fixture',?,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
						fmt.Sprintf("https://example.test/%d", i), "covers/"+id+".png")
					if err != nil {
						t.Fatal(err)
					}
				}
				if tc.name == "above product limit" {
					var pageSize int64
					if err := db.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
						t.Fatal(err)
					}
					if err := padRestoreWriteFixture(t, db, pageSize, restoreDatabaseWriteLimit+pageSize, true); err != nil {
						t.Fatal(err)
					}
					// Free the filler pages without shrinking or changing the expected schema.
					if _, err := db.ExecContext(ctx, "DROP TABLE filler"); err != nil {
						t.Fatal(err)
					}
					if stat, err := os.Stat(path); err != nil || stat.Size() != restoreDatabaseWriteLimit+pageSize {
						t.Fatalf("over-limit fixture size: %v, %v", stat, err)
					}
				}
			}()
			dbBytes, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			f := newRestoreFixtureWithImages(t, dbBytes, versions, data, func(m *backup.Manifest) {
				if tc.name == "unlisted reference" {
					m.OmittedImages = []backup.OmittedImage{}
				}
			})
			p, err := PrepareRestore(ctx, f.source, f.root)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if p.planMayBePublished {
					// Dispose of the isolated fixture. Placed images already had
					// their handles closed by the switch.
					_, _ = p.preparation.Cleanup(nil)
				} else if _, err := p.Cleanup(nil); err != nil {
					t.Error(err)
				}
				f.assertProtected(t)
			})
			checkCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			if tc.name == "cancelled" {
				cancel()
			}
			for i, file := range p.files {
				if file.ImageID == "" {
					continue
				}
				switch tc.name {
				case "cancelled during image read":
					p.files[i].Reader = cancelRestoreCoverReader{file.Reader, cancel}
				case "prepared bytes changed":
					changed := bytes.Clone(data)
					changed[0] ^= 1
					p.files[i].Reader = bytes.NewReader(changed)
				case "prepared bytes extended":
					p.files[i].Reader = bytes.NewReader(append(bytes.Clone(data), 0))
				}
			}
			covers, r, err := checkPreparedRestoreWithImages(checkCtx, p, backup.MaxDatabaseBytes)
			if !errors.Is(err, tc.want) || r.ReleaseErr != nil {
				t.Fatal(r, err)
			}
			if tc.want != nil {
				if covers != nil {
					t.Fatalf("failed validation returned image information: %v", covers)
				}
				if tc.name == "broken PNG" {
					lock, err := platform.AcquireStorageLock(f.root)
					if err != nil {
						t.Fatal(err)
					}
					defer lock.Close()
					result, err := p.validateAndPublishRestorePlan(checkCtx, f.root, 1<<20, func(context.Context, restore.Plan) error {
						t.Fatal("switch called after image validation failed")
						return nil
					})
					if !errors.Is(err, tc.want) || result.MayHavePublishedPlan() {
						t.Fatalf("validation failure reached publication: %v, %v", result, err)
					}
				}
				return
			}
			want := storage.ManagedCoverInfo{VolumeSerial: 0xaaaaaaaaaaaaaaaa, ByteSize: int64(len(data)), SHA256: sha256.Sum256(data)}
			for i := range want.FileID {
				want.FileID[i] = 0xbb
			}
			if len(covers) != 1 || covers[strings.Repeat("1", 32)] != want {
				t.Fatalf("included image information: %v", covers)
			}
			lock, err := platform.AcquireStorageLock(f.root)
			if err != nil {
				t.Fatal(err)
			}
			defer lock.Close()
			if err := os.WriteFile(filepath.Join(f.root, "manga.sqlite"), []byte("old DB"), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.name == "above product limit" {
				result, err := p.switchPreparedRestore(checkCtx, f.root)
				if !errors.Is(err, errRestoreWriteVFSBounds) || result.MayHavePublishedPlan() {
					t.Fatalf("product limit allowed publication: %v, %v", result, err)
				}
				if live, err := os.ReadFile(filepath.Join(f.root, "manga.sqlite")); err != nil || string(live) != "old DB" {
					t.Fatalf("product limit changed live database: %v", err)
				}
				return
			}
			lowLimit := f.manifest.Database.Size - 1
			rejectedCovers, rejectedSQL, err := checkPreparedRestoreWithImages(checkCtx, p, lowLimit)
			if !errors.Is(err, errRestoreWriteVFSBounds) || !errors.Is(rejectedSQL.OperationErr, errRestoreWriteVFSBounds) ||
				rejectedSQL.ReleaseErr != nil || rejectedCovers != nil {
				t.Fatalf("read-only validation did not reject the budget: %v, %v", rejectedSQL, err)
			}
			rejected, err := p.validateAndPublishRestorePlan(checkCtx, f.root, lowLimit, func(context.Context, restore.Plan) error {
				t.Fatal("over-budget restore reached database placement")
				return nil
			})
			if !errors.Is(err, errRestoreWriteVFSBounds) || rejected.MayHavePublishedPlan() {
				t.Fatalf("over-budget restore reached publication: %v, %v", rejected, err)
			}
			if live, err := os.ReadFile(filepath.Join(f.root, "manga.sqlite")); err != nil || string(live) != "old DB" {
				t.Fatalf("over-budget restore changed the live database: %q, %v", live, err)
			}
			staged := p.files[0]
			plan, err := p.buildPlan(checkCtx, f.root)
			if err != nil {
				t.Fatal(err)
			}
			result, err := p.switchPreparedRestore(checkCtx, f.root)
			if err != nil || !result.MayHavePublishedPlan() {
				t.Fatalf("verified restore switch: %v, %v", result, err)
			}
			if got := completedSQLTestIdentity(t, filepath.Join(f.root, "manga.sqlite")); got != plan.NewDatabase.Identity {
				t.Fatalf("placed database identity: %v", got)
			}
			if _, err := staged.Reader.ReadAt(make([]byte, 1), 0); err == nil {
				t.Fatal("placed database handle still open")
			}
			if _, err := os.Stat(filepath.Join(f.root, "restore-active", "complete.json")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

type cancelRestoreCoverReader struct {
	io.ReaderAt
	cancel context.CancelFunc
}

func (r cancelRestoreCoverReader) ReadAt(p []byte, offset int64) (int, error) {
	n, err := r.ReaderAt.ReadAt(p, offset)
	r.cancel()
	return n, err
}
