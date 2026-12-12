package jobs

import (
	"context"
	"fmt"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The pHash backfill recomputes every stored pHash under the preferred
// recipe. Its jobs run in their own lane (lanePHashBackfill) with the
// lowest processing priority (processing.Backfill), so previews, sprites,
// first pHashes, hashing and metadata always go first. How many run at once
// follows playback: up to the idle limit while nobody streams, and the
// streaming limit while anyone does. Running jobs are never interrupted; the
// limit only gates starts.
const (
	// DefaultPHashBackfillIdleWorkers bounds backfill jobs while nothing
	// streams. The processing mode's backfill cap (1, 2 or 4) bounds it too.
	DefaultPHashBackfillIdleWorkers = 4
	// DefaultPHashBackfillStreamingWorkers bounds backfill jobs while anyone
	// streams.
	DefaultPHashBackfillStreamingWorkers = 1
	// MaxPHashBackfillWorkers bounds both settings.
	MaxPHashBackfillWorkers = 16
	// phashBackfillPoll is how often a waiting backfill job rechecks the
	// streaming state when no backfill job has finished.
	phashBackfillPoll = time.Second
	// phashBackfillIdleInterval is how long the backfill walk rests after a
	// whole walk found no target.
	phashBackfillIdleInterval = 5 * time.Minute
)

// SetPHashBackfill sizes the pHash backfill lane: idle bounds its jobs while
// streaming reports false, and whileStreaming bounds them while it reports
// true. Zero while streaming pauses new backfill jobs during playback. A nil
// streaming function never reports playback. Values out of range keep the
// defaults. Call it before Recover starts any work.
func (service *Service) SetPHashBackfill(idle, whileStreaming int, streaming func() bool) {
	if idle < 1 || idle > MaxPHashBackfillWorkers {
		idle = DefaultPHashBackfillIdleWorkers
	}
	if whileStreaming < 0 || whileStreaming > idle {
		whileStreaming = min(DefaultPHashBackfillStreamingWorkers, idle)
	}
	service.mutex.Lock()
	defer service.mutex.Unlock()
	service.phashBackfillIdle, service.phashBackfillWhileStreaming = idle, whileStreaming
	service.streamingActive = streaming
	service.phashBackfillWorkers = make(chan struct{}, idle)
}

// phashBackfillLimitLocked is how many backfill jobs may run now, and whether
// playback set it. The caller holds mutex.
func (service *Service) phashBackfillLimitLocked() (int, bool) {
	if service.streamingActive != nil && service.streamingActive() {
		return service.phashBackfillWhileStreaming, true
	}
	return service.phashBackfillIdle, false
}

// awaitPHashBackfillSlot waits until fewer backfill jobs run than the current
// limit allows and takes a slot. It reports false when ctx ends first. While
// it waits, the job's deferral reason says why.
func (service *Service) awaitPHashBackfillSlot(ctx context.Context, jobID string) (func(), bool) {
	for {
		service.mutex.Lock()
		limit, streaming := service.phashBackfillLimitLocked()
		if service.phashBackfillRunning < limit {
			service.phashBackfillRunning++
			delete(service.deferred, jobID)
			service.mutex.Unlock()
			return func() {
				service.mutex.Lock()
				service.phashBackfillRunning--
				service.mutex.Unlock()
				signal(service.phashBackfillFreed)
			}, true
		}
		if service.deferred == nil {
			service.deferred = make(map[string]string)
		}
		switch {
		case streaming && limit == 0:
			service.deferred[jobID] = "pHash backfill is paused while media is streaming."
		case streaming:
			service.deferred[jobID] = fmt.Sprintf("pHash backfill runs %d at a time while media is streaming.", limit)
		default:
			service.deferred[jobID] = fmt.Sprintf("pHash backfill runs %d at a time.", limit)
		}
		freed := service.phashBackfillFreed
		service.mutex.Unlock()
		timer := time.NewTimer(phashBackfillPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			service.mutex.Lock()
			delete(service.deferred, jobID)
			service.mutex.Unlock()
			return nil, false
		case <-freed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// phashBackfillWithinLimit reports whether the backfill jobs holding slots,
// including the caller's, still fit the limit for the current streaming
// state.
func (service *Service) phashBackfillWithinLimit() bool {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	limit, _ := service.phashBackfillLimitLocked()
	return service.phashBackfillRunning <= limit
}

// phashBackfillQueueBound is how many backfill jobs may be queued or running
// at once. The backfill walk adds work only below it, so the durable queue
// never holds the whole backfill and first pHashes never queue behind it.
func (service *Service) phashBackfillQueueBound() int {
	return max(2, 2*cap(service.phashBackfillWorkers))
}

// scheduleBackfillPHashes queues the next blobs whose stored pHash needs the
// preferred recipe, up to the backfill lane's queue bound. Its own cursor
// walks only backfill targets and advances only past blobs it examined, so
// every blob is reached however slowly the lane drains.
func (service *Service) scheduleBackfillPHashes(ctx context.Context) error {
	if service.generatedAssets == nil {
		return nil
	}
	service.mutex.Lock()
	cursor, idle := service.phashBackfillCursor, time.Now().Before(service.phashBackfillIdleUntil)
	service.mutex.Unlock()
	if idle {
		return nil
	}
	bound := service.phashBackfillQueueBound()
	active, err := service.repository.CountActivePHashBackfillJobs(ctx, bound)
	if err != nil {
		return fmt.Errorf("count pHash backfill jobs: %w", err)
	}
	// A job can already be complete in storage while its worker is still
	// releasing the lane. Do not advance the cursor past a replacement we
	// cannot launch yet. Both counts include running work, so use the larger.
	service.mutex.Lock()
	active = max(active, service.laneLaunches[lanePHashBackfill])
	service.mutex.Unlock()
	if active >= bound {
		return nil
	}
	targets, next, err := service.repository.ListFingerprintGenerationTargetPage(ctx,
		storage.FingerprintTargetPage{AfterBlobID: cursor, Limit: bound - active, Kind: storage.FingerprintTargetsBackfill})
	if err != nil {
		return fmt.Errorf("list pHash backfill targets: %w", err)
	}
	service.mutex.Lock()
	service.phashBackfillCursor = next
	if cursor == "" && len(targets) == 0 {
		// A whole walk found nothing: the backfill is done, or waits only
		// for work already queued. Look again after a while instead of
		// scanning the library every pass.
		service.phashBackfillIdleUntil = time.Now().Add(phashBackfillIdleInterval)
	}
	service.mutex.Unlock()
	for _, target := range targets {
		if _, err := service.scheduleFingerprintTarget(ctx, target, true); err != nil {
			return err
		}
	}
	return nil
}
