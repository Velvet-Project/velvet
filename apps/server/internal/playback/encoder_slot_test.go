package playback

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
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
	go func() { done <- awaitDemandWithoutSlot(context.Background(), vod, paused, next, nil, nil) }()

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
	go func() { done <- awaitDemandWithoutSlot(context.Background(), vod, paused, next, nil, nil) }()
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

// A viewer joining a paused run has no playlist, so it could never ask for the
// segments that end the pause: the run publishes to it at once and keeps
// waiting, while it waits for demand and while it waits for its slot again.
func TestPausedRunCatchesUpAJoiningViewer(t *testing.T) {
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
	wake := make(chan struct{}, 1)
	caughtUp := make(chan struct{}, 4)
	next := vodThrottleAhead + 1
	done := make(chan error, 1)
	go func() {
		done <- awaitDemandWithoutSlot(context.Background(), vod, paused, next, wake,
			func() error { caughtUp <- struct{}{}; return nil })
	}()

	// Paused: a join is caught up, and the run keeps waiting.
	wake <- struct{}{}
	select {
	case <-caughtUp:
	case <-time.After(5 * time.Second):
		t.Fatal("a viewer joining a paused run got nothing")
	}
	select {
	case err := <-done:
		t.Fatalf("the run stopped waiting after a join: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	// Waiting for its slot again: another session holds it; a join is caught up too.
	other := newEncoderSlot(pool, "other", false)
	if err := other.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	demand.SegmentRequested("a", next-vodResumeWithin+1)
	time.Sleep(700 * time.Millisecond) // past the demand poll
	wake <- struct{}{}
	select {
	case <-caughtUp:
	case <-time.After(5 * time.Second):
		t.Fatal("a viewer joining while the run waited for its slot got nothing")
	}
	other.release()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not resume once the slot freed")
	}
}

func TestJoiningAFlightSignalsItsProducer(t *testing.T) {
	flight := &packageFlight{clients: map[string]*packageClient{}, cancel: func() {}}
	signal := flight.joinSignal()
	client := &packageClient{ctx: context.Background(),
		publisher: &packagePublisher{session: storage.PlaybackSession{ID: "joiner"}}, done: make(chan error, 1)}
	if joined, _ := flight.add(client); !joined {
		t.Fatal("not joined")
	}
	select {
	case <-signal:
	default:
		t.Fatal("joining did not signal the producer")
	}
	var nilFlight *packageFlight
	if nilFlight.joinSignal() != nil {
		t.Fatal("a missing flight has a signal")
	}
}

// Playlist requests keep a paused run alive even when its segments do not
// advance. Catching up a joining session, without requests, does not renew it.
func TestPausedRunEndsOnlyWhenItsViewersAreIdle(t *testing.T) {
	for _, wait := range []string{"demand", "encoder slot"} {
		t.Run(wait, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				now := time.Now()
				vod, demand := longVODRunner(t, &now)
				vod.now, demand.now = time.Now, time.Now
				vod.idle = 10 * time.Minute
				demand.SegmentRequested("a", 1)
				vod.testRun(0, vodThrottleAhead+1)
				if !vod.shouldStop() || !vod.takeThrottled() {
					t.Fatal("did not throttle")
				}
				slot := newEncoderSlot(make(chan struct{}, 1), "paused", false)
				if wait == "encoder slot" {
					// Another encode holds the only slot when this viewer catches up.
					slot.pool <- struct{}{}
					demand.SegmentRequested("a", vodThrottleAhead+2-vodResumeWithin)
				}
				// A second viewer's playlist alone keeps the shared run active.
				vod.viewer("b", map[string]namedPlaybackResource{})
				wake := make(chan struct{}, 1)
				caughtUp := make(chan struct{}, 1)
				done := make(chan error, 1)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go func() {
					done <- awaitDemandWithoutSlot(ctx, vod, slot, vodThrottleAhead+1, wake,
						func() error { caughtUp <- struct{}{}; return nil })
				}()
				synctest.Wait()
				time.Sleep(9 * time.Minute)
				demand.PlaylistRequested("b")
				time.Sleep(5 * time.Minute)
				select {
				case err := <-done:
					t.Fatalf("an active viewer's paused run ended: %v", err)
				default:
				}
				// A join catches up, but does not reset the no-request clock.
				wake <- struct{}{}
				synctest.Wait()
				select {
				case <-caughtUp:
				default:
					t.Fatal("joining viewer was not caught up")
				}
				time.Sleep(5 * time.Minute)
				synctest.Wait()
				select {
				case err := <-done:
					if !errors.Is(err, errVODIdle) {
						t.Fatalf("idle paused run ended with %v", err)
					}
				default:
					t.Fatal("an idle paused run kept waiting after a catch-up")
				}
			})
		})
	}
}

func TestStreamCopyDoesNotWaitForConversion(t *testing.T) {
	service := DeliveryService{encoders: make(chan struct{}, 1), remuxers: make(chan struct{}, 1)}
	service.encoders <- struct{}{}
	session := storage.PlaybackSession{Purpose: storage.PlaybackPurposeStream, StreamPlanJSON: `{"video":{"action":"copy"},"audio":{"action":"copy"},"subtitle":{"action":"omit"}}`}
	plan := playbackStreamPlan(session)
	pool := service.packagingPool(session, plan)
	if pool != service.remuxers {
		t.Fatal("direct playback queued behind conversion")
	}
	slot := newEncoderSlot(pool, "direct", true)
	if err := slot.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	slot.release()
	session.Purpose = storage.PlaybackPurposeDownload
	if service.packagingPool(session, plan) != service.encoders {
		t.Fatal("download bypassed encoder limit")
	}
	session.Purpose = storage.PlaybackPurposeStream
	plan.Video.Action = "transcode"
	if service.packagingPool(session, plan) != service.encoders {
		t.Fatal("conversion bypassed encoder limit")
	}
}

func TestQueuedViewerPausesQuietEncodeUntilFreshDemand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		vod, demand := longVODRunner(t, &now)
		vod.testRun(0, 8)
		demand.SegmentRequested("a", 1)
		pool := make(chan struct{}, 1)
		var waiters atomic.Int32
		vod.waiters = &waiters
		holder := newEncoderSlot(pool, "old", true)
		holder.waiters = &waiters
		if err := holder.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		now = now.Add(vodBusyWindow)
		if vod.shouldStop() {
			t.Fatal("no viewer waiting")
		}
		other := newEncoderSlot(pool, "new", true)
		other.waiters = &waiters
		acquired := make(chan error, 1)
		go func() { acquired <- other.acquire(t.Context()) }()
		synctest.Wait()
		vod.viewer("b", map[string]namedPlaybackResource{})
		demand.SegmentRequested("b", 5)
		if vod.shouldStop() {
			t.Fatal("shared viewer is still active")
		}
		now = now.Add(vodBusyWindow)
		if !vod.shouldStop() || !vod.takeThrottled() {
			t.Fatal("quiet run kept the slot")
		}
		resumed := make(chan error, 1)
		go func() { resumed <- awaitDemandWithoutSlot(t.Context(), vod, holder, 8, nil, nil) }()
		if err := <-acquired; err != nil {
			t.Fatal(err)
		}
		other.release()
		synctest.Wait()
		if waiters.Load() != 0 || len(pool) != 0 {
			t.Fatal("stale playhead immediately reacquired the slot")
		}
		now = now.Add(time.Second)
		demand.SegmentRequested("a", 6)
		if err := <-resumed; err != nil {
			t.Fatal(err)
		}
		holder.release()
	})
}

func TestEncoderWaitersExcludeDownloadsAndCancelledStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		pool := make(chan struct{}, 1)
		pool <- struct{}{}
		var waiters atomic.Int32
		for _, interactive := range []bool{false, true} {
			slot := newEncoderSlot(pool, "queued", interactive)
			slot.waiters = &waiters
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- slot.acquire(ctx) }()
			synctest.Wait()
			if (waiters.Load() == 1) != interactive {
				t.Fatalf("interactive=%v waiters=%d", interactive, waiters.Load())
			}
			cancel()
			if !errors.Is(<-done, context.Canceled) || waiters.Load() != 0 {
				t.Fatal("cancelled waiter left pressure behind")
			}
		}
	})
}

func TestEncoderPressureProtectsStartupAndDemandDuringStop(t *testing.T) {
	now := time.Unix(10000, 0)
	vod, demand := longVODRunner(t, &now)
	var waiters atomic.Int32
	waiters.Store(1)
	vod.waiters = &waiters
	vod.testRun(0, 1)
	now = now.Add(vodBusyWindow)
	if vod.shouldStop() {
		t.Fatal("stopped before startup output")
	}
	vod.testRun(0, 3)
	if vod.shouldStop() {
		t.Fatal("stopped a fresh run")
	}
	now = now.Add(vodBusyWindow)
	if !vod.shouldStop() {
		t.Fatal("unclaimed warm stream kept the slot")
	}
	now = now.Add(time.Millisecond)
	demand.PlaylistRequested("a")
	now = now.Add(time.Second)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := vod.awaitDemand(ctx, 3); err != nil {
		t.Fatalf("lost demand during shutdown: %v", err)
	}
	vod.beginRun(3, "next")
	if !vod.yieldedAt.IsZero() {
		t.Fatal("carried pressure pause into next run")
	}
}

func TestQueuedStartBorrowsSlotOnlyBeyondActiveViewersBuffer(t *testing.T) {
	now := time.Now()
	vod, demand := longVODRunner(t, &now)
	var waiters atomic.Int32
	vod.waiters = &waiters
	vod.testRun(0, 10)
	demand.SegmentRequested("a", 1)
	if vod.shouldStop() {
		t.Fatal("uncontended run yielded")
	}
	waiters.Add(1)
	vod.viewer("b", map[string]namedPlaybackResource{})
	demand.SegmentRequested("b", 5)
	if vod.shouldStop() {
		t.Fatal("furthest viewer has only ten seconds ahead")
	}
	vod.testRun(0, 11)
	if !vod.shouldStop() || !vod.takeThrottled() || vod.yieldedAt.IsZero() {
		t.Fatal("active run with twelve seconds ahead blocked a queued start")
	}
	vod.testRun(40, 48)
	if vod.shouldStop() {
		t.Fatal("seek across a hole counted as buffered")
	}
}

func TestThirdViewerStartsWhileTwoStreamsAreActive(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		vod, demand := longVODRunner(t, &now)
		vod.starts = transcodeGrid(300_000, 1000).starts
		vod.testRun(0, 13)
		demand.SegmentRequested("a", 1)
		pool := make(chan struct{}, 2)
		var waiters atomic.Int32
		vod.waiters = &waiters
		first := newEncoderSlot(pool, "first", true)
		second := newEncoderSlot(pool, "second", true)
		third := newEncoderSlot(pool, "third", true)
		for _, slot := range []*encoderSlot{first, second, third} {
			slot.waiters = &waiters
			defer slot.release()
		}
		for _, slot := range []*encoderSlot{first, second} {
			if err := slot.acquire(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		started := make(chan error, 1)
		go func() { started <- third.acquire(t.Context()) }()
		synctest.Wait()
		if !vod.shouldStop() || !vod.takeThrottled() {
			t.Fatal("active one-second grid did not yield")
		}
		resumed := make(chan error, 1)
		go func() { resumed <- awaitDemandWithoutSlot(t.Context(), vod, first, 13, nil, nil) }()
		if err := <-started; err != nil {
			t.Fatal(err)
		}
		synctest.Wait() // Let the yielding runner finish reading the test clock.
		now = now.Add(time.Second)
		demand.SegmentRequested("a", 2)
		time.Sleep(time.Second)
		if waiters.Load() != 0 {
			t.Fatal("fresh demand restarted a run with eleven seconds still buffered")
		}
		demand.SegmentRequested("a", 5)
		time.Sleep(time.Second)
		if waiters.Load() != 1 {
			t.Fatal("did not queue for a slot with eight seconds remaining")
		}
		second.release()
		if err := <-resumed; err != nil {
			t.Fatal(err)
		}
	})
}

func TestPressureHandoffReusesContiguousOutputAcrossRuns(t *testing.T) {
	now := time.Now()
	vod, demand := longVODRunner(t, &now)
	vod.testRun(0, 10)
	vod.testRun(10, 15)
	demand.SegmentRequested("a", 8)
	if vod.bufferedForHandoffLocked() {
		t.Fatal("restarted encoder yielded before a full batch")
	}
	vod.testRun(10, 16)
	if !vod.bufferedForHandoffLocked() {
		t.Fatal("ignored contiguous previous batch")
	}
	vod.produced[9] = false
	if vod.bufferedForHandoffLocked() {
		t.Fatal("counted a gap as playable")
	}
	vod.produced[9] = true
	vod.demand["b"] = vodDemand{index: 2, at: now}
	vod.produced[2] = false
	if vod.bufferedForHandoffLocked() {
		t.Fatal("ignored another viewer waiting for missing media")
	}
}

func TestOnlyColdStartBorrowsEncoderAtResumeCushion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
		vod, demand := longVODRunner(t, &now)
		var waiters, starts atomic.Int32
		vod.waiters, vod.queuedStarts = &waiters, &starts
		pool := make(chan struct{}, 1)
		pool <- struct{}{}
		for _, cold := range []bool{false, true} {
			slot := newEncoderSlot(pool, "viewer", true)
			slot.waiters, slot.starts = &waiters, &starts
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			acquire := slot.resume
			if cold {
				acquire = slot.acquire
			}
			go func() { done <- acquire(ctx) }()
			synctest.Wait()
			vod.testRun(0, 5)
			demand.SegmentRequested("a", 2)
			if vod.shouldStop() {
				t.Fatal("yielded with only six seconds ahead")
			}
			demand.SegmentRequested("a", 1)
			if vod.shouldStop() != cold {
				t.Fatalf("unexpected handoff for cold=%v", cold)
			}
			cancel()
			if !errors.Is(<-done, context.Canceled) || starts.Load() != 0 || waiters.Load() != 0 {
				t.Fatal("cancel left pressure behind")
			}
		}
	})
}

func TestSingleWaiterReservesOnlyOneEncoderHandoff(t *testing.T) {
	pool := make(chan struct{}, 2)
	var waiters, handoffs atomic.Int32
	first, second := newEncoderSlot(pool, "a", true), newEncoderSlot(pool, "b", true)
	for _, s := range []*encoderSlot{first, second} {
		s.waiters, s.handoffs = &waiters, &handoffs
		if err := s.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		defer s.release()
	}
	waiters.Store(1)
	if !first.reserveHandoff() || !first.reserveHandoff() || second.reserveHandoff() {
		t.Fatal("two holders stopped for one waiter")
	}
	waiters.Store(2)
	if !second.reserveHandoff() {
		t.Fatal("second viewer could not get a handoff")
	}
	first.release()
	first.release()
	second.release()
	if handoffs.Load() != 0 {
		t.Fatal("leaked handoff reservation")
	}
}

func TestRefillBatchRelaxesForSlowEncodersAndNewStarts(t *testing.T) {
	now := time.Now()
	vod, _ := longVODRunner(t, &now)
	vod.queuedStarts = new(atomic.Int32)
	vod.testRun(0, 7)
	if vod.bufferedForHandoffLocked() {
		t.Fatal("fast refill stopped early")
	}
	vod.queuedStarts.Store(1)
	if !vod.bufferedForHandoffLocked() {
		t.Fatal("cold start delayed for larger batch")
	}
	vod.queuedStarts.Store(0)
	now = now.Add(3 * time.Second)
	if !vod.bufferedForHandoffLocked() {
		t.Fatal("slow refill waited for larger batch")
	}
	vod.testRun(0, 13)
	if !vod.bufferedForHandoffLocked() {
		t.Fatal("full batch did not yield")
	}
}

func TestColdHandoffOnlyCreditsSequentialOpening(t *testing.T) {
	now := time.Now()
	vod, demand := longVODRunner(t, &now)
	vod.starts = transcodeGrid(300_000, 1000).starts
	vod.testRun(0, 11)
	vod.queuedStarts = new(atomic.Int32)
	vod.queuedStarts.Store(1)
	for i := 1; i <= 5; i++ {
		demand.SegmentRequested("a", i)
	}
	check := func(reason string, want bool) {
		t.Helper()
		if vod.bufferedForHandoffLocked() != want {
			t.Fatal(reason)
		}
	}
	check("unpublished opening", false)
	vod.markPublished("a", []int{0, 1, 3, 4})
	check("publication hole", false)
	vod.markPublished("a", []int{2})
	now = now.Add(time.Second)
	check("six seconds plus two prefetched", true)
	vod.queuedStarts.Store(0)
	check("regular refill", false)
	vod.queuedStarts.Store(1)
	vod.viewer("b", nil)
	check("shared runner", false)
	vod.drop("b")
	vod.demand["a"] = vodDemand{index: 11}
	check("missing segment", false)
	delete(vod.demand, "a")
	now = now.Add(time.Second)
	check("credit drained at double speed", false)
	now = now.Add(-time.Second)
	demand.SegmentRequested("a", 2)
	demand.SegmentRequested("a", 5)
	check("seek invalidates credit", false)
}
