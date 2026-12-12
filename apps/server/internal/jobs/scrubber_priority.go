package jobs

import (
	"context"
	"log/slog"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Scrubber priority (storage.PrioritizeSceneScrubbers). A lane
// with marked work starts it ahead of its backlog, most recently asked for
// first, but never all of it: of every viewPriorityShare jobs the lane starts
// while it holds both, at least one is its oldest backlog job. A flood of
// marks therefore slows the backlog by at most that share and never stops it,
// and every other lane, with its own workers and its own permits, is not
// affected at all. The lane's limits are the same either way: a mark changes
// which queued job starts next, never how many start.
const viewPriorityShare = 4

type viewPriorityQueue interface {
	ListViewPriorityGeneratedAssetJobs(context.Context, storage.GeneratedAssetJobLane, int, bool) ([]storage.Job, error)
}

type scrubberPriorityCarrier interface {
	CarryScrubberPriority(context.Context, string, string) error
}

// listViewPriorityLane lists lane's marked runnable jobs, or none when the
// repository keeps no marks.
func (service *Service) listViewPriorityLane(ctx context.Context, lane storage.GeneratedAssetJobLane, limit int,
	skipHeavy bool) ([]storage.Job, error) {
	queue, ok := service.repository.(viewPriorityQueue)
	if !ok || limit < 1 {
		return nil, nil
	}
	return queue.ListViewPriorityGeneratedAssetJobs(ctx, lane, limit, skipHeavy)
}

type recentSpriteQueue interface {
	ListRecentSpriteJobs(context.Context, int, bool) ([]storage.Job, error)
}

// Unlike a view mark, a recent addition only affects launch order. It never
// consumes a viewer's mark budget, bypasses a hold or writes viewing data.
func (service *Service) recentSprites(ctx context.Context, limit int, skipHeavy bool) []storage.Job {
	queue, ok := service.repository.(recentSpriteQueue)
	if !ok {
		return nil
	}
	service.mutex.Lock()
	full := service.laneLaunches[laneSprite] >= 2*service.laneWaitingLimit(laneSprite)
	service.mutex.Unlock()
	if full {
		return nil
	}
	jobs, err := queue.ListRecentSpriteJobs(ctx, limit, skipHeavy)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("recent sprite priority unavailable, using the backlog", "error", err)
		}
		return nil
	}
	return jobs
}

func (service *Service) launchWithViewPriority(lane workerLane, marked, recent, backlog []storage.Job) {
	offerWithViewPriority(marked, recent, backlog, func() bool { return service.backlogTurn(lane) },
		func(job storage.Job, origin launchOrigin) bool {
			_, full := service.startInLane(job, lane, origin)
			return full
		})
}

// Both priority sources share the same cap. Real marks are removed from
// the backlog so they stay in request order. Recent titles stay eligible for
// the oldest turn too, even if the recent window covers the entire queue.
func offerWithViewPriority(marked, recent, backlog []storage.Job, backlogTurn func() bool,
	start func(storage.Job, launchOrigin) (full bool)) {
	priority := marked
	if len(marked) == 0 {
		priority = recent
	}
	seen := make(map[string]bool, len(priority))
	for _, job := range marked {
		seen[job.ID] = true
	}
	for len(priority) > 0 || len(backlog) > 0 {
		var job storage.Job
		origin := launchMarked
		if len(priority) == 0 || (len(backlog) > 0 && backlogTurn()) {
			origin = launchBacklog
			job, backlog = backlog[0], backlog[1:]
		} else {
			job, priority = priority[0], priority[1:]
		}
		if origin == launchBacklog || len(marked) == 0 {
			if seen[job.ID] {
				continue
			}
			if len(recent) > 0 {
				seen[job.ID] = true
			}
		}
		if start(job, origin) {
			return
		}
	}
}

// backlogTurn reports whether lane's next start must be a backlog job.
func (service *Service) backlogTurn(lane workerLane) bool {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	return service.viewPriorityStreak[lane] >= viewPriorityShare-1
}

// countViewPriorityLaunchLocked records a start for the fair share. The
// caller holds mutex.
func (service *Service) countViewPriorityLaunchLocked(lane workerLane, origin launchOrigin) {
	if origin == launchBacklog {
		if service.viewPriorityStreak[lane] != 0 {
			delete(service.viewPriorityStreak, lane)
		}
		return
	}
	if service.viewPriorityStreak == nil {
		service.viewPriorityStreak = make(map[workerLane]int)
	}
	service.viewPriorityStreak[lane]++
}

// carryScrubberPriority moves a finished sprite's mark to the job of its
// seek manifest when that job is queued. A failure is logged and otherwise
// ignored: the manifest then waits its normal turn.
func (service *Service) carryScrubberPriority(ctx context.Context, spriteJob, manifestJob storage.Job) {
	carrier, ok := service.repository.(scrubberPriorityCarrier)
	if !ok || manifestJob.ID == "" || manifestJob.Status != storage.JobQueued {
		return
	}
	if err := carrier.CarryScrubberPriority(ctx, spriteJob.ID, manifestJob.ID); err != nil && ctx.Err() == nil {
		slog.Warn("scrubber priority could not follow the sprite to its seek manifest", "error", err)
	}
}
