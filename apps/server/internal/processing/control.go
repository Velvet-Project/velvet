// Package processing owns durable operator preferences and bounded admission.
// It never interrupts an operation that already acquired a permit.
package processing

import (
	"context"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// policyRefreshInterval bounds how long a cached policy is trusted, and so how
// late a waiter observes a policy edit made outside this controller.
const policyRefreshInterval = 250 * time.Millisecond

// Work names the kind of work a caller asks admission for. Every kind but
// Gate and Metadata holds one permit of the processing mode's budget while
// it runs.
type Work uint8

const (
	// Gate takes no permit: it honors a pause and policy read failures only.
	Gate Work = iota
	// Hashing is the scanner's byte pass over a new or changed file.
	Hashing
	// Fingerprinting generates a pHash.
	Fingerprinting
	// Generation renders background thumbnails, previews, sprites and captions.
	Generation
	// Metadata runs a background metadata provider lookup. Lookups are
	// network work, so they take no permit of the shared budget and the
	// GPU/CPU pause does not stop them: only the metadata lookups pause and
	// policy read failures do. Their concurrency is bounded by the jobs
	// service's own metadata worker pools.
	Metadata
	// Backfill recomputes a stored pHash under a newer recipe. It has the
	// lowest priority: it takes a permit only while no other kind that fits is
	// waiting, never takes the turn, and reserves nothing.
	Backfill
	workKinds
)

func (work Work) String() string {
	if work >= workKinds {
		return "unknown"
	}
	return [...]string{"gate", "hashing", "fingerprinting", "generation", "metadata", "backfill"}[work]
}

// share bounds one kind of work: it never holds more than cap permits, and
// reserve of them are kept free for it while it holds fewer.
type share struct{ cap, reserve int }

// lowModeHashTurns is how many permits hashing takes in a row, in low mode,
// before the turn moves on while other kinds wait. Low mode has a single
// permit, and a file hash holds it for milliseconds where a pHash holds it
// for over a second, so strict one-for-one turns left a new-file batch
// waiting behind a pHash per file. Weighting the turn keeps new files hashing
// at about the earlier rate while pHash still gets a permit every few hashes.
const lowModeHashTurns = 8

// budget is one processing mode: total is the mode's permit budget, which
// every kind together never exceeds. hashTurns, when above one, lets hashing
// keep the turn for that many permits in a row.
type budget struct {
	total     int
	shares    [workKinds]share
	hashTurns int
}

func (budget budget) share(work Work) share { return budget.shares[work] }

// budgets keeps each mode's total at its existing limit (1, 4 and 8) and
// splits it by kind. Standard and high reserve permits for hashing and for
// fingerprinting, so neither backlog can delay the other; no background kind
// may hold more than half the budget. Low mode has one permit, so it reserves
// none and arbitrates by turn (see Controller.try). Metadata has no share:
// lookups never take a permit of the budget.
var budgets = map[string]budget{
	"low": {total: 1, hashTurns: lowModeHashTurns, shares: [workKinds]share{
		Hashing: {cap: 1}, Fingerprinting: {cap: 1}, Generation: {cap: 1}, Backfill: {cap: 1}}},
	"standard": {total: 4, shares: [workKinds]share{
		Hashing: {cap: 4, reserve: 1}, Fingerprinting: {cap: 2, reserve: 1}, Generation: {cap: 2},
		Backfill: {cap: 2}}},
	"high": {total: 8, shares: [workKinds]share{
		Hashing: {cap: 8, reserve: 2}, Fingerprinting: {cap: 4, reserve: 1}, Generation: {cap: 4},
		Backfill: {cap: 4}}},
}

// budgeted reports whether work takes a permit of the shared budget.
func (work Work) budgeted() bool { return work != Gate && work != Metadata }

// budgetFor returns the mode's budget; an unknown mode admits nothing.
func budgetFor(mode string) budget { return budgets[mode] }

type Store interface {
	GetProcessingPolicy(context.Context) (storage.ProcessingPolicy, error)
}
type Controller struct {
	store              Store
	playbackLimit      func() int
	verificationLimits func() (int, int)
	// refresh serializes policy reads so the store is read outside mutex.
	refresh sync.Mutex
	mutex   sync.Mutex
	sampled time.Time
	policy  storage.ProcessingPolicy
	// active counts held permits by kind; waiting counts callers of each kind
	// blocked in Wait.
	active  [workKinds]int
	waiting [workKinds]int
	// turn is the kind that comes first for the next permit taken outside a
	// reserve. It moves past each kind that takes one, except that hashing
	// keeps it for the budget's hashTurns permits in a row.
	turn Work
	// hashStreak counts hashing's consecutive permits taken outside a
	// reserve; any other kind's grant resets it.
	hashStreak int
	// changed is closed, then replaced, when a permit is released or taken
	// outside a reserve, a waiter leaves, or the policy changes, waking every
	// waiter to retry.
	changed chan struct{}
	// refreshTimer starts the wait after which an idle waiter retries anyway
	// and so re-reads the policy; it returns the timer's channel and its stop.
	// Tests replace it to drive the interval without a clock.
	refreshTimer func(time.Duration) (<-chan time.Time, func())
}

func New(store Store) *Controller {
	return &Controller{store: store, turn: Hashing, changed: make(chan struct{}), refreshTimer: realTimer}
}

// SetPlaybackLimit installs a nonblocking sample of the local playback
// monitor. Negative means normal operation. No operator settings are changed.
func (control *Controller) SetPlaybackLimit(limit func() int) {
	control.mutex.Lock()
	defer control.mutex.Unlock()
	control.playbackLimit = limit
	control.broadcast()
}

// SetVerificationLimits supplies the scanner's nonblocking reader target
// and a shared ceiling for competing background media jobs. Zero readers
// restores the configured policy on the next admission check.
func (control *Controller) SetVerificationLimits(limits func() (int, int)) {
	control.mutex.Lock()
	defer control.mutex.Unlock()
	control.verificationLimits = limits
	control.broadcast()
}

// Reserve space for hashing when large Ceph files are being read. Keep a
// media turn even in Standard mode. Existing grants drain normally, and
// playback can still reduce the budget further.
func (b budget) forVerification(readers, media int) budget {
	if readers <= 0 || b.total <= 1 {
		return b
	}
	readers = min(readers, b.total-1, b.share(Hashing).cap)
	b.total = min(b.total, readers+max(1, media))
	b.shares[Hashing] = share{cap: readers, reserve: readers}
	// A single media slot must rotate between first fingerprints and
	// previews. A dedicated fingerprint reserve would block all previews.
	if b.total-readers == 1 {
		b.shares[Fingerprinting].reserve = 0
	}
	return b
}

// During pressure leave one independent slot for file verification. A
// fingerprint reserve would monopolize the single media slot, so arbitrate
// media work by the usual turn order. Preserve low mode's single shared slot.
// Apply the same budget to every fits check, including competing waiters.
func (b budget) forPlayback(limit int) budget {
	if limit < 0 || b.total == 0 {
		return b
	}
	if limit == 0 {
		b.total = 0
		return b
	}
	b.total = min(b.total, 1+limit)
	b.shares[Hashing] = share{cap: 1, reserve: min(1, b.share(Hashing).reserve)}
	b.shares[Fingerprinting].reserve = 0
	return b
}

func realTimer(interval time.Duration) (<-chan time.Time, func()) {
	timer := time.NewTimer(interval)
	return timer.C, func() { timer.Stop() }
}

// broadcast wakes all current waiters. The caller holds mutex.
func (control *Controller) broadcast() {
	close(control.changed)
	control.changed = make(chan struct{})
}

// current returns the cached policy, reading the store first when it is
// older than policyRefreshInterval. The read happens outside mutex so slot
// releases never wait on the database.
func (control *Controller) current(ctx context.Context) (storage.ProcessingPolicy, bool) {
	control.mutex.Lock()
	fresh := !control.sampled.IsZero() && time.Since(control.sampled) < policyRefreshInterval
	policy := control.policy
	control.mutex.Unlock()
	if fresh {
		return policy, true
	}
	control.refresh.Lock()
	defer control.refresh.Unlock()
	control.mutex.Lock()
	if !control.sampled.IsZero() && time.Since(control.sampled) < policyRefreshInterval {
		policy = control.policy
		control.mutex.Unlock()
		return policy, true
	}
	control.mutex.Unlock()
	read, err := control.store.GetProcessingPolicy(ctx)
	if err != nil {
		return storage.ProcessingPolicy{}, false
	}
	control.mutex.Lock()
	defer control.mutex.Unlock()
	if read != control.policy {
		control.policy = read
		control.broadcast()
	}
	control.sampled = time.Now()
	return read, true
}

// BackgroundCPUPercent shares the live processing policy snapshot.
func (control *Controller) BackgroundCPUPercent(ctx context.Context) (int, bool) {
	policy, ok := control.current(ctx)
	return policy.CPUPercent(), ok
}

// Keep the first generation slot in the normal rotation, so a sustained
// import cannot starve previews. Extra generators (notably long-running
// sprites) yield to byte hashing and first pHashes only when that work can
// actually start. Use this rule in the turn walk as well as admission:
// otherwise the waiting generator could block the very work it yields to.
func (control *Controller) fits(budget budget, work Work) bool {
	if !control.hasCapacity(budget, work) {
		return false
	}
	if work == Generation && control.active[Generation] > 0 {
		for _, kind := range [...]Work{Hashing, Fingerprinting} {
			if control.waiting[kind] > 0 && control.hasCapacity(budget, kind) {
				return false
			}
		}
	}
	return true
}

// hasCapacity reports whether work may take one more permit of budget: the total
// and the kind's cap both have room, and the permits left still cover every
// other kind's unfilled reserve. The caller holds mutex.
func (control *Controller) hasCapacity(budget budget, work Work) bool {
	held := 0
	for kind := Hashing; kind < workKinds; kind++ {
		held += control.active[kind]
	}
	if held >= budget.total || control.active[work] >= budget.share(work).cap {
		return false
	}
	owed := 0
	for kind := Hashing; kind < workKinds; kind++ {
		if kind != work {
			owed += max(0, budget.share(kind).reserve-control.active[kind])
		}
	}
	return budget.total-held-1 >= owed
}

// nextKind returns the permit kind after work in turn order, wrapping past
// Generation. Metadata takes no permit and Backfill is never in turn.
func nextKind(work Work) Work {
	if work+1 >= Metadata {
		return Hashing
	}
	return work + 1
}

// try admits work once or returns why it waits. A permit drawn from the
// kind's own reserve is taken at once. Any other permit goes, in turn order,
// to the first waiting kind that fits, so every waiting kind gets one within
// a bounded number of grants; in low mode that is the whole arbitration,
// with hashing's turn weighted by lowModeHashTurns.
func (control *Controller) try(ctx context.Context, work Work) (func(), string) {
	if control == nil {
		return func() {}, ""
	}
	if _, ok := control.current(ctx); !ok {
		return nil, "Processing preferences could not be read. Background work is waiting."
	}
	control.mutex.Lock()
	defer control.mutex.Unlock()
	// Decide against the newest sampled policy, which another waiter may have
	// refreshed since current returned.
	policy := control.policy
	if work == Metadata {
		// Lookups answer only to their own pause; their worker pools bound them.
		if policy.MetadataLookupsPaused {
			return nil, "Metadata lookups are paused by an administrator."
		}
		return func() {}, ""
	}
	if policy.Paused {
		return nil, "Background work is paused by an administrator."
	}
	if work == Gate {
		return func() {}, ""
	}
	budget := budgetFor(policy.Mode)
	if control.playbackLimit != nil {
		limit := control.playbackLimit()
		budget = budget.forPlayback(limit)
		if limit >= 0 && !control.hasCapacity(budget, work) {
			return nil, "Waiting for playback to catch up."
		}
	}
	if control.verificationLimits != nil {
		readers, media := control.verificationLimits()
		paced := budget.forVerification(readers, media)
		// Reducing media admissions cannot recall an existing job. If two
		// jobs are still draining, don't let the extra one consume the
		// scanner's reservation when the operator budget has room for both.
		// Only a hash may use this headroom, never a new media job.
		if work == Hashing && readers > 0 && media == 1 {
			running := control.active[Fingerprinting] + control.active[Generation] + control.active[Backfill]
			if running > media {
				paced.total = min(budget.total, paced.share(Hashing).cap+running)
			}
		}
		if paced != budget && !control.hasCapacity(paced, work) {
			return nil, "Waiting for library verification."
		}
		budget = paced
	}
	if !control.fits(budget, work) {
		return nil, "Waiting for a processing slot."
	}
	if work == Backfill {
		// Lowest priority: any other waiting kind that fits goes first, and a
		// backfill grant leaves the turn where it is.
		for kind := Hashing; kind < Backfill; kind++ {
			if control.waiting[kind] > 0 && control.fits(budget, kind) {
				return nil, "Waiting behind other background work."
			}
		}
		control.active[work]++
		control.waiting[work]--
		return control.releaser(work), ""
	}
	reserved := control.active[work] < budget.share(work).reserve
	if !reserved {
		for kind := control.turn; kind != work; kind = nextKind(kind) {
			if control.waiting[kind] > 0 && control.fits(budget, kind) {
				return nil, "Waiting for a processing slot."
			}
		}
	}
	control.active[work]++
	control.waiting[work]--
	if !reserved {
		control.turn = control.passTurn(budget, work)
		// Passing the turn on can admit a waiter this grant had held back.
		control.broadcast()
	}
	return control.releaser(work), ""
}

// releaser returns the idempotent release of one permit of work.
func (control *Controller) releaser(work Work) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			control.mutex.Lock()
			control.active[work]--
			control.broadcast()
			control.mutex.Unlock()
		})
	}
}

// passTurn returns the turn after work takes a permit outside its reserve.
// Hashing keeps the turn until it has taken budget.hashTurns permits in a
// row; with hashTurns at one or below, every kind passes it on at once. The
// caller holds mutex.
func (control *Controller) passTurn(budget budget, work Work) Work {
	if work == Hashing && budget.hashTurns > 1 {
		control.hashStreak++
		if control.hashStreak < budget.hashTurns {
			return Hashing
		}
	}
	control.hashStreak = 0
	return nextKind(work)
}

// leave removes a waiter of work that gives up without a permit, and wakes
// the others in case it was first in turn.
func (control *Controller) leave(work Work) {
	control.mutex.Lock()
	defer control.mutex.Unlock()
	control.waiting[work]--
	control.broadcast()
}

func (control *Controller) wake() <-chan struct{} {
	if control == nil {
		return nil
	}
	control.mutex.Lock()
	defer control.mutex.Unlock()
	return control.changed
}

// Wait blocks until admission succeeds or ctx ends. A waiter retries when a
// permit is released or passes the turn on, another waiter leaves, or the
// policy changes, and at least every policyRefreshInterval so edits made
// outside this process are observed. The returned release is idempotent.
func (control *Controller) Wait(ctx context.Context, work Work, waiting func(string)) (func(), error) {
	if control != nil && work.budgeted() {
		control.mutex.Lock()
		control.waiting[work]++
		control.mutex.Unlock()
	}
	for {
		if err := ctx.Err(); err != nil {
			control.abandon(work)
			return nil, err
		}
		// Take the wake channel before trying so a release between a failed
		// attempt and the wait below is never missed.
		changed := control.wake()
		release, reason := control.try(ctx, work)
		if waiting != nil {
			waiting(reason)
		}
		if release != nil {
			return release, nil
		}
		elapsed, stop := control.refreshTimer(policyRefreshInterval)
		select {
		case <-ctx.Done():
			stop()
			control.abandon(work)
			return nil, ctx.Err()
		case <-changed:
			stop()
		case <-elapsed:
		}
	}
}

// abandon unregisters a waiter that leaves Wait without a permit.
func (control *Controller) abandon(work Work) {
	if control != nil && work.budgeted() {
		control.leave(work)
	}
}

// inUse returns the permits held across every kind.
func (control *Controller) inUse() int {
	control.mutex.Lock()
	defer control.mutex.Unlock()
	held := 0
	for _, count := range control.active {
		held += count
	}
	return held
}

func (control *Controller) waitingFor(work Work) int {
	control.mutex.Lock()
	defer control.mutex.Unlock()
	return control.waiting[work]
}
