package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/processing"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Lookup on open: when a person opens or plays a scene whose scene-scoped
// provider lookup (timestamp.trade) is overdue or has never run, the lookup
// is queued at once on the interactive metadata lane instead of waiting for
// the backlog to reach it.
const (
	// SceneOpenLookupsPerAccount bounds the lookups one account queues per
	// minute; SceneOpenLookupsPerMinute bounds them for the whole server.
	SceneOpenLookupsPerAccount = 30
	SceneOpenLookupsPerMinute  = 120
	// SceneOpenAccountLimit bounds the lookups one account's opens have
	// queued or running at once; SceneOpenQueueLimit bounds the queued ones
	// for the whole server. Past either, an open queues nothing more.
	SceneOpenAccountLimit = 8
	SceneOpenQueueLimit   = 32
	// sceneOpenRecheck is how long a scene that was checked is not checked
	// again, so repeated opens of one scene cost one read.
	sceneOpenRecheck = 10 * time.Minute
	// sceneOpenRecentLimit bounds the remembered scenes.
	sceneOpenRecentLimit = 10_000
)

// SceneOpenLookupResult says what one open queued.
type SceneOpenLookupResult struct {
	// Queued counts the lookups this open queued.
	Queued int
	// Skipped says why nothing (more) was queued: "recent", "paused",
	// "rate_limited", "account_full", "queue_full", "unsupported" or "".
	Skipped string
}

// sceneLookupRepository lists a scene's due scene-scoped lookups.
type sceneLookupRepository interface {
	ListDueSceneLookupTargets(context.Context, string, time.Time) ([]storage.MetadataProviderRefreshTarget, error)
}

// interactiveQueueCounter counts the lookups queued on the interactive lane.
type interactiveQueueCounter interface {
	CountQueuedInteractiveMetadataJobs(context.Context) (int, error)
}

// backgroundLookupPromoter finds a scene's queued background lookups and
// moves one to the interactive lane.
type backgroundLookupPromoter interface {
	ListQueuedBackgroundSceneLookups(context.Context, string) ([]storage.Job, error)
	PromoteQueuedMetadataJob(context.Context, string, string, json.RawMessage) (storage.Job, bool, error)
	GetJobByIdempotencyKey(context.Context, string, storage.JobType, string) (storage.Job, error)
}

// sceneOpenLimiter deduplicates scene checks, rate-limits queued lookups per
// account and globally over fixed one-minute windows, and caps each
// account's lookups in flight.
type sceneOpenLimiter struct {
	mutex      sync.Mutex
	window     time.Time
	perAccount map[string]int
	global     int
	recent     map[string]time.Time
	// inFlight holds each account's places: reservations an open holds while
	// it queues a lookup, then the queued or running lookups by job ID.
	// owners maps each bound job ID to its account.
	inFlight     map[string]map[string]struct{}
	owners       map[string]string
	reservations uint64
	// queueing serializes the global cap's count and the create it allows.
	queueing sync.Mutex
}

// sceneOpenReservation is one of an account's places, held from before a
// lookup is created until it is bound to the job or released.
type sceneOpenReservation struct {
	limiter      *sceneOpenLimiter
	account, key string
	// window is the rate window the open's take was spent in.
	window time.Time
}

// reserve takes one of account's SceneOpenAccountLimit places, checking and
// taking in one step so concurrent opens cannot overshoot, or reports none.
func (limiter *sceneOpenLimiter) reserve(account string) (*sceneOpenReservation, bool) {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	if len(limiter.inFlight[account]) >= SceneOpenAccountLimit {
		return nil, false
	}
	if limiter.inFlight == nil {
		limiter.inFlight, limiter.owners = make(map[string]map[string]struct{}), make(map[string]string)
	}
	if limiter.inFlight[account] == nil {
		limiter.inFlight[account] = make(map[string]struct{})
	}
	limiter.reservations++
	key := fmt.Sprintf("reserved:%d", limiter.reservations)
	limiter.inFlight[account][key] = struct{}{}
	return &sceneOpenReservation{limiter: limiter, account: account, key: key}, true
}

// bind turns the reservation into jobID's place. It runs before the job can
// launch, so the job's end always finds its owner.
func (reservation *sceneOpenReservation) bind(jobID string) {
	if reservation == nil {
		return
	}
	limiter := reservation.limiter
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	delete(limiter.inFlight[reservation.account], reservation.key)
	if limiter.inFlight[reservation.account] == nil {
		limiter.inFlight[reservation.account] = make(map[string]struct{})
	}
	limiter.inFlight[reservation.account][jobID] = struct{}{}
	limiter.owners[jobID] = reservation.account
	reservation.key = ""
}

// release gives back a reservation that queued nothing; a bound one is
// released by its job's end instead.
func (reservation *sceneOpenReservation) release() {
	if reservation == nil || reservation.key == "" {
		return
	}
	limiter := reservation.limiter
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	delete(limiter.inFlight[reservation.account], reservation.key)
	if len(limiter.inFlight[reservation.account]) == 0 {
		delete(limiter.inFlight, reservation.account)
	}
	reservation.key = ""
}

// finished frees jobID's place once its run has ended for good.
func (limiter *sceneOpenLimiter) finished(jobID string) {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	account, ok := limiter.owners[jobID]
	if !ok {
		return
	}
	delete(limiter.owners, jobID)
	delete(limiter.inFlight[account], jobID)
	if len(limiter.inFlight[account]) == 0 {
		delete(limiter.inFlight, account)
	}
}

// accountRoom reports whether account has a free place, for the early exit
// before any work; reserve is what holds one.
func (limiter *sceneOpenLimiter) accountRoom(account string) bool {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	return len(limiter.inFlight[account]) < SceneOpenAccountLimit
}

// claimScene reports whether sceneID was not checked within sceneOpenRecheck
// and, if so, remembers it as checked at now.
func (limiter *sceneOpenLimiter) claimScene(sceneID string, now time.Time) bool {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	if limiter.recent == nil {
		limiter.recent = make(map[string]time.Time)
	}
	if checked, ok := limiter.recent[sceneID]; ok && now.Sub(checked) < sceneOpenRecheck {
		return false
	}
	if len(limiter.recent) >= sceneOpenRecentLimit {
		for id, checked := range limiter.recent {
			if now.Sub(checked) >= sceneOpenRecheck {
				delete(limiter.recent, id)
			}
		}
		if len(limiter.recent) >= sceneOpenRecentLimit {
			return false
		}
	}
	limiter.recent[sceneID] = now
	return true
}

// forgetScene lets a scene be checked again, after a check that queued
// nothing because of a limit or a failure.
func (limiter *sceneOpenLimiter) forgetScene(sceneID string) {
	limiter.mutex.Lock()
	delete(limiter.recent, sceneID)
	limiter.mutex.Unlock()
}

// roll starts a new window when now is past the current one. The caller
// holds mutex.
func (limiter *sceneOpenLimiter) roll(now time.Time) {
	if limiter.perAccount == nil || now.Sub(limiter.window) >= time.Minute {
		limiter.window, limiter.perAccount, limiter.global = now, make(map[string]int), 0
	}
}

// room reports whether account may queue another lookup now.
func (limiter *sceneOpenLimiter) room(account string, now time.Time) bool {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	limiter.roll(now)
	return limiter.global < SceneOpenLookupsPerMinute && limiter.perAccount[account] < SceneOpenLookupsPerAccount
}

// take spends one lookup of account's and the server's budget, or reports
// that either is spent.
func (limiter *sceneOpenLimiter) take(account string, now time.Time) bool {
	_, ok := limiter.takeIn(account, now)
	return ok
}

// takeIn is take that also returns the window the take was spent in, which
// a refund must name (see giveBack).
func (limiter *sceneOpenLimiter) takeIn(account string, now time.Time) (time.Time, bool) {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	limiter.roll(now)
	if limiter.global >= SceneOpenLookupsPerMinute || limiter.perAccount[account] >= SceneOpenLookupsPerAccount {
		return time.Time{}, false
	}
	limiter.global++
	limiter.perAccount[account]++
	return limiter.window, true
}

// giveBack returns a lookup take spent in window on an attempt that queued
// nothing, only while window is still the current one: a refund after
// another open rolled the window would come out of the new window's budget.
func (limiter *sceneOpenLimiter) giveBack(account string, window time.Time) {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	if limiter.perAccount == nil || !limiter.window.Equal(window) {
		return
	}
	if limiter.global > 0 {
		limiter.global--
	}
	if limiter.perAccount[account] > 0 {
		limiter.perAccount[account]--
	}
}

// acquire holds one of account's places and spends one of its rate budget
// for a lookup an open is about to queue or raise, or says which limit
// stopped it.
func (limiter *sceneOpenLimiter) acquire(account string, now time.Time) (*sceneOpenReservation, string) {
	reservation, ok := limiter.reserve(account)
	if !ok {
		return nil, "account_full"
	}
	window, ok := limiter.takeIn(account, now)
	if !ok {
		reservation.release()
		return nil, "rate_limited"
	}
	reservation.window = window
	return reservation, ""
}

// unspent releases a place and the rate take an attempt did not use, the
// take only into the window it was spent in.
func (limiter *sceneOpenLimiter) unspent(reservation *sceneOpenReservation, account string) {
	reservation.release()
	if reservation != nil {
		limiter.giveBack(account, reservation.window)
	}
}

// QueueSceneOpenLookups queues the scene's overdue or never-run scene-scoped
// provider lookups on the interactive metadata lane. account identifies the
// person (a digest), for the per-account rate limit. It queues nothing while
// metadata lookups are paused, for a scene checked recently, or past either
// rate limit. A held provider's lookup moves to the hold's end as a
// scheduled refresh's would. Each lookup takes the scheduled refresh's
// idempotency key and advances its target, so the backlog and an open never
// queue the same lookup twice.
func (service *Service) QueueSceneOpenLookups(ctx context.Context, sceneID,
	account string) (SceneOpenLookupResult, error) {
	repository, ok := service.repository.(sceneLookupRepository)
	if !ok || sceneID == "" {
		return SceneOpenLookupResult{Skipped: "unsupported"}, nil
	}
	if store, ok := service.repository.(processing.Store); ok {
		policy, err := store.GetProcessingPolicy(ctx)
		if err != nil {
			return SceneOpenLookupResult{}, fmt.Errorf("read processing policy: %w", err)
		}
		if policy.MetadataLookupsPaused {
			return SceneOpenLookupResult{Skipped: "paused"}, nil
		}
	}
	now := time.Now().UTC()
	limiter := &service.sceneOpens
	if !limiter.room(account, now) {
		return SceneOpenLookupResult{Skipped: "rate_limited"}, nil
	}
	if !limiter.accountRoom(account) {
		return SceneOpenLookupResult{Skipped: "account_full"}, nil
	}
	if !limiter.claimScene(sceneID, now) {
		return SceneOpenLookupResult{Skipped: "recent"}, nil
	}
	targets, err := repository.ListDueSceneLookupTargets(ctx, sceneID, now)
	if err != nil {
		limiter.forgetScene(sceneID)
		return SceneOpenLookupResult{}, err
	}
	result := SceneOpenLookupResult{}
	unheld, ready := map[string]bool{}, make(map[refreshCapability]bool)
	for _, target := range targets {
		if held, err := service.deferHeldRefresh(ctx, target, now, unheld); err != nil {
			// No take is spent yet for this target; the scene is checked
			// again at its next open.
			limiter.forgetScene(sceneID)
			return result, err
		} else if held {
			continue
		}
		if !service.metadataProviderReady(ctx, target, ready) {
			continue
		}
		// Past a limit the rest stay due for the backlog or a later open;
		// the open never waits for room.
		reservation, stopped := limiter.acquire(account, now)
		if stopped != "" {
			limiter.forgetScene(sceneID)
			result.Skipped = stopped
			return result, nil
		}
		created, full, err := service.queueSceneOpenLookup(ctx, target, now, reservation)
		if !created {
			limiter.unspent(reservation, account)
		}
		if err != nil {
			limiter.forgetScene(sceneID)
			return result, err
		}
		if full {
			limiter.forgetScene(sceneID)
			result.Skipped = "queue_full"
			return result, nil
		}
		if created {
			result.Queued++
		}
	}
	// A lookup of this scene the backlog already queued (its target then no
	// longer shows as due) is raised to the interactive lane.
	promoter, ok := service.repository.(backgroundLookupPromoter)
	if !ok {
		return result, nil
	}
	queued, err := promoter.ListQueuedBackgroundSceneLookups(ctx, sceneID)
	if err != nil {
		// No take is spent yet for a raise; the scene is checked again at
		// its next open.
		limiter.forgetScene(sceneID)
		return result, err
	}
	for _, job := range queued {
		// A raise stopped by a limit leaves the scene to be checked again
		// at its next open, not after the recheck window.
		reservation, stopped := limiter.acquire(account, now)
		if stopped != "" {
			limiter.forgetScene(sceneID)
			result.Skipped = stopped
			return result, nil
		}
		raised, full, err := service.raiseSceneLookup(ctx, job, reservation)
		if !raised {
			// Nothing was raised (a limit, or the job already left the
			// background queue): its place and rate take go back.
			limiter.unspent(reservation, account)
		}
		if err != nil {
			limiter.forgetScene(sceneID)
			return result, err
		}
		if full {
			limiter.forgetScene(sceneID)
			result.Skipped = "queue_full"
			return result, nil
		}
		if raised {
			result.Queued++
		}
	}
	return result, nil
}

// raiseSceneLookup moves a queued background lookup to the interactive lane,
// within SceneOpenQueueLimit, and wakes its worker so it runs there.
func (service *Service) raiseSceneLookup(ctx context.Context, job storage.Job,
	reservation *sceneOpenReservation) (raised, full bool, err error) {
	service.sceneOpens.queueing.Lock()
	defer service.sceneOpens.queueing.Unlock()
	if full, err = service.interactiveQueueFull(ctx); err != nil || full {
		return false, full, err
	}
	return service.promoteMetadataJob(ctx, job, reservation)
}

// promoteMetadataJob rewrites a queued background lookup as interactive,
// binds reservation to it, then wakes the worker waiting for it on the
// background lane, which gives it up and relaunches it on the interactive
// lane; with no worker it is launched there. The caller holds
// sceneOpens.queueing.
func (service *Service) promoteMetadataJob(ctx context.Context, job storage.Job,
	reservation *sceneOpenReservation) (bool, bool, error) {
	promoter, ok := service.repository.(backgroundLookupPromoter)
	if !ok {
		return false, false, nil
	}
	var request metadataProviderRequest
	if err := json.Unmarshal(job.RequestJSON, &request); err != nil {
		return false, false, nil
	}
	request.Interactive, request.Background = true, false
	requestJSON, err := json.Marshal(request)
	if err != nil {
		return false, false, fmt.Errorf("encode raised scene lookup: %w", err)
	}
	promoted, changed, err := promoter.PromoteQueuedMetadataJob(ctx, job.LibraryID, job.ID, requestJSON)
	if err != nil || !changed {
		return false, false, err
	}
	reservation.bind(promoted.ID)
	if !service.signalPromotion(promoted.ID) {
		service.launch(promoted)
	}
	return true, false, nil
}

// watchPromotionLocked registers, as job becomes active, the channel a scene
// open closes to raise it, when it is a background scene lookup. Doing it
// with the job's activation means an open that finds the job active always
// finds the channel, even before the job's worker has run. The caller holds
// mutex.
func (service *Service) watchPromotionLocked(job storage.Job) {
	if job.Type != storage.JobTypeMetadataProvider ||
		metadataLane(service, context.Background(), job) != laneMetadata {
		return
	}
	if service.promotions == nil {
		service.promotions = make(map[string]chan struct{})
	}
	service.promotions[job.ID] = make(chan struct{})
}

// promotionSignal returns the channel registered for jobID as it became
// active, closed once a scene open raises the job (possibly before this
// worker asks), or nil when nothing can raise it.
func (service *Service) promotionSignal(jobID string) <-chan struct{} {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if promoted, ok := service.promotions[jobID]; ok {
		return promoted
	}
	return nil
}

// unwatchPromotion stops watching a job that has passed admission or ended.
func (service *Service) unwatchPromotion(jobID string) {
	service.mutex.Lock()
	delete(service.promotions, jobID)
	service.mutex.Unlock()
}

// signalPromotion wakes the worker of jobID, registered or still to ask, and
// reports whether the job's worker will act on it. A job with no worker
// (not active) reports false, for the caller to launch it.
func (service *Service) signalPromotion(jobID string) bool {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if promoted, ok := service.promotions[jobID]; ok {
		// Closed but kept: the worker picks it up whenever it asks.
		select {
		case <-promoted:
		default:
			close(promoted)
		}
		return true
	}
	return false
}

// isClosed reports whether signal has been closed.
func isClosed(signal <-chan struct{}) bool {
	select {
	case <-signal:
		return true
	default:
		return false
	}
}

// promotedJob reloads a job its worker gave up for promotion, to relaunch it
// on the interactive lane, or nil when it is no longer queued.
func (service *Service) promotedJob(queued storage.Job) *storage.Job {
	ctx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
	defer cancel()
	job, err := service.repository.GetJob(ctx, queued.LibraryID, queued.ID)
	if err != nil || job.Status != storage.JobQueued {
		return nil
	}
	return &job
}

// interactiveQueueFull reports whether SceneOpenQueueLimit lookups already
// wait on the interactive lane. The caller holds sceneOpens.queueing.
func (service *Service) interactiveQueueFull(ctx context.Context) (bool, error) {
	counter, ok := service.repository.(interactiveQueueCounter)
	if !ok {
		return false, nil
	}
	queued, err := counter.CountQueuedInteractiveMetadataJobs(ctx)
	if err != nil {
		return false, fmt.Errorf("count queued scene open lookups: %w", err)
	}
	return queued >= SceneOpenQueueLimit, nil
}

// queueSceneOpenLookup queues one due target as an interactive lookup and
// advances the target, as the scheduler does for a background one. It
// reports full, queueing nothing, when SceneOpenQueueLimit lookups already
// wait. A lookup it queues or raises takes reservation, bound before the job
// can launch.
func (service *Service) queueSceneOpenLookup(ctx context.Context, target storage.MetadataProviderRefreshTarget,
	now time.Time, reservation *sceneOpenReservation) (created, full bool, err error) {
	purpose := metadataservice.RefreshPurposeForTarget(target.Purpose)
	requestJSON, err := json.Marshal(metadataProviderRequest{ProviderID: target.ProviderID,
		EntityID: target.EntityID, Actor: purpose.Actor(), Purpose: string(purpose), Kind: target.EntityKind,
		Interactive: true, SceneMatchTransferID: target.SceneMatchTransferID})
	if err != nil {
		return false, false, fmt.Errorf("encode scene open lookup: %w", err)
	}
	service.sceneOpens.queueing.Lock()
	defer service.sceneOpens.queueing.Unlock()
	if full, err = service.interactiveQueueFull(ctx); err != nil || full {
		return false, full, err
	}
	key := scheduledMetadataRefreshKey(purpose, target)
	conflict := false
	_, created, err = service.admit(func() (storage.Job, bool, error) {
		job, created, err := service.repository.CreateJob(ctx, storage.CreateJobParams{LibraryID: target.LibraryID,
			Type: storage.JobTypeMetadataProvider, IdempotencyKey: key,
			MaxAttempts: defaultMaxRetries, ProgressTotal: 1, ProgressUnit: "entity", RequestJSON: requestJSON})
		if errors.Is(err, storage.ErrJobConflict) {
			// The backlog already queued this due time.
			conflict = true
			return job, false, nil
		}
		if err == nil && created {
			// admit launches the job when this returns: its place is
			// bound first, so its end always frees it.
			reservation.bind(job.ID)
		}
		return job, created, err
	})
	if err != nil {
		return false, false, fmt.Errorf("create scene open lookup: %w", err)
	}
	if promoter, ok := service.repository.(backgroundLookupPromoter); ok && conflict {
		// Raise the backlog's job rather than leave it at background priority.
		existing, err := promoter.GetJobByIdempotencyKey(ctx, target.LibraryID, storage.JobTypeMetadataProvider, key)
		if err == nil && existing.Status == storage.JobQueued {
			if created, _, err = service.promoteMetadataJob(ctx, existing, reservation); err != nil {
				return false, false, err
			}
		}
	}
	if err := service.repository.MarkMetadataProviderRefreshScheduled(ctx, target, now); err != nil &&
		!errors.Is(err, storage.ErrJobConflict) {
		return created, false, fmt.Errorf("advance scene open lookup: %w", err)
	}
	return created, false, nil
}
