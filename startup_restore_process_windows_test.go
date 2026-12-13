package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"unsafe"

	"github.com/asam-masa/manga-update-manager/internal/application"
	"github.com/asam-masa/manga-update-manager/internal/platform"
	"github.com/asam-masa/manga-update-manager/internal/restore"
	"github.com/asam-masa/manga-update-manager/internal/storage"
	"golang.org/x/sys/windows"
)

const (
	startupRestoreMode  = "MANGA_TEST_STARTUP_RESTORE_MODE"
	startupRestoreKey   = "MANGA_TEST_STARTUP_RESTORE_KEY"
	startupRestoreMark  = ".synthetic-startup-restore"
	startupRestoreID    = "11111111111111111111111111111111"
	startupWorkspaceID  = "22222222222222222222222222222222"
	startupStagedID     = "33333333333333333333333333333333"
	startupImageID      = "44444444444444444444444444444444"
	startupImageStageID = "55555555555555555555555555555555"
)

func startupRestoreProcessFixture(t *testing.T) (string, context.Context, func(string) *exec.Cmd) {
	t.Helper()
	root := canonicalAppTestDirectory(t)
	key := rand.Text()
	if err := os.WriteFile(filepath.Join(root, startupRestoreMark), []byte(key), 0600); err != nil {
		t.Fatal(err)
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	command := func(mode string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, executable, "-test.run=^TestStartupRestoreProcessHelper$")
		cmd.Dir = root
		cmd.Env = append(os.Environ(), startupRestoreMode+"="+mode, startupRestoreKey+"="+key)
		return cmd
	}
	return root, ctx, command
}

func TestStartupRestoreAfterProcessInterruption(t *testing.T) {
	t.Run("database only", func(t *testing.T) { verifyStartupRestoreRollback(t, "switch", "old DB retired") })
	t.Run("with covers", func(t *testing.T) { verifyStartupRestoreRollback(t, "image-switch", "new cover placed") })
	t.Run("new DB before completion", func(t *testing.T) {
		verifyStartupRestoreRollback(t, "database-switch", "new DB placed")
	})
}

const startupOldCoverName = "66666666666666666666666666666666.png"

func verifyStartupRestoreRollback(t *testing.T, mode, checkpoint string) {
	t.Helper()
	root, ctx, command := startupRestoreProcessFixture(t)
	killStartupRestoreChild(t, ctx, command(mode), checkpoint, func() {
		requireStartupRestoreLockHeld(t, root)
	})
	live := filepath.Join(root, "manga.sqlite")
	staged := filepath.Join(root, ".manga-update-backup-db-"+startupWorkspaceID, ".manga-update-restore-"+startupStagedID+".partial")
	newDBPath := staged
	expectedAbsent := live
	if mode == "database-switch" {
		newDBPath = live
		expectedAbsent = staged
	}
	if _, err := os.Lstat(expectedAbsent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected DB placement at the checkpoint: %s: %v", expectedAbsent, err)
	}
	newDBID := startupRestoreIdentity(t, newDBPath)
	newDBBody, err := os.ReadFile(newDBPath)
	if err != nil {
		t.Fatal(err)
	}
	checkStagedDB := func() {
		t.Helper()
		if id := startupRestoreIdentity(t, staged); id != newDBID {
			t.Fatalf("staged DB changed identity: got %+v, want %+v", id, newDBID)
		}
		if body, err := os.ReadFile(staged); err != nil || !bytes.Equal(body, newDBBody) {
			t.Fatalf("staged DB changed contents: %v", err)
		}
	}
	old := startupRestoreIdentity(t, filepath.Join(root, "restore-retired", startupRestoreID, "manga.sqlite"))
	active := filepath.Join(root, restore.ActiveDirectory, restore.PlanName)
	if _, err := os.Lstat(filepath.Join(filepath.Dir(active), restore.CompletionName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completion record exists or absence is unconfirmed: %v", err)
	}
	plan, err := os.ReadFile(active)
	if err != nil {
		t.Fatal(err)
	}
	planIdentity := startupRestoreIdentity(t, active)
	archived := filepath.Join(root, "restore-records", "rolled-back", startupRestoreID, restore.PlanName)
	checkArchive := func() {
		t.Helper()
		if got := startupRestoreIdentity(t, archived); got != planIdentity {
			t.Fatalf("archive replaced the plan: got %+v, want %+v", got, planIdentity)
		}
		if got, err := os.ReadFile(archived); err != nil || !bytes.Equal(got, plan) {
			t.Fatalf("archive was not preserved: %v", err)
		}
	}
	var checkCovers func()
	if mode == "image-switch" || mode == "database-switch" {
		checkCovers = startupRollbackCoverCheck(t, root)
	}
	killStartupRestoreChild(t, ctx, command("recover"), "records archived before DB open", func() {
		requireStartupRestoreLockHeld(t, root)
		if got := startupRestoreIdentity(t, live); got != old {
			t.Fatalf("recovery did not restore the original DB: got %+v, want %+v", got, old)
		}
		checkArchive()
		if checkCovers != nil {
			checkCovers()
		}
		checkStagedDB()
	})
	if output, err := command("restart").CombinedOutput(); err != nil {
		t.Fatalf("restart: %v\n%s", err, output)
	}
	if got := startupRestoreIdentity(t, live); got != old {
		t.Fatalf("restart changed DB identity: got %+v, want %+v", got, old)
	}
	if _, err := os.Lstat(filepath.Dir(active)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("active records reappeared: %v", err)
	}
	checkArchive()
	if checkCovers != nil {
		checkCovers()
	}
	checkStagedDB()
}

func startupRollbackCoverCheck(t *testing.T, root string) func() {
	t.Helper()
	covers := filepath.Join(root, "covers")
	retired := filepath.Join(root, "restore-retired", startupRestoreID, "covers")
	newCover := filepath.Join(covers, startupImageID+".png")
	staged := filepath.Join(root, ".manga-update-backup-db-"+startupWorkspaceID, ".manga-update-restore-"+startupImageStageID+".partial")
	originalDirectory := startupRestoreIdentity(t, retired)
	type coverSnapshot struct {
		path string
		id   restore.FileIdentity
		body []byte
	}
	var snapshots []coverSnapshot
	for source, destination := range map[string]string{
		filepath.Join(retired, startupOldCoverName): filepath.Join(covers, startupOldCoverName),
		newCover: staged,
	} {
		body, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		snapshots = append(snapshots, coverSnapshot{destination, startupRestoreIdentity(t, source), body})
	}
	return func() {
		t.Helper()
		if id := startupRestoreIdentity(t, covers); id != originalDirectory {
			t.Fatalf("old covers directory was not restored: got %+v, want %+v", id, originalDirectory)
		}
		for _, file := range snapshots {
			if id := startupRestoreIdentity(t, file.path); id != file.id {
				t.Fatalf("cover %s changed identity: got %+v, want %+v", file.path, id, file.id)
			}
			if body, err := os.ReadFile(file.path); err != nil || !bytes.Equal(body, file.body) {
				t.Fatalf("cover %s changed contents: %v", file.path, err)
			}
		}
		for _, path := range []string{retired, newCover} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("previous cover location remains or is unconfirmed: %s: %v", path, err)
			}
		}
	}
}

func TestStartupKeepsCompletedRestoreAfterProcessInterruption(t *testing.T) {
	root, ctx, command := startupRestoreProcessFixture(t)
	killStartupRestoreChild(t, ctx, command("complete-switch"), "completion record written", func() {
		requireStartupRestoreLockHeld(t, root)
	})
	live := filepath.Join(root, "manga.sqlite")
	retired := filepath.Join(root, "restore-retired", startupRestoreID, "manga.sqlite")
	archive := filepath.Join(root, "restore-records", "completed", startupRestoreID)
	active := filepath.Join(root, restore.ActiveDirectory)
	newID, oldID := startupRestoreIdentity(t, live), startupRestoreIdentity(t, retired)
	cover := filepath.Join(root, "covers", startupImageID+".png")
	coverID := startupRestoreIdentity(t, cover)
	coverBody, err := os.ReadFile(cover)
	if err != nil {
		t.Fatal(err)
	}
	type recordSnapshot struct {
		name string
		id   restore.FileIdentity
		body string
	}
	var records []recordSnapshot
	for _, name := range []string{restore.PlanName, restore.CompletionName} {
		path := filepath.Join(active, name)
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, recordSnapshot{name, startupRestoreIdentity(t, path), string(body)})
	}
	checkRecovered := func() {
		t.Helper()
		if got := startupRestoreIdentity(t, live); got != newID {
			t.Fatalf("new DB identity changed: got %+v, want %+v", got, newID)
		}
		if got := startupRestoreIdentity(t, retired); got != oldID {
			t.Fatalf("retired DB identity changed: got %+v, want %+v", got, oldID)
		}
		if got := startupRestoreIdentity(t, cover); got != coverID {
			t.Fatalf("cover identity changed: got %+v, want %+v", got, coverID)
		}
		if body, err := os.ReadFile(cover); err != nil || !bytes.Equal(body, coverBody) {
			t.Fatalf("cover contents changed: %v", err)
		}
		if _, err := os.Lstat(active); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("active records remain or cannot be observed: %v", err)
		}
		for _, record := range records {
			path := filepath.Join(archive, record.name)
			if got := startupRestoreIdentity(t, path); got != record.id {
				t.Fatalf("archived %s identity changed: got %+v, want %+v", record.name, got, record.id)
			}
			if body, err := os.ReadFile(path); err != nil || string(body) != record.body {
				t.Fatalf("archived %s contents changed: %v", record.name, err)
			}
		}
	}
	killStartupRestoreChild(t, ctx, command("recover"), "records archived before DB open", func() {
		requireStartupRestoreLockHeld(t, root)
		checkRecovered()
	})
	if output, err := command("restart").CombinedOutput(); err != nil {
		t.Fatalf("restart: %v\n%s", err, output)
	}
	checkRecovered()
}

func TestStartupStopsOnDamagedRestoreCompletion(t *testing.T) {
	root, ctx, command := startupRestoreProcessFixture(t)
	killStartupRestoreChild(t, ctx, command("complete-switch"), "completion record written", func() {
		requireStartupRestoreLockHeld(t, root)
	})
	active := filepath.Join(root, restore.ActiveDirectory)
	completion := filepath.Join(active, restore.CompletionName)
	if err := os.WriteFile(completion, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	type snapshot struct {
		path string
		id   restore.FileIdentity
		body []byte
	}
	var originals []snapshot
	for _, path := range []string{
		filepath.Join(root, "manga.sqlite"),
		filepath.Join(root, "restore-retired", startupRestoreID, "manga.sqlite"),
		filepath.Join(root, "covers", startupImageID+".png"),
		filepath.Join(active, restore.PlanName),
		completion,
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		originals = append(originals, snapshot{path, startupRestoreIdentity(t, path), body})
	}
	if output, err := command("reject-damaged-completion").CombinedOutput(); err != nil {
		t.Fatalf("startup rejection: %v\n%s", err, output)
	}
	for _, file := range originals {
		if got := startupRestoreIdentity(t, file.path); got != file.id {
			t.Fatalf("%s changed identity: got %+v, want %+v", file.path, got, file.id)
		}
		if body, err := os.ReadFile(file.path); err != nil || !bytes.Equal(body, file.body) {
			t.Fatalf("%s changed contents: %v", file.path, err)
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "restore-records")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("archive root appeared or could not be observed: %v", err)
	}
}

func requireStartupRestoreLockHeld(t *testing.T, root string) {
	t.Helper()
	lock, err := platform.AcquireStorageLock(root)
	if lock != nil {
		_ = lock.Close()
	}
	if !errors.Is(err, platform.ErrStorageInUse) {
		t.Fatalf("child did not hold storage exclusively: %v", err)
	}
}

func killStartupRestoreChild(t *testing.T, ctx context.Context, cmd *exec.Cmd, checkpoint string, check func()) {
	t.Helper()
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	line, err := bufio.NewReader(output).ReadString('\n')
	if err != nil || line != checkpoint+"\n" {
		t.Fatalf("child missed checkpoint %q: %q, %v", checkpoint, line, err)
	}
	check()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) || ctx.Err() != nil {
		t.Fatalf("expected forced child termination: %v, context=%v", err, ctx.Err())
	}
}

func TestStartupRestoreProcessHelper(t *testing.T) {
	mode := os.Getenv(startupRestoreMode)
	if mode == "" {
		return
	}
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	mark, err := os.ReadFile(filepath.Join(root, startupRestoreMark))
	if key := os.Getenv(startupRestoreKey); err != nil || key == "" || string(mark) != key {
		t.Fatal("refusing to operate outside the synthetic fixture")
	}
	switch mode {
	case "switch", "complete-switch", "image-switch", "database-switch":
		interruptStartupRestoreSwitch(t, root, mode)
	case "recover", "restart", "reject-damaged-completion":
		app := NewApp()
		app.dataDirectory = func() (string, error) { return root, nil }
		err := runApplication(app, platform.AcquireStorageLock, application.RecoverRestoreOnStartup, func(app *App) error {
			if mode == "reject-damaged-completion" {
				t.Fatal("normal startup ran with a damaged completion record")
			}
			if mode == "recover" {
				if app.store != nil {
					t.Fatal("normal DB was opened before the checkpoint")
				}
				pauseStartupRestoreChild(t, "records archived before DB open")
			}
			app.startup(context.Background())
			if app.store == nil {
				t.Fatal("normal DB connection did not start")
			}
			return nil
		})
		if mode == "reject-damaged-completion" {
			var stopped *startupRestoreError
			if !errors.As(err, &stopped) || !errors.Is(err, restore.ErrInvalidRecord) {
				t.Fatalf("expected startup to stop on invalid restore record: %v", err)
			}
			return
		}
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("unknown startup restore fixture mode")
	}
}

func interruptStartupRestoreSwitch(t *testing.T, root, mode string) {
	t.Helper()
	completed := mode == "complete-switch"
	withRollbackCovers := mode == "image-switch" || mode == "database-switch"
	lock, err := platform.AcquireStorageLock(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	live := filepath.Join(root, "manga.sqlite")
	createStartupRestoreDB(t, live)
	workspace := filepath.Join(root, ".manga-update-backup-db-"+startupWorkspaceID)
	staged := filepath.Join(workspace, ".manga-update-restore-"+startupStagedID+".partial")
	retired := filepath.Join(root, "restore-retired", startupRestoreID)
	active := filepath.Join(root, restore.ActiveDirectory)
	for _, path := range []string{workspace, retired, active} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if completed || mode == "database-switch" {
		createStartupRestoreDB(t, staged)
	} else if err := os.WriteFile(staged, []byte("synthetic staged DB"), 0600); err != nil {
		t.Fatal(err)
	}
	oldID, newID := startupRestoreIdentity(t, live), startupRestoreIdentity(t, staged)
	covers := filepath.Join(root, "covers")
	stagedCover := filepath.Join(workspace, ".manga-update-restore-"+startupImageStageID+".partial")
	oldCovers := "null"
	var imageRecord string
	if completed {
		coverID := createStartupRestoreCover(t, root, staged)
		imageRecord = fmt.Sprintf(`{"imageId":%q,"stagedId":%q,"identity":{"volumeSerial":%q,"fileId":%q}}`,
			startupImageID, startupImageStageID, coverID.VolumeSerial, coverID.FileID)
	} else if withRollbackCovers {
		if err := os.Mkdir(covers, 0700); err != nil {
			t.Fatal(err)
		}
		writeStartupRestorePNG(t, filepath.Join(covers, startupOldCoverName), color.RGBA{R: 255, A: 255})
		writeStartupRestorePNG(t, stagedCover, color.RGBA{B: 255, A: 255})
		oldCoverID := startupRestoreIdentity(t, covers)
		newCoverID := startupRestoreIdentity(t, stagedCover)
		oldCovers = fmt.Sprintf(`{"volumeSerial":%q,"fileId":%q}`, oldCoverID.VolumeSerial, oldCoverID.FileID)
		imageRecord = fmt.Sprintf(`{"imageId":%q,"stagedId":%q,"identity":{"volumeSerial":%q,"fileId":%q}}`,
			startupImageID, startupImageStageID, newCoverID.VolumeSerial, newCoverID.FileID)
	}
	body := fmt.Sprintf(`{"version":1,"restoreId":%q,"workspaceId":%q,"oldDatabase":{"volumeSerial":%q,"fileId":%q},"oldCovers":%s,"newDatabase":{"stagedId":%q,"identity":{"volumeSerial":%q,"fileId":%q}},"newImages":[%s]}`,
		startupRestoreID, startupWorkspaceID, oldID.VolumeSerial, oldID.FileID, oldCovers, startupStagedID, newID.VolumeSerial, newID.FileID, imageRecord)
	if err := os.WriteFile(filepath.Join(active, restore.PlanName), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(live, filepath.Join(retired, "manga.sqlite")); err != nil {
		t.Fatal(err)
	}
	if !completed {
		if withRollbackCovers {
			if err := os.Rename(covers, filepath.Join(retired, "covers")); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(covers, 0700); err != nil {
				t.Fatal(err)
			}
			liveCover := filepath.Join(covers, startupImageID+".png")
			if err := os.Rename(stagedCover, liveCover); err != nil {
				t.Fatal(err)
			}
			if mode == "database-switch" {
				body, err := os.ReadFile(liveCover)
				if err != nil {
					t.Fatal(err)
				}
				writeStartupRestoreCoverRow(t, staged, startupRestoreIdentity(t, liveCover), body)
				if err := os.Rename(staged, live); err != nil {
					t.Fatal(err)
				}
				pauseStartupRestoreChild(t, "new DB placed")
				return
			}
			pauseStartupRestoreChild(t, "new cover placed")
			return
		}
		pauseStartupRestoreChild(t, "old DB retired")
		return
	}
	if err := os.Rename(staged, live); err != nil {
		t.Fatal(err)
	}
	completion := fmt.Sprintf(`{"version":1,"restoreId":%q,"planSha256":"%x"}`, startupRestoreID, sha256.Sum256([]byte(body)))
	if err := os.WriteFile(filepath.Join(active, restore.CompletionName), []byte(completion), 0600); err != nil {
		t.Fatal(err)
	}
	pauseStartupRestoreChild(t, "completion record written")
}

func createStartupRestoreCover(t *testing.T, root, databasePath string) restore.FileIdentity {
	t.Helper()
	covers := filepath.Join(root, "covers")
	if err := os.Mkdir(covers, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(covers, startupImageID+".png")
	pngBody := writeStartupRestorePNG(t, path, color.RGBA{B: 255, A: 255})
	id := startupRestoreIdentity(t, path)
	writeStartupRestoreCoverRow(t, databasePath, id, pngBody)
	return id
}

func writeStartupRestoreCoverRow(t *testing.T, databasePath string, id restore.FileIdentity, pngBody []byte) {
	t.Helper()
	digest := sha256.Sum256(pngBody)
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO managed_covers(id,state,volume_serial,file_id,byte_size,sha256) VALUES (?,'ready',?,?,?,?)`,
		startupImageID, id.VolumeSerial, id.FileID, len(pngBody), digest[:])
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
}

func writeStartupRestorePNG(t *testing.T, path string, pixel color.RGBA) []byte {
	t.Helper()
	var body bytes.Buffer
	cover := image.NewRGBA(image.Rect(0, 0, 1, 1))
	cover.SetRGBA(0, 0, pixel)
	if err := png.Encode(&body, cover); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func createStartupRestoreDB(t *testing.T, path string) {
	t.Helper()
	db, err := storage.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func pauseStartupRestoreChild(t *testing.T, checkpoint string) {
	t.Helper()
	if _, err := fmt.Fprintln(os.Stdout, checkpoint); err != nil {
		t.Fatal(err)
	}
	_, err := bufio.NewReader(os.Stdin).ReadByte()
	t.Fatalf("child was released instead of terminated: %v", err)
}

func startupRestoreIdentity(t *testing.T, path string) restore.FileIdentity {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var identity platform.BackupWorkDirectoryIdentity
	err = windows.GetFileInformationByHandleEx(windows.Handle(file.Fd()), windows.FileIdInfo, (*byte)(unsafe.Pointer(&identity)), uint32(unsafe.Sizeof(identity)))
	if err := errors.Join(err, file.Close()); err != nil {
		t.Fatal(err)
	}
	return restore.FileIdentity{VolumeSerial: fmt.Sprintf("%016x", identity.VolumeSerial), FileID: fmt.Sprintf("%x", identity.FileID)}
}
