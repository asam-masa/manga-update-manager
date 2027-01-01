package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/manga"
	"github.com/asam-masa/manga-update-manager/internal/settings"
	"github.com/asam-masa/manga-update-manager/internal/storage"
)

func waitAppGate(t *testing.T, a *App, want error) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		end, err := a.operationGate.BeginNormal()
		if errors.Is(err, want) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		end()
		select {
		case <-deadline.C:
			t.Fatal("gate did not change state")
		case <-tick.C:
		}
	}
}

func TestWorkAPIsRefuseBackupBeforeSideEffects(t *testing.T) {
	a := testApp(t, t.TempDir())
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/one", Title: "Before"})
	if err != nil {
		t.Fatal(err)
	}
	opened := 0
	a.opener = application.NewWorkOpener(a.store, func(string) error { opened++; return nil }, time.Now)
	op, err := a.operationGate.BeginBackup(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer op.End()
	calls := map[string]func() error{
		"create": func() error {
			_, e := a.CreateWork(CreateWorkInput{URL: "https://example.com/two", Title: "New"})
			return e
		},
		"list":     func() error { _, e := a.ListWorks(); return e },
		"snapshot": func() error { _, e := a.LoadLibrarySnapshot(); return e },
		"open":     func() error { _, e := a.OpenWork(w.ID); return e },
		"edit":     func() error { _, e := a.EditWork(w.ID, EditWorkInput{URL: w.URL, Title: "Changed"}); return e },
		"delete":   func() error { _, e := a.DeleteWork(w.ID, DeleteWorkInput{URL: w.URL, Title: w.Title}); return e },
	}
	for name, call := range calls {
		if err := call(); errorCode(t, err) != "backup_in_progress" || strings.Contains(err.Error(), "manga.sqlite") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	stored, err := a.store.WorkByID(context.Background(), w.ID)
	if err != nil || stored.Title != "Before" || stored.LastAccessedAt != nil || opened != 0 {
		t.Fatalf("side effect: %#v %d %v", stored, opened, err)
	}
	op.End()
	works, err := a.ListWorks()
	if err != nil || len(works) != 1 {
		t.Fatalf("list resumed %#v %v", works, err)
	}
	if _, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/two", Title: "New"}); err != nil {
		t.Fatal(err)
	}
}

type blockedAccessSave struct {
	application.AccessRepository
	entered, release chan struct{}
}

func (r blockedAccessSave) RecordLastAccess(ctx context.Context, id int64, at time.Time) error {
	close(r.entered)
	select {
	case <-r.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	return r.AccessRepository.RecordLastAccess(ctx, id, at)
}

func TestBackupWaitsForOpenWorkSaveAndReleases(t *testing.T) {
	for _, mode := range []string{"cancel", "drain"} {
		t.Run(mode, func(t *testing.T) {
			a := testApp(t, t.TempDir())
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			a.ctx = ctx
			w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/one", Title: "One"})
			if err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			a.opener = application.NewWorkOpener(blockedAccessSave{a.store, entered, release}, func(string) error { return nil }, time.Now)
			opened := make(chan error, 1)
			go func() { _, err := a.OpenWork(w.ID); opened <- err }()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			backupCtx, stopBackup := context.WithCancel(ctx)
			defer stopBackup()
			type outcome struct {
				op  *application.BackupOperation
				err error
			}
			ready := make(chan outcome, 1)
			go func() { op, err := a.operationGate.BeginBackup(backupCtx); ready <- outcome{op, err} }()
			waitAppGate(t, a, application.ErrOperationsPaused)
			notices := 0
			a.backupBusyNotice = func(context.Context) { notices++ }
			if !a.beforeClose(ctx) || notices != 1 {
				t.Fatal("waiting backup did not prevent close")
			}
			select {
			case <-ready:
				t.Fatal("backup passed unfinished access save")
			default:
			}
			if mode == "cancel" {
				stopBackup()
				select {
				case r := <-ready:
					if r.op != nil || !errors.Is(r.err, context.Canceled) {
						t.Fatalf("cancel %#v", r)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if _, err := a.ListWorks(); err != nil {
					t.Fatal("normal admission not restored", err)
				}
			}
			close(release)
			select {
			case err := <-opened:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if mode == "drain" {
				select {
				case r := <-ready:
					if r.err != nil || r.op == nil {
						t.Fatalf("drain %#v", r)
					}
					defer r.op.End()
					stored, err := a.store.WorkByID(ctx, w.ID)
					if err != nil || stored.LastAccessedAt == nil {
						t.Fatalf("save not finished %#v %v", stored, err)
					}
					if !a.mu.TryLock() {
						t.Fatal("App lock retained")
					}
					a.mu.Unlock()
					end, err := a.workOperations.Begin(w.ID)
					if err != nil {
						t.Fatal("work ticket retained", err)
					}
					end()
					if !a.beforeClose(ctx) || notices != 2 {
						t.Fatal("running backup did not prevent close")
					}
					r.op.End()
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if a.beforeClose(ctx) {
				t.Fatal("close not restored")
			}
		})
	}
}

func TestCloseWaitsForNormalAndImageDrains(t *testing.T) {
	for _, first := range []string{"normal", "image"} {
		t.Run(first, func(t *testing.T) {
			a := NewApp()
			end, _ := a.operationGate.BeginNormal()
			image, err := a.coverOperations.BeginRead()
			if err != nil {
				t.Fatal(err)
			}
			closed := make(chan bool, 1)
			go func() { closed <- a.beforeClose(context.Background()) }()
			waitAppGate(t, a, application.ErrOperationsClosing)
			if !a.beforeClose(context.Background()) {
				t.Fatal("second close stole drain ownership")
			}
			if first == "normal" {
				end()
			} else if err := image.End(); err != nil {
				t.Fatal(err)
			}
			select {
			case <-closed:
				t.Fatal("close passed unfinished drain")
			default:
			}
			end()
			if err := image.End(); err != nil {
				t.Fatal(err)
			}
			select {
			case rejected := <-closed:
				if rejected {
					t.Fatal("close rejected")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("close deadlock")
			}
		})
	}
}

func TestCoverAPIsRefuseBackupBeforeSideEffects(t *testing.T) {
	a, dir, _, w := coverStopFixture(t)
	before, err := a.store.LoadLibrarySnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, filepath.FromSlash(w.ThumbnailPath))
	image, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	choices := 0
	a.covers = application.NewCoverImporter(a.store, &a.coverOperations, dir, func(context.Context) (string, error) { choices++; return "", nil }, time.Now)
	a.coverSelectionFinished = func(context.Context, int64, string) { t.Error("unexpected notification") }
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	op, err := a.operationGate.BeginBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer op.End()
	for name, call := range map[string]func() error{
		"select":           func() error { _, e := a.SelectWorkCover(w.ID); return e },
		"select-operation": func() error { _, e := a.SelectWorkCoverWithOperation(w.ID, strings.Repeat("e", 32)); return e },
		"remove":           func() error { _, e := a.RemoveWorkCover(w.ID); return e },
		"remove-operation": func() error { _, e := a.RemoveWorkCoverWithOperation(w.ID, strings.Repeat("f", 32)); return e },
	} {
		if err := call(); errorCode(t, err) != "backup_in_progress" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	after, err := a.store.LoadLibrarySnapshot(ctx)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("reference changed", err)
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(image, actual) || choices != 0 || len(a.LoadCoverProgress()) != 0 {
		t.Fatalf("side effects %d %v", choices, err)
	}
	op.End()
	r, err := a.SelectWorkCover(w.ID)
	if err != nil || !r.Cancelled || choices != 1 {
		t.Fatalf("resume %#v %v", r, err)
	}
}

func TestBackupWaitsForCoverWorkAndObservations(t *testing.T) {
	for _, kind := range []string{"select", "select-operation", "remove", "remove-operation", "notification"} {
		t.Run(kind, func(t *testing.T) {
			a, dir, _, w := coverStopFixture(t)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			a.ctx = ctx
			entered, release := make(chan struct{}), make(chan struct{})
			block := func(ctx context.Context) error {
				close(entered)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			var repo application.CoverRepository = a.store
			if strings.HasPrefix(kind, "remove") {
				repo = blockingWorkLookup{a.store, w.ID, entered, release}
			}
			a.covers = application.NewCoverImporter(repo, &a.coverOperations, dir, func(ctx context.Context) (string, error) {
				if kind == "notification" {
					return "", nil
				}
				return "", block(ctx)
			}, time.Now)
			a.coverSelectionFinished = func(ctx context.Context, _ int64, _ string) {
				if kind == "notification" {
					_ = block(ctx)
				}
			}
			done := make(chan error, 1)
			go func() {
				var err error
				switch kind {
				case "select":
					_, err = a.SelectWorkCover(w.ID)
				case "select-operation", "notification":
					_, err = a.SelectWorkCoverWithOperation(w.ID, strings.Repeat("a", 32))
				case "remove":
					_, err = a.RemoveWorkCover(w.ID)
				case "remove-operation":
					_, err = a.RemoveWorkCoverWithOperation(w.ID, strings.Repeat("b", 32))
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			type outcome struct {
				op  *application.BackupOperation
				err error
			}
			ready := make(chan outcome, 1)
			go func() { op, err := a.operationGate.BeginBackup(ctx); ready <- outcome{op, err} }()
			waitAppGate(t, a, application.ErrOperationsPaused)
			// Progress remains a control call even while normal admission is paused.
			_ = a.LoadCoverProgress()
			select {
			case <-ready:
				t.Fatal("backup passed unfinished image operation")
			default:
			}
			close(release)
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			select {
			case r := <-ready:
				if r.err != nil || r.op == nil {
					t.Fatalf("backup %#v", r)
				}
				defer r.op.End()
				if len(a.LoadCoverProgress()) != 0 {
					t.Fatal("progress record retained")
				}
				if !a.mu.TryLock() {
					t.Fatal("App lock retained")
				}
				a.mu.Unlock()
				end, err := a.workOperations.Begin(w.ID)
				if err != nil {
					t.Fatal("work ticket retained", err)
				}
				end()
				cover, err := a.coverOperations.BeginChange(w.ID, true)
				if err != nil {
					t.Fatal("cover ticket retained", err)
				}
				if err := cover.End(); err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestCoverEarlyErrorsReleaseAdmission(t *testing.T) {
	a, dir := coverHTTPFixture(t)
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/error", Title: "One"})
	if err != nil {
		t.Fatal(err)
	}
	a.covers = application.NewCoverImporter(a.store, &a.coverOperations, dir, func(context.Context) (string, error) { return "", io.EOF }, time.Now)
	id := strings.Repeat("d", 32)
	_, finish, ok := a.coverProgress.Begin(id, w.ID, "select")
	if !ok {
		t.Fatal("fixture")
	}
	defer finish()
	for _, call := range []func() error{
		func() error { _, e := a.SelectWorkCoverWithOperation(w.ID, "bad"); return e },
		func() error { _, e := a.RemoveWorkCoverWithOperation(w.ID, "bad"); return e },
		func() error { _, e := a.SelectWorkCoverWithOperation(w.ID, id); return e },
		func() error { _, e := a.RemoveWorkCoverWithOperation(w.ID, id); return e },
		func() error { _, e := a.SelectWorkCover(w.ID); return e },
	} {
		if err := call(); err == nil {
			t.Fatal("expected error")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		op, err := a.operationGate.BeginBackup(ctx)
		cancel()
		if err != nil {
			t.Fatal("normal ticket leaked", err)
		}
		op.End()
	}
}

func TestCoverAPIsPreserveClosingError(t *testing.T) {
	a := NewApp()
	if _, err := a.operationGate.RequestClose(nil); err != nil {
		t.Fatal(err)
	}
	for _, call := range []func() error{
		func() error { _, e := a.SelectWorkCover(1); return e },
		func() error { _, e := a.SelectWorkCoverWithOperation(1, strings.Repeat("e", 32)); return e },
		func() error { _, e := a.RemoveWorkCover(1); return e },
		func() error { _, e := a.RemoveWorkCoverWithOperation(1, strings.Repeat("f", 32)); return e },
	} {
		if err := call(); errorCode(t, err) != "cover_unavailable" {
			t.Fatal(err)
		}
	}
}

func TestTagSettingsAPIsRefuseBackupWithoutChanges(t *testing.T) {
	a := testApp(t, t.TempDir())
	w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/tag", Title: "One"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.EditWork(w.ID, publicTagEdit(w, &TagEditInput{NewNames: []string{"Before"}})); err != nil {
		t.Fatal(err)
	}
	tags, err := a.LoadTags()
	if err != nil {
		t.Fatal(err)
	}
	preview, err := a.LoadTagDeletePreview(tags[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.SetRegistrationFormVisible(false); err != nil {
		t.Fatal(err)
	}
	if err := a.SetWorkListMode("rows"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetWorkSort("title_desc"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetShowFutureSchedules(false); err != nil {
		t.Fatal(err)
	}
	before, err := a.store.LoadLibrarySnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	op, err := a.operationGate.BeginBackup(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer op.End()
	calls := map[string]func() error{
		"tags":        func() error { _, e := a.LoadTags(); return e },
		"work-tags":   func() error { _, e := a.LoadWorkTags(w.ID); return e },
		"usage":       func() error { _, e := a.LoadTagUsage(); return e },
		"preview":     func() error { _, e := a.LoadTagDeletePreview(tags[0].ID); return e },
		"rename":      func() error { _, e := a.RenameTag(tags[0], "Changed"); return e },
		"delete":      func() error { _, e := a.DeleteTag(preview); return e },
		"form-load":   func() error { _, e := a.LoadDisplaySettings(); return e },
		"form-save":   func() error { return a.SetRegistrationFormVisible(true) },
		"mode-load":   func() error { _, e := a.LoadWorkListMode(); return e },
		"mode-save":   func() error { return a.SetWorkListMode("compact") },
		"sort-load":   func() error { _, e := a.LoadWorkSort(); return e },
		"sort-save":   func() error { return a.SetWorkSort("registration_asc") },
		"future-load": func() error { _, e := a.LoadShowFutureSchedules(); return e },
		"future-save": func() error { return a.SetShowFutureSchedules(true) },
	}
	for name, call := range calls {
		if err := call(); errorCode(t, err) != "backup_in_progress" {
			t.Fatalf("%s: %v", name, err)
		}
	}
	after, err := a.store.LoadLibrarySnapshot(ctx)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatalf("library changed %v", err)
	}
	form, e1 := a.store.DisplaySettings(ctx)
	mode, e2 := a.store.WorkListMode(ctx)
	order, e3 := a.store.WorkSort(ctx)
	future, e4 := a.store.ShowFutureSchedules(ctx)
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil || form.RegistrationFormVisible || mode != settings.Rows || order != settings.TitleDesc || future {
		t.Fatalf("settings changed %#v %s %s %v %v %v %v %v", form, mode, order, future, e1, e2, e3, e4)
	}
	op.End()
	if _, err := a.RenameTag(tags[0], "Changed"); err != nil {
		t.Fatal(err)
	}
	if err := a.SetRegistrationFormVisible(true); err != nil {
		t.Fatal(err)
	}
}

type blockingSettingsAdmission struct {
	application.DisplaySettingsRepository
	read, write func(context.Context) error
}

func (r blockingSettingsAdmission) DisplaySettings(ctx context.Context) (settings.Display, error) {
	if r.read != nil {
		if err := r.read(ctx); err != nil {
			return settings.Display{}, err
		}
	}
	return r.DisplaySettingsRepository.DisplaySettings(ctx)
}
func (r blockingSettingsAdmission) SetRegistrationFormVisible(ctx context.Context, v bool) error {
	if r.write != nil {
		if err := r.write(ctx); err != nil {
			return err
		}
	}
	return r.DisplaySettingsRepository.SetRegistrationFormVisible(ctx, v)
}

func TestBackupWaitsForTagAndSettingsOperations(t *testing.T) {
	for _, kind := range []string{"rename", "delete", "settings-read", "settings-write", "settings-write-cancel"} {
		t.Run(kind, func(t *testing.T) {
			cancelWait := kind == "settings-write-cancel"
			if cancelWait {
				kind = "settings-write"
			}
			a := testApp(t, t.TempDir())
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			a.ctx = ctx
			w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/tag", Title: "One"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.EditWork(w.ID, publicTagEdit(w, &TagEditInput{NewNames: []string{"Before"}})); err != nil {
				t.Fatal(err)
			}
			tags, err := a.LoadTags()
			if err != nil {
				t.Fatal(err)
			}
			preview, err := a.LoadTagDeletePreview(tags[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			block := func(ctx context.Context) error {
				close(entered)
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			a.tagManager = application.NewTagManager(managementChangeRepository{
				rename: func(ctx context.Context, tag manga.Tag, name string) (manga.Tag, error) {
					if err := block(ctx); err != nil {
						return manga.Tag{}, err
					}
					return a.store.RenameTag(ctx, tag, name)
				},
				remove: func(ctx context.Context, p storage.TagDeletePreview) (manga.Tag, error) {
					if err := block(ctx); err != nil {
						return manga.Tag{}, err
					}
					return a.store.DeleteTag(ctx, p)
				},
			})
			r := blockingSettingsAdmission{DisplaySettingsRepository: a.store}
			if kind == "settings-read" {
				r.read = block
			} else {
				r.write = block
			}
			a.display = application.NewDisplaySettings(r)
			done := make(chan error, 1)
			go func() {
				var err error
				switch kind {
				case "rename":
					_, err = a.RenameTag(tags[0], "Changed")
				case "delete":
					_, err = a.DeleteTag(preview)
				case "settings-read":
					_, err = a.LoadDisplaySettings()
				case "settings-write":
					err = a.SetRegistrationFormVisible(false)
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			type outcome struct {
				op  *application.BackupOperation
				err error
			}
			ready := make(chan outcome, 1)
			backupCtx, stopBackup := context.WithCancel(ctx)
			defer stopBackup()
			go func() { op, err := a.operationGate.BeginBackup(backupCtx); ready <- outcome{op, err} }()
			waitAppGate(t, a, application.ErrOperationsPaused)
			select {
			case <-ready:
				t.Fatal("backup passed unfinished operation")
			default:
			}
			if cancelWait {
				stopBackup()
				select {
				case r := <-ready:
					if r.op != nil || !errors.Is(r.err, context.Canceled) {
						t.Fatalf("cancel %#v", r)
					}
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
				if err := a.SetWorkSort("title_asc"); err != nil {
					t.Fatal("admission not restored", err)
				}
			}
			close(release)
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if cancelWait {
				op, err := a.operationGate.BeginBackup(ctx)
				ready <- outcome{op, err}
			}
			select {
			case r := <-ready:
				if r.err != nil || r.op == nil {
					t.Fatalf("backup %#v", r)
				}
				defer r.op.End()
				if !a.mu.TryLock() {
					t.Fatal("App lock retained")
				}
				a.mu.Unlock()
				end, err := a.workOperations.BeginTagChange(1)
				if err != nil {
					t.Fatal("tag ticket retained", err)
				}
				end()
				if kind == "settings-write" {
					v, err := a.store.DisplaySettings(ctx)
					if err != nil || v.RegistrationFormVisible {
						t.Fatalf("save not finished %#v %v", v, err)
					}
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		})
	}
}

func TestTagSettingsEarlyErrorsReleaseNormalTicket(t *testing.T) {
	a := testApp(t, t.TempDir())
	for _, call := range []func() error{
		func() error { _, e := a.RenameTag(TagDTO{}, "bad"); return e },
		func() error { _, e := a.DeleteTag(TagDeletePreviewDTO{}); return e },
		func() error { _, e := a.LoadTagDeletePreview("bad"); return e },
		func() error { return a.SetWorkListMode("bad") },
		func() error { return a.SetWorkSort("bad") },
	} {
		if err := call(); errorCode(t, err) != "invalid_input" {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		op, err := a.operationGate.BeginBackup(ctx)
		cancel()
		if err != nil {
			t.Fatal("normal ticket leaked", err)
		}
		op.End()
	}
}

type blockingWorkLookup struct {
	application.CoverRepository
	id      int64
	entered chan struct{}
	release chan struct{}
}

func (r blockingWorkLookup) WorkByID(ctx context.Context, id int64) (manga.Work, error) {
	if id == r.id {
		close(r.entered)
		select {
		case <-r.release:
		case <-ctx.Done():
			return manga.Work{}, ctx.Err()
		}
	}
	return r.CoverRepository.WorkByID(ctx, id)
}

func TestAppWorkOperationCrossExclusion(t *testing.T) {
	for _, first := range []string{"open", "select", "select-operation", "remove", "remove-operation"} {
		t.Run(first, func(t *testing.T) {
			directory := t.TempDir()
			a := testApp(t, directory)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			a.ctx = ctx
			if _, err := a.LoadCoverWarnings(); err != nil {
				t.Fatal(err)
			}
			w, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/one", Title: "One"})
			if err != nil {
				t.Fatal(err)
			}
			other, err := a.CreateWork(CreateWorkInput{URL: "https://example.com/two", Title: "Two"})
			if err != nil {
				t.Fatal(err)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			defer func() {
				select {
				case <-release:
				default:
					close(release)
				}
			}()
			a.coverSelectionFinished = func(context.Context, int64, string) {}
			a.opener = application.NewWorkOpener(a.store, func(url string) error {
				if first == "open" && url == w.URL {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				return nil
			}, time.Now)
			var repo application.CoverRepository = a.store
			if strings.HasPrefix(first, "remove") {
				repo = blockingWorkLookup{a.store, w.ID, entered, release}
			}
			a.covers = application.NewCoverImporter(repo, &a.coverOperations, directory, func(context.Context) (string, error) {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return "", ctx.Err()
				}
				return "", nil
			}, time.Now)
			done := make(chan error, 1)
			go func() {
				var err error
				switch first {
				case "open":
					_, err = a.OpenWork(w.ID)
				case "select":
					_, err = a.SelectWorkCover(w.ID)
				case "select-operation":
					_, err = a.SelectWorkCoverWithOperation(w.ID, strings.Repeat("a", 32))
				case "remove":
					_, err = a.RemoveWorkCover(w.ID)
				case "remove-operation":
					_, err = a.RemoveWorkCoverWithOperation(w.ID, strings.Repeat("a", 32))
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if _, err := a.OpenWork(w.ID); errorCode(t, err) != "work_open_in_progress" {
				t.Fatal(err)
			}
			if _, err := a.SelectWorkCover(w.ID); errorCode(t, err) != "cover_busy" {
				t.Fatal(err)
			}
			if _, err := a.RemoveWorkCover(w.ID); errorCode(t, err) != "cover_busy" {
				t.Fatal(err)
			}
			if _, err := a.workOperations.BeginEdit(w.ID); !errors.Is(err, application.ErrWorkBusy) {
				t.Fatal(err)
			}
			if _, err := a.EditWork(w.ID, EditWorkInput{URL: w.URL, Title: w.Title}); errorCode(t, err) != "work_busy" {
				t.Fatal(err)
			}
			if _, err := a.OpenWork(other.ID); err != nil {
				t.Fatal("other work blocked", err)
			}
			close(release)
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			end, err := a.workOperations.BeginEdit(w.ID)
			if err != nil {
				t.Fatal("reservation leaked", err)
			}
			end()
		})
	}
}

func TestBeforeCloseWithImageOperation(t *testing.T) {
	app := NewApp()
	notices := 0
	app.coverBusyNotice = func(context.Context) { notices++ }
	op, err := app.coverOperations.BeginChange(1, true)
	if err != nil {
		t.Fatal(err)
	}
	if !app.beforeClose(context.Background()) || notices != 1 {
		t.Fatal("close not refused")
	}
	if err := op.End(); err != nil {
		t.Fatal(err)
	}
	if app.beforeClose(context.Background()) || notices != 1 {
		t.Fatal("close still refused")
	}
	if _, err := app.coverOperations.BeginChange(1, true); !errors.Is(err, application.ErrCoverClosing) {
		t.Fatal(err)
	}
}
