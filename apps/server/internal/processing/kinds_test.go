package processing

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// permitKinds take a permit of the shared budget. Metadata lookups do not
// (see metadata_test.go), and Backfill is tested on its own.
var permitKinds = []Work{Hashing, Fingerprinting, Generation}

// Today's mode limits. The split must never change these totals.
var modeLimits = map[string]int{"low": 1, "standard": 4, "high": 8}

func controllerIn(mode string) (*Controller, *policyStore) {
	store := &policyStore{policy: storage.ProcessingPolicy{Mode: mode}}
	return New(store), store
}

// eventually polls condition until it holds or the deadline passes.
func eventually(t *testing.T, within time.Duration, condition func() bool, format string, args ...any) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf(format, args...)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// holdForever starts count holders of work that keep their permits until
// the returned stop function runs.
func holdForever(t *testing.T, control *Controller, work Work, count int) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	var holders sync.WaitGroup
	for range count {
		holders.Add(1)
		go func() {
			defer holders.Done()
			release, err := control.Wait(ctx, work, nil)
			if err != nil {
				return
			}
			<-ctx.Done()
			release()
		}()
	}
	return func() { cancel(); holders.Wait() }
}

// acquireWithin reports whether work is admitted before timeout.
func acquireWithin(control *Controller, work Work, timeout time.Duration) (func(), bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	release, err := control.Wait(ctx, work, nil)
	return release, err == nil
}

func TestModeBudgetsKeepTodaysTotalsAndAssignEveryKind(t *testing.T) {
	for mode, limit := range modeLimits {
		budget := budgetFor(mode)
		if budget.total != limit {
			t.Fatalf("%s total = %d, want today's %d", mode, budget.total, limit)
		}
		reserved := 0
		for _, work := range permitKinds {
			share := budget.share(work)
			if share.cap < 1 || share.cap > limit {
				t.Fatalf("%s %s cap = %d, want 1..%d", mode, work, share.cap, limit)
			}
			if share.reserve < 0 || share.reserve > share.cap {
				t.Fatalf("%s %s reserve = %d, want 0..cap", mode, work, share.reserve)
			}
			reserved += share.reserve
		}
		if reserved > limit {
			t.Fatalf("%s reserves %d of %d permits", mode, reserved, limit)
		}
		if mode != "low" && (budget.share(Hashing).reserve < 1 || budget.share(Fingerprinting).reserve < 1) {
			t.Fatalf("%s must reserve a permit for hashing and for fingerprinting", mode)
		}
	}
	if budgetFor("low").hashTurns != lowModeHashTurns || lowModeHashTurns < 2 {
		t.Fatalf("low mode gives hashing %d turns; want lowModeHashTurns (%d) of at least 2",
			budgetFor("low").hashTurns, lowModeHashTurns)
	}
	// Standard and high keep strict turns: weighting is low mode only.
	for _, mode := range []string{"standard", "high"} {
		if turns := budgetFor(mode).hashTurns; turns > 1 {
			t.Fatalf("%s gives hashing %d turns in a row; want strict turns", mode, turns)
		}
	}
	if budget := budgetFor("unknown"); budget.total != 0 {
		t.Fatalf("an unknown mode admits %d permits", budget.total)
	}
}

// Under contention from every kind at once, the total in use never exceeds
// the mode's existing budget, each kind stays within its cap, and the
// budget is actually used.
func TestPermitsStayWithinModeBudgetForEveryKindMix(t *testing.T) {
	for mode, limit := range modeLimits {
		t.Run(mode, func(t *testing.T) {
			control, _ := controllerIn(mode)
			budget := budgetFor(mode)
			var mutex sync.Mutex
			active := map[Work]int{}
			total, peakTotal := 0, 0
			peak := map[Work]int{}
			var workers sync.WaitGroup
			for _, work := range permitKinds {
				for range 6 {
					workers.Add(1)
					go func() {
						defer workers.Done()
						for range 15 {
							release, err := control.Wait(context.Background(), work, nil)
							if err != nil {
								t.Error(err)
								return
							}
							mutex.Lock()
							active[work]++
							total++
							peak[work] = max(peak[work], active[work])
							peakTotal = max(peakTotal, total)
							mutex.Unlock()
							time.Sleep(time.Millisecond)
							mutex.Lock()
							active[work]--
							total--
							mutex.Unlock()
							release()
						}
					}()
				}
			}
			workers.Wait()
			if peakTotal > limit {
				t.Fatalf("peak permits in use = %d, budget %d", peakTotal, limit)
			}
			if peakTotal < limit {
				t.Fatalf("peak permits in use = %d; the %d-permit budget was never filled", peakTotal, limit)
			}
			for _, work := range permitKinds {
				if peak[work] > budget.share(work).cap {
					t.Fatalf("%s peak = %d, cap %d", work, peak[work], budget.share(work).cap)
				}
			}
			if control.inUse() != 0 {
				t.Fatalf("permits in use after every release = %d", control.inUse())
			}
		})
	}
}

// Standard and high keep a hashing permit that waiting fingerprint (and
// other background) work cannot take, so a new file is hashed at once
// however deep the backlog is.
func TestHashingKeepsReservedPermitsUnderBackgroundBacklog(t *testing.T) {
	for _, mode := range []string{"standard", "high"} {
		t.Run(mode, func(t *testing.T) {
			control, _ := controllerIn(mode)
			budget := budgetFor(mode)
			limit, hashReserve := budget.total, budget.share(Hashing).reserve
			var stops []func()
			for _, work := range []Work{Fingerprinting, Generation} {
				stops = append(stops, holdForever(t, control, work, 3*limit))
			}
			defer func() {
				for _, stop := range stops {
					stop()
				}
			}()
			eventually(t, time.Second, func() bool { return control.inUse() == limit-hashReserve },
				"background backlog holds %d permits, want %d", control.inUse(), limit-hashReserve)
			time.Sleep(50 * time.Millisecond)
			if got := control.inUse(); got != limit-hashReserve {
				t.Fatalf("waiting background work took a reserved hashing permit: %d in use", got)
			}
			var releases []func()
			for index := range hashReserve {
				release, ok := acquireWithin(control, Hashing, 100*time.Millisecond)
				if !ok {
					t.Fatalf("hash %d of %d reserved permits was not admitted under the backlog", index+1, hashReserve)
				}
				releases = append(releases, release)
			}
			if control.inUse() != limit {
				t.Fatalf("permits in use = %d, budget %d", control.inUse(), limit)
			}
			if release, ok := acquireWithin(control, Hashing, 50*time.Millisecond); ok {
				release()
				t.Fatal("hashing was admitted beyond the mode budget")
			}
			for _, release := range releases {
				release()
			}
		})
	}
}

// The reverse: a scan that keeps every hash worker busy cannot take the
// permit reserved for fingerprint work.
func TestFingerprintingKeepsReservedPermitWhileHashingSaturates(t *testing.T) {
	for _, mode := range []string{"standard", "high"} {
		t.Run(mode, func(t *testing.T) {
			control, _ := controllerIn(mode)
			budget := budgetFor(mode)
			limit, reserve := budget.total, budget.share(Fingerprinting).reserve
			stop := holdForever(t, control, Hashing, 3*limit)
			defer stop()
			eventually(t, time.Second, func() bool { return control.inUse() == limit-reserve },
				"hashing holds %d permits, want %d", control.inUse(), limit-reserve)
			release, ok := acquireWithin(control, Fingerprinting, 100*time.Millisecond)
			if !ok {
				t.Fatal("fingerprint work was not admitted while hashing saturated the budget")
			}
			release()
		})
	}
}

// Low mode keeps one permit. While hashing and fingerprinting both wait,
// hashing takes lowModeHashTurns grants in a row, then fingerprinting takes
// one, then hashing again: a weighted turn, so neither side starves.
func TestLowModeGivesHashingWeightedTurnsBeforeFingerprinting(t *testing.T) {
	weight := lowModeHashTurns
	control, _ := controllerIn("low")
	// The first hash grant, with nothing else waiting, opens hashing's turn.
	held, ok := acquireWithin(control, Hashing, 100*time.Millisecond)
	if !ok {
		t.Fatal("hashing was not admitted on an idle controller")
	}
	type grant struct {
		work    Work
		release func()
	}
	grants := make(chan grant, 4*weight)
	wait := func(work Work) {
		go func() {
			release, err := control.Wait(context.Background(), work, nil)
			if err != nil {
				t.Error(err)
				return
			}
			grants <- grant{work, release}
		}()
	}
	hashes := 2 * weight
	for range hashes {
		wait(Hashing)
	}
	wait(Fingerprinting)
	wait(Fingerprinting)
	eventually(t, time.Second, func() bool {
		return control.waitingFor(Hashing) == hashes && control.waitingFor(Fingerprinting) == 2
	}, "waiters did not register")
	held()
	var got []Work
	for range hashes + 2 {
		select {
		case next := <-grants:
			got = append(got, next.work)
			next.release()
		case <-time.After(2 * time.Second):
			t.Fatalf("a released permit was not granted; sequence so far %v", got)
		}
	}
	// The open turn continues for weight-1 hashes, fingerprinting gets one,
	// hashing gets a full turn of weight, fingerprinting one, then the rest.
	var want []Work
	for range weight - 1 {
		want = append(want, Hashing)
	}
	want = append(want, Fingerprinting)
	for range weight {
		want = append(want, Hashing)
	}
	want = append(want, Fingerprinting, Hashing)
	if len(got) != len(want) {
		t.Fatalf("grants = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("grants = %v, want %v", got, want)
		}
	}
	if control.inUse() != 0 {
		t.Fatalf("permits in use after every release = %d", control.inUse())
	}
}

// grantLog records which kind took each permit, in order.
type grantLog struct {
	mutex sync.Mutex
	kinds []Work
}

func (log *grantLog) add(work Work) {
	log.mutex.Lock()
	log.kinds = append(log.kinds, work)
	log.mutex.Unlock()
}

func (log *grantLog) count(work Work) int {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	total := 0
	for _, kind := range log.kinds {
		if kind == work {
			total++
		}
	}
	return total
}

// churn keeps workers of work taking and holding the single permit until ctx
// ends, logging each grant.
func churn(ctx context.Context, control *Controller, work Work, workers int, hold time.Duration,
	log *grantLog, done *sync.WaitGroup) {
	for range workers {
		done.Add(1)
		go func() {
			defer done.Done()
			for ctx.Err() == nil {
				release, err := control.Wait(ctx, work, nil)
				if err != nil {
					return
				}
				log.add(work)
				time.Sleep(hold)
				release()
			}
		}()
	}
}

// pHash keeps advancing in low mode while a scan's hash workers never stop
// asking for the permit: it waits at most about one weighted hashing turn.
func TestLowModeFingerprintingAdvancesUnderContinuousHashBacklog(t *testing.T) {
	control, _ := controllerIn("low")
	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	log := &grantLog{}
	churn(ctx, control, Hashing, 8, time.Millisecond, log, &workers)
	defer func() { cancel(); workers.Wait() }()
	eventually(t, time.Second, func() bool { return control.waitingFor(Hashing) > 0 }, "hashing never queued")
	const pHashes = 5
	for index := range pHashes {
		release, ok := acquireWithin(control, Fingerprinting, time.Second)
		if !ok {
			t.Fatalf("pHash %d of %d starved under a continuous hashing backlog", index+1, pHashes)
		}
		log.add(Fingerprinting)
		release()
	}
	// Between fingerprint grants, hashing runs no longer than its weighted
	// turn plus the grants it takes before the fingerprint waiter re-registers.
	log.mutex.Lock()
	run, longest, seenFingerprint := 0, 0, false
	for _, kind := range log.kinds {
		if kind == Fingerprinting {
			if seenFingerprint {
				longest = max(longest, run)
			}
			run, seenFingerprint = 0, true
			continue
		}
		run++
	}
	log.mutex.Unlock()
	if longest > 2*lowModeHashTurns {
		t.Fatalf("hashing took %d grants in a row between pHashes; weighted turn is %d", longest, lowModeHashTurns)
	}
}

// Hashing keeps its weighted share in low mode under a continuous pHash
// backlog: about lowModeHashTurns hash grants for each pHash grant.
func TestLowModeHashingGetsWeightedShareUnderPHashBacklog(t *testing.T) {
	control, _ := controllerIn("low")
	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	log := &grantLog{}
	churn(ctx, control, Fingerprinting, 4, 2*time.Millisecond, log, &workers)
	churn(ctx, control, Hashing, 6, time.Millisecond, log, &workers)
	target := 4 * lowModeHashTurns
	eventually(t, 5*time.Second, func() bool { return log.count(Hashing) >= target },
		"hashing reached %d grants, want %d", log.count(Hashing), target)
	cancel()
	workers.Wait()
	hashes, pHashes := log.count(Hashing), log.count(Fingerprinting)
	if pHashes == 0 {
		t.Fatal("pHash never advanced under hashing's weighted turns")
	}
	if ratio := float64(hashes) / float64(pHashes); ratio < float64(lowModeHashTurns)/2 {
		t.Fatalf("hashing took %d grants to pHash's %d (%.1f:1); want about %d:1", hashes, pHashes, ratio, lowModeHashTurns)
	}
}

// A kind with no reserve still makes bounded progress while hashing keeps
// releasing and retaking every shared permit.
func TestUnreservedKindProgressesWhileHashingChurns(t *testing.T) {
	for _, mode := range []string{"low", "standard", "high"} {
		t.Run(mode, func(t *testing.T) {
			control, _ := controllerIn(mode)
			ctx, cancel := context.WithCancel(context.Background())
			var churn sync.WaitGroup
			for range 8 {
				churn.Add(1)
				go func() {
					defer churn.Done()
					for ctx.Err() == nil {
						release, err := control.Wait(ctx, Hashing, nil)
						if err != nil {
							return
						}
						time.Sleep(2 * time.Millisecond)
						release()
					}
				}()
			}
			defer func() { cancel(); churn.Wait() }()
			eventually(t, time.Second, func() bool { return control.waitingFor(Hashing) > 0 }, "hashing never queued")
			for _, work := range []Work{Generation, Metadata, Fingerprinting} {
				release, ok := acquireWithin(control, work, 200*time.Millisecond)
				if !ok {
					t.Fatalf("%s starved while hashing churned", work)
				}
				release()
			}
		})
	}
}

// A policy change never revokes a held permit. Lowering the mode only stops
// new grants until enough held permits finish.
func TestPolicyChangeNeverPreemptsHeldPermits(t *testing.T) {
	control, store := controllerIn("high")
	var held []func()
	for _, work := range []Work{Hashing, Hashing, Fingerprinting, Fingerprinting, Generation, Generation, Backfill, Backfill} {
		release, ok := acquireWithin(control, work, 100*time.Millisecond)
		if !ok {
			t.Fatalf("%s was not admitted in high mode", work)
		}
		held = append(held, release)
	}
	store.set(storage.ProcessingPolicy{Mode: "low"}, nil)
	// Observe the edit through the periodic refresh.
	time.Sleep(policyRefreshInterval + 20*time.Millisecond)
	if release, ok := acquireWithin(control, Hashing, 50*time.Millisecond); ok {
		release()
		t.Fatal("admitted new work while held permits exceed the new low budget")
	}
	if control.inUse() != 8 {
		t.Fatalf("the mode change revoked permits: %d in use, want 8", control.inUse())
	}
	for _, release := range held[:7] {
		release()
	}
	if release, ok := acquireWithin(control, Fingerprinting, 50*time.Millisecond); ok {
		release()
		t.Fatal("admitted new work while one held permit fills the low budget")
	}
	held[7]()
	release, ok := acquireWithin(control, Fingerprinting, 100*time.Millisecond)
	if !ok {
		t.Fatal("work was not admitted after held permits drained below the new budget")
	}
	release()
}

// Pausing keeps in-flight permits running to completion; it only stops new
// grants of every kind until an unpause.
func TestPauseKeepsHeldPermitsAndBlocksEveryKind(t *testing.T) {
	control, store := controllerIn("standard")
	hash, _ := acquireWithin(control, Hashing, 100*time.Millisecond)
	fingerprint, _ := acquireWithin(control, Fingerprinting, 100*time.Millisecond)
	store.set(storage.ProcessingPolicy{Paused: true, Mode: "standard"}, nil)
	time.Sleep(policyRefreshInterval + 20*time.Millisecond)
	for _, work := range append([]Work{Gate}, permitKinds...) {
		if release, ok := acquireWithin(control, work, 30*time.Millisecond); ok {
			release()
			t.Fatalf("%s was admitted during a pause", work)
		}
	}
	if control.inUse() != 2 {
		t.Fatalf("pause revoked permits: %d in use, want 2", control.inUse())
	}
	hash()
	fingerprint()
	store.set(storage.ProcessingPolicy{Mode: "standard"}, nil)
	release, ok := acquireWithin(control, Generation, 3*policyRefreshInterval)
	if !ok {
		t.Fatal("unpause was not observed")
	}
	release()
}

// A canceled waiter stops counting as waiting, so it never holds a turn
// that a live waiter of another kind needs.
func TestCancelledWaiterGivesUpItsTurn(t *testing.T) {
	control, _ := controllerIn("low")
	held, _ := acquireWithin(control, Hashing, 100*time.Millisecond)
	ctx, cancel := context.WithCancel(context.Background())
	cancelled := make(chan error, 1)
	go func() {
		_, err := control.Wait(ctx, Fingerprinting, nil)
		cancelled <- err
	}()
	acquired := make(chan func(), 1)
	go func() {
		release, err := control.Wait(context.Background(), Hashing, nil)
		if err == nil {
			acquired <- release
		}
	}()
	eventually(t, time.Second, func() bool { return control.waitingFor(Fingerprinting) == 1 && control.waitingFor(Hashing) == 1 },
		"waiters did not register")
	cancel()
	<-cancelled
	if control.waitingFor(Fingerprinting) != 0 {
		t.Fatalf("canceled waiter still counted: %d", control.waitingFor(Fingerprinting))
	}
	held()
	select {
	case release := <-acquired:
		release()
	case <-time.After(policyRefreshInterval / 2):
		t.Fatal("the live hash waiter did not get the permit the canceled fingerprint waiter gave up")
	}
}

// When the waiter whose turn it is leaves, the others are woken at once
// rather than on the next periodic retry.
func TestLeavingWaiterWakesOthersAtOnce(t *testing.T) {
	control, _ := controllerIn("low")
	if _, ok := control.current(context.Background()); !ok {
		t.Fatal("policy unreadable")
	}
	// A fingerprint waiter is registered and holds the turn on a free permit.
	control.mutex.Lock()
	control.waiting[Fingerprinting]++
	control.turn = Fingerprinting
	control.mutex.Unlock()
	var admitted atomic.Bool
	done := make(chan func(), 1)
	go func() {
		release, err := control.Wait(context.Background(), Hashing, nil)
		if err == nil {
			admitted.Store(true)
			done <- release
		}
	}()
	time.Sleep(30 * time.Millisecond)
	if admitted.Load() {
		t.Fatal("hashing took the permit while fingerprinting held the turn")
	}
	left := time.Now()
	control.leave(Fingerprinting)
	select {
	case release := <-done:
		if wait := time.Since(left); wait > policyRefreshInterval/2 {
			t.Fatalf("waiter admitted %s after the turn holder left; want a wake-up, not the periodic retry", wait)
		}
		release()
	case <-time.After(2 * time.Second):
		t.Fatal("hash waiter never admitted")
	}
}

// Model the next grant with a full queue and one running generator. A
// generator at the front of the rotation must let the hash take its turn.
func TestExtraGenerationYieldsToReadyHashWork(t *testing.T) {
	for _, mode := range []string{"standard", "high"} {
		for _, kind := range []Work{Hashing, Fingerprinting} {
			t.Run(mode+"/"+kind.String(), func(t *testing.T) {
				c, _ := controllerIn(mode)
				c.turn = Generation
				c.active[Generation] = 1
				c.active[Hashing] = budgetFor(mode).share(Hashing).reserve
				c.active[Fingerprinting] = 1
				c.waiting[Generation] = 1
				c.waiting[kind] = 1
				if grant, _ := c.try(context.Background(), Generation); grant != nil {
					t.Fatal("extra generation jumped ahead of a ready hash")
				}
				grant, _ := c.try(context.Background(), kind)
				if grant == nil {
					t.Fatal("hash blocked behind the yielding generator")
				}
				grant()
				grant, _ = c.try(context.Background(), Generation)
				if grant == nil {
					t.Fatal("generation did not reclaim idle capacity")
				}
				grant()
			})
		}
	}
}

func TestFirstGeneratorKeepsTurnAndCappedFingerprintDoesNotBlock(t *testing.T) {
	c, _ := controllerIn("high")
	b := budgetFor("high")
	c.active[Fingerprinting] = b.share(Fingerprinting).cap
	c.waiting[Fingerprinting] = 1
	c.waiting[Hashing] = 1
	if !c.fits(b, Generation) {
		t.Fatal("first generator must stay in rotation")
	}
	c.active[Generation] = 1
	c.waiting[Hashing] = 0
	if !c.fits(b, Generation) {
		t.Fatal("capped fingerprints cannot take the available slot")
	}
}
