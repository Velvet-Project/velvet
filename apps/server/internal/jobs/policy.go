package jobs

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/processing"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// workerLane names the bounded worker pool a job holds while it runs.
type workerLane uint8

const (
	laneGeneral workerLane = iota
	laneMetadata
	laneInteractiveMetadata
	laneGeneratedAsset
	laneFingerprint
	laneInteractiveAsset
	// Decode small downloaded photos independently of video jobs. Keep separate
	// slots so a background request waiting for admission never blocks a user.
	laneProviderArtwork
	laneInteractiveProviderArtwork
	laneSprite
	lanePeople
	// lanePHashBackfill recomputes stored pHashes under the preferred recipe,
	// below every other background work and fewer at once while media streams.
	lanePHashBackfill
	// laneStereoPreview renders background stereo previews of VR scenes, one
	// at a time by default, apart from the background generated-asset lane.
	laneStereoPreview
	// laneSeekVideo renders background seek videos (see seek_video.go), a
	// few at a time, apart from every other presentation asset.
	laneSeekVideo
	// laneSceneOpenAsset renders what a person's playback asked for
	// (scene_open_assets.go): ahead of the background backlog and through the
	// background pause, but behind resource admission, a few at a time.
	laneSceneOpenAsset
	// laneViewedPreview runs card replacements independently of playback.
	laneViewedPreview
)

// interactive lanes serve a person waiting on the result, so their work never
// waits for background admission or for scan hashing to stop.
func (lane workerLane) interactive() bool {
	return lane == laneInteractiveMetadata || lane == laneInteractiveAsset || lane == laneInteractiveProviderArtwork
}

// permitWork is the processing permit kind a background job in lane holds
// while it runs.
func (lane workerLane) permitWork() processing.Work {
	switch lane {
	case laneProviderArtwork:
		// Remote stills have one bounded worker. Respect pause and resource
		// admission without waiting behind long video generation permits.
		return processing.Gate
	case laneFingerprint:
		return processing.Fingerprinting
	case lanePHashBackfill:
		return processing.Backfill
	case laneMetadata, lanePeople:
		return processing.Metadata
	default:
		return processing.Generation
	}
}

// admissionRule says whether background work waits for resource admission.
type admissionRule uint8

const (
	// admitImmediately never waits for resource admission.
	admitImmediately admissionRule = iota
	// admitWhenResourcesAllow waits while any resource stall is reported.
	admitWhenResourcesAllow
	// admitThroughDiskStall waits for memory pressure but runs through disk
	// and CPU stall, so provider lookups proceed while a scan is hashing.
	admitThroughDiskStall
	// admitResourcesOnly waits for resource admission only: not for the
	// background pause, and with no processing permit.
	admitResourcesOnly
)

// jobRunner executes one claimed job and returns a retry job to launch once
// the worker has released its slot, or nil.
type jobRunner func(*Service, context.Context, storage.Job) *storage.Job

// jobPolicy declares, once per job type, how the service schedules that type.
type jobPolicy struct {
	jobType storage.JobType
	// lane chooses the worker pool for a queued job.
	lane func(*Service, context.Context, storage.Job) workerLane
	// lease is the claim lease; long-running work renews it with heartbeats.
	lease time.Duration
	// admission applies outside interactive lanes.
	admission admissionRule
	// permit says whether an admitted job holds a processing permit of its
	// lane's kind while it runs. A path scan holds none itself; its file
	// hashes take hashing permits one file at a time.
	permit bool
	// relaunchQueued launches an existing queued job returned for a repeated
	// request; otherwise only a newly created job is launched, and recovery
	// picks up the rest.
	relaunchQueued bool
	// recoverByType lists runnable jobs of this type during recovery. Generated
	// assets recover per storage lane instead.
	recoverByType bool
	run           jobRunner
}

// jobPolicies is ordered as recovery launches job types. It is assigned in
// init because runners start further work through admit, which reads it.
var jobPolicies []jobPolicy

// fallbackPolicy schedules a type without a declaration like synthetic media.
var fallbackPolicy jobPolicy

func init() {
	jobPolicies = []jobPolicy{
		{jobType: storage.JobTypeSyntheticMedia, lane: generalLane, lease: leaseDuration,
			recoverByType: true, run: (*Service).runSynthetic},
		{jobType: storage.JobTypePathScan, lane: pathScanLane, lease: generatedAssetLeaseDuration,
			admission: admitWhenResourcesAllow, recoverByType: true, run: (*Service).runPathScan},
		{jobType: storage.JobTypeAssistedApply, lane: generalLane, lease: leaseDuration,
			recoverByType: true, run: (*Service).runAssistedApply},
		{jobType: storage.JobTypeMetadataProvider, lane: metadataLane, lease: generatedAssetLeaseDuration,
			admission: admitThroughDiskStall, permit: true, recoverByType: true, run: (*Service).runMetadataProvider},
		{jobType: storage.JobTypeExtensionTask, lane: generalLane, lease: generatedAssetLeaseDuration,
			recoverByType: true, run: (*Service).runExtensionTask},
		{jobType: storage.JobTypeGeneratedAsset, lane: generatedAssetLane, lease: generatedAssetLeaseDuration,
			admission: admitWhenResourcesAllow, permit: true, relaunchQueued: true, run: (*Service).runGeneratedAsset},
		{jobType: storage.JobTypeFingerprintBackfill, lane: generalLane, lease: generatedAssetLeaseDuration,
			recoverByType: true, run: (*Service).runFingerprintOperation},
		{jobType: storage.JobTypeFingerprintRetry, lane: generalLane, lease: generatedAssetLeaseDuration,
			recoverByType: true, run: (*Service).runFingerprintOperation},
		// A VR reclassification is background work: it waits for resource
		// admission and a processing pause, but holds no media permit
		// because it only reads and writes catalog rows.
		{jobType: storage.JobTypeVRReclassification, lane: generalLane, lease: generatedAssetLeaseDuration,
			admission: admitWhenResourcesAllow, recoverByType: true, run: (*Service).runVRReclassification},
		// The performer identity backfill is a maintenance operation the velvet-performer-identity
		// tool runs while Core is stopped: its jobs are never recovered,
		// so an interrupted apply waits for the tool.
		{jobType: storage.JobTypePerformerIdentityBackfill, lane: generalLane, lease: generatedAssetLeaseDuration,
			admission: admitWhenResourcesAllow, run: (*Service).runPerformerIdentityBackfill},
	}
	fallbackPolicy = jobPolicies[0]
}

func policyFor(jobType storage.JobType) jobPolicy {
	for _, policy := range jobPolicies {
		if policy.jobType == jobType {
			return policy
		}
	}
	return fallbackPolicy
}

// runPlan is a policy resolved for one queued job.
type runPlan struct {
	lane      workerLane
	lease     time.Duration
	admission admissionRule
	// work is the processing permit kind admission takes.
	work processing.Work
	run  jobRunner
}

func (service *Service) planRun(ctx context.Context, job storage.Job) runPlan {
	policy := policyFor(job.Type)
	plan := runPlan{lane: policy.lane(service, ctx, job), lease: policy.lease, run: policy.run}
	if plan.lane == laneSceneOpenAsset || plan.lane == laneViewedPreview {
		plan.admission = admitResourcesOnly
		return plan
	}
	if !plan.lane.interactive() {
		plan.admission = policy.admission
		if policy.permit && plan.admission != admitImmediately {
			plan.work = plan.lane.permitWork()
		}
	}
	return plan
}

func (service *Service) workerPool(lane workerLane) chan struct{} {
	switch lane {
	case laneMetadata:
		return service.metadataWorkers
	case laneInteractiveMetadata:
		return service.interactiveMetadataWorkers
	case laneGeneratedAsset:
		return service.generatedAssetWorkers
	case laneFingerprint:
		return service.fingerprintWorkers
	case laneInteractiveAsset:
		return service.interactiveAssetWorkers
	case laneInteractiveProviderArtwork:
		return service.interactiveArtworkWorkers
	case laneProviderArtwork:
		return service.artworkWorkers
	case laneSprite:
		return service.spriteWorkers
	case laneStereoPreview:
		return service.stereoPreviewWorkers
	case lanePeople:
		return service.peopleMetadataWorkers
	case lanePHashBackfill:
		return service.phashBackfillWorkers
	case laneSeekVideo:
		return service.seekVideoWorkers
	case laneSceneOpenAsset:
		return service.sceneOpenAssetWorkers
	case laneViewedPreview:
		return service.viewedPreviewWorkers
	default:
		return service.workers
	}
}

func generalLane(*Service, context.Context, storage.Job) workerLane { return laneGeneral }

func metadataLane(_ *Service, _ context.Context, job storage.Job) workerLane {
	var request metadataProviderRequest
	if json.Unmarshal(job.RequestJSON, &request) == nil && isInteractiveMetadataRequest(request) {
		return laneInteractiveMetadata
	}
	if request.Kind == "performer" || request.Kind == "studio" {
		return lanePeople
	}
	return laneMetadata
}

func pathScanLane(_ *Service, _ context.Context, job storage.Job) workerLane {
	var request pathScanRequest
	if json.Unmarshal(job.RequestJSON, &request) == nil && request.Interactive {
		return laneInteractiveAsset
	}
	return laneGeneral
}

func generatedAssetLane(service *Service, ctx context.Context, job storage.Job) workerLane {
	var request struct {
		AssetID string `json:"assetId"`
	}
	if json.Unmarshal(job.RequestJSON, &request) != nil || request.AssetID == "" {
		return laneGeneratedAsset
	}
	asset, err := service.repository.GetGeneratedAsset(ctx, job.LibraryID, request.AssetID)
	if err != nil {
		return laneGeneratedAsset
	}
	return workerLaneForAsset(job, asset)
}

// admit is the single admission path for starting work. Under the admission
// lock it refuses work after Close, runs request, and launches the returned
// job as its type's policy allows. A request error leaves the job unlaunched.
func (service *Service) admit(request func() (storage.Job, bool, error)) (storage.Job, bool, error) {
	service.admission.Lock()
	defer service.admission.Unlock()
	if service.closed {
		return storage.Job{}, false, ErrServiceClosed
	}
	job, created, err := request()
	if err != nil {
		return job, created, err
	}
	if created || (policyFor(job.Type).relaunchQueued && job.Status == storage.JobQueued) {
		service.launch(job)
	}
	return job, created, nil
}
