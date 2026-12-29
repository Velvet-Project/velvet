package jobs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// maxWokenFingerprints bounds the blobs waiting for an immediate pHash
// schedule. Wakes beyond it are dropped; the safety-net pass finds those
// blobs, as it finds any blob whose wake was lost.
const maxWokenFingerprints = 4096

// InspectionStored is called with the blob of each stored inspection. The
// inspection can add a rendition that needs presentation assets and a pHash,
// so it wakes both: the pHash is queued now, not on the next recovery pass,
// and the next presentation pass examines the blob before its window.
func (service *Service) InspectionStored(blobID string) {
	service.WakePresentationAssets()
	blobID = strings.TrimSpace(blobID)
	if blobID == "" {
		return
	}
	service.mutex.Lock()
	if service.wokenFingerprints == nil {
		service.wokenFingerprints = make(map[string]struct{})
	}
	if len(service.wokenFingerprints) < maxWokenFingerprints {
		service.wokenFingerprints[blobID] = struct{}{}
	}
	// The next presentation pass examines the blob's renditions before its
	// window; a blob dropped here is found by the walk.
	if service.wokenPresentations == nil {
		service.wokenPresentations = make(map[string]struct{})
	}
	if len(service.wokenPresentations) < maxWokenFingerprints {
		service.wokenPresentations[blobID] = struct{}{}
	}
	service.mutex.Unlock()
	signal(service.fingerprintWake)
}

// scheduleWokenFingerprints queues pHash work for the blobs named since the
// last call, under the same rules as the recovery pass, whose cursor it
// leaves alone. A blob that is not yet a target, or whose scheduling fails, is
// left to the safety-net pass.
func (service *Service) scheduleWokenFingerprints(ctx context.Context) error {
	if service.generatedAssets == nil {
		return nil
	}
	for {
		service.mutex.Lock()
		blobIDs := make([]string, 0, min(len(service.wokenFingerprints), fingerprintBackfillBatch))
		for blobID := range service.wokenFingerprints {
			if len(blobIDs) == fingerprintBackfillBatch {
				break
			}
			blobIDs = append(blobIDs, blobID)
			delete(service.wokenFingerprints, blobID)
		}
		service.mutex.Unlock()
		if len(blobIDs) == 0 {
			return nil
		}
		// A blob can back several renditions; the page bound leaves room for
		// them, and any it cuts off are recovered by the safety net.
		targets, _, err := service.repository.ListFingerprintGenerationTargetPage(ctx,
			storage.FingerprintTargetPage{BlobIDs: blobIDs, Limit: 5 * fingerprintBackfillBatch})
		if err != nil {
			return fmt.Errorf("list inspected media fingerprints: %w", err)
		}
		for _, target := range targets {
			if _, err := service.scheduleFingerprintTarget(ctx, target, true); err != nil {
				return err
			}
		}
	}
}

// laneWaitingLimit is how many jobs launchInLane lets wait for a worker of
// the lane, on top of the workers themselves.
func (service *Service) laneWaitingLimit(lane workerLane) int {
	return max(1, cap(service.workerPool(lane)))
}

// launchInLane starts a queued job found by recovery or a wake unless its lane
// already holds its workers plus as many waiting jobs. A job it leaves queued
// is durable: it starts when a job of that lane finishes (see refillLanes) or
// on the next safety-net pass. Jobs a person or a running job starts use
// launch and are not limited here.
func (service *Service) launchInLane(job storage.Job, lane workerLane) {
	service.startInLane(job, lane, launchBacklog)
}

// launchOrigin says whether a lane launch came from the lane's scrubber
// priority marks or from its ordinary backlog (see viewPriorityShare).
type launchOrigin uint8

const (
	launchBacklog launchOrigin = iota
	launchMarked
)

// startInLane is launchInLane reporting whether it started job, and whether
// the lane is full (or the service stopping), so a caller stops offering
// more. A start counts toward the lane's scrubber priority streak.
func (service *Service) startInLane(job storage.Job, lane workerLane, origin launchOrigin) (started, full bool) {
	limit := 2 * service.laneWaitingLimit(lane)
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if service.stopping {
		return false, true
	}
	if _, exists := service.active[job.ID]; exists {
		return false, false
	}
	if service.claimBackedOffLocked(job.ID) {
		// Its claim was deferred; the backoff's end wakes the lane.
		return false, false
	}
	if service.laneFullLocked(lane, limit) {
		return false, true
	}
	if service.laneLaunches == nil {
		service.laneLaunches = make(map[workerLane]int)
		service.launchLanes = make(map[string]workerLane)
	}
	service.laneLaunches[lane]++
	service.launchLanes[job.ID] = lane
	service.countViewPriorityLaunchLocked(lane, origin)
	service.startLocked(job)
	return true, false
}

// A full lane cannot take even a marked job. Remember to refill it on
// release, just as if we had queried the queue and declined the first job.
func (service *Service) laneFullLocked(lane workerLane, limit int) bool {
	if service.laneLaunches[lane] < limit {
		return false
	}
	if service.laneBacklog == nil {
		service.laneBacklog = make(map[workerLane]bool)
	}
	service.laneBacklog[lane] = true
	return true
}

// releaseLaneLocked forgets a finished job's lane launch and reports whether
// that lane left queued work behind for refillLanes. The caller holds mutex.
func (service *Service) releaseLaneLocked(jobID string) bool {
	lane, ok := service.launchLanes[jobID]
	if !ok {
		return false
	}
	delete(service.launchLanes, jobID)
	service.laneLaunches[lane]--
	return service.laneBacklog[lane]
}

// assetJobLanes pairs each storage lane of generated asset jobs with the
// worker lane its jobs run in.
var assetJobLanes = []struct {
	storage storage.GeneratedAssetJobLane
	worker  workerLane
}{
	{storage.GeneratedAssetJobLaneInteractiveArtwork, laneInteractiveProviderArtwork},
	{storage.GeneratedAssetJobLaneInteractive, laneInteractiveAsset},
	{storage.GeneratedAssetJobLaneArtwork, laneProviderArtwork},
	// Scene opens' jobs are listed apart from a person's requests, each
	// within its own limit.
	{storage.GeneratedAssetJobLaneSceneOpen, laneSceneOpenAsset},
	{storage.GeneratedAssetJobLaneViewedPreview, laneViewedPreview},
	{storage.GeneratedAssetJobLaneBackground, laneGeneratedAsset},
	{storage.GeneratedAssetJobLaneFingerprint, laneFingerprint},
	{storage.GeneratedAssetJobLaneSprite, laneSprite},
	{storage.GeneratedAssetJobLaneStereoPreview, laneStereoPreview},
	{storage.GeneratedAssetJobLanePHashBackfill, lanePHashBackfill},
	{storage.GeneratedAssetJobLaneSeekVideo, laneSeekVideo},
}

// launchRunnable starts runnable queued jobs within each lane's limit. With
// only set, it lists only those lanes.
func (service *Service) launchRunnable(ctx context.Context, only map[workerLane]bool) error {
	service.mutex.Lock()
	launched := len(service.active)
	service.mutex.Unlock()
	listLimit := func(lane workerLane) int {
		// Enough rows to see past every job already launched, fill the lane,
		// and see one more, so a lane that leaves work behind is refilled.
		return min(recoveryBatch, launched+2*service.laneWaitingLimit(lane)+1)
	}
	for _, policy := range jobPolicies {
		if !policy.recoverByType {
			continue
		}
		if only != nil && !policyMayUse(policy, only) {
			continue
		}
		queued, err := service.repository.ListRunnableJobs(ctx, policy.jobType, recoveryBatch)
		if err != nil {
			return fmt.Errorf("list recovered %s jobs: %w", policy.jobType, err)
		}
		for _, job := range queued {
			lane := policy.lane(service, ctx, job)
			if only == nil || only[lane] {
				service.launchInLane(job, lane)
			}
		}
	}
	// Read once a pass: which backlog previews and sprites may start now.
	previewPolicy := service.previewGenerationPolicy(ctx)
	mode := service.HeavyBackgroundMode(ctx)
	skipHeavy := mode == generatedassets.HeavyBackgroundHeld
	if mode == generatedassets.HeavyBackgroundSlow {
		skipHeavy = service.generatedAssets.(heavyBackgroundRunner).HeavyBackgroundBusy()
	}
	var leaseErr error
	leasesRead := time.Now()
	for _, lane := range assetJobLanes {
		if only != nil && !only[lane.worker] {
			continue
		}
		if only == nil {
			// Listing the lanes of a long queue can take minutes, and this loop is also what refills them and
			// what returns the jobs of a stopped worker to the queue once their lease is over.
			if time.Since(leasesRead) >= service.safetyNetInterval {
				_, err := service.repository.RecoverExpiredJobLeases(ctx, time.Now().UTC(), recoveryBatch)
				if err != nil {
					leaseErr = fmt.Errorf("recover abandoned jobs: %w", err)
				}
				leasesRead = time.Now()
			}
			if err := service.refillViewerLanes(ctx); err != nil {
				return err
			}
		}
		service.mutex.Lock()
		full := service.laneFullLocked(lane.worker, 2*service.laneWaitingLimit(lane.worker))
		service.mutex.Unlock()
		if full {
			continue
		}
		skip := skipHeavy && backgroundAssetLane(lane.worker)
		queued, err := service.listBacklogLane(ctx, previewPolicy, lane.storage, lane.worker, listLimit(lane.worker), skip)
		if err != nil {
			return fmt.Errorf("list recovered generated asset %s jobs: %w", lane.storage, err)
		}
		marked, err := service.listViewPriorityLane(ctx, lane.storage, listLimit(lane.worker), skip)
		if err != nil {
			return fmt.Errorf("list scrubber priority %s jobs: %w", lane.storage, err)
		}
		// A held sprite lane has no backlog to reorder. Viewer requests
		// retain precedence and their own policy exceptions.
		var recent []storage.Job
		if lane.worker == laneSprite && len(marked) == 0 && len(queued) > 0 {
			recent = service.recentSprites(ctx, listLimit(lane.worker), skip)
		}
		service.launchWithViewPriority(lane.worker, marked, recent, queued)
	}
	return leaseErr
}

// policyMayUse reports whether jobs of a policy recovered by type can run in
// any of the lanes. Their lane depends only on the request, never storage.
func policyMayUse(policy jobPolicy, lanes map[workerLane]bool) bool {
	switch policy.jobType {
	case storage.JobTypeMetadataProvider:
		return lanes[laneMetadata] || lanes[lanePeople] || lanes[laneInteractiveMetadata]
	case storage.JobTypePathScan:
		return lanes[laneGeneral] || lanes[laneInteractiveAsset]
	default:
		return lanes[laneGeneral]
	}
}

// refillLanes starts queued work for lanes that had to leave some behind,
// once one of their jobs has finished.
func (service *Service) refillLanes(ctx context.Context) error {
	service.mutex.Lock()
	lanes := service.laneBacklog
	service.laneBacklog = nil
	service.mutex.Unlock()
	if len(lanes) == 0 {
		return nil
	}
	return service.launchRunnable(ctx, lanes)
}

// viewerLanes run what somebody is waiting for. Small indexes hold their queued jobs.
var viewerLanes = []workerLane{laneInteractiveMetadata, laneInteractiveProviderArtwork, laneInteractiveAsset,
	laneSceneOpenAsset, laneViewedPreview}

// refillViewerLanes is refillLanes for the viewer lanes that have room again. The other lanes wait for the loop.
func (service *Service) refillViewerLanes(ctx context.Context) error {
	var freed map[workerLane]bool
	for _, lane := range viewerLanes {
		limit := 2 * service.laneWaitingLimit(lane)
		service.mutex.Lock()
		if service.laneBacklog[lane] && service.laneLaunches[lane] < limit {
			delete(service.laneBacklog, lane)
			if freed == nil {
				freed = map[workerLane]bool{}
			}
			freed[lane] = true
		}
		service.mutex.Unlock()
	}
	if freed == nil {
		return nil
	}
	return service.launchRunnable(ctx, freed)
}

// workerLaneForAsset is the lane a generated asset job runs in, for a job
// whose asset is already known.
func workerLaneForAsset(job storage.Job, asset storage.GeneratedAsset) workerLane {
	switch classifyGeneratedAssetWorker(job, asset) {
	case generatedAssetWorkerInteractiveArtwork:
		return laneInteractiveProviderArtwork
	case generatedAssetWorkerArtwork:
		return laneProviderArtwork
	case generatedAssetWorkerInteractive:
		return laneInteractiveAsset
	case generatedAssetWorkerFingerprint:
		return laneFingerprint
	case generatedAssetWorkerSprite:
		return laneSprite
	case generatedAssetWorkerStereoPreview:
		return laneStereoPreview
	case generatedAssetWorkerPHashBackfill:
		return lanePHashBackfill
	case generatedAssetWorkerSeekVideo:
		return laneSeekVideo
	case generatedAssetWorkerSceneOpen:
		return laneSceneOpenAsset
	case generatedAssetWorkerViewedPreview:
		return laneViewedPreview
	default:
		return laneGeneratedAsset
	}
}

// runPipelineSignal handles a wake or refill in the recovery loop. Failures
// are logged, not kept as the recovery error: the safety-net pass repeats the
// work.
func runPipelineSignal(ctx context.Context, name string, work func(context.Context) error) {
	if err := work(ctx); err != nil && ctx.Err() == nil {
		slog.Warn("job pipeline "+name+" deferred to the recovery pass", "error", err)
	}
}

// signal wakes a loop waiting on channel without blocking.
func signal(channel chan struct{}) {
	if channel == nil {
		return
	}
	select {
	case channel <- struct{}{}:
	default:
	}
}
