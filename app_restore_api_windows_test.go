package main

import (
	"testing"
)

func TestRestorePublicAPIRejectsMissingOrCancelledSelection(t *testing.T) {
	a := NewApp()
	if _, err := a.SelectRestoreArchive(); err == nil {
		t.Fatal("selection admitted before startup")
	}
	if got := a.StartRestore("unknown"); got.Status != "rejected" {
		t.Fatalf("start before startup: %+v", got)
	}
	a = testApp(t, backupAppRoot(t))
	a.restoreSelection = &restoreArchiveChoice{id: "current"}
	if a.CancelRestoreSelection("previous") || !a.CancelRestoreSelection("current") {
		t.Fatal("confirmation cancellation did not distinguish selection IDs")
	}
	if got := a.StartRestore("current"); got.Status != "rejected" || a.restoreStoreCloseAttempted {
		t.Fatalf("cancelled selection: %+v", got)
	}
}

func TestRestorePublicAPIRequiresRestartWhenStoreIsStopped(t *testing.T) {
	a := testApp(t, backupAppRoot(t))
	if _, err := a.LoadCoverWarnings(); err != nil {
		t.Fatal(err)
	}
	a.restoreSelection = &restoreArchiveChoice{id: "current"}
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	if got := a.StartRestore("current"); got.Status != "restart_required" || a.restoreStoreCloseAttempted {
		t.Fatalf("stopped store: %+v", got)
	}
}
