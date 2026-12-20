package processing

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPlaybackBudgetDrainsAndRecovers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		control, _ := controllerIn("high")
		var limit atomic.Int32
		limit.Store(-1)
		control.SetPlaybackLimit(func() int { return int(limit.Load()) })
		take := func(work Work) func() {
			t.Helper()
			release, err := control.Wait(t.Context(), work, nil)
			if err != nil {
				t.Fatal(err)
			}
			return release
		}
		first, second := take(Generation), take(Generation)
		limit.Store(0)
		// Network work and scan discovery are independent of the cap.
		take(Metadata)()
		take(Gate)()
		var reason string
		admitted := make(chan func(), 1)
		next := func(work Work) {
			release, err := control.Wait(t.Context(), work, func(s string) { reason = s })
			if err != nil {
				t.Error(err)
			}
			admitted <- release
		}
		go next(Fingerprinting)
		synctest.Wait()
		if len(admitted) != 0 || control.inUse() != 2 || reason != "Waiting for playback to catch up." {
			t.Fatalf("existing work did not drain normally, reason %q", reason)
		}
		limit.Store(1)
		first()
		synctest.Wait()
		if len(admitted) != 0 {
			t.Fatal("a fingerprint bypassed the shared media limit")
		}
		hash := take(Hashing)
		second()
		fingerprint := <-admitted
		go next(Generation)
		synctest.Wait()
		if len(admitted) != 0 {
			t.Fatal("generation bypassed the fingerprint")
		}
		// No permit release, policy change, or wake signal is required.
		limit.Store(2)
		time.Sleep(policyRefreshInterval)
		generator := <-admitted
		go next(Generation)
		synctest.Wait()
		if len(admitted) != 0 {
			t.Fatal("recovery admitted a third media job")
		}
		limit.Store(-1)
		time.Sleep(policyRefreshInterval)
		(<-admitted)()
		fingerprint()
		hash()
		generator()
		if reason != "" || control.inUse() != 0 {
			t.Fatalf("recovery left %d permits, reason %q", control.inUse(), reason)
		}
	})
}

func TestPlaybackBudgetPreservesPolicyAndCancellation(t *testing.T) {
	for _, mode := range []string{"low", "standard", "high"} {
		control, store := controllerIn(mode)
		control.SetPlaybackLimit(func() int { return 0 })
		ctx, cancel := context.WithCancel(t.Context())
		release, err := control.Wait(ctx, Backfill, func(string) { cancel() })
		if !errors.Is(err, context.Canceled) || release != nil || control.waitingFor(Backfill) != 0 || control.inUse() != 0 {
			t.Fatalf("%s cancelled wait leaked a slot: %v", mode, err)
		}
		store.set(storage.ProcessingPolicy{Mode: mode, Paused: true}, nil)
		control.sampled = time.Time{}
		control.SetPlaybackLimit(func() int { return -1 })
		if release, reason := control.try(t.Context(), Generation); release != nil || reason != "Background work is paused by an administrator." {
			t.Fatalf("%s recovery overrode the manual pause: %q", mode, reason)
		}
	}
	for _, n := range []int{1, 2} {
		if b := budgetFor("low").forPlayback(n); b != budgetFor("low") {
			t.Fatalf("low mode changed during recovery: %+v", b)
		}
		if b := budgetFor("unknown").forPlayback(n); b.total != 0 {
			t.Fatal("invalid policy admitted work")
		}
	}
}
