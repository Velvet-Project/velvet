package processing

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestVerificationBudgetReservesReadersAndKeepsMediaMoving(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		control, _ := controllerIn("high")
		readers, media := 2, 2
		control.SetVerificationLimits(func() (int, int) { return readers, media })
		take := func(work Work) func() {
			t.Helper()
			release, err := control.Wait(t.Context(), work, nil)
			if err != nil {
				t.Fatal(err)
			}
			return release
		}
		checkWait := func(work Work, reason string) {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var got string
			release, err := control.Wait(ctx, work, func(msg string) { got = msg; cancel() })
			if release != nil || !errors.Is(err, context.Canceled) || got != reason {
				t.Fatalf("unexpected %v admission %q (%v)", work, got, err)
			}
		}
		first, second := take(Generation), take(Fingerprinting)
		const waiting = "Waiting for library verification."
		checkWait(Backfill, waiting)
		a, b := take(Hashing), take(Hashing)
		checkWait(Hashing, waiting)
		take(Metadata)()
		take(Gate)()
		readers = 6
		var extra []func()
		for range 4 {
			extra = append(extra, take(Hashing))
		}
		if control.inUse() != 8 {
			t.Fatal("failed to fill high budget")
		}
		readers, media = 2, 1
		checkWait(Generation, waiting)
		if control.inUse() != 8 {
			t.Fatal("interrupted existing operation")
		}
		for _, release := range extra {
			release()
		}
		second()
		checkWait(Fingerprinting, waiting)
		first()
		take(Fingerprinting)()
		take(Generation)()
		take(Backfill)()
		control.SetPlaybackLimit(func() int { return 0 })
		checkWait(Generation, "Waiting for playback to catch up.")
		a()
		b()
		checkWait(Hashing, "Waiting for playback to catch up.")
		control.SetPlaybackLimit(func() int { return 1 })
		take(Hashing)()
		control.SetPlaybackLimit(nil)
		readers, media = 0, 0
		for range 4 {
			defer take(Generation)()
		}
	})
}

func TestVerificationRespectsOperatorPolicy(t *testing.T) {
	for _, mode := range []string{"low", "standard", "high", "invalid"} {
		base := budgetFor(mode)
		if base.forVerification(0, 0) != base {
			t.Fatalf("changed idle %s", mode)
		}
		for _, n := range []int{2, 4, 6} {
			b := base.forVerification(n, 2)
			if b.total > base.total || b.share(Hashing).cap > base.share(Hashing).cap || (base.total <= 1 && base != b) {
				t.Fatalf("exceeded %s: %+v", mode, b)
			}
		}
	}
	synctest.Test(t, func(t *testing.T) {
		control, store := controllerIn("standard")
		control.SetVerificationLimits(func() (int, int) { return 6, 2 })
		store.set(storage.ProcessingPolicy{Mode: "standard", Paused: true}, nil)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if release, err := control.Wait(ctx, Hashing, nil); release != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("manual pause bypassed")
		}
	})
}

func TestStalledVerificationOnlyBorrowsAvailableHashCapacity(t *testing.T) {
	for _, mode := range []string{"standard", "high"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, _ := controllerIn(mode)
				c.SetVerificationLimits(func() (int, int) { return 2, 2 })
				take := func(work Work, want bool) func() {
					t.Helper()
					ctx, cancel := context.WithTimeout(t.Context(), time.Second)
					defer cancel()
					release, err := c.Wait(ctx, work, nil)
					if (release != nil) != want || (!want && !errors.Is(err, context.DeadlineExceeded)) {
						t.Fatalf("%s grant = %v, want %v (%v)", work, release != nil, want, err)
					}
					return release
				}
				defer take(Generation, true)()
				draining := take(Fingerprinting, true)
				defer take(Hashing, true)()
				defer take(Hashing, true)()
				c.SetVerificationLimits(func() (int, int) { return 3, 1 })
				c.SetPlaybackLimit(func() int { return 1 })
				take(Hashing, false)
				c.SetPlaybackLimit(nil)
				spare := take(Hashing, mode == "high")
				draining()
				if mode == "standard" {
					spare = take(Hashing, true)
				}
				take(Hashing, false)
				take(Fingerprinting, false)
				spare()
				take(Generation, false)
			})
		})
	}
}
