package playback

import (
	"context"
	"errors"
	"log/slog"
	"sync"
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
	pool    chan struct{}
	session string
	// bounded makes a wait longer than encoderSlotWait fail; a download,
	// which no viewer waits on, waits as long as its delivery lasts.
	bounded bool
	mu      sync.Mutex
	held    bool
}

func newEncoderSlot(pool chan struct{}, session string, bounded bool) *encoderSlot {
	return &encoderSlot{pool: pool, session: session, bounded: bounded}
}

// acquire takes a slot, waiting at most encoderSlotWait when bounded. A nil
// slot or pool has nothing to take.
func (slot *encoderSlot) acquire(ctx context.Context) error {
	return slot.take(ctx, slot != nil && slot.bounded)
}

// resume takes a slot again for a delivery that is already streaming: it
// waits as long as its delivery lasts, so a play in progress is never ended
// for want of a slot that new sessions are refused for.
func (slot *encoderSlot) resume(ctx context.Context) error {
	return slot.take(ctx, false)
}

// take is acquire and resume. Acquire and release run on the delivery's own
// goroutine, so holding mu while waiting blocks no one.
func (slot *encoderSlot) take(ctx context.Context, bounded bool) error {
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
	began := time.Now()
	slog.Info("playback waits for an encoder slot", "session", slot.session, "slots", cap(slot.pool))
	var expired <-chan time.Time
	if bounded {
		timer := time.NewTimer(encoderSlotWait)
		defer timer.Stop()
		expired = timer.C
	}
	select {
	case slot.pool <- struct{}{}:
		slot.held = true
		slog.Info("playback took an encoder slot", "session", slot.session,
			"waited_ms", time.Since(began).Milliseconds())
		return nil
	case <-expired:
		slog.Warn("playback found no free encoder slot", "session", slot.session, "slots", cap(slot.pool),
			"waited_ms", time.Since(began).Milliseconds())
		return ErrEncoderSlotsBusy
	case <-ctx.Done():
		return ctx.Err()
	}
}

// release gives the slot back; it does nothing when none is held.
func (slot *encoderSlot) release() {
	if slot == nil || slot.pool == nil {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.held {
		slot.held = false
		<-slot.pool
	}
}

// awaitDemandWithoutSlot waits for viewers to need segment next without
// holding an encoder slot, then takes one again: a paused run (or one whose
// viewer left) never keeps another session from starting.
func awaitDemandWithoutSlot(ctx context.Context, vod *vodRunner, slot *encoderSlot, next int) error {
	slot.release()
	if err := vod.awaitDemand(ctx, next); err != nil {
		return err
	}
	return slot.resume(ctx)
}
