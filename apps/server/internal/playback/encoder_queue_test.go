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
		var waiters, urgent atomic.Int32
		pool := make(chan struct{}, 1)
		slot := func(name string, interactive bool) *encoderSlot {
			s := newEncoderSlot(pool, name, interactive)
			s.queue, s.waiters, s.starts = &q, &waiters, &urgent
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
					err = s.take(t.Context(), false, nil, func() bool { return false }, low.Load)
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
		if waiters.Load() != 4 || urgent.Load() != 2 {
			t.Fatal("incorrect initial pressure")
		}
		low.Store(true)
		time.Sleep(time.Second)
		if urgent.Load() != 3 {
			t.Fatal("low buffer was not promoted")
		}
		for _, name := range []string{"low", "start", "start2", "refill", "download"} {
			holder.release()
			holder = <-got
			if holder.session != name || len(pool) != 1 {
				t.Fatalf("wanted %s, got %s", name, holder.session)
			}
		}
		holder.release()
		if waiters.Load() != 0 || urgent.Load() != 0 || len(pool) != 0 {
			t.Fatal("leaked capacity")
		}
	})
}

func TestEncoderQueueCancellationDuringGrant(t *testing.T) {
	var q encoderQueue
	var waiters, urgent atomic.Int32
	pool := make(chan struct{}, 1)
	pool <- struct{}{}
	slot := newEncoderSlot(pool, "a", true)
	slot.waiters, slot.starts = &waiters, &urgent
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
	if waiters.Load() != 0 || urgent.Load() != 0 || len(pool) != 0 {
		t.Fatal("leaked capacity")
	}
}
