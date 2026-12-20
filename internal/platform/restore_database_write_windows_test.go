package platform

import (
	"errors"
	"os"
	"testing"
)

func TestPreparedDatabaseWriteReleaseUnconfirmed(t *testing.T) {
	ctx := t.Context()
	root, _ := holdRestoreArchiveTestStorage(t)
	p, err := CreateRestorePreparation(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.work.Close() })
	f, err := p.CreateFile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if _, err := f.Write([]byte("DB")); err != nil {
		t.Fatal(err)
	}
	expected, err := f.observePlanFile()
	if err != nil {
		t.Fatal(err)
	}
	p.writeDB = f // Model the permit created by verified image placement.
	use, err := p.BeginDatabaseWrite(ctx, expected)
	if err != nil {
		t.Fatal(err)
	}
	alias := use.IO()
	fault := errors.New("unconfirmed VFS release")
	if err := use.End(false, fault); !errors.Is(err, fault) || !errors.Is(err, ErrRestoreDatabaseWriteRelease) {
		t.Fatalf("write release: %v", err)
	}
	if _, err := alias.WriteAt([]byte("X"), 0); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("revoked I/O alias: %v", err)
	}
	if err := use.End(true, nil); !errors.Is(err, ErrRestoreDatabaseWriteUnavailable) {
		t.Fatalf("repeated release: %v", err)
	}
	if _, err := p.BeginDatabaseWrite(ctx, expected); !errors.Is(err, fault) {
		t.Fatalf("restarted write use: %v", err)
	}
	if _, err := p.Cleanup(nil); !errors.Is(err, fault) || f.ReleaseResult().CloseAttempted {
		t.Fatalf("cleanup touched retained preparation: %+v, %v", f.ReleaseResult(), err)
	}
	got := make([]byte, 2)
	if _, err := f.ReadAt(got, 0); err != nil || string(got) != "DB" {
		t.Fatalf("retained DB: %q, %v", got, err)
	}
}
