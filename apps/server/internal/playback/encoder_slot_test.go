package playback

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestEncoderSlotWaitIsBoundedForViewers(t *testing.T) {
	previous := encoderSlotWait
	encoderSlotWait = 50 * time.Millisecond
	t.Cleanup(func() { encoderSlotWait = previous })
	pool := make(chan struct{}, 1)
	holder := newEncoderSlot(pool, "playing", true)
	if err := holder.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	waiting := newEncoderSlot(pool, "waiting", true)
	if err := waiting.acquire(context.Background()); !errors.Is(err, ErrEncoderSlotsBusy) {
		t.Fatalf("a viewer's session waited past its bound: %v", err)
	}
	holder.release()
	holder.release() // twice is harmless
	if err := waiting.acquire(context.Background()); err != nil {
		t.Fatalf("a free slot was refused: %v", err)
	}
	if len(pool) != 1 {
		t.Fatalf("pool holds %d slots; want 1", len(pool))
	}
}

func TestEncoderSlotDownloadWaitsUntilASlotFrees(t *testing.T) {
	previous := encoderSlotWait
	encoderSlotWait = 20 * time.Millisecond
	t.Cleanup(func() { encoderSlotWait = previous })
	pool := make(chan struct{}, 1)
	holder := newEncoderSlot(pool, "playing", true)
	if err := holder.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	download := newEncoderSlot(pool, "download", false)
	done := make(chan error, 1)
	go func() { done <- download.acquire(context.Background()) }()
	select {
	case err := <-done:
		t.Fatalf("the download stopped waiting: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	holder.release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A run paused ahead of its viewer (or whose viewer left) lets another
// session start, and takes a slot again once its viewer catches up.
func TestPausedOnDemandRunLetsGoOfItsEncoderSlot(t *testing.T) {
	now := time.Unix(10_000, 0)
	vod, demand := longVODRunner(t, &now)
	demand.SegmentRequested("a", 1)
	vod.testRun(0, vodThrottleAhead+1)
	if !vod.shouldStop() || !vod.takeThrottled() {
		t.Fatal("did not throttle")
	}
	pool := make(chan struct{}, 1)
	paused := newEncoderSlot(pool, "paused", true)
	if err := paused.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	next := vodThrottleAhead + 1
	done := make(chan error, 1)
	go func() { done <- awaitDemandWithoutSlot(context.Background(), vod, paused, next) }()

	other := newEncoderSlot(pool, "other", true)
	if err := other.acquire(context.Background()); err != nil {
		t.Fatalf("a new session could not start while the run was paused: %v", err)
	}
	other.release()

	demand.SegmentRequested("a", next-vodResumeWithin+1)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("did not resume: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not resume")
	}
	if !paused.held || len(pool) != 1 {
		t.Fatalf("the resumed run holds no slot (held %t, pool %d)", paused.held, len(pool))
	}
}

// A run that already streams waits past the new-session bound for its slot
// rather than ending a play in progress as busy.
func TestResumedRunWaitsPastTheBoundForItsSlot(t *testing.T) {
	previous := encoderSlotWait
	encoderSlotWait = 20 * time.Millisecond
	t.Cleanup(func() { encoderSlotWait = previous })
	now := time.Unix(10_000, 0)
	vod, demand := longVODRunner(t, &now)
	demand.SegmentRequested("a", 1)
	vod.testRun(0, vodThrottleAhead+1)
	if !vod.shouldStop() || !vod.takeThrottled() {
		t.Fatal("did not throttle")
	}
	pool := make(chan struct{}, 1)
	paused := newEncoderSlot(pool, "paused", true)
	if err := paused.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	next := vodThrottleAhead + 1
	done := make(chan error, 1)
	go func() { done <- awaitDemandWithoutSlot(context.Background(), vod, paused, next) }()
	// Unbounded, so it does not race the paused run letting go.
	other := newEncoderSlot(pool, "other", false)
	if err := other.acquire(context.Background()); err != nil {
		t.Fatalf("a new session could not start while the run was paused: %v", err)
	}
	// The viewer catches up while the other session holds the only slot.
	demand.SegmentRequested("a", next-vodResumeWithin+1)
	select {
	case err := <-done:
		t.Fatalf("the resumed run stopped waiting: %v", err)
	case <-time.After(10 * encoderSlotWait):
	}
	other.release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("did not resume: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not resume once the slot freed")
	}
}

func TestEncoderSlotRefusesACancelledDelivery(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	slot := newEncoderSlot(make(chan struct{}, 1), "cancelled", true)
	if err := slot.acquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled delivery took a slot: %v", err)
	}
}
