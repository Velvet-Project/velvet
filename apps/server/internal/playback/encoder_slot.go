package playback

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// encoderSlotWait bounds how long a delivery waits for one of the bounded
// encoder slots. Past it the session fails with a cause instead of staying
// pending while its viewer polls the master playlist.
var encoderSlotWait = 45 * time.Second

// ErrEncoderSlotsBusy is a delivery that found no free encoder slot in time.
var ErrEncoderSlotsBusy = errors.New("every playback encoder slot is busy")

// BusyCode is the client-visible failure code of a session that found no
// free encoder slot: its manifest and resources answer 503 playback_busy
// with Retry-After, and the client asks for a new plan after it.
const BusyCode = "playback_busy"

// encoderSlot is one delivery's hold on a slot of a bounded encoder pool. It
// may be let go while the delivery does no encoding (an on-demand run paused
// ahead of its viewers) and taken again before it encodes more.
type encoderSlot struct {
	pool     chan struct{}
	queue    *encoderQueue
	session  string
	waiters  *atomic.Int32
	starts   *atomic.Int32
	handoffs *atomic.Int32
	yielding bool
	// bounded makes a wait longer than encoderSlotWait fail; a download,
	// which no viewer waits on, waits as long as its delivery lasts.
	bounded bool
	// waited is what the delivery already spent of encoderSlotWait on
	// other slots and its package.
	waited time.Duration
	mu     sync.Mutex
	held   bool
}

func newEncoderSlot(pool chan struct{}, session string, bounded bool) *encoderSlot {
	return &encoderSlot{pool: pool, session: session, bounded: bounded}
}

// acquire takes a slot, waiting at most encoderSlotWait when bounded. A nil
// slot or pool has nothing to take.
func (slot *encoderSlot) acquire(ctx context.Context) error {
	return slot.take(ctx, slot != nil && slot.bounded, nil, nil, nil, nil)
}

// resume takes a slot again for a delivery that is already streaming: it
// waits as long as its delivery lasts, so a play in progress is never ended
// for want of a slot that new sessions are refused for.
func (slot *encoderSlot) resume(ctx context.Context) error {
	return slot.take(ctx, false, nil, nil, nil, nil)
}

// errSlotWaitWoken is a resume wait that a viewer joining the encode woke.
var errSlotWaitWoken = errors.New("a viewer joined while the encode waited for its slot")

// take is acquire and resume; wake, when it fires, ends the wait with
// errSlotWaitWoken. An idle check keeps a resumed run's no-request limit in
// force while every slot is held. Acquire and release run on the delivery's
// own goroutine, so holding mu while waiting blocks no one.
func (slot *encoderSlot) take(ctx context.Context, bounded bool, wake <-chan struct{}, idle func() bool, pressure func() (urgent, seek bool), seekWake <-chan struct{}) error {
	if slot == nil || slot.pool == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.held {
		return nil
	}
	select {
	case slot.pool <- struct{}{}:
		slot.held = true
		return nil
	default:
	}
	// Only interactive sessions (including resumes) can displace idle work.
	pool := slot.pool
	var grant <-chan struct{}
	var request *encoderRequest
	if slot.queue != nil {
		request = slot.queue.enqueue(slot, bounded)
		if request == nil {
			slot.held = true
			return nil
		}
		grant = request.ready
		pool = nil
		defer func() {
			if !slot.held {
				slot.queue.cancel(request)
			}
		}()
	} else if slot.bounded && slot.waiters != nil {
		slot.waiters.Add(1)
		defer slot.waiters.Add(-1)
		// Only first acquisitions use the bounded wait. A returning
		// encoder already has playable output and can wait for a full batch.
		if bounded && slot.starts != nil {
			slot.starts.Add(1)
			defer slot.starts.Add(-1)
		}
	}
	began := time.Now()
	slog.Info("playback waits for an encoder slot", "session", slot.session, "slots", cap(slot.pool), "startup", bounded)
	var expired <-chan time.Time
	if bounded {
		timer := time.NewTimer(encoderSlotWait - slot.waited)
		defer timer.Stop()
		expired = timer.C
	}
	var activityPoll <-chan time.Time
	if idle != nil {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()
		activityPoll = ticker.C
	}
	for {
		if idle != nil && idle() {
			return errVODIdle
		}
		if request != nil && pressure != nil {
			if urgent, seek := pressure(); urgent || seek {
				slot.queue.promote(request, seek)
			}
		}
		select {
		case pool <- struct{}{}:
		case <-grant:
			if err := ctx.Err(); err != nil {
				return err
			}
		case <-seekWake:
			continue
		case <-activityPoll:
			continue
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
			return errSlotWaitWoken
		case <-expired:
			slog.Warn("playback found no free encoder slot", "session", slot.session, "slots", cap(slot.pool), "waited_ms", time.Since(began).Milliseconds(), "startup", bounded)
			return ErrEncoderSlotsBusy
		}
		slot.held = true
		slog.Info("playback took an encoder slot", "session", slot.session,
			"waited_ms", time.Since(began).Milliseconds(), "startup", bounded)
		return nil
	}
}

// Reserve one pending handoff per queued viewer while FFmpeg shuts down.
// Otherwise both holders can decide to stop before either releases its slot.
func (slot *encoderSlot) reserveHandoff() bool {
	if slot == nil || slot.handoffs == nil {
		return true
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if !slot.held || slot.yielding {
		return slot.yielding
	}
	for {
		n := slot.handoffs.Load()
		if n >= slot.waiters.Load() {
			return false
		}
		if slot.handoffs.CompareAndSwap(n, n+1) {
			slot.yielding = true
			return true
		}
	}
}

// release gives the slot back; it does nothing and reports false when none is
// held.
func (slot *encoderSlot) release() (released bool) {
	if slot == nil || slot.pool == nil {
		return false
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.held {
		slot.held, released = false, true
		if slot.queue != nil {
			slot.queue.mu.Lock()
			slot.queue.transfer(slot.pool)
			slot.queue.mu.Unlock()
		} else {
			<-slot.pool
		}
		if slot.yielding {
			slot.yielding = false
			slot.handoffs.Add(-1)
		}
	}
	return released
}

// awaitDemandWithoutSlot waits for viewers to need segment next without
// holding an encoder slot, then takes one again: a paused run (or one whose
// viewer left) never keeps another session from starting. A viewer that joins
// meanwhile (wake) gets what the encode has (catchUp) at once: it has no
// playlist yet, so it could never ask for the segments that would end the
// pause.
func awaitDemandWithoutSlot(ctx context.Context, vod *vodRunner, slot *encoderSlot, next int,
	wake <-chan struct{}, catchUp func() error) error {
	slot.release()
	paused := vod.now()
	for {
		woken, err := vod.awaitDemandOrWake(ctx, next, wake, paused)
		if err != nil {
			return err
		}
		if !woken {
			break
		}
		if err := catchUp(); err != nil {
			return err
		}
	}
	idle := func() bool {
		vod.mu.Lock()
		defer vod.mu.Unlock()
		return vod.idleLocked(paused)
	}
	pressure := func() (bool, bool) {
		vod.mu.Lock()
		defer vod.mu.Unlock()
		// Leave a gap below the normal eight-second resume threshold.
		return vod.bufferedAheadLocked(next) <= 6_000, vod.want >= 0
	}
	for {
		err := slot.take(ctx, false, wake, idle, pressure, vod.seek)
		if !errors.Is(err, errSlotWaitWoken) {
			return err
		}
		if err := catchUp(); err != nil {
			return err
		}
	}
}
