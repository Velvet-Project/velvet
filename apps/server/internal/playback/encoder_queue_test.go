package playback

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func TestEncoderQueuePriority(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var q encoderQueue
		var waiters, starts atomic.Int32
		pool := make(chan struct{}, 1)
		slot := func(name string, interactive bool) *encoderSlot {
			s := newEncoderSlot(pool, name, interactive)
			s.queue, s.waiters, s.starts = &q, &waiters, &starts
			return s
		}
		holder := slot("holder", true)
		if err := holder.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		got := make(chan *encoderSlot, 5)
		var low atomic.Bool
		for _, name := range []string{"download", "refill", "low", "start", "start2"} {
			s := slot(name, name != "download")
			go func() {
				var err error
				switch name {
				case "refill":
					err = s.resume(t.Context())
				case "low":
					err = s.take(t.Context(), false, nil, func() bool { return false }, func() (bool, bool) { return low.Load(), false }, nil)
				default:
					err = s.acquire(t.Context())
				}
				if err != nil {
					t.Error(err)
					return
				}
				got <- s
			}()
			synctest.Wait()
		}
		if waiters.Load() != 4 || starts.Load() != 2 {
			t.Fatal("incorrect initial pressure")
		}
		low.Store(true)
		time.Sleep(time.Second)
		if starts.Load() != 2 {
			t.Fatal("promotion changed cold-start pressure")
		}
		for _, name := range []string{"low", "start", "start2", "refill", "download"} {
			holder.release()
			holder = <-got
			if holder.session != name || len(pool) != 1 {
				t.Fatalf("wanted %s, got %s", name, holder.session)
			}
		}
		holder.release()
		if waiters.Load() != 0 || starts.Load() != 0 || len(pool) != 0 {
			t.Fatal("leaked capacity")
		}
	})
}

func TestEncoderQueueCancellationDuringGrant(t *testing.T) {
	var q encoderQueue
	var waiters, starts atomic.Int32
	pool := make(chan struct{}, 1)
	pool <- struct{}{}
	slot := newEncoderSlot(pool, "a", true)
	slot.waiters, slot.starts = &waiters, &starts
	first := q.enqueue(slot, true)
	second := q.enqueue(slot, false)
	third := q.enqueue(slot, true)
	q.cancel(third)
	q.transfer(pool)
	q.cancel(first)
	select {
	case <-second.ready:
	default:
		t.Fatal("cancelled grant not passed on")
	}
	q.cancel(second)
	if waiters.Load() != 0 || starts.Load() != 0 || len(pool) != 0 {
		t.Fatal("leaked capacity")
	}
}

func TestFarSeekWakesPausedAndQueuedEncoderImmediately(t *testing.T) {
	for _, queued := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			now := time.Now()
			vod, demand := longVODRunner(t, &now)
			vod.testRun(0, 30)
			vod.endRun(false)
			vod.yieldedAt = now
			if queued {
				demand.SegmentRequested("a", 29)
			}
			var q encoderQueue
			var waiters, starts atomic.Int32
			pool := make(chan struct{}, 1)
			holder := newEncoderSlot(pool, "holder", true)
			slot := newEncoderSlot(pool, "resume", true)
			for _, s := range []*encoderSlot{slot, holder} {
				s.queue, s.waiters, s.starts = &q, &waiters, &starts
			}
			if err := holder.acquire(t.Context()); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- awaitDemandWithoutSlot(t.Context(), vod, slot, 30, nil, nil) }()
			synctest.Wait()
			if (waiters.Load() == 1) != queued || starts.Load() != 0 {
				t.Fatal("unexpected refill pressure")
			}
			for _, index := range []int{120, 200} {
				if _, _, err := vod.request("a", index, now); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if waiters.Load() != 1 || starts.Load() != 1 || !time.Now().Equal(now) {
					t.Fatal("seek failed to promote exactly once before poll")
				}
			}
			holder.release()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			slot.release()
			if n, ok := vod.nextStart(); !ok || n != 200 || starts.Load() != 0 || waiters.Load() != 0 {
				t.Fatal("lost seek or leaked pressure")
			}
		})
	}
}
