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
	root, ctx, command := startupRestoreProcessFixture(t)
	killStartupRestoreChild(t, ctx, command("switch"), "old DB retired", func() {
		requireStartupRestoreLockHeld(t, root)
	})
	live := filepath.Join(root, "manga.sqlite")
	if _, err := os.Lstat(live); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ordinary DB must be absent at the checkpoint: %v", err)
	}
	old := startupRestoreIdentity(t, filepath.Join(root, "restore-retired", startupRestoreID, "manga.sqlite"))
	active := filepath.Join(root, restore.ActiveDirectory, restore.PlanName)
	plan, err := os.ReadFile(active)
	if err != nil {
		t.Fatal(err)
	}
	planIdentity := startupRestoreIdentity(t, active)
	archived := filepath.Join(root, "restore-records", "rolled-back", startupRestoreID, restore.PlanName)
	killStartupRestoreChild(t, ctx, command("recover"), "records archived before DB open", func() {
		requireStartupRestoreLockHeld(t, root)
		if got := startupRestoreIdentity(t, live); got != old {
			t.Fatalf("recovery did not restore the original DB: got %+v, want %+v", got, old)
		}
		if got := startupRestoreIdentity(t, archived); got != planIdentity {
			t.Fatalf("archive replaced the plan: got %+v, want %+v", got, planIdentity)
		}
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
	if got, err := os.ReadFile(archived); err != nil || string(got) != string(plan) {
		t.Fatalf("archive was not preserved: %v", err)
	}
	staged := filepath.Join(root, ".manga-update-backup-db-"+startupWorkspaceID, ".manga-update-restore-"+startupStagedID+".partial")
	if got, err := os.ReadFile(staged); err != nil || string(got) != "synthetic staged DB" {
		t.Fatalf("staged DB was not preserved: %v", err)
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
	case "switch", "complete-switch":
		interruptStartupRestoreSwitch(t, root, mode == "complete-switch")
	case "recover", "restart":
		app := NewApp()
		app.dataDirectory = func() (string, error) { return root, nil }
		err := runApplication(app, platform.AcquireStorageLock, application.RecoverRestoreOnStartup, func(app *App) error {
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
		if err != nil {
			t.Fatal(err)
		}
	default:
		t.Fatal("unknown startup restore fixture mode")
	}
}

func interruptStartupRestoreSwitch(t *testing.T, root string, completed bool) {
	t.Helper()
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
	if completed {
		createStartupRestoreDB(t, staged)
	} else if err := os.WriteFile(staged, []byte("synthetic staged DB"), 0600); err != nil {
		t.Fatal(err)
	}
	oldID, newID := startupRestoreIdentity(t, live), startupRestoreIdentity(t, staged)
	var imageRecord string
	if completed {
		coverID := createStartupRestoreCover(t, root, staged)
		imageRecord = fmt.Sprintf(`{"imageId":%q,"stagedId":%q,"identity":{"volumeSerial":%q,"fileId":%q}}`,
			startupImageID, startupImageStageID, coverID.VolumeSerial, coverID.FileID)
	}
	body := fmt.Sprintf(`{"version":1,"restoreId":%q,"workspaceId":%q,"oldDatabase":{"volumeSerial":%q,"fileId":%q},"oldCovers":null,"newDatabase":{"stagedId":%q,"identity":{"volumeSerial":%q,"fileId":%q}},"newImages":[%s]}`,
		startupRestoreID, startupWorkspaceID, oldID.VolumeSerial, oldID.FileID, startupStagedID, newID.VolumeSerial, newID.FileID, imageRecord)
	if err := os.WriteFile(filepath.Join(active, restore.PlanName), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(live, filepath.Join(retired, "manga.sqlite")); err != nil {
		t.Fatal(err)
	}
	if !completed {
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
	var pngBody bytes.Buffer
	if err := png.Encode(&pngBody, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(covers, startupImageID+".png")
	if err := os.WriteFile(path, pngBody.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	id := startupRestoreIdentity(t, path)
	digest := sha256.Sum256(pngBody.Bytes())
	db, err := sql.Open("sqlite", databasePath)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`INSERT INTO managed_covers(id,state,volume_serial,file_id,byte_size,sha256) VALUES (?,'ready',?,?,?,?)`,
		startupImageID, id.VolumeSerial, id.FileID, pngBody.Len(), digest[:])
	if err := errors.Join(err, db.Close()); err != nil {
		t.Fatal(err)
	}
	return id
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
