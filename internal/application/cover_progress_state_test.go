package application

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCoverProgressTimingIdentityAndCopies(t *testing.T) {
	var progress CoverProgressState
	now := time.Now()
	progress.now = func() time.Time { return now }
	id := strings.Repeat("a", 32)
	notify, finish, ok := progress.Begin(id, 7, "select")
	if !ok || len(progress.Snapshot()) != 0 {
		t.Fatal("unobserved request published")
	}
	notify(CoverProgressChoosing)
	now = now.Add(time.Minute)
	if got := progress.Snapshot(); len(got) != 1 || got[0].Timed || got[0].ElapsedMilliseconds != 0 {
		t.Fatal(got)
	}
	_, duplicateFinish, ok := progress.Begin(id, 8, "remove")
	duplicateFinish()
	if ok || len(progress.Snapshot()) != 1 {
		t.Fatal("duplicate replaced or retired first request")
	}
	notify(CoverProgressGenerating)
	now = now.Add(1234 * time.Millisecond)
	notify(CoverProgressReleasing)
	got := progress.Snapshot()
	want := CoverProgressObservation{OperationID: id, WorkID: 7, Kind: "select", Stage: "releasing", Timed: true, ElapsedMilliseconds: 1234}
	if len(got) != 1 || got[0] != want {
		t.Fatal(got, want)
	}
	got[0].Stage = "caller mutation"
	if progress.Snapshot()[0] != want {
		t.Fatal("mutable snapshot")
	}
	finish()
	// A stale callback/finish may not change a reused ID's new entry.
	other, otherFinish, ok := progress.Begin(id, 8, "remove")
	if !ok {
		t.Fatal("completed entry retained")
	}
	other(CoverProgressChecking)
	now = now.Add(2 * time.Second)
	notify(CoverProgressSaving)
	finish()
	if got := progress.Snapshot(); len(got) != 1 || got[0].Stage != "checking" || got[0].ElapsedMilliseconds != 2000 {
		t.Fatal(got)
	}
	otherFinish()
	if got := progress.Snapshot(); got == nil || len(got) != 0 {
		t.Fatal(got)
	}
}

func TestCoverProgressConcurrentReadAndFinish(t *testing.T) {
	var progress CoverProgressState
	var wg sync.WaitGroup
	for _, id := range []string{strings.Repeat("a", 32), strings.Repeat("b", 32)} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			notify, finish, ok := progress.Begin(id, 1, "remove")
			if !ok {
				t.Error("independent ID rejected")
				return
			}
			defer finish()
			for range 100 {
				notify(CoverProgressChecking)
				_ = progress.Snapshot()
			}
		}()
	}
	wg.Wait()
	if !reflect.DeepEqual(progress.Snapshot(), []CoverProgressObservation{}) {
		t.Fatal(progress.Snapshot())
	}
}
