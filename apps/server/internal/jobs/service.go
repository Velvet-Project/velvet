package jobs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/coverpick"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/pluginid"
	"github.com/Velvet-Project/velvet-server/internal/processing"
	"github.com/Velvet-Project/velvet-server/internal/scanner"
	"github.com/Velvet-Project/velvet-server/internal/stereopreview"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

const (
	leaseDuration               = 30 * time.Second
	generatedAssetLeaseDuration = 5 * time.Minute
	generatedAssetHeartbeat     = generatedAssetLeaseDuration / 3
	terminalTimeout             = 3 * time.Second
	recoveryBatch               = 500
	defaultMaxRetries           = 3
	defaultWorkers              = 4
	backgroundAssetWorkers      = 4
	defaultMetadataWorkers      = 2
	// defaultPeopleMetadataWorkers run performer and studio refreshes, so
	// people never wait behind scene matching.
	defaultPeopleMetadataWorkers = 2
	// By default two fingerprint jobs run at once only while the GPU decodes
	// pHash frames; software decoding uses every core, so it runs one at a
	// time. SetFingerprintWorkers changes both caps.
	fingerprintAssetWorkers         = 2
	softwareFingerprintAssetWorkers = 1
	// A sprite decodes a whole video, so few run at once and they never fill
	// the background lane or the GPU that fingerprints share.
	spriteAssetWorkers = 2
	// defaultStereoPreviewWorkers is how many stereo previews run at once by
	// default.
	defaultStereoPreviewWorkers = 1
	interactiveAssetWorkers     = 2
	recoveryInterval            = 5 * time.Second
	// presentationIdleInterval is how long the background loop waits after a
	// whole presentation asset walk creates no work.
	presentationIdleInterval = 5 * time.Minute
	// presentationWindow is how many renditions one presentation pass
	// examines, and presentationPageTargets how many of them it schedules.
	presentationWindow      = 1000
	presentationPageTargets = 100
	// defaultStereoPreviewBacklog is how many stereo preview jobs the
	// presentation walk keeps queued or running by default.
	defaultStereoPreviewBacklog = 8
	// fingerprintBackfillBatch bounds the blobs one backfill pass examines.
	fingerprintBackfillBatch = 100
)

var ErrServiceClosed = errors.New("job service is closed")

type Repository interface {
	CreateJob(context.Context, storage.CreateJobParams) (storage.Job, bool, error)
	GetJob(context.Context, string, string) (storage.Job, error)
	ListRunnableJobs(context.Context, storage.JobType, int) ([]storage.Job, error)
	ListRunnableGeneratedAssetJobs(context.Context, storage.GeneratedAssetJobLane, int) ([]storage.Job, error)
	ClaimJob(context.Context, string, string, time.Duration) (storage.Job, error)
	UpdateJobProgress(context.Context, string, storage.UpdateJobProgressParams, time.Duration) (storage.Job, error)
	UpsertJobSubtask(context.Context, string, storage.UpsertJobSubtaskParams) (storage.JobSubtask, error)
	RequestJobCancellation(context.Context, string, string) (storage.Job, error)
	FinishJob(context.Context, string, storage.FinishJobParams) (storage.Job, error)
	RecoverAbandonedJobs(context.Context, time.Time, int) ([]storage.Job, error)
	RecoverExpiredJobLeases(context.Context, time.Time, int) ([]storage.Job, error)
	ApplyAssistedPreview(context.Context, string, string, string) (storage.AssistedApplyResult, error)
	RequestThumbnail(context.Context, string, string, string, storage.ThumbnailParameters) (storage.GeneratedAsset, storage.Job, bool, error)
	RequestClip(context.Context, string, string, string, storage.ClipParameters) (storage.GeneratedAsset, storage.Job, bool, error)
	RequestSeekAsset(context.Context, string, string, string, storage.SeekAssetParameters) (storage.GeneratedAsset, storage.Job, bool, error)
	RequestTranscodedRendition(context.Context, string, string, storage.TranscodedRenditionParameters) (storage.GeneratedAsset, storage.Job, bool, error)
	RegenerateThumbnail(context.Context, string, string, string, bool) (storage.GeneratedAsset, storage.Job, bool, error)
	RegenerateSceneFingerprint(context.Context, string, string, string, string) (storage.GeneratedAsset, storage.Job, bool, error)
	GetGeneratedAsset(context.Context, string, string) (storage.GeneratedAsset, error)
	ListGeneratedAssetAttempts(context.Context, string, string) ([]storage.GeneratedAssetAttempt, error)
	FailGeneratedAsset(context.Context, string, string, string, string) error
	CancelGeneratedAsset(context.Context, string, string) error
	RetryGeneratedAssetJob(context.Context, string, string, string, string) (storage.Job, error)
	ResolveArtworkRecipe(context.Context, string, storage.ArtworkTargetKind, string, string) (storage.ArtworkRecipe, error)
	ResolveSceneArtworkFrameRecipe(context.Context, string, string, string, int64) (storage.ArtworkRecipe, error)
	BindAutomaticArtwork(context.Context, storage.ArtworkRecipe, string, string) (storage.CatalogArtwork, error)
	BindArtwork(context.Context, storage.ArtworkRecipe, string, string) (storage.CatalogArtwork, error)
	RetainArtworkCandidate(context.Context, storage.ArtworkRecipe, string, string) (storage.CatalogArtwork, error)
	ListDueMetadataProviderRefreshTargets(context.Context, time.Time, int) ([]storage.MetadataProviderRefreshTarget, error)
	ListDueMetadataProviderRefreshTargetsFor(context.Context, time.Time, int, bool) ([]storage.MetadataProviderRefreshTarget, error)
	CountQueuedBackgroundMetadataJobs(context.Context, bool) (int, error)
	MarkMetadataProviderRefreshScheduled(context.Context, storage.MetadataProviderRefreshTarget, time.Time) error
	ListFingerprintGenerationTargetPage(context.Context, storage.FingerprintTargetPage) ([]storage.FingerprintGenerationTarget, string, error)
	ListFailedFingerprintAssetPage(context.Context, string, string, int, time.Time) ([]storage.FailedFingerprintAsset, error)
	RepairFingerprintAsset(context.Context, string, string, time.Time) (storage.GeneratedAsset, storage.Job, bool, error)
	RetryFailedFingerprintAsset(context.Context, string, string, string, time.Time, string) (storage.GeneratedAsset, storage.Job, bool, error)
	ClaimPacedDiscoveryDispatch(context.Context, string, time.Time) (time.Time, bool, error)
	DeferPacedDiscovery(context.Context, storage.MetadataProviderRefreshTarget, time.Time) error
	CountActivePHashBackfillJobs(context.Context, int) (int, error)
	GetLibraryFingerprintStatus(context.Context, string, time.Time) (storage.LibraryFingerprintStatus, error)
	ListJobs(context.Context, storage.ListJobsParams) ([]storage.Job, error)
	ListPresentationAssetTargetPage(context.Context, storage.PresentationAssetTargetPage) ([]storage.PresentationAssetRepairTarget, string, error)
	CountActiveStereoPreviewJobs(context.Context, int) (int, error)
	ListMetadataProviders(context.Context, string) ([]storage.MetadataProvider, error)
	JobRetries
	MetadataRefreshDeferrals
	// ProviderHolds is read when a run is queued and extended when a run is
	// throttled.
	metadataservice.ProviderHolds
}

// JobRetries requeue a failed attempt of a running job for another attempt.
// The runner relies on each one: without it a retryable failure would end
// the job.
type JobRetries interface {
	RetryPathScanJob(context.Context, string, string, string, string) (storage.Job, error)
	RetryExtensionTaskJob(context.Context, string, string, string, string) (storage.Job, error)
	RetryMetadataProviderJob(context.Context, string, string, string, string) (storage.Job, error)
}

// MetadataRefreshDeferrals move a provider refresh target's due time instead
// of losing the refresh. DeferMetadataProviderRefresh moves one throttled
// target; DeferHeldMetadataProviderRefresh moves a due target to the end of
// its provider's hold and reports whether the provider was held.
type MetadataRefreshDeferrals interface {
	DeferMetadataRefreshScheduling(context.Context, storage.MetadataProviderRefreshTarget, time.Time) error
	DeferMetadataProviderRefresh(context.Context, storage.MetadataProviderRefreshTarget) error
	DeferHeldMetadataProviderRefresh(context.Context, storage.MetadataProviderRefreshTarget,
		time.Time) (time.Time, bool, error)
}

type GeneratedAssetRunner interface {
	Run(context.Context, string, string) (storage.GeneratedAsset, error)
	Capabilities(context.Context) ([]generatedassets.Capability, error)
	GeneratedAssetHardware
}

// GeneratedAssetHardware is what the generated-asset runner knows about the
// encoders and decoders on this host. FingerprintHardwareReady runs on every
// fingerprint launch, so it answers from what the runner already knows and
// never probes a process or the database.
type GeneratedAssetHardware interface {
	FingerprintHardwareReady(context.Context) bool
	SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error)
	RecordCapabilityResult(string, bool)
}

type MetadataProviderRunner interface {
	RunWithIDOptions(context.Context, string, string, string, string, metadataservice.RunOptions) (metadataservice.RunResult, error)
	ProviderPluginReadiness
}

// ProviderPluginReadiness reports whether a provider's plugin can serve a
// scheduled refresh. A provider that needs no plugin is ready.
type ProviderPluginReadiness interface {
	ProviderPluginReady(ctx context.Context, providerID, entityKind string) (bool, error)
}

type ExtensionTaskRunner interface {
	RunExtensionTask(context.Context, string, string, json.RawMessage, string, string) (json.RawMessage, error)
}

type PathScanRunner interface {
	ResolvePath(context.Context, string, string) (scanner.PathIdentity, error)
	RunPath(context.Context, string, string, string) (scanner.PathScanResult, error)
}

type StartSyntheticParams struct {
	IdempotencyKey string
	ParentJobID    string
}

type StartPathScanParams struct {
	Path        string
	EventType   string
	DeliveryID  string
	Interactive bool
}

type StartThumbnailParams struct {
	BlobID, IdempotencyKey     string
	Width, Height, TimestampMS int64
	Interactive                bool
}

type StartClipParams struct {
	BlobID, IdempotencyKey string
	Width, Height          int64
	StartMS, DurationMS    int64
	Interactive            bool
}

type StartSeekAssetParams struct {
	BlobID, IdempotencyKey     string
	Kind                       storage.SeekAssetKind
	RenditionID, SpriteAssetID string
	Width, Height              int64
	StartMS, DurationMS        int64
	IntervalMS, Columns, Rows  int64
	Interactive                bool
	// MetadataRefreshSceneID, when set, asks for a stash-box match of this
	// scene once the fingerprint is ready.
	MetadataRefreshSceneID string
}

type StartTranscodedRenditionParams struct {
	RenditionID, IdempotencyKey             string
	Client                                  transcode.Client
	Projections, StereoLayouts, VRViewModes []string
}

type StartArtworkParams struct {
	TargetKind     storage.ArtworkTargetKind
	TargetID       string
	Role           string
	IdempotencyKey string
	Actor          string
	RenditionID    string
	TimestampMS    *int64
}

type StartUploadedArtworkParams struct {
	Automatic                     bool
	Framing                       *storage.ArtworkFraming
	TargetKind                    storage.ArtworkTargetKind
	TargetID, Role, BlobID, Actor string
	IdempotencyKey                string
	Width, Height                 int64
}

type StartAssistedApplyParams struct {
	PreviewID      string
	IdempotencyKey string
	ParentJobID    string
	Actor          string
}

type StartMetadataProviderParams struct {
	PullGalleries                               bool
	Background                                  bool
	ProviderID, EntityID, IdempotencyKey, Actor string
	SearchQuery, ExternalID                     string
}

type StartExtensionTaskParams struct {
	ExtensionID, TaskName, IdempotencyKey, ParentJobID, ActorSubject, ActorRole string
	Payload                                                                     json.RawMessage
	// EventTrace is internal host metadata, separate from the guest task payload.
	EventTrace []string
}

type assistedApplyRequest struct {
	PreviewID string `json:"previewId"`
	Actor     string `json:"actor"`
}

type metadataProviderRequest struct {
	PullGalleries bool   `json:"pullGalleries,omitempty"`
	Background    bool   `json:"background,omitempty"`
	ProviderID    string `json:"providerId"`
	EntityID      string `json:"entityId"`
	Actor         string `json:"actor"`
	SearchQuery   string `json:"searchQuery,omitempty"`
	ExternalID    string `json:"externalId,omitempty"`
	// Purpose names why a scheduled refresh was queued: "recurring",
	// "discovery" or "interest". Older jobs leave it empty and carry it only
	// through Actor, which metadataservice.ParseRefreshPurpose still reads.
	Purpose string `json:"purpose,omitempty"`
	// Kind is the entity kind of a scheduled refresh: "scene", "performer",
	// or "studio". Older jobs leave it empty.
	Kind string `json:"kind,omitempty"`
	// CoverRepull marks a lost agent cover's re-pull: a
	// run that holds the scene's frame cover, whose intent is written back if
	// it ends without trying the scene.
	CoverRepull bool `json:"coverRepull,omitempty"`
	// SceneMatchTransferID binds the work to an undoable enrollment.
	SceneMatchTransferID string `json:"sceneMatchTransferId,omitempty"`
	// Interactive runs a system refresh on the interactive metadata lane,
	// for a lookup a person's scene open or play queued.
	Interactive bool `json:"interactive,omitempty"`
}

type extensionTaskRequest struct {
	ExtensionID  string          `json:"extensionId"`
	TaskName     string          `json:"taskName"`
	Payload      json.RawMessage `json:"payload"`
	ActorSubject string          `json:"actorSubject"`
	ActorRole    string          `json:"actorRole"`
	EventTrace   []string        `json:"eventTrace,omitempty"`
}

type pathScanRequest struct {
	Path        string `json:"path"`
	Interactive bool   `json:"interactive,omitempty"`
}

type Service struct {
	processingControl *processing.Controller
	// nominalFrameRateProber runs the nominal frame rate backfill
	// (nominal_frame_rate.go); nominalFrameRateWaitScale shortens its waits in tests.
	nominalFrameRateProber    NominalFrameRateProber
	nominalFrameRateWaitScale float64
	// nominalFrameRateOpen is the on-open probe lane (nominal_frame_rate_open.go).
	nominalFrameRateOpen *nominalFrameRateOpen
	// nominalFrameRateProbing holds the blobs a nominal frame rate probe is
	// running for, in either lane, so the two never probe one file at once.
	nominalFrameRateProbing map[string]struct{}
	// nominalFrameRateWaited, when set, sees every wait the backfill asks for (tests).
	nominalFrameRateWaited func(time.Duration)
	repository             Repository
	fingerprintMatches     *metadataservice.FingerprintMatches
	workerID               string

	admission                  sync.Mutex
	closed                     bool
	mutex                      sync.Mutex
	active                     map[string]context.CancelFunc
	terminalFailures           map[string]terminalFailure
	workers                    chan struct{}
	metadataWorkers            chan struct{}
	peopleMetadataWorkers      chan struct{}
	interactiveMetadataWorkers chan struct{}
	generatedAssetWorkers      chan struct{}
	fingerprintWorkers         chan struct{}
	softwareFingerprintWorkers chan struct{}
	spriteWorkers              chan struct{}
	stereoPreviewWorkers       chan struct{}
	seekVideoWorkers           chan struct{}
	interactiveAssetWorkers    chan struct{}
	interactiveArtworkWorkers  chan struct{}
	artworkWorkers             chan struct{}
	waiters                    sync.WaitGroup
	recoveryCancel             context.CancelFunc
	recoveryErr                error
	recoveryLogged             time.Time
	recoveryLogText            string
	stopping                   bool
	generatedAssets            GeneratedAssetRunner
	metadataProvider           MetadataProviderRunner
	extensionTasks             ExtensionTaskRunner
	pathScans                  PathScanRunner
	backgroundAdmission        func(context.Context) string
	scanActive                 func() bool
	verificationReading        func() string
	admissionInterval          time.Duration
	deferred                   map[string]string
	resourceReadings           []string
	// softwareRetries are pHash jobs whose next claimed run must decode in
	// software only (generatedassets.RunError.SoftwareRetry). In the
	// fingerprint lane that run also takes a software fingerprint slot; the
	// backfill and interactive lanes keep their own limits and only switch
	// to a software-only plan. Held in memory: a restart drops them.
	softwareRetries   map[string]bool
	fingerprintBatch  int
	fingerprintCursor string
	// presentationCursor is the last rendition the presentation walk
	// examined, or "" when the next pass starts a walk. presentationWalkActive
	// records that the current walk created work, so it does not end in an
	// idle. wokenPresentations holds inspected blobs the next pass
	// examines before its window.
	presentationIdleUntil  time.Time
	presentationCursor     string
	presentationWalkActive bool
	// presentationWakes counts WakePresentationAssets calls, and
	// presentationWalkWakes is the count when the current walk started.
	presentationWakes     uint64
	presentationWalkWakes uint64
	presentationWindow    int
	// vrReevaluationRetryAt and vrReevaluationBackoff hold off the VR
	// re-evaluation drain after a failed batch, and vrReevaluationBatch is
	// the drain's adaptive batch size.
	vrReevaluationRetryAt time.Time
	vrReevaluationBackoff time.Duration
	vrReevaluationBatch   int
	// performerIdentityRetryAt and performerIdentityBackoff hold off the performer identity
	// check drain after a failed batch.
	performerIdentityRetryAt time.Time
	performerIdentityBackoff time.Duration
	wokenPresentations       map[string]struct{}
	// stereoPreviews sizes the stereo previews of VR scenes and bounds how
	// many the presentation walk keeps queued (see SetStereoPreviews).
	stereoPreviews StereoPreviewSettings
	// safetyNetInterval is how often the recovery pass repeats.
	safetyNetInterval time.Duration
	// sourceWaitSweepInterval is how often the source wait sweep repeats.
	sourceWaitSweepInterval time.Duration
	// sourceWaitSweepBatch is how many waits the sweep reads per page.
	sourceWaitSweepBatch int
	// sourceWaits, when set, is swept instead of the repository (tests).
	sourceWaits sourceWaitSweeper
	// fingerprintWake and wokenFingerprints carry stored inspections to the
	// recovery loop, which queues their pHash at once (see InspectionStored).
	fingerprintWake   chan struct{}
	wokenFingerprints map[string]struct{}
	// laneLaunches counts jobs launchInLane started per lane, and launchLanes
	// remembers each one's lane. laneBacklog marks lanes that left queued
	// work behind, and laneRefill wakes the loop to start it.
	laneLaunches map[workerLane]int
	launchLanes  map[string]workerLane
	laneBacklog  map[workerLane]bool
	laneRefill   chan struct{}
	// viewPriorityStreak counts, per lane, the scrubber priority jobs started
	// in a row since the lane last started a backlog job.
	viewPriorityStreak map[workerLane]int
	// previewTrickle spaces the backlog starts of hover previews and
	// scrubbers under the preview generation policy's trickle, and
	// previewHeldLog rate-limits the log of the jobs it held.
	previewTrickle previewTrickle
	previewHeldLog struct {
		last time.Time
		held int
	}
	// claimBackoff holds, by job, when a job whose claim was deferred may be
	// launched again. Storage keeps the same backoff
	// durably; this one holds even when storage could not write it.
	claimBackoff map[string]time.Time
	// claimDeferralLog rate-limits the log of deferred claims.
	claimDeferralLog struct {
		last       time.Time
		suppressed int
	}
	// The pHash backfill lane (see phash_backfill.go): its worker pool, its
	// limits while idle and while streaming, how many of its jobs run, the
	// playback signal, its walk's cursor, and a wake for waiting jobs.
	phashBackfillWorkers        chan struct{}
	phashBackfillIdle           int
	phashBackfillWhileStreaming int
	phashBackfillRunning        int
	streamingActive             func() bool
	phashBackfillCursor         string
	phashBackfillFreed          chan struct{}
	phashBackfillIdleUntil      time.Time
	// featured paces the featured categories recalculation per library.
	featured featuredCategoryState
	// sceneOpens deduplicates and rate-limits lookups queued on scene open.
	sceneOpens sceneOpenLimiter
	// sceneOpenAssets bounds the presentation assets a scene's playback
	// queues or promotes (scene_open_assets.go), and sceneOpenAssetWorkers
	// is the pool their jobs run in.
	sceneOpenAssets       sceneOpenAssets
	sceneOpenAssetWorkers chan struct{}
	viewedPreviewWorkers  chan struct{}
	// Only one best-effort card request may contend for job admission at a time.
	viewedPreviewRequesting sync.Mutex
	// promotions wakes a background lookup's waiting worker when a scene
	// open raises the lookup to the interactive lane.
	promotions map[string]chan struct{}
	// The seek video walk (see seek_video.go): its cursor, whether the
	// current walk created work, and when an idle walk looks again.
	seekVideoCursor      string
	seekVideoWalkCreated bool
	seekVideoIdleUntil   time.Time
	// seekVideoRequests bounds on-demand seek videos (seek_video_quota.go);
	// seekVideoQuota serializes their quota check and request.
	seekVideoRequests seekVideoLedger
	seekVideoQuota    sync.Mutex
	// clipThumbnailRequests bounds the new clip thumbnails each account and
	// the server make (clip_thumbnail_quota.go).
	clipThumbnailRequests clipThumbnailLedger
}

func (service *Service) SetGeneratedAssetRunner(runner GeneratedAssetRunner) {
	service.generatedAssets = runner
}

// SetFingerprintWorkers sizes the fingerprint lane: total bounds concurrent
// fingerprint jobs, and software bounds those of them whose pHash frames
// decode in software. Values below one keep the defaults, and software never
// exceeds total. Call it before Recover starts any work.
func (service *Service) SetFingerprintWorkers(total, software int) {
	if total < 1 {
		total = fingerprintAssetWorkers
	}
	if software < 1 {
		software = softwareFingerprintAssetWorkers
	}
	service.fingerprintWorkers = make(chan struct{}, total)
	service.softwareFingerprintWorkers = make(chan struct{}, min(software, total))
}

// SetGeneratedAssetWorkers sizes the background lane that renders thumbnails,
// previews, and captions. Values below one keep the default. Call it before
// Recover starts any work.
func (service *Service) SetGeneratedAssetWorkers(total int) {
	if total < 1 {
		total = backgroundAssetWorkers
	}
	service.generatedAssetWorkers = make(chan struct{}, total)
}

// SetStereoPreviewWorkers sizes the lane that renders background stereo
// previews. It is apart from the background generated-asset lane, so long
// stereo encodes never hold the workers covers, previews and captions need.
// Values below one keep the default. Call it before Recover starts any work.
func (service *Service) SetStereoPreviewWorkers(total int) {
	if total < 1 {
		total = defaultStereoPreviewWorkers
	}
	service.stereoPreviewWorkers = make(chan struct{}, total)
}

// StereoPreviewSettings configure the stereo previews of stereo VR scenes:
// the square size of each eye, the angle each eye's center crop
// covers, and how many stereo preview jobs the presentation walk keeps queued
// or running at once. A backlog of zero stops the walk requesting them.
type StereoPreviewSettings struct {
	EyeSize, CropDegrees int64
	Backlog              int
}

// DefaultStereoPreviewSettings are the settings a service starts with.
func DefaultStereoPreviewSettings() StereoPreviewSettings {
	return StereoPreviewSettings{EyeSize: stereopreview.DefaultEyeSize, CropDegrees: stereopreview.DefaultCropDegrees,
		Backlog: defaultStereoPreviewBacklog}
}

// SetStereoPreviews replaces the stereo preview settings. An eye size or
// crop angle out of range keeps the default. Call it before Recover starts
// any work.
func (service *Service) SetStereoPreviews(settings StereoPreviewSettings) {
	defaults := DefaultStereoPreviewSettings()
	if settings.EyeSize < stereopreview.MinEyeSize || settings.EyeSize > stereopreview.MaxEyeSize {
		settings.EyeSize = defaults.EyeSize
	}
	if settings.CropDegrees < stereopreview.MinCropDegrees || settings.CropDegrees > stereopreview.MaxCropDegrees {
		settings.CropDegrees = defaults.CropDegrees
	}
	settings.Backlog = max(0, settings.Backlog)
	service.stereoPreviews = settings
}

// SetSpriteWorkers sizes the lane that renders background sprites. Values
// below one keep the default. Call it before Recover starts any work.
func (service *Service) SetSpriteWorkers(total int) {
	if total < 1 {
		total = spriteAssetWorkers
	}
	service.spriteWorkers = make(chan struct{}, total)
}

// SetMetadataWorkers sizes the background lane that runs metadata provider
// refreshes. A provider plugin admits no more calls than its manifest's
// maxConcurrentTasks, shared with interactive refreshes, so a lane wider than
// that only turns waiting refreshes into rejected ones. Values below one keep
// the default. Call it before Recover starts any work.
func (service *Service) SetMetadataWorkers(total int) {
	if total < 1 {
		total = defaultMetadataWorkers
	}
	service.metadataWorkers = make(chan struct{}, total)
}

// SetPeopleMetadataWorkers sizes the lane that runs scheduled performer and
// studio refreshes. It shares the provider plugin's maxConcurrentTasks with
// the metadata and interactive lanes. Values below one keep the default.
// Call it before Recover starts any work.
func (service *Service) SetPeopleMetadataWorkers(total int) {
	if total < 1 {
		total = defaultPeopleMetadataWorkers
	}
	service.peopleMetadataWorkers = make(chan struct{}, total)
}

func (service *Service) SetMetadataProviderRunner(runner MetadataProviderRunner) {
	service.metadataProvider = runner
}

func (service *Service) SetExtensionTaskRunner(runner ExtensionTaskRunner) {
	service.extensionTasks = runner
}

func (service *Service) SetPathScanRunner(runner PathScanRunner) {
	service.pathScans = runner
}

type terminalFailure struct {
	params storage.FinishJobParams
	err    error
}

func New(repository Repository) (*Service, error) {
	workerID, err := randomWorkerID()
	if err != nil {
		return nil, err
	}
	service := &Service{repository: repository, workerID: workerID, active: make(map[string]context.CancelFunc),
		terminalFailures: make(map[string]terminalFailure), workers: make(chan struct{}, defaultWorkers),
		metadataWorkers: make(chan struct{}, defaultMetadataWorkers), interactiveMetadataWorkers: make(chan struct{}, 2),
		peopleMetadataWorkers:      make(chan struct{}, defaultPeopleMetadataWorkers),
		generatedAssetWorkers:      make(chan struct{}, backgroundAssetWorkers),
		stereoPreviews:             DefaultStereoPreviewSettings(),
		fingerprintWorkers:         make(chan struct{}, fingerprintAssetWorkers),
		softwareFingerprintWorkers: make(chan struct{}, softwareFingerprintAssetWorkers),
		spriteWorkers:              make(chan struct{}, spriteAssetWorkers),
		stereoPreviewWorkers:       make(chan struct{}, defaultStereoPreviewWorkers),
		seekVideoWorkers:           make(chan struct{}, DefaultSeekVideoWorkers),
		interactiveAssetWorkers:    make(chan struct{}, interactiveAssetWorkers),
		interactiveArtworkWorkers:  make(chan struct{}, 1),
		artworkWorkers:             make(chan struct{}, 1),
		sceneOpenAssetWorkers:      make(chan struct{}, sceneOpenAssetWorkers),
		viewedPreviewWorkers:       make(chan struct{}, 1),
		fingerprintBatch:           fingerprintBackfillBatch, safetyNetInterval: recoveryInterval,
		sourceWaitSweepInterval: sourceWaitSweepInterval, sourceWaitSweepBatch: sourceWaitSweepBatch,
		fingerprintWake: make(chan struct{}, 1), laneRefill: make(chan struct{}, 1),
		phashBackfillWorkers:        make(chan struct{}, DefaultPHashBackfillIdleWorkers),
		phashBackfillIdle:           DefaultPHashBackfillIdleWorkers,
		phashBackfillWhileStreaming: DefaultPHashBackfillStreamingWorkers,
		phashBackfillFreed:          make(chan struct{}, 1)}
	if store, ok := repository.(processing.Store); ok {
		service.processingControl = processing.New(store)
	}
	service.fingerprintMatches = metadataservice.NewFingerprintMatches(repository, service)
	return service, nil
}

// Start is StartHeld for a caller that has nothing to finish before the queued jobs run.
func (service *Service) Start(ctx context.Context) error {
	launch, err := service.StartHeld(ctx)
	if err != nil {
		return err
	}
	launch()
	return nil
}

// StartHeld returns the jobs of a stopped worker to the queue before requests are served, and the function that
// lets the queued jobs run. The caller calls it at the end of its own start: until then no queued job is launched,
// so none meets a bundled plugin upgrade. While a first start is held, a second one's function launches nothing: the
// queue waits for the first caller. Starting the queued jobs and catalog discovery can take minutes on
// a cold library, and no request needs them finished: the recovery loop starts the queued jobs at once and runs
// discovery on its first tick, with the same cancellation, retry and shutdown semantics.
func (service *Service) StartHeld(ctx context.Context) (launch func(), err error) {
	return service.start(ctx, false)
}

// Recover runs an explicit maintenance pass, including catalog discovery.
func (service *Service) Recover(ctx context.Context) error {
	launch, err := service.start(ctx, true)
	if err != nil {
		return err
	}
	launch()
	return nil
}

func (service *Service) start(ctx context.Context, maintenance bool) (func(), error) {
	service.admission.Lock()
	defer service.admission.Unlock()
	if service.closed {
		return nil, ErrServiceClosed
	}
	if maintenance {
		if err := service.recoverAndLaunch(ctx, false); err != nil {
			return nil, err
		}
	} else if _, err := service.repository.RecoverExpiredJobLeases(ctx, time.Now().UTC(), recoveryBatch); err != nil {
		return nil, fmt.Errorf("recover abandoned jobs: %w", err)
	}
	if service.recoveryCancel != nil {
		return func() {}, nil
	}
	recoveryContext, cancel := context.WithCancel(context.Background())
	service.recoveryCancel = cancel
	service.startSourceWaitSweep(recoveryContext)
	service.startNominalFrameRateBackfill(recoveryContext)
	service.startNominalFrameRateOpen(recoveryContext)
	service.startSceneOpenAssets(recoveryContext)
	var once sync.Once
	return func() { once.Do(func() { service.runRecoveryLoop(recoveryContext, !maintenance) }) }, nil
}

// runRecoveryLoop starts the recovery loop unless the service was closed meanwhile.
func (service *Service) runRecoveryLoop(ctx context.Context, launch bool) {
	service.admission.Lock()
	defer service.admission.Unlock()
	if service.closed {
		return
	}
	service.waiters.Add(1)
	go func() {
		if launch {
			service.launchQueuedAfterStart(ctx)
		}
		service.recoveryLoop(ctx)
	}()
}

func (service *Service) recoverDurable(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, leaseErr := service.repository.RecoverAbandonedJobs(ctx, time.Now().UTC(), recoveryBatch)
	if leaseErr != nil {
		leaseErr = fmt.Errorf("recover abandoned jobs: %w", leaseErr)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(leaseErr, service.launchRunnable(ctx, nil))
}

func (service *Service) recoverAndLaunch(ctx context.Context, background bool) error {
	// Each pass is independently retryable. One broken maintenance queue must
	// not prevent already durable jobs or unrelated queues from progressing.
	var failures []error
	run := func(pass func(context.Context) error) {
		if ctx.Err() == nil {
			if err := pass(ctx); err != nil {
				failures = append(failures, err)
			}
		}
	}
	run(service.recoverDurable)
	run(service.scheduleMissingMediaFingerprints)
	run(func(ctx context.Context) error { return service.scheduleMissingPresentationAssets(ctx, background) })
	run(func(ctx context.Context) error { return service.scheduleMissingSeekVideos(ctx, background) })
	run(service.scheduleDueMetadataRefreshes)
	run(service.scheduleDueFeaturedCategories)
	// A performer merge queues its scenes for the following VR pass.
	run(service.reconcileQueuedPerformerIdentities)
	run(service.reevaluateQueuedVRScenes)
	if err := ctx.Err(); err != nil {
		return err
	}
	return errors.Join(failures...)
}

// WakePresentationAssets makes the next background pass look for missing
// presentation assets again. It is called when an inspection adds a
// rendition or an asset fails and may be due a repair. A wake that arrives
// after a walk started, even during its first page, also keeps that walk
// from ending in an idle, since the work it announced may lie behind the
// cursor.
func (service *Service) WakePresentationAssets() {
	service.mutex.Lock()
	service.presentationIdleUntil = time.Time{}
	service.presentationWakes++
	service.mutex.Unlock()
}

// presentationPageWindow is how many renditions one background pass examines.
func (service *Service) presentationPageWindow() int {
	if service.presentationWindow > 0 {
		return service.presentationWindow
	}
	return presentationWindow
}

// scheduleMissingPresentationAssets requests covers, previews, sprites, and
// seek manifests for renditions still missing them. Each pass examines the
// renditions of freshly inspected blobs and then one window of renditions
// after the cursor the last pass left, wrapping to the start after the last
// one. Once a whole walk creates no work the background loop waits
// presentationIdleInterval, or until WakePresentationAssets, before walking
// again; an explicit Recover always looks.
func (service *Service) scheduleMissingPresentationAssets(ctx context.Context, background bool) error {
	if service.generatedAssets == nil {
		return nil
	}
	service.mutex.Lock()
	idle := background && time.Now().Before(service.presentationIdleUntil)
	cursor := service.presentationCursor
	if !idle && cursor == "" {
		// A walk starts here; a wake from now on keeps it from idling.
		service.presentationWalkWakes = service.presentationWakes
	}
	service.mutex.Unlock()
	if idle {
		return nil
	}
	// Runs an older server dispatched without recording them hold their
	// scenes' frame covers too.
	if reconciler, ok := service.repository.(sceneDiscoveryRunReconciler); ok {
		_, skipped, err := reconciler.ReconcileSceneDiscoveryRuns(ctx)
		if err != nil {
			return err
		}
		if skipped > 0 {
			slog.Warn("metadata jobs with no JSON request were skipped for frame-cover holds", "skipped", skipped)
		}
	}
	created, scheduled, failed := 0, 0, error(nil)
	if blobIDs := service.takeWokenPresentationBlobs(); len(blobIDs) > 0 {
		// A blob backs few renditions; any the page bound cuts off are found
		// by the walk.
		targets, _, err := service.repository.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
			BlobIDs: blobIDs, Limit: 5 * presentationPageTargets, MaxTargets: presentationPageTargets})
		if err != nil {
			return fmt.Errorf("list inspected presentation assets: %w", err)
		}
		created, scheduled, failed = service.schedulePresentationTargets(ctx, targets)
	}
	targets, next, err := service.repository.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
		AfterRenditionID: cursor, Limit: service.presentationPageWindow(), MaxTargets: presentationPageTargets, RefreshPreviews: true})
	if err != nil {
		return fmt.Errorf("list missing presentation assets: %w", err)
	}
	pageCreated, pageScheduled, pageFailed := service.schedulePresentationTargets(ctx, targets)
	created += pageCreated
	scheduled += pageScheduled
	if pageFailed != nil {
		failed = pageFailed
	}
	service.mutex.Lock()
	service.presentationCursor = next
	service.presentationWalkActive = service.presentationWalkActive || created > 0
	service.presentationIdleUntil = time.Time{}
	if next == "" {
		// The walk reached the last rendition. Idle only when none of its
		// passes created work and no wake arrived since it started.
		if !service.presentationWalkActive && service.presentationWakes == service.presentationWalkWakes {
			service.presentationIdleUntil = time.Now().Add(presentationIdleInterval)
		}
		service.presentationWalkActive = false
	}
	service.mutex.Unlock()
	if scheduled == 0 && failed != nil {
		return failed
	}
	return nil
}

// takeWokenPresentationBlobs removes and returns up to one page of the blobs
// InspectionStored named since the last pass.
func (service *Service) takeWokenPresentationBlobs() []string {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	blobIDs := make([]string, 0, min(len(service.wokenPresentations), presentationPageTargets))
	for blobID := range service.wokenPresentations {
		if len(blobIDs) == presentationPageTargets {
			break
		}
		blobIDs = append(blobIDs, blobID)
		delete(service.wokenPresentations, blobID)
	}
	return blobIDs
}

// schedulePresentationTargets requests what each target is missing: first
// every missing cover, then previews, sprites, and seek manifests. It
// returns how many jobs it created, counting repairs, how many targets it
// scheduled without a failure, and the last failure. A request that finds
// its asset already queued or running creates nothing.
func (service *Service) schedulePresentationTargets(ctx context.Context,
	targets []storage.PresentationAssetRepairTarget) (int, int, error) {
	var failed error
	created, scheduled := 0, 0
	launch := func(target storage.PresentationAssetRepairTarget, asset storage.GeneratedAsset, job storage.Job,
		isNew bool, requestErr error) error {
		if requestErr != nil {
			return fmt.Errorf("schedule presentation assets for rendition %s: %w", target.RenditionID, requestErr)
		}
		launched, err := service.launchPresentationAsset(ctx, target.LibraryID, asset, job, isNew)
		created += launched
		return err
	}
	stereoBudget := service.stereoPreviewBudget(ctx, targets)
	coverFailed := make(map[string]bool)
	for _, target := range targets {
		if !target.NeedsArtwork {
			continue
		}
		recipe, recipeErr := service.repository.ResolveArtworkRecipe(ctx, target.LibraryID,
			storage.ArtworkTargetScene, target.SceneID, string(storage.ArtworkRoleCover))
		if recipeErr != nil {
			failed = fmt.Errorf("resolve scene artwork for %s: %w", target.SceneID, recipeErr)
			coverFailed[target.RenditionID] = true
			continue
		}
		asset, job, isNew, requestErr := service.repository.RequestThumbnail(ctx, target.LibraryID, recipe.BlobID,
			"presentation-artwork-"+target.SceneID, AutomaticSceneCoverParameters(recipe))
		// Bound before it is launched, so its claim knows it as the scene's
		// automatic cover.
		if requestErr == nil {
			if _, err := service.repository.BindArtwork(ctx, recipe, asset.ID, "automatic"); err != nil {
				failed = fmt.Errorf("bind scene artwork for %s: %w", target.SceneID, err)
				coverFailed[target.RenditionID] = true
				continue
			}
		}
		if err := launch(target, asset, job, isNew, requestErr); err != nil {
			failed = err
			coverFailed[target.RenditionID] = true
		}
	}
	for _, target := range targets {
		if coverFailed[target.RenditionID] {
			continue
		}
		if !target.HasPreview || target.NeedsPreviewRefresh {
			preview := automaticPreviewRequest(storage.SeekAssetPreview, target.RenditionID, target.DurationMS, service.stereoPreviews)
			preview.parameters.PreviewRefresh = target.NeedsPreviewRefresh
			asset, job, isNew, requestErr := service.repository.RequestSeekAsset(ctx, target.LibraryID, target.BlobID,
				preview.key, preview.parameters)
			if err := launch(target, asset, job, isNew, requestErr); err != nil &&
				!errors.Is(err, storage.ErrPreviewRefreshDeferred) {
				failed = err
				continue
			}
		}
		if (target.NeedsStereoPreview || target.NeedsStereoPreviewRefresh) && stereoBudget > 0 {
			preview := automaticPreviewRequest(storage.SeekAssetStereoPreview, target.RenditionID, target.DurationMS, service.stereoPreviews)
			preview.parameters.PreviewRefresh = target.NeedsStereoPreviewRefresh
			asset, job, isNew, requestErr := service.repository.RequestSeekAsset(ctx, target.LibraryID, target.BlobID,
				preview.key, preview.parameters)
			// A layout the catalog records but the plan cannot crop keeps only
			// its ordinary preview. A failed request does not hold back the sprite.
			if !errors.Is(requestErr, storage.ErrStereoPreviewUnavailable) {
				before := created
				if err := launch(target, asset, job, isNew, requestErr); err != nil &&
					!errors.Is(err, storage.ErrPreviewRefreshDeferred) {
					failed = err
				}
				stereoBudget -= created - before
			}
		}
		interval := max(int64(10_000), (target.DurationMS+399)/400)
		frameCount := (target.DurationMS + interval - 1) / interval
		columns := min(int64(20), frameCount)
		rows := (frameCount + columns - 1) / columns
		asset, job, isNew, requestErr := service.repository.RequestSeekAsset(ctx, target.LibraryID, target.BlobID,
			"presentation-sprite-"+target.RenditionID, storage.SeekAssetParameters{Kind: storage.SeekAssetSprite,
				RenditionID: target.RenditionID, Width: 160, Height: 90, IntervalMS: interval,
				Columns: columns, Rows: rows})
		if err := launch(target, asset, job, isNew, requestErr); err != nil {
			failed = err
			continue
		}
		if target.ReadySpriteAssetID != "" {
			asset, job, isNew, requestErr = service.requestSeekManifest(ctx, target.LibraryID, target.BlobID,
				target.RenditionID, target.ReadySpriteAssetID, "")
			if err := launch(target, asset, job, isNew, requestErr); err != nil {
				failed = err
				continue
			}
		}
		scheduled++
	}
	return created, scheduled, failed
}

// stereoPreviewBudget is the backlog bound less stereo previews already
// queued or running. A failed count creates none this pass.
func (service *Service) stereoPreviewBudget(ctx context.Context,
	targets []storage.PresentationAssetRepairTarget) int {
	limit := service.stereoPreviews.Backlog
	if limit < 1 {
		return 0
	}
	for _, target := range targets {
		if !target.NeedsStereoPreview && !target.NeedsStereoPreviewRefresh {
			continue
		}
		active, err := service.repository.CountActiveStereoPreviewJobs(ctx, limit)
		if err != nil {
			slog.Warn("stereo preview backlog could not be counted", "error", err)
			return 0
		}
		return limit - active
	}
	return 0
}

// launchPresentationAsset launches the job of a presentation asset a request
// just created. An asset that already existed and is stale, or failed fewer
// than AutomaticPresentationAssetAttemptLimit times, is regenerated under
// the presentation repair key instead. It returns how many jobs it created.
func (service *Service) launchPresentationAsset(ctx context.Context, libraryID string, asset storage.GeneratedAsset,
	job storage.Job, created bool) (int, error) {
	if created {
		if !storage.JobRequestPreviewRefresh(string(job.RequestJSON)) {
			service.launchInLane(job, workerLaneForAsset(job, asset))
		}
		return 1, nil
	}
	if asset.Status != string(storage.GeneratedAssetStale) &&
		(asset.Status != string(storage.GeneratedAssetFailed) ||
			asset.AttemptCount >= storage.AutomaticPresentationAssetAttemptLimit) {
		return 0, nil
	}
	repairVersion := asset.AttemptCount
	if asset.StaleAt != nil {
		repairVersion = asset.StaleAt.Unix()
	}
	key := fmt.Sprintf("presentation-repair-%s-%d", asset.ID, repairVersion)
	if asset.ReopenCount > 0 {
		// Reopening its source reset its attempts; the reopen count keeps the
		// keys it used before apart.
		key = fmt.Sprintf("presentation-repair-%s-r%d-%d", asset.ID, asset.ReopenCount, repairVersion)
	}
	_, repairJob, repairCreated, err := service.repository.RegenerateThumbnail(ctx, libraryID, asset.ID, key, false)
	if err != nil {
		return 0, fmt.Errorf("repair presentation asset %s: %w", asset.ID, err)
	}
	if !repairCreated {
		return 0, nil
	}
	if !storage.JobRequestPreviewRefresh(string(repairJob.RequestJSON)) {
		service.launchInLane(repairJob, workerLaneForAsset(repairJob, asset))
	}
	return 1, nil
}

// requestSeekManifest requests the seek manifest of a rendition's ready
// sprite, under the identity both the sprite's completion and the repair
// walk use. spriteRequest is the request of the sprite's job, whose priority
// the manifest takes: a person's or a scene open's sprite gets
// its timing at the same priority, so a scrubber never waits for the
// background pause with its frames ready; "" is the walk's.
func (service *Service) requestSeekManifest(ctx context.Context, libraryID, blobID, renditionID,
	spriteAssetID, spriteRequest string) (storage.GeneratedAsset, storage.Job, bool, error) {
	return service.repository.RequestSeekAsset(ctx, libraryID, blobID, "presentation-vtt-"+renditionID,
		storage.SeekAssetParameters{Kind: storage.SeekAssetVTT, RenditionID: renditionID, SpriteAssetID: spriteAssetID,
			Interactive: storage.JobRequestInteractive(spriteRequest) && !storage.JobRequestSceneOpen(spriteRequest),
			SceneOpen:   storage.JobRequestSceneOpen(spriteRequest), SceneOpenAccount: storage.JobRequestSceneOpenAccount(spriteRequest)})
}

// spriteReady requests the seek manifest of a scrubber sprite that just
// became ready, or repairs the manifest it already has when that went stale
// with the sprite's regeneration or failed under the attempt limit. A request
// that fails wakes the repair walk, which finds a ready sprite without a
// usable manifest.
func (service *Service) spriteReady(job storage.Job, assetID string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	sprite, err := service.repository.GetGeneratedAsset(ctx, job.LibraryID, assetID)
	if err != nil {
		return
	}
	renditionID, ok := storage.SeekManifestSprite(sprite)
	if !ok {
		return
	}
	spriteRequest := string(job.RequestJSON)
	switch {
	case storage.JobRequestSceneOpen(spriteRequest):
		// A scene open's manifest goes through the scene-open bounds, on the
		// sprite's account.
		err = service.queueSceneOpenManifest(ctx, sprite, renditionID, spriteRequest)
	case storage.JobRequestInteractive(spriteRequest):
		// A person's sprite gets its timing at a person's priority, and an
		// existing failed or stale manifest is repaired at that priority under
		// the same no-loop rules, never left behind the pause.
		err = service.queuePersonManifest(ctx, sprite, renditionID, spriteRequest)
	default:
		var manifest storage.GeneratedAsset
		var manifestJob storage.Job
		var created bool
		manifest, manifestJob, created, err = service.requestSeekManifest(ctx, sprite.LibraryID, sprite.BlobID,
			renditionID, sprite.ID, spriteRequest)
		if err == nil {
			// A sprite a viewer's cards asked for keeps its place for its
			// manifest.
			service.carryScrubberPriority(ctx, job, manifestJob)
			_, err = service.launchPresentationAsset(ctx, sprite.LibraryID, manifest, manifestJob, created)
		}
	}
	if err != nil {
		slog.Warn("seek manifest request failed", "sprite_asset_id", sprite.ID, "error", err)
		service.WakePresentationAssets()
	}
}

// scheduleMissingMediaFingerprints runs one bounded backfill pass. Each pass
// continues from the previous pass's cursor and wraps at the end, so targets
// the pass cannot act on never keep it from reaching the rest.
func (service *Service) scheduleMissingMediaFingerprints(ctx context.Context) error {
	if service.generatedAssets == nil {
		return nil
	}
	service.mutex.Lock()
	cursor := service.fingerprintCursor
	service.mutex.Unlock()
	// This walk covers blobs with no usable pHash; blobs that only need their
	// stored pHash recomputed are paced by the backfill's own walk.
	targets, next, err := service.repository.ListFingerprintGenerationTargetPage(ctx,
		storage.FingerprintTargetPage{AfterBlobID: cursor, Limit: service.fingerprintBatch,
			Kind: storage.FingerprintTargetsFirst})
	if err != nil {
		return fmt.Errorf("list missing media fingerprints: %w", err)
	}
	service.mutex.Lock()
	service.fingerprintCursor = next
	service.mutex.Unlock()
	for _, target := range targets {
		if _, err := service.scheduleFingerprintTarget(ctx, target, true); err != nil {
			return err
		}
	}
	return service.scheduleBackfillPHashes(ctx)
}

// scheduleFingerprintTarget requests the background pHash asset for one
// target, or repairs its retryable failure below the automatic attempt limit.
// It reports whether a new job was queued. A launched job still waits its turn
// within the lane's limit (see launchInLane); without launch the queued job
// waits for the recovery loop, which starts runnable work in bounded batches.
func (service *Service) scheduleFingerprintTarget(ctx context.Context,
	target storage.FingerprintGenerationTarget, launch bool) (bool, error) {
	fingerprintInterval := storage.FingerprintIntervalMS(target.DurationMS)
	if fingerprintInterval > 120_000 {
		return false, nil
	}
	asset, job, created, err := service.repository.RequestSeekAsset(ctx, target.LibraryID, target.BlobID,
		"stash-compatible-video-phash-"+target.BlobID, storage.SeekAssetParameters{
			RenditionID: target.RenditionID, Kind: storage.SeekAssetFingerprint,
			IntervalMS: fingerprintInterval, PHashBackfill: target.Backfill,
		})
	if err != nil {
		return false, fmt.Errorf("schedule media fingerprint for blob %s: %w", target.BlobID, err)
	}
	if created {
		if launch {
			service.launchInLane(job, workerLaneForAsset(job, asset))
		}
		return true, nil
	}
	if asset.Status == string(storage.GeneratedAssetFailed) && storage.FingerprintFailureRepairable(asset.Error.Code) {
		// Every failure but a content-invalid one is repaired, with an
		// exponential backoff storage keeps, so an offline source is
		// retried less often but never given up on.
		_, repairJob, repairCreated, repairErr := service.repository.RepairFingerprintAsset(ctx, target.LibraryID,
			asset.ID, time.Now().UTC())
		if repairErr != nil {
			return false, fmt.Errorf("repair media fingerprint for blob %s: %w", target.BlobID, repairErr)
		}
		if repairCreated {
			if launch {
				service.launchInLane(repairJob, workerLaneForAsset(repairJob, asset))
			}
			return true, nil
		}
	}
	return false, nil
}

// minimumMetadataQueueDepth keeps a few scheduled refreshes queued for a lane
// even when no worker count is known.
const minimumMetadataQueueDepth = 8

// metadataQueueDepths are how many background scene and people metadata jobs
// may wait for a worker. Workers take queued jobs in launch order, so a short
// queue keeps the order the refresh targets are listed in, discovery first,
// instead of one fixed when a backlog of refreshes was queued. Each lane gets
// its own room, so scene matching never crowds out people.
func (service *Service) metadataQueueDepths() (scenes, people int) {
	return max(minimumMetadataQueueDepth, 4*cap(service.metadataWorkers)),
		max(minimumMetadataQueueDepth, 4*cap(service.peopleMetadataWorkers))
}

// lostSceneCoverRecoverer recovers a scene cover whose file is lost
// (storage.Database).
type lostSceneCoverRecoverer interface {
	RecoverLostSceneCover(ctx context.Context, libraryID, assetID string) (storage.LostSceneCover, error)
}

// RecoverMissingContent answers a view of generated content whose file is
// lost, and reports whether the asset is being repaired. Viewing never makes
// a new frame grab: a lost automatic scene
// cover goes back through the cover precedence and the walk, and a lost
// agent cover is re-pulled from its agent, neither repaired here. A frame a
// person picked is extracted again, as is any other asset, under key.
func (service *Service) RecoverMissingContent(ctx context.Context, libraryID, assetID, key string) (bool, error) {
	if recoverer, ok := service.repository.(lostSceneCoverRecoverer); ok {
		lost, err := recoverer.RecoverLostSceneCover(ctx, libraryID, assetID)
		if err != nil {
			return false, err
		}
		switch lost.Kind {
		case "automatic":
			service.wakePresentationBlobs(lost.BlobIDs)
			return false, nil
		case "agent", "frame":
			return false, nil
		case "nfo":
			// Read again from the NFO's poster, its source file, in the
			// background: not a frame.
			asset, job, created, err := service.repository.RegenerateThumbnail(ctx, libraryID, assetID, "nfo-"+key, false)
			if err == nil && created {
				service.launchInLane(job, workerLaneForAsset(job, asset))
			}
			return false, err
		}
	}
	_, _, _, err := service.RegenerateThumbnail(ctx, libraryID, assetID, key)
	return err == nil, err
}

// sceneDiscoveryRunReconciler records the runs of active scene discovery jobs
// that have none (storage.Database).
type sceneDiscoveryRunReconciler interface {
	ReconcileSceneDiscoveryRuns(ctx context.Context) (int64, int64, error)
}

// sceneBlobLister lists a scene's rendition blobs (storage.Database).
type sceneBlobLister interface {
	SceneRenditionBlobIDs(ctx context.Context, sceneID string) ([]string, error)
}

// WakeSceneCover has the next presentation pass look at sceneID's blobs:
// the metadata service's scene image pull callback.
func (service *Service) WakeSceneCover(sceneID string) {
	service.wakeSceneCover(context.Background(), sceneID)
}

// sceneCoverHold is the hold of job, a scene discovery or re-pull run of
// request that ends without trying its scene,
// due again at dueAt.
func sceneCoverHold(job storage.Job, request metadataProviderRequest, dueAt time.Time) storage.SceneCoverHold {
	return storage.SceneCoverHold{ProviderID: request.ProviderID, LibraryID: job.LibraryID, SceneID: request.EntityID,
		Repull: request.CoverRepull, DueAt: dueAt}
}

// failHolding fails jobID with its scene cover hold written in the same
// transaction. If the write cannot be made, the job is
// not ended: it stays running until its lease expires, and recovery then
// retries it or, at its last attempt, fails it restoring the hold.
func (service *Service) failHolding(jobID, code, message string, hold storage.SceneCoverHold) {
	service.finish(jobID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobFailed,
		Error: storage.JobError{Code: code, Message: message}, SceneCoverHold: &hold})
}

// coverRunFinder finds the scene a job's recorded cover-holding run holds
// (storage.Database).
type coverRunFinder interface {
	SceneOfCoverHoldingRun(ctx context.Context, jobID string) (string, error)
}

// coverRepullRun reports whether job, a metadata run of request, re-pulls a
// lost agent cover: its request says so, or it is not a
// discovery and the scheduler recorded it as the scene's cover-holding run,
// which it does only for discoveries and re-pulls. A run row that cannot be
// read counts as a re-pull, so the scene keeps its hold.
func (service *Service) coverRepullRun(ctx context.Context, job storage.Job, request metadataProviderRequest) bool {
	if request.CoverRepull {
		return true
	}
	if metadataservice.ParseRefreshPurpose(request.Purpose, request.Actor) == metadataservice.RefreshDiscovery {
		return false
	}
	finder, ok := service.repository.(coverRunFinder)
	if !ok {
		return false
	}
	sceneID, err := finder.SceneOfCoverHoldingRun(context.WithoutCancel(ctx), job.ID)
	if err != nil {
		slog.Warn("cover holding run could not be read", "job_id", job.ID, "error", err)
		return true
	}
	return sceneID != "" && sceneID == request.EntityID
}

// wakeSceneCoverAfterDiscovery wakes the scene of job, a metadata job that
// reached an end, when it held a frame cover: its recorded discovery or
// re-pull run, whatever its purpose, or a discovery or
// re-pull by its request when no run was recorded.
func (service *Service) wakeSceneCoverAfterDiscovery(ctx context.Context, job storage.Job) {
	if job.Type != storage.JobTypeMetadataProvider {
		return
	}
	if finder, ok := service.repository.(coverRunFinder); ok {
		if sceneID, err := finder.SceneOfCoverHoldingRun(context.WithoutCancel(ctx), job.ID); err == nil && sceneID != "" {
			service.wakeSceneCover(ctx, sceneID)
			return
		}
	}
	var request metadataProviderRequest
	if json.Unmarshal(job.RequestJSON, &request) != nil || request.EntityID == "" {
		return
	}
	if request.CoverRepull ||
		metadataservice.ParseRefreshPurpose(request.Purpose, request.Actor) == metadataservice.RefreshDiscovery {
		service.wakeSceneCover(ctx, request.EntityID)
	}
}

// wakeSceneCover has the next presentation pass look at sceneID's blobs,
// whose frame-cover gate a discovery run's end may have released.
func (service *Service) wakeSceneCover(ctx context.Context, sceneID string) {
	lister, ok := service.repository.(sceneBlobLister)
	if !ok {
		return
	}
	blobIDs, err := lister.SceneRenditionBlobIDs(context.WithoutCancel(ctx), sceneID)
	if err != nil {
		slog.Warn("scene cover wake failed", "scene_id", sceneID, "error", err)
		return
	}
	service.wakePresentationBlobs(blobIDs)
}

// wakePresentationBlobs has the next presentation pass look at blobIDs'
// renditions before its window, as an inspection does.
func (service *Service) wakePresentationBlobs(blobIDs []string) {
	if len(blobIDs) == 0 {
		return
	}
	service.mutex.Lock()
	if service.wokenPresentations == nil {
		service.wokenPresentations = make(map[string]struct{})
	}
	for _, blobID := range blobIDs {
		if len(service.wokenPresentations) < maxWokenFingerprints {
			service.wokenPresentations[blobID] = struct{}{}
		}
	}
	service.presentationIdleUntil = time.Time{}
	service.presentationWakes++
	service.mutex.Unlock()
}

// jobByKeyFinder finds a job by its idempotency key (storage.Database).
type jobByKeyFinder interface {
	GetJobByIdempotencyKey(ctx context.Context, libraryID string, jobType storage.JobType, key string) (storage.Job, error)
}

// discoveryPluginRetry is how long a discovery target waits for its
// provider's plugin before it is listed again.
const discoveryPluginRetry = 15 * time.Minute

const metadataRefreshSchedulingRetry = 15 * time.Minute

// discoveryTargetDeferrer moves a discovery target's due time later
// (storage.Database).
type discoveryTargetDeferrer interface {
	DeferMetadataDiscoveryTarget(ctx context.Context, target storage.MetadataProviderRefreshTarget, until time.Time) error
}

// sceneDiscoveryRunRecorder records a scene's metadata discovery run
// (storage.Database).
type sceneDiscoveryRunRecorder interface {
	RecordSceneMetadataDiscoveryRun(ctx context.Context, providerID, sceneID, jobID string) error
}

func (service *Service) scheduleDueMetadataRefreshes(ctx context.Context) error {
	now := time.Now().UTC()
	sceneDepth, peopleDepth := service.metadataQueueDepths()
	ready := make(map[refreshCapability]bool)
	for _, lane := range []struct {
		people bool
		depth  int
	}{{false, sceneDepth}, {true, peopleDepth}} {
		if err := service.scheduleDueMetadataLane(ctx, now, lane.people, lane.depth, ready); err != nil {
			return err
		}
	}
	return nil
}

// Leave due targets untouched until the next scheduler tick under load.
// Running jobs and explicit user requests are independent of this refill.
func (service *Service) pauseMetadataRefill() bool {
	pool, ok := service.repository.(interface{ MetadataPoolBusy() bool })
	return ok && pool.MetadataPoolBusy()
}

func (service *Service) scheduleDueMetadataLane(ctx context.Context, now time.Time, people bool, depth int,
	ready map[refreshCapability]bool) error {
	if service.pauseMetadataRefill() {
		return nil
	}
	queued, err := service.repository.CountQueuedBackgroundMetadataJobs(ctx, people)
	if err != nil {
		return fmt.Errorf("count queued metadata refreshes: %w", err)
	}
	room := depth - queued
	if room <= 0 {
		return nil
	}
	targets, err := service.repository.ListDueMetadataProviderRefreshTargetsFor(ctx, now, min(room, 100), people)
	if err != nil {
		return fmt.Errorf("list scheduled metadata refreshes: %w", err)
	}
	unheld := map[string]bool{}
	for _, target := range targets {
		if service.pauseMetadataRefill() {
			break
		}
		if held, err := service.deferHeldRefresh(ctx, target, now, unheld); err != nil {
			return err
		} else if held {
			continue
		}
		if paced, err := service.deferPacedDiscovery(ctx, target, now); err != nil {
			return err
		} else if paced {
			continue
		}
		if !service.metadataProviderReady(ctx, target, ready) {
			if target.Purpose == string(metadataservice.RefreshPersonSearch) {
				if err := service.repository.DeferMetadataRefreshScheduling(ctx, target, now.Add(discoveryPluginRetry)); err != nil {
					return fmt.Errorf("defer performer search: %w", err)
				}
				continue
			}
			// A provider without its plugin can only fail, so its target
			// waits without a job rather than recording one. A discovery
			// target is kept for later, never cleared unsearched: the scene's
			// frame-grab cover waits for that search.
			if deferrer, ok := service.repository.(discoveryTargetDeferrer); ok &&
				(target.Purpose == "discovery" || target.CoverRepull) {
				if err := deferrer.DeferMetadataDiscoveryTarget(ctx, target,
					now.Add(discoveryPluginRetry)); err != nil && !errors.Is(err, storage.ErrJobConflict) {
					return fmt.Errorf("defer metadata discovery: %w", err)
				}
				continue
			}
			if err := service.repository.MarkMetadataProviderRefreshScheduled(ctx, target, now); err != nil &&
				!errors.Is(err, storage.ErrJobConflict) {
				return fmt.Errorf("advance scheduled metadata refresh: %w", err)
			}
			continue
		}
		purpose := metadataservice.RefreshPurposeForTarget(target.Purpose)
		requestJSON, err := json.Marshal(metadataProviderRequest{ProviderID: target.ProviderID,
			EntityID: target.EntityID, Actor: purpose.Actor(), Purpose: string(purpose), Kind: target.EntityKind,
			CoverRepull: target.CoverRepull, SceneMatchTransferID: target.SceneMatchTransferID})
		if err != nil {
			return fmt.Errorf("encode scheduled metadata refresh: %w", err)
		}
		key := scheduledMetadataRefreshKey(purpose, target)
		job, created, err := service.repository.CreateJob(ctx, storage.CreateJobParams{LibraryID: target.LibraryID,
			Type: storage.JobTypeMetadataProvider, IdempotencyKey: key,
			MaxAttempts: defaultMaxRetries, ProgressTotal: 1, ProgressUnit: "entity", RequestJSON: requestJSON})
		if errors.Is(err, storage.ErrJobConflict) {
			// A server from before the typed purpose already queued this
			// due time under the same key without it. That job is the
			// refresh, so the target advances instead of stalling the pass;
			// a discovery run is recorded against it.
			created, err = false, nil
			if finder, ok := service.repository.(jobByKeyFinder); ok {
				if existing, findErr := finder.GetJobByIdempotencyKey(ctx, target.LibraryID,
					storage.JobTypeMetadataProvider, key); findErr == nil {
					job = existing
				} else if !errors.Is(findErr, storage.ErrJobNotFound) {
					return fmt.Errorf("find scheduled metadata refresh: %w", findErr)
				}
			}
		}
		if err != nil {
			reason := metadataRefreshCreationFailureReason(err)
			if reason == "" {
				return fmt.Errorf("create scheduled metadata refresh: %w", err)
			}
			if deferErr := service.repository.DeferMetadataRefreshScheduling(ctx, target,
				now.Add(metadataRefreshSchedulingRetry)); deferErr != nil {
				return fmt.Errorf("defer rejected metadata refresh: %w", deferErr)
			}
			slog.Warn("scheduled metadata refresh creation rejected", "reason", reason)
			continue
		}
		// A scene's discovery run is recorded before its target goes, so a
		// frame-grab cover keeps waiting for the agent's while the run is
		// queued or running.
		if recorder, ok := service.repository.(sceneDiscoveryRunRecorder); ok &&
			(target.Purpose == "discovery" || target.CoverRepull) && job.ID != "" {
			if err := recorder.RecordSceneMetadataDiscoveryRun(ctx, target.ProviderID, target.EntityID,
				job.ID); err != nil {
				return err
			}
		}
		if err := service.repository.MarkMetadataProviderRefreshScheduled(ctx, target, now); err != nil &&
			!errors.Is(err, storage.ErrJobConflict) {
			return fmt.Errorf("advance scheduled metadata refresh: %w", err)
		}
		if created {
			service.launch(job)
		}
	}
	return nil
}

// metadataRefreshCreationFailureReason classifies failures confined to a
// single job. Connection, transaction, and unexpected storage errors propagate.
func metadataRefreshCreationFailureReason(err error) string {
	switch {
	case errors.Is(err, storage.ErrInvalidJob):
		return "invalid_job"
	case errors.Is(err, storage.ErrLibraryNotFound):
		return "library_missing"
	}
	var databaseErr interface{ SQLState() string }
	if errors.As(err, &databaseErr) {
		state := databaseErr.SQLState()
		switch {
		case strings.HasPrefix(state, "22"):
			return "invalid_job_data"
		case strings.HasPrefix(state, "23"):
			return "job_constraint_violation"
		}
	}
	return ""
}

func scheduledMetadataRefreshKey(purpose metadataservice.RefreshPurpose, target storage.MetadataProviderRefreshTarget) string {
	// Keep legacy keys where their fields already identify the full request:
	// discovery has nanosecond precision and recurring keys encode seconds.
	provider, entity := target.ProviderID, target.EntityID
	const uuidLength = 36
	unambiguousIDs := (len(provider) == uuidLength && len(entity) == uuidLength) ||
		(!strings.Contains(provider, "-") && !strings.Contains(entity, "-"))
	if target.SceneMatchTransferID == "" && unambiguousIDs &&
		(purpose == metadataservice.RefreshDiscovery ||
			(purpose == metadataservice.RefreshRecurring && target.DueAt.Nanosecond() == 0)) {
		key := purpose.ScheduledRunKey(provider, entity, target.DueAt)
		if len(key) <= storage.MaxJobIdempotencyKeyBytes {
			return key
		}
	}

	// Quoting preserves field boundaries for arbitrary IDs. The prefix is
	// distinct from the legacy key spaces, including both refresh purposes.
	tuple := fmt.Sprintf("%q/%q/%q/%q/%q", purpose, provider, entity,
		target.DueAt.UTC().Format(time.RFC3339Nano), target.SceneMatchTransferID)
	digest := sha256.Sum256([]byte(tuple))
	return "scheduled-metadata:" + hex.EncodeToString(digest[:])
}

// deferPacedDiscovery holds back a due discovery a pHash backfill enrolled
// until its provider's next paced slot, so paced discoveries run one
// backfill interval apart per provider even when many are due at once after
// downtime or a hold. The slot is durable, in storage. It reports whether the
// target was held back.
func (service *Service) deferPacedDiscovery(ctx context.Context, target storage.MetadataProviderRefreshTarget,
	now time.Time) (bool, error) {
	if !target.Paced || target.Purpose != "discovery" {
		return false, nil
	}
	next, granted, err := service.repository.ClaimPacedDiscoveryDispatch(ctx, target.ProviderID, now)
	if err != nil {
		return false, fmt.Errorf("claim paced discovery: %w", err)
	}
	if granted {
		return false, nil
	}
	if err := service.repository.DeferPacedDiscovery(ctx, target, next); err != nil &&
		!errors.Is(err, storage.ErrJobConflict) {
		return false, fmt.Errorf("defer paced discovery: %w", err)
	}
	return true, nil
}

// deferHeldRefresh skips a due target whose provider is held: storage moves
// the target to the hold's end, so it gets no job now and is not lost. A
// provider found unheld is not checked again in the same pass.
func (service *Service) deferHeldRefresh(ctx context.Context, target storage.MetadataProviderRefreshTarget,
	now time.Time, unheld map[string]bool) (bool, error) {
	if unheld[target.ProviderID] {
		return false, nil
	}
	_, held, err := service.repository.DeferHeldMetadataProviderRefresh(ctx, target, now)
	switch {
	case errors.Is(err, storage.ErrJobConflict):
		// Another pass already moved or advanced this target.
		return true, nil
	case err != nil:
		return false, fmt.Errorf("defer held metadata refresh: %w", err)
	case !held:
		unheld[target.ProviderID] = true
	}
	return held, nil
}

type refreshCapability struct {
	providerID, entityKind string
}

// A scene lookup in the same pass says nothing about support for people.
func (service *Service) metadataProviderReady(ctx context.Context, target storage.MetadataProviderRefreshTarget, ready map[refreshCapability]bool) bool {
	key := refreshCapability{target.ProviderID, target.EntityKind}
	if answer, ok := ready[key]; ok {
		return answer
	}
	// Regular jobs can report a readiness error. Keep a one-shot search
	// pending until we can confirm the plugin can run it.
	if service.metadataProvider == nil {
		return target.Purpose != string(metadataservice.RefreshPersonSearch)
	}
	answer, err := service.metadataProvider.ProviderPluginReady(ctx, key.providerID, key.entityKind)
	if err != nil {
		return target.Purpose != string(metadataservice.RefreshPersonSearch)
	}
	ready[key] = answer
	return answer
}

func (service *Service) StartThumbnail(ctx context.Context, libraryID string,
	params StartThumbnailParams) (storage.GeneratedAsset, storage.Job, bool, error) {
	var asset storage.GeneratedAsset
	job, created, err := service.admit(func() (job storage.Job, created bool, err error) {
		asset, job, created, err = service.repository.RequestThumbnail(ctx, libraryID, params.BlobID,
			params.IdempotencyKey, storage.ThumbnailParameters{Width: params.Width, Height: params.Height,
				TimestampMS: params.TimestampMS, Interactive: params.Interactive})
		return job, created, err
	})
	return asset, job, created, err
}

func (service *Service) StartSeekAsset(ctx context.Context, libraryID string,
	params StartSeekAssetParams) (storage.GeneratedAsset, storage.Job, bool, error) {
	var asset storage.GeneratedAsset
	job, created, err := service.admit(func() (job storage.Job, created bool, err error) {
		asset, job, created, err = service.repository.RequestSeekAsset(ctx, libraryID, params.BlobID,
			params.IdempotencyKey, storage.SeekAssetParameters{Kind: params.Kind, RenditionID: params.RenditionID,
				SpriteAssetID: params.SpriteAssetID, Width: params.Width, Height: params.Height,
				StartMS: params.StartMS, DurationMS: params.DurationMS, IntervalMS: params.IntervalMS,
				Columns: params.Columns, Rows: params.Rows, Interactive: params.Interactive,
				MetadataRefreshSceneID: params.MetadataRefreshSceneID})
		return job, created, err
	})
	if err == nil && job.Status == storage.JobSucceeded {
		service.queueFingerprintMatches(job)
	}
	return asset, job, created, err
}

func (service *Service) StartTranscodedRendition(ctx context.Context, libraryID string,
	params StartTranscodedRenditionParams) (storage.GeneratedAsset, storage.Job, bool, error) {
	var asset storage.GeneratedAsset
	job, created, err := service.admit(func() (job storage.Job, created bool, err error) {
		asset, job, created, err = service.repository.RequestTranscodedRendition(ctx, libraryID,
			params.IdempotencyKey, storage.TranscodedRenditionParameters{RenditionID: params.RenditionID,
				Client: params.Client, Projections: params.Projections, StereoLayouts: params.StereoLayouts,
				VRViewModes: params.VRViewModes})
		return job, created, err
	})
	return asset, job, created, err
}

// AutomaticSceneCoverParameters is the walk's last-resort frame cover of
// recipe, a scene cover recipe: picked from candidates across the video,
// like the backup still, rather than taken at 20%, which stays
// the fallback when every candidate is dropped.
func AutomaticSceneCoverParameters(recipe storage.ArtworkRecipe) storage.ThumbnailParameters {
	cover := storage.ThumbnailParameters{Width: recipe.Width, Height: recipe.Height,
		TimestampMS: max(recipe.TimestampMS, recipe.FrameStartMS), RecipeVersion: recipe.Version}
	candidates := coverpick.CandidateTimestamps(recipe.DurationMS)
	for len(candidates) > 0 && candidates[0] < recipe.FrameStartMS {
		candidates = candidates[1:]
	}
	if len(candidates) > 0 {
		cover.PickFromMS, cover.PickDurationMS = candidates, recipe.DurationMS
	}
	return cover
}

func (service *Service) StartArtwork(ctx context.Context, libraryID string,
	params StartArtworkParams) (storage.CatalogArtwork, storage.GeneratedAsset, storage.Job, bool, error) {
	var artwork storage.CatalogArtwork
	var asset storage.GeneratedAsset
	var bindErr error
	job, created, err := service.admit(func() (storage.Job, bool, error) {
		var recipe storage.ArtworkRecipe
		var err error
		if params.TimestampMS != nil || strings.TrimSpace(params.RenditionID) != "" {
			if params.TimestampMS == nil || params.TargetKind != storage.ArtworkTargetScene ||
				params.Role != string(storage.ArtworkRoleCover) {
				return storage.Job{}, false, storage.ErrArtworkInvalid
			}
			recipe, err = service.repository.ResolveSceneArtworkFrameRecipe(ctx, libraryID, params.TargetID,
				params.RenditionID, *params.TimestampMS)
		} else {
			recipe, err = service.repository.ResolveArtworkRecipe(ctx, libraryID, params.TargetKind, params.TargetID, params.Role)
		}
		if err != nil {
			return storage.Job{}, false, err
		}
		thumbnail := storage.ThumbnailParameters{Width: recipe.Width, Height: recipe.Height,
			TimestampMS: recipe.TimestampMS, RecipeVersion: recipe.Version}
		if params.TimestampMS == nil && recipe.TargetKind == storage.ArtworkTargetScene &&
			recipe.Role == string(storage.ArtworkRoleCover) {
			// The automatic frame cover a person asks for is the one Velvet picks by
			// itself: the best of the candidates across the video, with
			// the 20% frame as the fallback. Use current frame keeps the
			// exact frame it names.
			thumbnail = AutomaticSceneCoverParameters(recipe)
		}
		thumbnail.Interactive = true
		var job storage.Job
		var created bool
		asset, job, created, err = service.repository.RequestThumbnail(ctx, libraryID, recipe.BlobID,
			params.IdempotencyKey, thumbnail)
		if err != nil {
			return storage.Job{}, false, err
		}
		if asset.Status == string(storage.GeneratedAssetStale) || asset.Status == string(storage.GeneratedAssetFailed) {
			// A person's request makes the artwork, so an asset that is out of date or
			// failed is made again rather than returned as it is: a scene's frame from
			// before the cover picker that the gate held is stale.
			asset, job, created, err = service.repository.RegenerateThumbnail(ctx, libraryID, asset.ID,
				params.IdempotencyKey, true)
			if err != nil {
				return storage.Job{}, false, err
			}
		}
		// The thumbnail job runs even when the artwork binding cannot be recorded.
		artwork, bindErr = service.bindRequestedArtwork(ctx, recipe, asset, params.Actor)
		return job, created, nil
	})
	if err == nil {
		err = bindErr
	}
	if err != nil {
		return storage.CatalogArtwork{}, storage.GeneratedAsset{}, storage.Job{}, false, err
	}
	return artwork, asset, job, created, nil
}

func (service *Service) StartUploadedArtwork(ctx context.Context, libraryID string,
	params StartUploadedArtworkParams) (storage.CatalogArtwork, storage.GeneratedAsset, storage.Job, bool, error) {
	var artwork storage.CatalogArtwork
	var asset storage.GeneratedAsset
	var bindErr error
	job, created, err := service.admit(func() (storage.Job, bool, error) {
		recipe := storage.ArtworkRecipe{LibraryID: strings.TrimSpace(libraryID), TargetKind: params.TargetKind,
			TargetID: strings.TrimSpace(params.TargetID), Role: strings.TrimSpace(params.Role),
			BlobID: strings.TrimSpace(params.BlobID), Version: storage.ManualArtworkRecipeVersion,
			Width: params.Width, Height: params.Height}
		if params.Automatic {
			recipe.Version = "provider-scene-cover-v1"
			recipe.PriorityKey = "local-nfo/" + params.BlobID
		}
		var job storage.Job
		var created bool
		var err error
		asset, job, created, err = service.repository.RequestThumbnail(ctx, recipe.LibraryID, recipe.BlobID,
			params.IdempotencyKey, storage.ThumbnailParameters{Width: recipe.Width, Height: recipe.Height,
				RecipeVersion: "manual-upload-v1", Interactive: true, Framing: params.Framing})
		if err != nil {
			return storage.Job{}, false, err
		}
		// The thumbnail job runs even when the artwork binding cannot be recorded.
		if params.Automatic {
			artwork, bindErr = service.repository.BindAutomaticArtwork(ctx, recipe, asset.ID, params.Actor)
		} else {
			artwork, bindErr = service.bindRequestedArtwork(ctx, recipe, asset, params.Actor)
		}
		return job, created, nil
	})
	if err == nil {
		err = bindErr
	}
	if err != nil {
		return storage.CatalogArtwork{}, storage.GeneratedAsset{}, storage.Job{}, false, err
	}
	return artwork, asset, job, created, nil
}

// bindRequestedArtwork binds a ready asset as the artwork, or retains a
// pending one as a candidate the worker binds when it completes.
func (service *Service) bindRequestedArtwork(ctx context.Context, recipe storage.ArtworkRecipe,
	asset storage.GeneratedAsset, actor string) (storage.CatalogArtwork, error) {
	if asset.Status == string(storage.GeneratedAssetReady) {
		return service.repository.BindArtwork(ctx, recipe, asset.ID, actor)
	}
	return service.repository.RetainArtworkCandidate(ctx, recipe, asset.ID, actor)
}

func (service *Service) StartClip(ctx context.Context, libraryID string,
	params StartClipParams) (storage.GeneratedAsset, storage.Job, bool, error) {
	var asset storage.GeneratedAsset
	job, created, err := service.admit(func() (job storage.Job, created bool, err error) {
		asset, job, created, err = service.repository.RequestClip(ctx, libraryID, params.BlobID,
			params.IdempotencyKey, storage.ClipParameters{Width: params.Width, Height: params.Height,
				StartMS: params.StartMS, DurationMS: params.DurationMS, Interactive: params.Interactive})
		return job, created, err
	})
	return asset, job, created, err
}

func (service *Service) RegenerateThumbnail(ctx context.Context, libraryID, assetID, idempotencyKey string) (storage.GeneratedAsset, storage.Job, bool, error) {
	var asset storage.GeneratedAsset
	job, created, err := service.admit(func() (job storage.Job, created bool, err error) {
		asset, job, created, err = service.repository.RegenerateThumbnail(ctx, libraryID, assetID, idempotencyKey, true)
		return job, created, err
	})
	if err == nil && job.Status == storage.JobSucceeded {
		service.queueFingerprintMatches(job)
	}
	return asset, job, created, err
}

// RegenerateSceneFingerprint regenerates a fingerprint asset interactively
// and asks for a stash-box match of sceneID once it is ready.
func (service *Service) RegenerateSceneFingerprint(ctx context.Context, libraryID, assetID, idempotencyKey,
	sceneID string) (storage.GeneratedAsset, storage.Job, bool, error) {
	var asset storage.GeneratedAsset
	job, created, err := service.admit(func() (job storage.Job, created bool, err error) {
		asset, job, created, err = service.repository.RegenerateSceneFingerprint(ctx, libraryID, assetID, idempotencyKey, sceneID)
		return job, created, err
	})
	if err == nil && job.Status == storage.JobSucceeded {
		service.queueFingerprintMatches(job)
	}
	return asset, job, created, err
}

func (service *Service) GetGeneratedAsset(ctx context.Context, libraryID, assetID string) (storage.GeneratedAsset, []storage.GeneratedAssetAttempt, error) {
	asset, err := service.repository.GetGeneratedAsset(ctx, libraryID, assetID)
	if err != nil {
		return storage.GeneratedAsset{}, nil, err
	}
	attempts, err := service.repository.ListGeneratedAssetAttempts(ctx, libraryID, assetID)
	if err != nil {
		return storage.GeneratedAsset{}, nil, err
	}
	return asset, attempts, nil
}

func (service *Service) GeneratedAssetCapabilities(ctx context.Context) ([]generatedassets.Capability, error) {
	if service.generatedAssets == nil {
		return []generatedassets.Capability{}, nil
	}
	return service.generatedAssets.Capabilities(ctx)
}

// MediaDevices is every media device with its health and per-operation
// graphs, for the administrator's capability page.
func (service *Service) MediaDevices(ctx context.Context) ([]generatedassets.DeviceReport, error) {
	reporter, ok := service.generatedAssets.(interface {
		MediaDevices(context.Context) ([]generatedassets.DeviceReport, error)
	})
	if !ok {
		return []generatedassets.DeviceReport{}, nil
	}
	return reporter.MediaDevices(ctx)
}

// ReprobeMediaDevices re-runs every GPU's probes in the background.
func (service *Service) ReprobeMediaDevices(ctx context.Context) error {
	reprober, ok := service.generatedAssets.(interface{ ReprobeDevices(context.Context) error })
	if !ok {
		return nil
	}
	return reprober.ReprobeDevices(ctx)
}

// LostMediaDevices reports previously sensed GPUs for the administrator's page.
func (service *Service) LostMediaDevices(ctx context.Context) ([]generatedassets.LostDevice, error) {
	reporter, ok := service.generatedAssets.(interface {
		LostDevices(context.Context) ([]generatedassets.LostDevice, error)
	})
	if !ok {
		return nil, nil
	}
	return reporter.LostDevices(ctx)
}

// fingerprintSoftwareGate returns the pool a fingerprint job also waits on
// when its pHash frames would decode in software, or nil when the GPU decodes
// them or the lane is not the fingerprint lane. Without a runner, frames are
// assumed to decode in software.
func (service *Service) fingerprintSoftwareGate(ctx context.Context, lane workerLane) chan struct{} {
	if lane != laneFingerprint {
		return nil
	}
	if service.generatedAssets != nil && service.generatedAssets.FingerprintHardwareReady(ctx) {
		return nil
	}
	return service.softwareFingerprintWorkers
}

// requestSoftwareRetry makes jobID's next claimed run in this process decode
// its pHash in software only (and, in the fingerprint lane, take a software
// fingerprint slot). The request lasts until a run claims the job, the job
// reaches a terminal state, or it is canceled.
func (service *Service) requestSoftwareRetry(jobID string) {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if service.softwareRetries == nil {
		service.softwareRetries = make(map[string]bool)
	}
	service.softwareRetries[jobID] = true
}

// softwareRetryRequested reports whether jobID's run must decode in
// software only.
func (service *Service) softwareRetryRequested(jobID string) bool {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	return service.softwareRetries[jobID]
}

// dropSoftwareRetryUnlessQueued handles a run that lost its claim: a
// request registered after the job was canceled, finished or replaced
// would otherwise never be consumed, so it is dropped unless the job is
// still queued for a later run.
func (service *Service) dropSoftwareRetryUnlessQueued(queued storage.Job) {
	if !service.softwareRetryRequested(queued.ID) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
	current, err := service.repository.GetJob(ctx, queued.LibraryID, queued.ID)
	cancel()
	if err == nil && current.Status == storage.JobQueued {
		return
	}
	service.forgetSoftwareRetry(queued.ID)
}

// forgetSoftwareRetry drops jobID's software retry request.
func (service *Service) forgetSoftwareRetry(jobID string) {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	delete(service.softwareRetries, jobID)
}

func (service *Service) SensedPlaybackEncoder(ctx context.Context) (generatedassets.Capability, bool, error) {
	if service.generatedAssets == nil {
		return generatedassets.Capability{}, false, nil
	}
	return service.generatedAssets.SensedPlaybackEncoder(ctx)
}

// SensedPlaybackEncoders is every sensed hardware playback encoder, one per
// visible GPU device, so playback can pass over a paused one.
func (service *Service) SensedPlaybackEncoders(ctx context.Context) ([]generatedassets.Capability, error) {
	if service.generatedAssets == nil {
		return nil, nil
	}
	if sensor, ok := service.generatedAssets.(interface {
		SensedPlaybackEncoders(context.Context) ([]generatedassets.Capability, error)
	}); ok {
		return sensor.SensedPlaybackEncoders(ctx)
	}
	encoder, found, err := service.generatedAssets.SensedPlaybackEncoder(ctx)
	if err != nil || !found {
		return nil, err
	}
	return []generatedassets.Capability{encoder}, nil
}

func (service *Service) RecordGeneratedAssetCapabilityResult(key string, succeeded bool) {
	if service.generatedAssets != nil {
		service.generatedAssets.RecordCapabilityResult(key, succeeded)
	}
}

// launchQueuedAfterStart starts the queued jobs the last run left. It takes minutes with a long queue on a cold
// disk, so requests are served meanwhile: it holds no lock, a job is claimed in the database before it runs, and
// a job somebody asks for starts at once. What it cannot start, the loop's next pass does.
func (service *Service) launchQueuedAfterStart(ctx context.Context) {
	started := time.Now()
	err := service.launchRunnable(ctx, nil)
	if ctx.Err() != nil {
		return
	}
	service.reportRecovery(err)
	if err != nil {
		return
	}
	slog.Info("queued jobs listed after the start", "duration_ms", time.Since(started).Milliseconds())
}

func (service *Service) recoveryLoop(ctx context.Context) {
	defer service.waiters.Done()
	ticker := time.NewTicker(service.safetyNetInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-service.fingerprintWake:
			runPipelineSignal(ctx, "pHash wake", service.scheduleWokenFingerprints)
		case <-service.laneRefill:
			runPipelineSignal(ctx, "lane refill", service.refillLanes)
		case <-ticker.C:
			err := service.recoverAndLaunch(ctx, true)
			if cancelledByShutdown(ctx, err) {
				return
			}
			service.reportRecovery(err)
		}
	}
}

// A lasting fault is logged once in recoveryRepeatInterval. One whose text changes from pass to pass, as with an
// ID in it, is logged at most once in recoveryLogInterval: passes run every few seconds.
const (
	recoveryLogInterval    = time.Minute
	recoveryRepeatInterval = 10 * time.Minute
)

// reportRecovery keeps the last pass's error for Close and logs it, and logs when a logged one is over.
func (service *Service) reportRecovery(err error) {
	service.mutex.Lock()
	service.recoveryErr = err
	logged, over := false, false
	if err != nil {
		pause := recoveryLogInterval
		if err.Error() == service.recoveryLogText {
			pause = recoveryRepeatInterval
		}
		if logged = time.Since(service.recoveryLogged) >= pause; logged {
			service.recoveryLogged, service.recoveryLogText = time.Now(), err.Error()
		}
	} else if over = service.recoveryLogText != ""; over {
		service.recoveryLogText = ""
	}
	service.mutex.Unlock()
	if logged {
		slog.Error("queued jobs could not be recovered; trying again", "error", err)
	}
	if over {
		slog.Info("queued jobs are recovered again")
	}
}

// cancelledByShutdown reports whether a recovery pass ended only because
// Close canceled the loop's context mid-flight. That is the shutdown, not a
// recovery failure, and Close must not report it as one. A cancellation while
// the loop's context is still live, or any other error during shutdown, is a
// real failure.
func cancelledByShutdown(ctx context.Context, err error) bool {
	return ctx.Err() != nil && errors.Is(err, context.Canceled)
}

func (service *Service) StartSynthetic(ctx context.Context, libraryID string, params StartSyntheticParams) (storage.Job, bool, error) {
	return service.admit(func() (storage.Job, bool, error) {
		return service.repository.CreateJob(ctx, storage.CreateJobParams{LibraryID: libraryID,
			Type: storage.JobTypeSyntheticMedia, IdempotencyKey: params.IdempotencyKey,
			ParentJobID: params.ParentJobID, MaxAttempts: defaultMaxRetries, ProgressTotal: 2, ProgressUnit: "steps"})
	})
}

func (service *Service) StartPathScan(ctx context.Context, libraryID string,
	params StartPathScanParams) (storage.Job, bool, error) {
	params.Path = strings.TrimSpace(params.Path)
	params.DeliveryID = strings.TrimSpace(params.DeliveryID)
	return service.admit(func() (storage.Job, bool, error) {
		if params.Path == "" || len(params.Path) > 4096 {
			return storage.Job{}, false, storage.ErrInvalidJob
		}
		if service.pathScans == nil {
			return storage.Job{}, false, errors.New("path scanning is unavailable")
		}
		identity, err := service.pathScans.ResolvePath(ctx, libraryID, params.Path)
		if err != nil {
			return storage.Job{}, false, err
		}
		idempotencyKey := params.DeliveryID
		if idempotencyKey == "" || len(idempotencyKey) > 96 {
			digest := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(params.EventType)) + "\x00" + identity.Path +
				"\x00" + fmt.Sprint(identity.Size) + "\x00" + fmt.Sprint(identity.ModifiedUnixNano)))
			idempotencyKey = hex.EncodeToString(digest[:])
		}
		request := pathScanRequest{Path: identity.Path, Interactive: params.Interactive}
		requestJSON, err := json.Marshal(request)
		if err != nil {
			return storage.Job{}, false, fmt.Errorf("encode path scan request: %w", err)
		}
		if existing, found, err := service.legacyPathScan(ctx, libraryID, idempotencyKey, request); err != nil || found {
			return existing, false, err
		}
		idempotencyKey = pathScanKeyPrefix + idempotencyKey
		return service.repository.CreateJob(ctx, storage.CreateJobParams{LibraryID: libraryID,
			Type: storage.JobTypePathScan, IdempotencyKey: idempotencyKey, MaxAttempts: defaultMaxRetries,
			ProgressTotal: 1, ProgressUnit: "path", RequestJSON: requestJSON})
	})
}

const (
	pathScanKeyPrefix = "path-scan:"
	// legacyPathScanKeyPrefix is the prefix older servers stored path scan keys under.
	legacyPathScanKeyPrefix = "whisparr:"
)

// legacyPathScan finds a path scan an older server queued for the same delivery.
func (service *Service) legacyPathScan(ctx context.Context, libraryID, key string,
	request pathScanRequest) (storage.Job, bool, error) {
	finder, ok := service.repository.(jobByKeyFinder)
	if !ok {
		return storage.Job{}, false, nil
	}
	job, err := finder.GetJobByIdempotencyKey(ctx, libraryID, storage.JobTypePathScan, legacyPathScanKeyPrefix+key)
	if errors.Is(err, storage.ErrJobNotFound) {
		return storage.Job{}, false, nil
	}
	if err != nil {
		return storage.Job{}, false, fmt.Errorf("find path scan job: %w", err)
	}
	var stored pathScanRequest
	if json.Unmarshal(job.RequestJSON, &stored) != nil || stored != request {
		return storage.Job{}, false, fmt.Errorf("%w: idempotency key belongs to a different request", storage.ErrJobConflict)
	}
	return job, true, nil
}

func (service *Service) StartAssistedApply(ctx context.Context, libraryID string,
	params StartAssistedApplyParams) (storage.Job, bool, error) {
	return service.admit(func() (storage.Job, bool, error) {
		requestJSON, err := json.Marshal(assistedApplyRequest{PreviewID: params.PreviewID, Actor: params.Actor})
		if err != nil {
			return storage.Job{}, false, fmt.Errorf("encode assisted apply request: %w", err)
		}
		return service.repository.CreateJob(ctx, storage.CreateJobParams{
			LibraryID: libraryID, Type: storage.JobTypeAssistedApply,
			IdempotencyKey: params.IdempotencyKey, ParentJobID: params.ParentJobID,
			MaxAttempts: defaultMaxRetries, ProgressTotal: 1, ProgressUnit: "preview",
			RequestJSON: requestJSON,
		})
	})
}

var _ metadataservice.ProviderRunQueue = (*Service)(nil)

// QueueProviderRun queues an interactive provider run for a Metadata
// Workflow, such as a forced studio refresh, and reports whether it is new.
func (service *Service) QueueProviderRun(ctx context.Context, libraryID string,
	run metadataservice.QueuedProviderRun) (bool, error) {
	_, created, err := service.StartMetadataProvider(ctx, libraryID, StartMetadataProviderParams{
		ProviderID: run.ProviderID, EntityID: run.EntityID, Actor: run.Actor, IdempotencyKey: run.IdempotencyKey})
	return created, err
}

func (service *Service) StartMetadataProvider(ctx context.Context, libraryID string,
	params StartMetadataProviderParams) (storage.Job, bool, error) {
	return service.admit(func() (storage.Job, bool, error) {
		options, err := metadataservice.ValidateRunRequest(metadataservice.RunRequest{SearchQuery: params.SearchQuery,
			ExternalID: params.ExternalID, PullGalleries: params.PullGalleries, Background: params.Background})
		if err != nil {
			return storage.Job{}, false, fmt.Errorf("%w: %w", storage.ErrInvalidJob, err)
		}
		if err := service.admitUnheldProvider(ctx, params.ProviderID); err != nil {
			return storage.Job{}, false, err
		}
		requestJSON, err := json.Marshal(metadataProviderRequest{ProviderID: params.ProviderID,
			EntityID: params.EntityID, Actor: params.Actor, SearchQuery: options.SearchQuery, ExternalID: options.ExternalID,
			Background: options.Background, PullGalleries: options.PullGalleries})
		if err != nil {
			return storage.Job{}, false, fmt.Errorf("encode metadata provider request: %w", err)
		}
		return service.repository.CreateJob(ctx, storage.CreateJobParams{
			LibraryID: libraryID, Type: storage.JobTypeMetadataProvider, IdempotencyKey: params.IdempotencyKey,
			MaxAttempts: defaultMaxRetries, ProgressTotal: 1, ProgressUnit: "entity", RequestJSON: requestJSON,
		})
	})
}

// admitUnheldProvider refuses a run for a held provider, which could only
// fail as rate_limited, with a ProviderHeldError naming the hold's end.
func (service *Service) admitUnheldProvider(ctx context.Context, providerID string) error {
	until, err := service.repository.MetadataProviderHold(ctx, providerID)
	if errors.Is(err, storage.ErrMetadataProviderNotFound) {
		// The run reports the missing provider as it always has.
		return nil
	}
	if err != nil {
		return fmt.Errorf("read metadata provider hold: %w", err)
	}
	if time.Now().Before(until) {
		return &metadataservice.ProviderHeldError{Until: until}
	}
	return nil
}

func (service *Service) StartExtensionTask(ctx context.Context, libraryID string,
	params StartExtensionTaskParams) (storage.Job, bool, error) {
	return service.admit(func() (storage.Job, bool, error) {
		if len(params.Payload) > 1<<20 || !json.Valid(params.Payload) ||
			strings.TrimSpace(params.ExtensionID) == "" || strings.TrimSpace(params.TaskName) == "" ||
			strings.TrimSpace(params.IdempotencyKey) == "" {
			return storage.Job{}, false, storage.ErrInvalidJob
		}
		traceContext, err := extensions.WithEventTrace(ctx, params.EventTrace)
		if err != nil {
			return storage.Job{}, false, err
		}
		requestJSON, err := json.Marshal(extensionTaskRequest{ExtensionID: params.ExtensionID, TaskName: params.TaskName,
			Payload: params.Payload, ActorSubject: params.ActorSubject, ActorRole: params.ActorRole, EventTrace: extensions.EventTrace(traceContext)})
		if err != nil {
			return storage.Job{}, false, err
		}
		return service.repository.CreateJob(ctx, storage.CreateJobParams{LibraryID: libraryID,
			Type: storage.JobTypeExtensionTask, OwnerExtensionID: params.ExtensionID,
			IdempotencyKey: extensionIdempotencyKey(params.ExtensionID, params.IdempotencyKey),
			ParentJobID:    params.ParentJobID, MaxAttempts: defaultMaxRetries,
			ProgressTotal: 1, ProgressUnit: "task", RequestJSON: requestJSON})
	})
}

func extensionIdempotencyKey(extensionID, key string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(extensionID) + "\x00" + strings.TrimSpace(key)))
	return hex.EncodeToString(digest[:])
}

func (service *Service) RetryExtensionTask(ctx context.Context, libraryID, jobID, idempotencyKey,
	actorSubject, actorRole string) (storage.Job, bool, error) {
	previous, err := service.repository.GetJob(ctx, libraryID, jobID)
	if err != nil {
		return storage.Job{}, false, err
	}
	if previous.Type != storage.JobTypeExtensionTask ||
		(previous.Status != storage.JobFailed && previous.Status != storage.JobCancelled) {
		return storage.Job{}, false, storage.ErrJobConflict
	}
	var request extensionTaskRequest
	if json.Unmarshal(previous.RequestJSON, &request) != nil || request.ExtensionID == "" || request.TaskName == "" ||
		len(request.Payload) == 0 || !json.Valid(request.Payload) {
		return storage.Job{}, false, storage.ErrInvalidJob
	}
	request.ExtensionID, _ = pluginid.Canonical(request.ExtensionID)
	return service.StartExtensionTask(ctx, libraryID, StartExtensionTaskParams{ExtensionID: request.ExtensionID,
		TaskName: request.TaskName, IdempotencyKey: idempotencyKey, ParentJobID: previous.ID,
		Payload: request.Payload, ActorSubject: actorSubject, ActorRole: actorRole, EventTrace: request.EventTrace})
}

func (service *Service) Cancel(ctx context.Context, libraryID, jobID string) (storage.Job, error) {
	job, err := service.repository.RequestJobCancellation(ctx, libraryID, jobID)
	if err != nil {
		return storage.Job{}, err
	}
	// A canceled queued discovery never reaches its runner's wake, but may
	// release the scene's frame-cover gate.
	service.wakeSceneCoverAfterDiscovery(ctx, job)
	service.mutex.Lock()
	cancel := service.active[jobID]
	delete(service.softwareRetries, jobID)
	service.mutex.Unlock()
	if cancel != nil {
		cancel()
	}
	return job, nil
}

func (service *Service) launch(job storage.Job) {
	service.mutex.Lock()
	if service.stopping {
		service.mutex.Unlock()
		return
	}
	if _, exists := service.active[job.ID]; exists {
		service.mutex.Unlock()
		return
	}
	service.startLocked(job)
	service.mutex.Unlock()
}

// startLocked starts a job's worker goroutine. The caller holds mutex and has
// checked that the service is not stopping and the job is not active.
func (service *Service) startLocked(job storage.Job) {
	ctx, cancel := context.WithCancel(context.Background())
	service.active[job.ID] = cancel
	// Registered with the job becoming active, so a scene open that raises
	// it can always wake its worker (see watchPromotionLocked).
	service.watchPromotionLocked(job)
	service.waiters.Add(1)
	go service.run(ctx, job)
}

func (service *Service) run(ctx context.Context, queued storage.Job) {
	var retryJob *storage.Job
	defer service.waiters.Done()
	defer func() {
		service.mutex.Lock()
		delete(service.active, queued.ID)
		delete(service.deferred, queued.ID)
		refill := service.releaseLaneLocked(queued.ID)
		service.mutex.Unlock()
		if refill {
			signal(service.laneRefill)
		}
		if retryJob != nil && !storage.JobRequestPreviewRefresh(string(retryJob.RequestJSON)) {
			service.launch(*retryJob)
		} else {
			// A lookup or asset job a scene open queued no longer counts for
			// its account.
			service.sceneOpens.finished(queued.ID)
		}
	}()
	// Runs first while unwinding, so the terminal failure is recorded before
	// the job leaves the active set and before shutdown stops waiting for it.
	defer func() {
		if panicValue := recover(); panicValue != nil {
			retryJob = nil
			slog.Error("job worker panicked", "job_id", queued.ID, "panic", panicValue, "stack", string(debug.Stack()))
			service.fail(queued.ID, "internal_panic", "The job could not be completed due to an internal error.")
		}
	}()
	plan := service.planRun(ctx, queued)
	workerPool := service.workerPool(plan.lane)
	// A scene open can raise a waiting background lookup to the interactive
	// lane: this worker then gives it up and it is launched again there.
	promoted := service.promotionSignal(queued.ID)
	defer service.unwatchPromotion(queued.ID)
	if isBackgroundAssetJob(queued, plan.lane) {
		// The preview generation policy holds a backlog preview
		// or sprite before it takes a worker; it stays queued for a later
		// pass or a viewer's mark.
		decision := service.admitPreviewGeneration(ctx, queued, plan.lane)
		if decision.hold {
			return
		}
		if decision.softwareOnly {
			ctx = generatedassets.WithSoftwareDecode(ctx)
		}
		mediaCtx, release, ok := service.admitHeavyBackground(ctx, queued, plan.lane)
		if !ok {
			if promoted != nil && ctx.Err() == nil && isClosed(promoted) {
				retryJob = service.promotedJob(queued)
			}
			return
		}
		defer release()
		ctx = generatedassets.WithBackgroundMedia(mediaCtx)
	}
	select {
	case workerPool <- struct{}{}:
		defer func() { <-workerPool }()
	case <-promoted:
		retryJob = service.promotedJob(queued)
		return
	case <-ctx.Done():
		return
	}
	gate := service.fingerprintSoftwareGate(ctx, plan.lane)
	if service.softwareRetryRequested(queued.ID) {
		// A GPU attempt of this job ended rather than run the software
		// executor in the same attempt: this run decodes in software only,
		// in every fingerprint lane, and in the fingerprint lane takes a
		// software slot even while the GPU is offered. The request is
		// consumed once the job is claimed, so a run that ends before that
		// leaves it for the next.
		ctx = generatedassets.WithSoftwareFingerprintRetry(ctx)
		if plan.lane == laneFingerprint {
			gate = service.softwareFingerprintWorkers
		}
	}
	if gate != nil {
		select {
		case gate <- struct{}{}:
			defer func() { <-gate }()
		case <-ctx.Done():
			return
		}
	} else if plan.lane == laneFingerprint {
		// Admitted to decode on the GPU without a software slot. The attempt
		// never decodes in software: if it would (hardware decoding paused,
		// its GPU pass stalled or failed), it ends and its retry comes back
		// through this admission into a software slot.
		ctx = generatedassets.WithHardwareFingerprintAdmission(ctx)
	}
	admitCtx, stopAdmit := context.WithCancel(ctx)
	if promoted != nil {
		go func() {
			select {
			case <-promoted:
				stopAdmit()
			case <-admitCtx.Done():
			}
		}()
	}
	release, ok := service.admitRun(admitCtx, plan, queued.ID)
	if ok && (plan.lane == laneFingerprint || plan.lane == lanePHashBackfill) &&
		isBackgroundAssetJob(queued, plan.lane) {
		if runner, hasBudget := service.generatedAssets.(interface {
			ReserveBackgroundFingerprint(context.Context, context.Context) (context.Context, func(), error)
		}); hasBudget {
			work, freeCPU, err := runner.ReserveBackgroundFingerprint(admitCtx, ctx)
			if err != nil {
				release()
				ok = false
			} else {
				defer freeCPU()
				ctx = work
			}
		}
	}
	stopAdmit()
	// Past admission the job runs here, raised or not.
	service.unwatchPromotion(queued.ID)
	if !ok {
		if promoted != nil && ctx.Err() == nil && isClosed(promoted) {
			retryJob = service.promotedJob(queued)
		}
		return
	}
	defer release()
	job, err := service.repository.ClaimJob(ctx, queued.ID, service.workerID, plan.lease)
	if errors.Is(err, storage.ErrPreviewRefreshDeferred) {
		// Higher priority work arrived while the refresh waited for admission.
		return
	}
	if errors.Is(err, storage.ErrSceneCoverAwaited) {
		// The frame-cover gate held it in the claim.
		return
	}
	if errors.Is(err, storage.ErrClaimDeferred) {
		// The gate could not be read, or the claim's write timed out: the
		// job stays queued and waits out its backoff, never a claim failure.
		service.deferClaim(queued.ID, plan.lane, err)
		return
	}
	if err != nil {
		if errors.Is(err, storage.ErrJobConflict) {
			service.dropSoftwareRetryUnlessQueued(queued)
		} else if !errors.Is(err, context.Canceled) {
			service.finish(queued.ID, storage.FinishJobParams{Status: storage.JobFailed,
				Error: storage.JobError{Code: "claim_failed", Message: "The job could not be claimed."}})
		}
		return
	}
	service.forgetSoftwareRetry(job.ID)
	service.forgetClaimBackoff(job.ID)
	retryJob = plan.run(service, ctx, job)
}

// claimDeferralLogInterval bounds how often deferred claims are logged.
const claimDeferralLogInterval = time.Minute

// deferredClaimBackoff is how long the scheduler holds a deferred claim
// whose error carries no later RetryAt of its own.
const deferredClaimBackoff = 5 * time.Second

// deferClaim keeps jobID, whose claim was deferred, from being launched
// again before its backoff passes, and wakes its lane then.
// The deferral is logged at most once a claimDeferralLogInterval,
// with how many were not.
func (service *Service) deferClaim(jobID string, lane workerLane, err error) {
	now := time.Now()
	retryAt := now.Add(deferredClaimBackoff)
	var deferred *storage.ClaimDeferredError
	if errors.As(err, &deferred) && deferred.RetryAt.After(now) {
		retryAt = deferred.RetryAt
	}
	service.mutex.Lock()
	if service.claimBackoff == nil {
		service.claimBackoff = make(map[string]time.Time)
	}
	for id, until := range service.claimBackoff {
		if !until.After(now) {
			delete(service.claimBackoff, id)
		}
	}
	service.claimBackoff[jobID] = retryAt
	logNow := err != nil && now.Sub(service.claimDeferralLog.last) >= claimDeferralLogInterval
	suppressed := service.claimDeferralLog.suppressed
	if logNow {
		service.claimDeferralLog.last, service.claimDeferralLog.suppressed = now, 0
	} else if err != nil {
		service.claimDeferralLog.suppressed++
	}
	stopping := service.stopping
	service.mutex.Unlock()
	if logNow {
		slog.Warn("job claim deferred", "job_id", jobID, "retry_at", retryAt.UTC().Format(time.RFC3339),
			"deferred_since_last_log", suppressed, "error", err)
	}
	if stopping {
		return
	}
	time.AfterFunc(time.Until(retryAt), func() {
		service.mutex.Lock()
		if service.stopping {
			service.mutex.Unlock()
			return
		}
		if service.laneBacklog == nil {
			service.laneBacklog = make(map[workerLane]bool)
		}
		service.laneBacklog[lane] = true
		service.mutex.Unlock()
		signal(service.laneRefill)
	})
}

// claimBackedOffLocked is true while jobID waits out a deferred claim's
// backoff. The caller holds mutex.
func (service *Service) claimBackedOffLocked(jobID string) bool {
	until, ok := service.claimBackoff[jobID]
	return ok && until.After(time.Now())
}

func (service *Service) forgetClaimBackoff(jobID string) {
	service.mutex.Lock()
	delete(service.claimBackoff, jobID)
	service.mutex.Unlock()
}

// admitRun waits for everything a job needs before it is claimed: a pHash
// backfill slot for the backfill lane, then resource admission and the
// processing permit for background work. Playback can start while a backfill
// job waits for admission, so once its permit is held the job checks the
// streaming limit again; over the limit it releases the permit and its slot
// and waits again, so it never waits while holding a permit. The returned
// release frees everything admitRun took.
func (service *Service) admitRun(ctx context.Context, plan runPlan, jobID string) (func(), bool) {
	for {
		var releases []func()
		releaseAll := func() {
			for index := len(releases) - 1; index >= 0; index-- {
				releases[index]()
			}
		}
		if plan.lane == lanePHashBackfill {
			release, ok := service.awaitPHashBackfillSlot(ctx, jobID)
			if !ok {
				return nil, false
			}
			releases = append(releases, release)
		}
		// Wait before claiming a lease. Deferred work remains durable and
		// does not consume attempts. Interactive lanes never wait (see
		// planRun); scene-open jobs wait for resources but not for the
		// background pause, and take no permit.
		if plan.admission != admitImmediately &&
			!service.awaitBackgroundAdmission(ctx, jobID, plan.admission == admitThroughDiskStall) {
			releaseAll()
			return nil, false
		}
		if plan.admission != admitImmediately && plan.admission != admitResourcesOnly {
			release, err := service.processingControl.Wait(ctx, plan.work, func(reason string) {
				service.mutex.Lock()
				defer service.mutex.Unlock()
				if service.deferred == nil {
					service.deferred = make(map[string]string)
				}
				if reason == "" {
					delete(service.deferred, jobID)
				} else {
					service.deferred[jobID] = reason
				}
			})
			if err != nil {
				releaseAll()
				return nil, false
			}
			releases = append(releases, release)
		}
		if plan.lane != lanePHashBackfill || service.phashBackfillWithinLimit() {
			return releaseAll, true
		}
		releaseAll()
	}
}

func (service *Service) runPathScan(ctx context.Context, job storage.Job) *storage.Job {
	var request pathScanRequest
	if json.Unmarshal(job.RequestJSON, &request) != nil || strings.TrimSpace(request.Path) == "" || service.pathScans == nil {
		service.fail(job.ID, "path_scan_unavailable", "The path scan worker is unavailable.")
		return nil
	}
	workContext, cancelWork := context.WithCancel(ctx)
	heartbeatContext, cancelHeartbeat := context.WithCancel(ctx)
	heartbeatResult := make(chan error, 1)
	go func() {
		heartbeatResult <- service.renewJobLease(heartbeatContext, cancelWork, job, generatedAssetHeartbeat, "scan")
	}()
	result, err := service.pathScans.RunPath(workContext, job.ID, job.LibraryID, request.Path)
	cancelHeartbeat()
	heartbeatErr := <-heartbeatResult
	cancelWork()
	if err != nil || (heartbeatErr != nil && !errors.Is(heartbeatErr, context.Canceled)) {
		if errors.Is(err, context.Canceled) || errors.Is(heartbeatErr, storage.ErrJobCancellation) {
			service.finishCancellationIfRequested(job)
			return nil
		}
		if job.Attempt < job.MaxAttempts {
			retryCtx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
			retry, retryErr := service.repository.RetryPathScanJob(retryCtx, job.ID, service.workerID,
				"path_scan_retry", "The requested path scan will be retried.")
			cancel()
			if retryErr == nil {
				return &retry
			}
		}
		service.fail(job.ID, "path_scan_failed", "The requested path could not be scanned.")
		return nil
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		service.fail(job.ID, "path_scan_result_failed", "The path scan result could not be recorded.")
		return nil
	}
	service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobSucceeded,
		Result: resultJSON, Detail: json.RawMessage(`{"step":"path-scan"}`)})
	return nil
}

type generatedAssetWorkerLane uint8

const (
	generatedAssetWorkerBackground generatedAssetWorkerLane = iota
	generatedAssetWorkerFingerprint
	generatedAssetWorkerInteractive
	generatedAssetWorkerInteractiveArtwork
	generatedAssetWorkerArtwork
	generatedAssetWorkerSprite
	generatedAssetWorkerPHashBackfill
	generatedAssetWorkerStereoPreview
	generatedAssetWorkerSeekVideo
	generatedAssetWorkerSceneOpen
	generatedAssetWorkerViewedPreview
)

func classifyGeneratedAssetWorker(job storage.Job, asset storage.GeneratedAsset) generatedAssetWorkerLane {
	var request struct {
		Interactive   bool `json:"interactive"`
		PHashBackfill bool `json:"phashBackfill"`
	}
	// A seek video is long background work in its own small lane behind
	// background admission, whoever asks for it: a regeneration (marked
	// interactive) waits for admission like the walk does.
	if asset.Type == string(storage.SeekAssetVideo) {
		return generatedAssetWorkerSeekVideo
	}
	decoded := json.Unmarshal(job.RequestJSON, &request) == nil
	if decoded && storage.JobRequestViewedPreview(string(job.RequestJSON)) {
		return generatedAssetWorkerViewedPreview
	}
	// A scene's playback asked for it: ahead of the backlog in
	// its own lane, behind resource admission.
	if decoded && request.Interactive && storage.JobRequestSceneOpen(string(job.RequestJSON)) {
		return generatedAssetWorkerSceneOpen
	}
	if asset.Type == "thumbnail" {
		var parameters struct {
			RecipeVersion string `json:"recipeVersion"`
		}
		if json.Unmarshal(asset.Parameters, &parameters) == nil {
			if strings.HasPrefix(parameters.RecipeVersion, "provider-") {
				if decoded && request.Interactive {
					return generatedAssetWorkerInteractiveArtwork
				}
				return generatedAssetWorkerArtwork
			}
			if parameters.RecipeVersion == "" {
				return generatedAssetWorkerInteractive
			}
		}
	}
	if decoded && request.Interactive {
		return generatedAssetWorkerInteractive
	}
	if storage.JobRequestPreviewRefresh(string(job.RequestJSON)) {
		return generatedAssetWorkerBackground
	}
	if decoded && request.PHashBackfill && asset.Type == string(storage.SeekAssetFingerprint) {
		return generatedAssetWorkerPHashBackfill
	}
	switch asset.Type {
	case string(storage.SeekAssetFingerprint):
		return generatedAssetWorkerFingerprint
	case string(storage.SeekAssetSprite):
		return generatedAssetWorkerSprite
	case string(storage.SeekAssetStereoPreview):
		return generatedAssetWorkerStereoPreview
	case string(storage.SeekAssetVideo):
		return generatedAssetWorkerSeekVideo
	}
	return generatedAssetWorkerBackground
}

func isInteractiveMetadataRequest(request metadataProviderRequest) bool {
	if request.Background {
		return false
	}
	return request.Interactive || strings.TrimSpace(request.SearchQuery) != "" || strings.TrimSpace(request.ExternalID) != "" ||
		(request.Actor != "" && !metadataservice.SystemActor(request.Actor))
}

func (service *Service) runExtensionTask(ctx context.Context, job storage.Job) *storage.Job {
	var request extensionTaskRequest
	if json.Unmarshal(job.RequestJSON, &request) != nil || request.ExtensionID == "" || request.TaskName == "" ||
		request.ActorRole == "" || len(request.Payload) == 0 || !json.Valid(request.Payload) || service.extensionTasks == nil {
		service.fail(job.ID, "extension_task_unavailable", "The extension task worker is unavailable.")
		return nil
	}
	// A job queued before its plugin moved to its current ID runs as the
	// moved plugin.
	request.ExtensionID, _ = pluginid.Canonical(request.ExtensionID)
	request.ActorSubject = pluginid.CanonicalSubject(request.ActorSubject)
	invocationContext, traceErr := extensions.WithEventTrace(ctx, request.EventTrace)
	if traceErr != nil {
		service.fail(job.ID, "extension_task_invalid_ancestry", "The extension task ancestry is invalid.")
		return nil
	}
	result, err := service.extensionTasks.RunExtensionTask(invocationContext, request.ExtensionID, request.TaskName,
		request.Payload, request.ActorSubject, request.ActorRole)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			service.finishCancellationIfRequested(job)
			return nil
		}
		if job.Attempt < job.MaxAttempts {
			retryCtx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
			retry, retryErr := service.repository.RetryExtensionTaskJob(retryCtx, job.ID, service.workerID,
				"extension_task_retry", "The extension task will be retried.")
			cancel()
			if retryErr == nil {
				return &retry
			}
		}
		service.fail(job.ID, "extension_task_failed", "The extension task failed safely.")
		return nil
	}
	if len(result) > 8<<10 || !json.Valid(result) {
		service.fail(job.ID, "extension_result_invalid", "The extension task result was not accepted.")
		return nil
	}
	service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobSucceeded,
		Result: result, Detail: json.RawMessage(`{"step":"extension-task"}`)})
	return nil
}

func (service *Service) runGeneratedAsset(ctx context.Context, job storage.Job) *storage.Job {
	var request struct {
		AssetID string `json:"assetId"`
	}
	if json.Unmarshal(job.RequestJSON, &request) != nil || request.AssetID == "" {
		service.fail(job.ID, "generated_asset_unavailable", "The generated asset worker is unavailable.")
		return nil
	}
	if service.generatedAssets == nil {
		service.failGeneratedAsset(job, request.AssetID, "generated_asset_unavailable",
			"The generated asset worker is unavailable.")
		return nil
	}
	assetLabel := "generated media asset"
	if asset, err := service.repository.GetGeneratedAsset(ctx, job.LibraryID, request.AssetID); err == nil && asset.Type != "" {
		assetLabel = strings.ReplaceAll(asset.Type, "_", " ")
	}
	if _, err := service.repository.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{
		Key: "asset", Label: "Generate " + assetLabel, Status: storage.JobRunning,
		Progress: storage.JobProgress{Total: 1}}); err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			service.cancelGeneratedAsset(job, request.AssetID)
			return nil
		}
		service.fail(job.ID, "subtask_failed", "The thumbnail subtask could not be recorded.")
		return nil
	}
	workContext, cancelWork := context.WithCancel(ctx)
	heartbeatContext, cancelHeartbeat := context.WithCancel(ctx)
	heartbeatResult := make(chan error, 1)
	go func() {
		heartbeatResult <- service.renewJobLease(heartbeatContext, cancelWork, job, generatedAssetHeartbeat, "generate")
	}()
	asset, err := service.generatedAssets.Run(workContext, request.AssetID, job.ID)
	cancelHeartbeat()
	heartbeatErr := <-heartbeatResult
	cancelWork()
	if heartbeatErr != nil {
		if errors.Is(heartbeatErr, storage.ErrJobCancellation) || errors.Is(heartbeatErr, context.Canceled) {
			service.cancelGeneratedAsset(job, request.AssetID)
			return nil
		}
		if errors.Is(heartbeatErr, storage.ErrJobLeaseLost) {
			return nil
		}
		service.failGeneratedAsset(job, request.AssetID, "job_lease_renewal_failed",
			"The generated media job lease could not be renewed.")
		return nil
	}
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, storage.ErrJobCancellation) {
			service.cancelGeneratedAsset(job, request.AssetID)
			return nil
		}
		var deferral *generatedassets.RunError
		if errors.As(err, &deferral) && deferral.Deferred {
			// Its claim's locks timed out: the job goes back to the queue with
			// its attempt, nothing recorded.
			if deferrer, ok := service.repository.(generatedAssetDeferrer); ok {
				deferCtx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
				deferErr := deferrer.DeferGeneratedAssetJob(deferCtx, job.ID, service.workerID)
				cancel()
				if deferErr == nil {
					if errors.Is(err, generatedassets.ErrBackgroundAdmission) {
						service.deferClaim(job.ID, service.planRun(ctx, job).lane, nil)
					}
					return nil
				}
			}
		}
		if generatedassets.IsRetryable(err) && job.Attempt < job.MaxAttempts {
			retryCtx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
			retry, retryErr := service.repository.RetryGeneratedAssetJob(retryCtx, job.ID, service.workerID,
				"generated_asset_retry", "The thumbnail will be retried.")
			cancel()
			if retryErr == nil {
				var failure *generatedassets.RunError
				if errors.As(err, &failure) && failure.SoftwareRetry {
					service.requestSoftwareRetry(retry.ID)
				}
				return &retry
			}
		}
		code := "generated_asset_failed"
		var failure *generatedassets.RunError
		if errors.As(err, &failure) && failure.Code != "" {
			code = failure.Code
		}
		service.failGeneratedAsset(job, request.AssetID, code, storage.GeneratedAssetFailureMessage(code))
		return nil
	}
	if _, err := service.repository.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{Key: "asset", Label: "Generate " + assetLabel,
		Status: storage.JobSucceeded, Progress: storage.JobProgress{Current: 1, Total: 1}}); err != nil {
		service.fail(job.ID, "subtask_failed", "The thumbnail subtask could not be completed.")
		return nil
	}
	result, _ := json.Marshal(map[string]any{"assetId": asset.ID, "status": asset.Status, "checksum": asset.Checksum})
	if asset.Type == string(storage.SeekAssetFingerprint) && asset.Status == string(storage.GeneratedAssetReady) {
		service.queueFingerprintMatches(job)
	}
	service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobSucceeded, Result: result})
	// A force request may have attached to this job while it was finishing.
	if asset.Type == string(storage.SeekAssetFingerprint) && asset.Status == string(storage.GeneratedAssetReady) {
		service.queueFingerprintMatches(job)
	}
	if asset.Type == string(storage.SeekAssetSprite) && asset.Status == string(storage.GeneratedAssetReady) {
		service.spriteReady(job, asset.ID)
	}
	return nil
}

// queueFingerprintMatches hands the scenes a finished fingerprint job was
// asked to match to the metadata module, which queues the stash-box runs.
// The job's request carries them as metadataRefreshSceneIds, as jobs queued
// by earlier servers already do.
func (service *Service) queueFingerprintMatches(job storage.Job) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	current, err := service.repository.GetJob(ctx, job.LibraryID, job.ID)
	if err != nil {
		return
	}
	if current.Status == storage.JobCancelling || current.Status == storage.JobCancelled || current.Status == storage.JobFailed {
		return
	}
	var request struct {
		SceneIDs []string `json:"metadataRefreshSceneIds"`
	}
	if json.Unmarshal(current.RequestJSON, &request) != nil || len(request.SceneIDs) == 0 {
		return
	}
	// A match is best effort, as it always has been: the fingerprint job
	// has succeeded either way, and a run that was not queued can be forced
	// again.
	_ = service.fingerprintMatches.Queue(ctx, metadataservice.FingerprintMatchRequest{
		LibraryID: job.LibraryID, FingerprintJobID: job.ID, SceneIDs: request.SceneIDs})
}

func (service *Service) renewJobLease(ctx context.Context, cancelWork context.CancelFunc,
	job storage.Job, interval time.Duration, step string) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			_, err := service.repository.UpdateJobProgress(ctx, job.ID, storage.UpdateJobProgressParams{
				WorkerID: service.workerID,
				Progress: job.Progress,
				Detail:   json.RawMessage(fmt.Sprintf(`{"step":%q,"heartbeat":true}`, step)),
			}, generatedAssetLeaseDuration)
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				cancelWork()
				return err
			}
		}
	}
}

func (service *Service) renewGeneratedAssetLease(ctx context.Context, cancelWork context.CancelFunc,
	job storage.Job, interval time.Duration) error {
	return service.renewJobLease(ctx, cancelWork, job, interval, "generate")
}

func (service *Service) cancelGeneratedAsset(job storage.Job, assetID string) {
	cancelCtx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
	err := service.repository.CancelGeneratedAsset(cancelCtx, assetID, job.ID)
	cancel()
	if err != nil && !errors.Is(err, storage.ErrGeneratedAssetInvalid) {
		service.fail(job.ID, "generated_asset_state_failed", "The thumbnail cancellation state could not be recorded.")
		return
	}
	service.mutex.Lock()
	stopping := service.stopping
	service.mutex.Unlock()
	if stopping && job.Attempt < job.MaxAttempts {
		// Shutdown is not an operator cancellation. Release this worker's lease
		// and retain the same durable asset/job for the next process. The storage
		// guard refuses a concurrently requested cancellation or changed owner.
		retryCtx, retryCancel := context.WithTimeout(context.Background(), terminalTimeout)
		_, retryErr := service.repository.RetryGeneratedAssetJob(retryCtx, job.ID, service.workerID,
			"worker_stopped", "Generation will resume after the server restarts.")
		retryCancel()
		if retryErr == nil {
			return
		}
	}
	service.finishCancellationIfRequested(job)
}

func (service *Service) failGeneratedAsset(job storage.Job, assetID, code, message string) {
	ctx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
	err := service.repository.FailGeneratedAsset(ctx, assetID, job.ID, code, message)
	cancel()
	// A failed presentation asset may be due a repair.
	service.WakePresentationAssets()
	if err != nil && !errors.Is(err, storage.ErrGeneratedAssetInvalid) {
		service.fail(job.ID, "generated_asset_state_failed", "The thumbnail failure state could not be recorded.")
		return
	}
	service.fail(job.ID, code, message)
}

func (service *Service) runSynthetic(ctx context.Context, job storage.Job) *storage.Job {
	for index, step := range []struct{ key, label string }{{"analyze", "Analyze synthetic media"}, {"finalize", "Finalize synthetic media"}} {
		if ctx.Err() != nil {
			service.finishCancellationIfRequested(job)
			return nil
		}
		if _, err := service.repository.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{
			Key: step.key, Label: step.label, Status: storage.JobRunning, Progress: storage.JobProgress{Total: 1}}); err != nil {
			service.fail(job.ID, "subtask_failed", "The synthetic media subtask could not be recorded.")
			return nil
		}
		if _, err := service.repository.UpdateJobProgress(ctx, job.ID, storage.UpdateJobProgressParams{
			WorkerID: service.workerID, Progress: storage.JobProgress{Current: int64(index + 1), Total: 2, Unit: "steps"},
			Detail: json.RawMessage(fmt.Sprintf(`{"step":%q}`, step.key))}, leaseDuration); err != nil {
			if errors.Is(err, storage.ErrJobCancellation) || errors.Is(err, context.Canceled) {
				service.finishCancellationIfRequested(job)
				return nil
			}
			service.fail(job.ID, "progress_failed", "The synthetic media progress could not be recorded.")
			return nil
		}
		if _, err := service.repository.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{
			Key: step.key, Label: step.label, Status: storage.JobSucceeded,
			Progress: storage.JobProgress{Current: 1, Total: 1}}); err != nil {
			service.fail(job.ID, "subtask_failed", "The synthetic media subtask could not be completed.")
			return nil
		}
	}
	service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobSucceeded,
		Result: json.RawMessage(`{"synthetic":true}`), Detail: json.RawMessage(`{"steps":2}`)})
	return nil
}

func (service *Service) runAssistedApply(ctx context.Context, job storage.Job) *storage.Job {
	var request assistedApplyRequest
	if err := json.Unmarshal(job.RequestJSON, &request); err != nil || request.PreviewID == "" ||
		request.Actor == "" {
		service.fail(job.ID, "invalid_job_request", "The assisted apply request is not valid.")
		return nil
	}
	if _, err := service.repository.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{
		Key: "apply", Label: "Apply reviewed metadata proposals", Status: storage.JobRunning,
		Progress: storage.JobProgress{Total: 1}}); err != nil {
		service.fail(job.ID, "subtask_failed", "The assisted apply subtask could not be recorded.")
		return nil
	}
	result, err := service.repository.ApplyAssistedPreview(ctx, job.ID, request.PreviewID, request.Actor)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, storage.ErrJobCancellation) {
			service.finishCancellationIfRequested(job)
			return nil
		}
		service.fail(job.ID, "assisted_apply_failed", "The reviewed metadata proposals could not be applied.")
		return nil
	}
	if _, err := service.repository.UpdateJobProgress(ctx, job.ID, storage.UpdateJobProgressParams{
		WorkerID: service.workerID, Progress: storage.JobProgress{Current: 1, Total: 1, Unit: "preview"},
		Detail: json.RawMessage(`{"step":"apply"}`)}, leaseDuration); err != nil {
		if errors.Is(err, storage.ErrJobCancellation) || errors.Is(err, context.Canceled) {
			service.finishCancellationIfRequested(job)
			return nil
		}
		service.fail(job.ID, "progress_failed", "The assisted apply progress could not be recorded.")
		return nil
	}
	if _, err := service.repository.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{
		Key: "apply", Label: "Apply reviewed metadata proposals", Status: storage.JobSucceeded,
		Progress: storage.JobProgress{Current: 1, Total: 1}}); err != nil {
		service.fail(job.ID, "subtask_failed", "The assisted apply subtask could not be completed.")
		return nil
	}
	resultJSON, err := json.Marshal(map[string]any{
		"previewId": result.PreviewID, "evidenceDigest": result.EvidenceDigest,
		"appliedClaims": result.AppliedClaims, "appliedRelationships": result.AppliedRelationships,
		"updatedTitles": result.UpdatedTitles, "skippedConflicts": result.SkippedConflicts,
		"physicalChanges": result.PhysicalChanges, "outboundSubmissions": result.OutboundSubmissions,
	})
	if err != nil {
		service.fail(job.ID, "result_failed", "The assisted apply result could not be recorded.")
		return nil
	}
	service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID,
		Status: storage.JobSucceeded, Result: resultJSON,
		Detail: json.RawMessage(`{"step":"apply"}`)})
	return nil
}

func (service *Service) runMetadataProvider(ctx context.Context, job storage.Job) *storage.Job {
	// However the job ends, early too (no worker, a skipped lookup), a scene
	// discovery's end may release the scene's frame-cover gate: the walk
	// looks at the scene's blobs on its next pass (2).
	defer service.wakeSceneCoverAfterDiscovery(ctx, job)
	var request metadataProviderRequest
	if err := json.Unmarshal(job.RequestJSON, &request); err != nil || request.ProviderID == "" ||
		request.EntityID == "" || request.Actor == "" || service.metadataProvider == nil {
		service.fail(job.ID, "metadata_provider_unavailable", "The metadata provider worker is unavailable.")
		return nil
	}
	if request.SceneMatchTransferID != "" {
		reader, ok := service.repository.(interface {
			SceneMatchTransferRefreshActive(context.Context, string, string, string) (bool, error)
		})
		if !ok {
			service.fail(job.ID, "transfer_refresh_check_failed", "The scene match transfer refresh could not be checked.")
			return nil
		}
		active, err := reader.SceneMatchTransferRefreshActive(ctx, request.ProviderID, request.EntityID, request.SceneMatchTransferID)
		if err != nil {
			service.fail(job.ID, "transfer_refresh_check_failed", "The scene match transfer refresh could not be checked.")
			return nil
		}
		if !active {
			service.finishUndoneTransferRefresh(job)
			return nil
		}
		ctx = storage.WithSceneMatchTransferRefresh(ctx, request.SceneMatchTransferID)
	}
	if skip, skipped := service.skipServerLookup(ctx, request); skipped {
		service.finishSkippedServerLookup(ctx, job, request, skip)
		return nil
	}
	if _, err := service.repository.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{
		Key: "refresh", Label: "Refresh provider metadata", Status: storage.JobRunning,
		Progress: storage.JobProgress{Total: 1}}); err != nil {
		service.fail(job.ID, "subtask_failed", "The metadata refresh subtask could not be recorded.")
		return nil
	}
	workContext, cancelWork := context.WithCancel(ctx)
	heartbeatContext, cancelHeartbeat := context.WithCancel(ctx)
	heartbeatResult := make(chan error, 1)
	go func() {
		heartbeatResult <- service.renewJobLease(heartbeatContext, cancelWork, job, generatedAssetHeartbeat, "refresh")
	}()
	result, err := service.metadataProvider.RunWithIDOptions(workContext, request.ProviderID, request.EntityID,
		request.Actor, job.ID, metadataservice.RunOptions{SearchQuery: request.SearchQuery, ExternalID: request.ExternalID,
			PullGalleries: request.PullGalleries, Background: request.Background})
	cancelHeartbeat()
	heartbeatErr := <-heartbeatResult
	cancelWork()
	if heartbeatErr != nil {
		if errors.Is(heartbeatErr, storage.ErrJobCancellation) || errors.Is(heartbeatErr, context.Canceled) {
			service.finishCancellationIfRequested(job)
			return nil
		}
		if errors.Is(heartbeatErr, storage.ErrJobLeaseLost) {
			return nil
		}
		service.fail(job.ID, "job_lease_renewal_failed", "The metadata provider job lease could not be renewed.")
		return nil
	}
	if err != nil {
		if request.SceneMatchTransferID != "" && errors.Is(err, storage.ErrMetadataMatchStale) {
			service.finishUndoneTransferRefresh(job)
			return nil
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, storage.ErrJobCancellation) {
			service.finishCancellationIfRequested(job)
			return nil
		}
		// A re-pull is known by its recorded run as well as by its request:
		// the run row is durable, while a request
		// written before the flag existed has none.
		request.CoverRepull = service.coverRepullRun(ctx, job, request)
		classification := metadataservice.ClassifyRunFailure(err,
			metadataservice.ParseRefreshPurpose(request.Purpose, request.Actor), time.Now())
		if outcome := classification.Outcome; outcome != "" {
			if _, progressErr := service.repository.UpdateJobProgress(ctx, job.ID, storage.UpdateJobProgressParams{
				WorkerID: service.workerID, Progress: storage.JobProgress{Current: 1, Total: 1, Unit: "entity"},
				Detail: json.RawMessage(`{"step":"refresh","outcome":"` + outcome + `"}`)}, leaseDuration); progressErr != nil {
				service.fail(job.ID, "progress_failed", "The metadata provider outcome could not be recorded.")
				return nil
			}
			if _, subtaskErr := service.repository.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{
				Key: "refresh", Label: "Refresh provider metadata", Status: storage.JobSucceeded,
				Progress: storage.JobProgress{Current: 1, Total: 1}}); subtaskErr != nil {
				service.fail(job.ID, "subtask_failed", "The metadata provider outcome could not be completed.")
				return nil
			}
			resultJSON, marshalErr := json.Marshal(map[string]any{"providerId": request.ProviderID,
				"entityId": request.EntityID, "outcome": outcome, "completedAt": time.Now().UTC(),
				"diagnostic": metadataservice.RunDiagnostic{Code: classification.Code, Retryable: false}})
			if marshalErr != nil {
				service.fail(job.ID, "result_failed", "The metadata provider outcome could not be recorded.")
				return nil
			}
			service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobSucceeded,
				Result: resultJSON, Detail: json.RawMessage(`{"step":"refresh","outcome":"` + outcome + `"}`)})
			return nil
		}
		if !classification.Hold.IsZero() {
			// Every throttled run holds the provider, on demand or scheduled.
			holdCtx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
			service.holdThrottledProvider(holdCtx, request.ProviderID, classification.Hold,
				!metadataservice.RetryAt(err).IsZero())
			cancel()
		}
		if classification.Retryable && job.Attempt < job.MaxAttempts {
			retryCtx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
			retry, retryErr := service.repository.RetryMetadataProviderJob(retryCtx, job.ID, service.workerID,
				"metadata_provider_retry", "The metadata provider refresh will be retried.")
			cancel()
			if retryErr == nil {
				return &retry
			}
		}
		holdsCover := request.CoverRepull ||
			metadataservice.ParseRefreshPurpose(request.Purpose, request.Actor) == metadataservice.RefreshDiscovery
		if deferral := classification.Deferral; deferral != nil {
			target := storage.MetadataProviderRefreshTarget{ProviderID: request.ProviderID, EntityID: request.EntityID,
				LibraryID: job.LibraryID, Purpose: deferral.TargetPurpose, DueAt: deferral.DueAt,
				SceneMatchTransferID: request.SceneMatchTransferID}
			if holdsCover {
				// The throttled target and the run's intent go back with the
				// job's end, in one write, so the scene stays held;
				// the job ends only once they are written.
				hold := sceneCoverHold(job, request, deferral.DueAt)
				hold.Deferral = &target
				service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobFailed,
					Error: storage.JobError{Code: classification.Code, Message: deferral.Message}, SceneCoverHold: &hold,
					RetryScheduled: true})
				return nil
			}
			deferCtx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
			deferErr := service.repository.DeferMetadataProviderRefresh(deferCtx, target)
			cancel()
			if deferErr == nil {
				// The deferred target runs again when the hold ends, so the
				// processing summary counts this job as waiting to retry.
				// A run with no deferral, on demand, or whose
				// deferral could not be written, stays a failure.
				service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobFailed,
					Error: storage.JobError{Code: classification.Code, Message: deferral.Message}, RetryScheduled: true})
				return nil
			}
		}
		if errors.Is(err, metadataservice.ErrPluginUnavailable) && holdsCover {
			// The plugin is not ready: the run tried nothing, so a scene it
			// held stays held until the plugin is back or the provider is off.
			service.failHolding(job.ID, classification.Code, classification.Message,
				sceneCoverHold(job, request, time.Now().UTC().Add(discoveryPluginRetry)))
			return nil
		}
		service.fail(job.ID, classification.Code, classification.Message)
		return nil
	}
	if _, err := service.repository.UpdateJobProgress(ctx, job.ID, storage.UpdateJobProgressParams{
		WorkerID: service.workerID, Progress: storage.JobProgress{Current: 1, Total: 1, Unit: "entity"},
		Detail: json.RawMessage(`{"step":"refresh"}`)}, leaseDuration); err != nil {
		if errors.Is(err, storage.ErrJobCancellation) || errors.Is(err, context.Canceled) {
			service.finishCancellationIfRequested(job)
			return nil
		}
		service.fail(job.ID, "progress_failed", "The metadata provider progress could not be recorded.")
		return nil
	}
	if _, err := service.repository.UpsertJobSubtask(ctx, job.ID, storage.UpsertJobSubtaskParams{
		Key: "refresh", Label: "Refresh provider metadata", Status: storage.JobSucceeded,
		Progress: storage.JobProgress{Current: 1, Total: 1}}); err != nil {
		service.fail(job.ID, "subtask_failed", "The metadata refresh subtask could not be completed.")
		return nil
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		service.fail(job.ID, "result_failed", "The metadata provider result could not be recorded.")
		return nil
	}
	service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobSucceeded,
		Result: resultJSON, Detail: json.RawMessage(`{"step":"refresh"}`)})
	return nil
}

func (service *Service) finishCancellationIfRequested(job storage.Job) {
	ctx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
	current, err := service.repository.GetJob(ctx, job.LibraryID, job.ID)
	cancel()
	if err == nil && current.Status == storage.JobCancelling {
		service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobCancelled})
	}
}

func (service *Service) finishUndoneTransferRefresh(job storage.Job) {
	service.finish(job.ID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobCancelled,
		Detail: json.RawMessage(`{"reason":"scene_match_transfer_undone"}`)})
}

func (service *Service) fail(jobID, code, message string) {
	service.finish(jobID, storage.FinishJobParams{WorkerID: service.workerID, Status: storage.JobFailed,
		Error: storage.JobError{Code: code, Message: message}})
}

func (service *Service) finish(jobID string, params storage.FinishJobParams) {
	service.forgetSoftwareRetry(jobID)
	var finishErr error
	for attempt := 0; attempt < 3; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), terminalTimeout)
		_, finishErr = service.repository.FinishJob(ctx, jobID, params)
		cancel()
		// Recovery has taken responsibility when this worker loses its lease.
		// Retaining its terminal callback for shutdown would retry obsolete
		// intent, potentially after the same service claims a later attempt.
		if finishErr == nil || errors.Is(finishErr, storage.ErrJobLeaseLost) {
			service.mutex.Lock()
			delete(service.terminalFailures, jobID)
			service.mutex.Unlock()
			return
		}
	}
	service.mutex.Lock()
	service.terminalFailures[jobID] = terminalFailure{params: params, err: finishErr}
	service.mutex.Unlock()
}

func (service *Service) Close() error {
	service.admission.Lock()
	service.closed = true
	if service.recoveryCancel != nil {
		service.recoveryCancel()
	}
	service.admission.Unlock()
	service.mutex.Lock()
	service.stopping = true
	for _, cancel := range service.active {
		cancel()
	}
	service.mutex.Unlock()
	service.waiters.Wait()
	service.mutex.Lock()
	failures := make(map[string]terminalFailure, len(service.terminalFailures))
	for jobID, failure := range service.terminalFailures {
		failures[jobID] = failure
	}
	service.mutex.Unlock()
	result := make([]error, 0, len(failures)+1)
	service.mutex.Lock()
	recoveryErr := service.recoveryErr
	service.mutex.Unlock()
	if recoveryErr != nil {
		result = append(result, fmt.Errorf("recover durable jobs: %w", recoveryErr))
	}
	for jobID, failure := range failures {
		service.finish(jobID, failure.params)
		service.mutex.Lock()
		remaining, exists := service.terminalFailures[jobID]
		service.mutex.Unlock()
		if exists {
			result = append(result, fmt.Errorf("persist terminal job %s: %w", jobID, remaining.err))
		}
	}
	return errors.Join(result...)
}

func randomWorkerID() (string, error) {
	buffer := make([]byte, 12)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("create job worker identifier: %w", err)
	}
	return "velvet-" + hex.EncodeToString(buffer), nil
}

// SetProcessingController shares admission with scanner file boundaries. Configure before recovery.
func (service *Service) SetProcessingController(control *processing.Controller) {
	service.processingControl = control
}
