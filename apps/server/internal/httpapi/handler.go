package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/Velvet-Project/velvet-server/internal/accountscope"
	"github.com/Velvet-Project/velvet-server/internal/adminauth"
	"github.com/Velvet-Project/velvet-server/internal/assetstore"
	"github.com/Velvet-Project/velvet-server/internal/assisted"
	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	dedupeservice "github.com/Velvet-Project/velvet-server/internal/dedupe"
	"github.com/Velvet-Project/velvet-server/internal/devicecredential"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/filelifecycle"
	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/localmetadata"
	"github.com/Velvet-Project/velvet-server/internal/mediaruntime"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/offlineauthorization"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/pluginretirement"
	"github.com/Velvet-Project/velvet-server/internal/problemreports"
	"github.com/Velvet-Project/velvet-server/internal/recommendations"
	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/stashimport"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/subtitles"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

const apiVersion = "v1"

type Handler struct {
	mediaLANIPv4, mediaInstance string
	slowRequests                slowRequestDiagnostic
	// previewBacklog keeps the processing monitor's last counted preview
	// generation backlog.
	previewBacklog       previewBacklogCache
	recommendations      *recommendations.Service
	offlineAuthorization *offlineauthorization.Signer
	offlineGrants        OfflineGrantStore
	deviceDownloads      DeviceDownloadStore
	// offlineGrantIssueLimiter and offlineGrantRevokeLimiter bound grant churn per principal.
	offlineGrantIssueLimiter  *principalRateLimiter
	offlineGrantRevokeLimiter *principalRateLimiter
	subtitles                 *subtitles.Service
	releases                  *releases.Service
	localMetadata             *localmetadata.Service
	buildInfo                 buildinfo.Info
	pluginCatalog             PluginCatalog
	pluginSetup               PluginSetup
	startedAt                 time.Time
	ready                     atomic.Bool
	readinessChecks           []ReadinessCheck
	libraries                 LibraryStore
	librarySources            LibrarySourceStore
	libraryScans              LibraryScanService
	mediaInspection           MediaInspectionCapabilities
	mediaRuntime              func() mediaruntime.Identity
	inspectionNotifier        func()
	librarySourceRemoved      func(string)
	canonicalScenes           CanonicalSceneStore
	catalog                   *catalogread.Reader
	homeRails                 HomeRailsStore
	favoriteReads             singleflight.Group
	watchedReads              singleflight.Group
	accountScope              AccountScopeStore
	timedActions              TimedActionStore
	catalogDiscovery          CatalogDiscoveryStore
	searchLimits              searchTimeLimits
	serverIdentity            ServerIdentityStore
	playbackPlanner           PlaybackPlanner
	playbackSessions          PlaybackSessionStore
	metadataInterest          MetadataInterestStore
	scrubberPriority          ScrubberPriorityStore
	scrubberPriorityLimiter   *principalRateLimiter
	externalPlayback          externalPlaybackState
	timedActionLinks          timedActionLinkState
	playbackCancellation      PlaybackCanceller
	streaming                 *playback.StreamingMonitor
	hardwareStall             HardwareStallReporter
	gpuQuarantineStore        GPUQuarantineStore
	catalogEntities           CatalogEntityStore
	entityDirectory           catalogEntityDirectoryCache
	imageGalleries            ImageGalleryStore
	artwork                   ArtworkStore
	stashImports              StashImportService
	fileLifecycle             *filelifecycle.Service
	generatedAssetRoot        string
	managedAssets             *assetstore.Store
	metadataStore             MetadataStore
	matchReview               MatchReviewService
	matchEvidence             MatchEvidenceService
	studioRefreshes           StudioRefreshService
	libraryRefreshes          LibraryRefreshService
	metadataSetup             MetadataSetupService
	dedupeStore               DedupeStore
	dedupeDiscovery           DedupeDiscoveryService
	jobs                      JobService
	jobRecords                JobRecordStore
	assisted                  AssistedService
	audit                     AuditStore
	anonymousDenials          *anonymousAuditSampler
	extensionProposals        ExtensionProposalStore
	identityResolver          IdentityResolver

	administrator              *adminauth.Service
	administratorLoginLimiter  *principalRateLimiter
	administratorGlobalLimiter *principalRateLimiter

	deviceCredentials       *devicecredential.Service
	deviceCredentialLimiter *principalRateLimiter
	devicePairing           devicePairingState
	logoutTokens            OIDCLogoutTokenVerifier
	authentication          AuthenticationCapabilities
	componentHealthChecks   ComponentHealthChecks
	extensions              ExtensionStore
	extensionExportRoot     string
	deployment              DeploymentInfo
	clientPolicies          ClientPolicyStore
	sourceBrowseRoots       []string
	performance             performanceState
	// problemReports serves opt-in problem reports.
	problemReports problemReportState
	// protocolHost serves protocol plugins' prefixes (protocol_host.go).
	protocolHost protocolHostState
	// internal is Core's own routing for in-process calls made as a
	// protocol request's principal (protocol_resources.go).
	internalOnce sync.Once
	internal     http.Handler

	// personalizationPIN is the configured PIN digest and its attempt budgets.
	personalizationPIN personalizationPINState
}

type ReadinessCheck func(context.Context) error

type ExtensionStore interface {
	Install(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error)
	Upgrade(context.Context, extensions.Origin, extensions.Manifest, []byte, string) (extensions.Installation, error)
	// Approve grants reviewed permissions, migrates, and enables a staged plugin.
	Approve(context.Context, string, string, []extensions.Permission) (extensions.Installation, error)
	Export(context.Context, string, io.Writer) error
	AbortInvocation(context.Context, string, extensions.AbortInvocationRequest) (extensions.InvocationAbortReceipt, error)
	ResolveEventQueueGap(context.Context, string, string, bool) (extensions.Installation, error)
	InspectInvocationRecovery(context.Context, extensions.Installation) *extensions.InvocationRecovery
	Disable(context.Context, string) (extensions.Installation, error)
	Enable(context.Context, string) (extensions.Installation, error)
	Uninstall(context.Context, string, bool) error
	List(context.Context) ([]extensions.Installation, error)
	InvokeCapability(context.Context, string, string, string, extensions.Invocation) (extensions.Response, error)
}

type ExtensionProposalStore interface {
	ListExtensionRelationshipProposals(context.Context, string, string, string, int) ([]storage.ExtensionRelationshipProposal, error)
	ReviewExtensionRelationshipProposal(context.Context, string, string, string, string) (storage.ExtensionRelationshipProposal, error)
	ListProviderPortraitCandidates(context.Context, string, int) ([]storage.ProviderPortraitCandidate, error)
	ValidateProviderPortraitEvidence(context.Context, string, string, string, string) (bool, error)
}

type ComponentHealthProbe struct {
	Configured bool
	Disabled   bool
	Check      ReadinessCheck
}

type ComponentHealthChecks struct {
	Database         ComponentHealthProbe
	Catalog          ComponentHealthProbe
	Scanner          ComponentHealthProbe
	MediaRuntime     ComponentHealthProbe
	Accelerators     ComponentHealthProbe
	StashAdapter     ComponentHealthProbe
	OutboundMetadata ComponentHealthProbe
}

type LibrarySourceStore interface {
	CreateLibrarySource(context.Context, storage.CreateLibrarySourceParams) (storage.LibrarySource, error)
	ListLibrarySources(context.Context) ([]storage.LibrarySource, error)
	ListLibrarySourcesByLibrary(context.Context, string) ([]storage.LibrarySource, error)
	GetLibrarySource(context.Context, string) (storage.LibrarySource, error)
	UpdateLibrarySource(context.Context, string, storage.CreateLibrarySourceParams) (storage.LibrarySource, error)
	DeleteLibrarySource(context.Context, string) error
}

type LibraryStore interface {
	CreateLibrary(context.Context, storage.CreateLibraryParams) (storage.Library, error)
	ListLibraries(context.Context) ([]storage.Library, error)
	ListLibrariesPage(context.Context, storage.ListLibrariesPageParams) (storage.LibraryPage, error)
	GetLibrary(context.Context, string) (storage.Library, error)
	UpdateLibrary(context.Context, string, storage.CreateLibraryParams) (storage.Library, error)
	DeleteLibrary(context.Context, string, storage.DeleteLibraryOptions) (storage.LibraryContents, error)
}

// HomeRailsStore forwards per-person operations to the user-data provider
// through the userdata operation catalog (behind the legacy handoff gate).
// HTTP asks it, never plugin manifests, what the provider can serve.
type HomeRailsStore interface {
	Available(context.Context) error
	Capabilities(context.Context) userdata.Capabilities
	Invoke(context.Context, string, string, userdata.Request) (userdata.Result, error)
}

// AccountScopeStore answers, in bulk, which library each scene or catalog
// entity a person-scoped answer names belongs to. Account Scope filters by it.
type AccountScopeStore = accountscope.Lookups

type CanonicalSceneStore interface {
	GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error)
	CatalogVisibility(context.Context, string) (storage.CatalogVisibility, error)
	ListScenesPage(context.Context, storage.ListScenesPageParams) (storage.ScenePage, error)
	ResolveExternalAlias(context.Context, string, string) (string, error)
	ResolveExternalAliasInLibrary(context.Context, string, string, string) (string, error)
	UpdateScene(context.Context, string, storage.UpdateSceneParams) (storage.CanonicalSceneGraph, error)
}

type TimedActionStore interface {
	ListRenditionTimedActions(context.Context, string, string) ([]storage.TimedActionTrack, error)
	ListTimedActionCandidates(context.Context, string) ([]storage.TimedActionCandidate, error)
	SetTimedActionBinding(context.Context, string, string, storage.SetTimedActionBindingParams) (storage.TimedActionTrack, error)
	DeleteTimedActionBinding(context.Context, string, string, string, *string) error
}

type CatalogDiscoveryStore interface {
	SearchCatalog(context.Context, storage.SearchCatalogParams) (storage.DiscoveryPage, error)
	DiscoveryCards(ctx context.Context, startExtras func() (context.Context, context.CancelFunc), libraryID string,
		results []storage.DiscoveryResult) (cards []storage.DiscoveryCard, complete bool, err error)
	GetCatalogStatistics(context.Context, string) (storage.CatalogStatistics, error)
	ContentCategoryDiagnostics(context.Context, string) (storage.ContentCategoryDiagnostics, error)
}

type PlaybackPlanner interface {
	Resolve(context.Context, string, playback.Request) (playback.Plan, error)
}

type PlaybackSessionStore interface {
	GetPlaybackSession(context.Context, string, string, bool) (storage.PlaybackSession, error)
	GetPlaybackResource(context.Context, string, string, string, bool) (storage.PlaybackResource, error)
	ListPlaybackResources(context.Context, string, string, bool) ([]storage.PlaybackResource, error)
	RevokePlaybackSession(context.Context, string, string, bool) error
	RecordPlaybackActivity(context.Context, string, string, bool, storage.PlaybackActivityInput) (storage.PlaybackActivity, error)
	GetPlaybackActivity(context.Context, string, string, bool) (storage.PlaybackActivity, error)
	ResolveRenditionOriginal(context.Context, string, string) (storage.OriginalMediaLocation, error)
}

type CatalogEntityStore interface {
	ResolveCatalogEntityAlias(context.Context, string, string, string) (string, error)
	CreateCatalogEntity(context.Context, storage.CreateCatalogEntityParams) (storage.CatalogEntity, error)
	BulkCreateCatalogEntities(context.Context, []storage.CreateCatalogEntityParams) ([]storage.CatalogEntity, error)
	GetCatalogEntityGraph(context.Context, string) (storage.CatalogEntityGraph, error)
	CatalogEntityAliasDetails(context.Context, string) (storage.ProviderAliasDetails, error)
	ResolveMergedCatalogEntity(context.Context, string, string) (string, error)
	ListCatalogEntitiesPage(context.Context, storage.ListCatalogEntitiesPageParams) (storage.CatalogEntityPage, error)
	ListCatalogEntityDirectory(context.Context, string, storage.CatalogEntityKind) ([]storage.CatalogEntity, error)
	ListCatalogEntityDirectoryPage(context.Context, string, storage.CatalogEntityKind, storage.EntityDirectoryFilters) (storage.CatalogEntityDirectoryPage, error)
	ListCatalogEntityDirectoryLetters(context.Context, string, storage.CatalogEntityKind, storage.EntityDirectoryFilters) ([]storage.DirectoryLetterStart, error)
	ListCatalogEntityDirectoryOrder(context.Context, string, storage.CatalogEntityKind, storage.EntityDirectoryFilters) (storage.DirectoryOrder, error)
	CatalogEntityDirectoryRows(context.Context, string, []string, map[string]int64) ([]storage.CatalogEntity, error)
	FollowedCatalogEntityIDs(context.Context, []string) ([]string, error)
	DirectoryChoicePending(context.Context, string, storage.CatalogEntityKind, storage.EntityDirectoryFilters) (bool, error)
	CatalogChangeGeneration(context.Context) (int64, error)
	UpdateCatalogEntity(context.Context, string, storage.UpdateCatalogEntityParams) (storage.CatalogEntity, error)
	BulkUpdateCatalogEntities(context.Context, []storage.CatalogEntityUpdate) ([]storage.CatalogEntity, error)
	DeleteCatalogEntity(context.Context, string) error
	BulkDeleteCatalogEntities(context.Context, []string) error
	CatalogEntityIDsBelongToLibrary(context.Context, string, []string) (bool, error)
	MergeCatalogEntities(context.Context, string, string, string) (storage.CatalogEntityGraph, error)
	CheckCatalogEntityMerge(context.Context, string, string, string) (storage.CatalogEntityGraph, error)
	ListCatalogEntityMerges(context.Context, string) ([]storage.CatalogEntityMerge, error)
	UnmergeCatalogEntity(context.Context, string) (storage.CatalogEntityGraph, error)
	ListPerformerSplits(context.Context, string) ([]storage.PerformerSplitEvent, error)
	ListPerformerIdentityProposals(context.Context, storage.PerformerProposalParams) (storage.PerformerProposalPage, error)
	CountPerformerIdentityProposals(context.Context, string) (int64, error)
	DecidePerformerIdentityProposalAsShown(context.Context, string, string, string, string, *storage.PerformerProposalShown) error
	MarkPerformerStaysCardSeen(context.Context, string, string, string, string) error
	UnsplitCatalogEntity(context.Context, string, string) (storage.CatalogEntityGraph, error)
	SetSceneCatalogEntities(context.Context, string, storage.CatalogEntityKind, []string) error
	ListSceneCatalogEntities(context.Context, string, storage.CatalogEntityKind) ([]storage.CatalogEntity, error)
	ListSceneLinkSources(context.Context, string, storage.CatalogEntityKind) (map[string]storage.SceneLinkSource, error)
	ReplaceGroupScenes(context.Context, string, []string) error
	CreateSceneMarker(context.Context, storage.CreateSceneMarkerParams) (storage.SceneMarker, error)
	BulkCreateSceneMarkers(context.Context, []storage.CreateSceneMarkerParams) ([]storage.SceneMarker, error)
	GetSceneMarker(context.Context, string) (storage.SceneMarker, error)
	ListSceneMarkersPage(context.Context, storage.ListSceneMarkersPageParams) (storage.SceneMarkerPage, error)
	UpdateSceneMarker(context.Context, string, storage.UpdateSceneMarkerParams) (storage.SceneMarker, error)
	BulkUpdateSceneMarkers(context.Context, []storage.SceneMarkerUpdate) ([]storage.SceneMarker, error)
	DeleteSceneMarker(context.Context, string) error
	BulkDeleteSceneMarkers(context.Context, []string) error
	SceneMarkerIDsBelongToScene(context.Context, string, []string) (bool, error)
}

type ImageGalleryStore interface {
	CreateCatalogImage(context.Context, storage.CreateCatalogImageParams) (storage.CatalogImage, error)
	ListAllowedCatalogImages(context.Context, string, time.Time, string, int, storage.ContentBlocks) (storage.CatalogImagePage, error)
	GetAllowedCatalogImage(context.Context, string, string, storage.ContentBlocks) (storage.CatalogImage, error)
	UpdateCatalogImage(context.Context, string, string, storage.UpdateCatalogImageParams) (storage.CatalogImage, error)
	BulkUpdateCatalogImages(context.Context, string, []storage.CatalogImageUpdate) error
	DeleteCatalogImage(context.Context, string, string, bool) error
	CreateCatalogGallery(context.Context, storage.CreateCatalogGalleryParams) (storage.CatalogGallery, error)
	ListAllowedCatalogGalleries(context.Context, string, time.Time, string, int, string, storage.ContentBlocks) (storage.CatalogGalleryPage, error)
	GetAllowedCatalogGallery(context.Context, string, string, storage.ContentBlocks) (storage.CatalogGallery, error)
	UpdateCatalogGallery(context.Context, string, string, storage.UpdateCatalogGalleryParams) (storage.CatalogGallery, error)
	BulkUpdateCatalogGalleries(context.Context, string, []storage.CatalogGalleryUpdate) error
	DeleteCatalogGallery(context.Context, string, string) error
	ResolveImageOriginal(context.Context, string, string) (storage.OriginalImageLocation, error)
	ResolveGeneratedAssetContent(context.Context, string, string) (storage.GeneratedAssetContent, error)
	LoadBackupStillSource(context.Context, string, string) (storage.BackupStillSource, error)
	RecordBackupStill(context.Context, string, string, string, string, int64) error
	ExportImageGalleryCatalog(context.Context, string) (storage.ImageGallerySnapshot, error)
	ImportImageGalleryCatalog(context.Context, string, storage.ImageGallerySnapshot) error
	ExportPortableCatalog(context.Context, string) (storage.PortableCatalogSnapshot, error)
	ImportPortableCatalog(context.Context, string, storage.PortableCatalogSnapshot, storage.PortableCatalogImportOptions) (storage.PortableCatalogImportResult, error)
}

// ArtworkStore reads, selects, resets, and imports catalog artwork bindings.
type ArtworkStore interface {
	ImportManualArtwork(context.Context, string, string, string, string, int64, time.Time) (string, error)
	GetArtwork(context.Context, string, storage.ArtworkTargetKind, string, string) (storage.CatalogArtwork, error)
	SelectArtwork(context.Context, string, storage.ArtworkTargetKind, string, string, string, string) (storage.CatalogArtwork, error)
	ResetArtwork(context.Context, string, storage.ArtworkTargetKind, string, string) error
}

type MetadataStore interface {
	CreateMetadataProvider(context.Context, storage.CreateMetadataProviderParams) (storage.MetadataProvider, error)
	GetMetadataProvider(context.Context, string) (storage.MetadataProvider, error)
	ListMetadataProviders(context.Context, string) ([]storage.MetadataProvider, error)
	UpdateMetadataProviderPolicy(context.Context, string, storage.UpdateMetadataProviderPolicyParams, string) (storage.MetadataProvider, error)
	SetMetadataProviderHostApprovals(context.Context, string, []string, string) (storage.MetadataProvider, error)
	ClearMetadataProviderHold(context.Context, string, string) (storage.MetadataProvider, error)
	// QueueMetadataProviderDiscovery queues a provider's search of its
	// library's existing scenes and reports whether one was queued.
	QueueMetadataProviderDiscovery(context.Context, string, string) (bool, error)
	ListMetadataProviderEvents(context.Context, string, int, ...string) ([]storage.MetadataProviderEvent, error)
	ListMetadataClaims(context.Context, string, string) ([]storage.MetadataClaim, error)
	ResolveMetadataField(context.Context, string, string) (storage.MetadataResolution, error)
	SetMetadataOverride(context.Context, storage.SetMetadataOverrideParams) (storage.MetadataOverride, storage.MetadataResolution, error)
	ClearMetadataOverride(context.Context, string, string, string) (*storage.MetadataResolution, error)
	ListMetadataOverrideHistory(context.Context, string, string) ([]storage.MetadataOverride, error)
	ListProviderMarkers(context.Context, string, string, string, int) ([]storage.ProviderMarkerItem, error)
	ReviewProviderMarkers(context.Context, storage.ReviewProviderMarkersParams) ([]storage.ProviderMarkerItem, error)
	// ListEntityMissingFingerprintTargets lists the scenes of a studio or a
	// performer that still need a fingerprint, by state; forcing them queues
	// pHash work, not provider runs.
	ListEntityMissingFingerprintTargets(context.Context, string, string, storage.CatalogEntityKind) (storage.StudioFingerprintTargets, error)
}

// MatchReviewService is how an operator leaves Match Review: the candidates
// in their public shape, the candidate images Core proxies, and decisions.
type MatchReviewService interface {
	Candidates(context.Context, metadataservice.CandidateQuery) ([]metadataservice.ReviewCandidate, error)
	CandidateImage(context.Context, string, string) (metadataservice.MatchCandidateImage, error)
	Decide(context.Context, metadataservice.ReviewDecision) (metadataservice.ReviewCandidate, error)
}

var _ MatchReviewService = (*metadataservice.MatchReview)(nil)

// MatchEvidenceService shows a scene's match evidence: what a stash-box run
// would send for it.
type MatchEvidenceService interface {
	Scene(context.Context, string, string) (metadataservice.SceneMatchEvidence, error)
}

var _ MatchEvidenceService = (*metadataservice.MatchEvidence)(nil)

// StudioRefreshService forces a metadata refresh of a studio and its scenes.
type StudioRefreshService interface {
	Force(context.Context, metadataservice.StudioRefreshRequest) (metadataservice.StudioRefreshResult, error)
}

var _ StudioRefreshService = (*metadataservice.StudioRefreshes)(nil)

// LibraryRefreshService queues a metadata refresh of a whole library.
type LibraryRefreshService interface {
	Queue(context.Context, metadataservice.LibraryRefreshRequest) (metadataservice.LibraryRefreshResult, error)
}

var _ LibraryRefreshService = (*metadataservice.LibraryRefreshes)(nil)

type MetadataSetupService interface {
	TestCredential(context.Context, metadataservice.ProviderSetupRequest) error
	Create(context.Context, string, metadataservice.ProviderSetupRequest, string) (storage.MetadataProvider, error)
	RevealCredential(context.Context, storage.MetadataProvider) (string, error)
	// PluginStatus reports a plugin-backed provider's plugin readiness, or nil
	// for a built-in provider.
	PluginStatus(context.Context, storage.MetadataProvider) (*extensions.MetadataProviderPlugin, error)
}

var _ MetadataSetupService = (*metadataservice.ProviderSetupService)(nil)

type StashImportService interface {
	Plan(context.Context, stashimport.Request) (stashimport.Plan, error)
	Import(context.Context, stashimport.Request) (storage.PortableCatalogImportResult, error)
	TestConnection(context.Context, stashimport.ConnectionRequest) (stashimport.ConnectionResult, error)
	PlanConnection(context.Context, stashimport.ConnectionPlanRequest) (stashimport.Plan, error)
	ImportConnection(context.Context, stashimport.ConnectionApplyRequest) (storage.PortableCatalogImportResult, error)
}

type DedupeStore interface {
	GetDedupeCandidate(context.Context, string) (storage.DedupeCandidate, error)
	ListDedupeCandidatesPage(context.Context, storage.ListDedupeCandidatesParams) (storage.DedupeCandidatePage, error)
	ReviewDedupeCandidate(context.Context, string, storage.ReviewDedupeCandidateParams) (storage.DedupeCandidate, storage.DedupeDecisionEvent, error)
	ListDedupeDecisionEvents(context.Context, string, int) ([]storage.DedupeDecisionEvent, error)
}

type DedupeDiscoveryService interface {
	Discover(context.Context, string, string) (dedupeservice.DiscoveryResult, error)
	DiscoverFilms(context.Context, string, string) (dedupeservice.DiscoveryResult, error)
}

type JobService interface {
	StartSynthetic(context.Context, string, jobservice.StartSyntheticParams) (storage.Job, bool, error)
	StartPathScan(context.Context, string, jobservice.StartPathScanParams) (storage.Job, bool, error)
	StartThumbnail(context.Context, string, jobservice.StartThumbnailParams) (storage.GeneratedAsset, storage.Job, bool, error)
	StartClip(context.Context, string, jobservice.StartClipParams) (storage.GeneratedAsset, storage.Job, bool, error)
	StartSeekAsset(context.Context, string, jobservice.StartSeekAssetParams) (storage.GeneratedAsset, storage.Job, bool, error)
	StartTranscodedRendition(context.Context, string, jobservice.StartTranscodedRenditionParams) (storage.GeneratedAsset, storage.Job, bool, error)
	RegenerateThumbnail(context.Context, string, string, string) (storage.GeneratedAsset, storage.Job, bool, error)
	RecoverMissingContent(context.Context, string, string, string) (bool, error)
	RegenerateSceneFingerprint(context.Context, string, string, string, string) (storage.GeneratedAsset, storage.Job, bool, error)
	GetGeneratedAsset(context.Context, string, string) (storage.GeneratedAsset, []storage.GeneratedAssetAttempt, error)
	GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error)
	StartArtwork(context.Context, string, jobservice.StartArtworkParams) (storage.CatalogArtwork, storage.GeneratedAsset, storage.Job, bool, error)
	StartUploadedArtwork(context.Context, string, jobservice.StartUploadedArtworkParams) (storage.CatalogArtwork, storage.GeneratedAsset, storage.Job, bool, error)
	StartAssistedApply(context.Context, string, jobservice.StartAssistedApplyParams) (storage.Job, bool, error)
	StartMetadataProvider(context.Context, string, jobservice.StartMetadataProviderParams) (storage.Job, bool, error)
	RetryExtensionTask(context.Context, string, string, string, string, string) (storage.Job, bool, error)
	Cancel(context.Context, string, string) (storage.Job, error)
	// ResourceReadings and DeferralReason observe this worker's live admission state.
	ResourceReadings() []string
	DeferralReason(string) string
}

// JobRecordStore reads durable job records, their events, and the generated
// assets jobs produce.
type JobRecordStore interface {
	GetJob(context.Context, string, string) (storage.Job, error)
	ListJobs(context.Context, storage.ListJobsParams) ([]storage.Job, error)
	ListJobEvents(context.Context, string, string, int64, int) ([]storage.JobEvent, error)
	ListGeneratedAssets(context.Context, string, storage.GeneratedAssetStatus, int) ([]storage.GeneratedAsset, error)
}

type AssistedService interface {
	PreviewFilename(context.Context, string, assisted.FilenamePreviewParams) (assisted.Preview, error)
	PreviewAutoTag(context.Context, string, assisted.AutoTagPreviewParams) (assisted.Preview, error)
	GetPreview(context.Context, string, string) (assisted.Preview, error)
}

type AuditStore interface {
	RecordAuthorizationAuditEvent(context.Context, storage.RecordAuthorizationAuditEventParams) (storage.AuthorizationAuditEvent, error)
	ListAuthorizationAuditEvents(context.Context, int) ([]storage.AuthorizationAuditEvent, error)
}

type LibraryScanService interface {
	ListProvisionalTitles(context.Context, string, storage.ProvisionalTitleQuery) ([]storage.ProvisionalTitle, error)
	ProvisionalPlayback(context.Context, string, string, bool) (storage.ProvisionalTitle, error)
	Start(context.Context, string) (storage.ScanJob, bool, error)
	StartSource(context.Context, string, string) (storage.ScanJob, bool, error)
	Get(context.Context, string, string) (storage.ScanJob, error)
	List(context.Context, string) ([]storage.ScanJob, error)
	Cancel(context.Context, string, string) (storage.ScanJob, error)
	ListFilesPage(context.Context, string, time.Time, string, int) (storage.FileLocationPage, error)
}

type requestIDContextKey struct{}

// errorCodeContextKey holds the request's *string API error code, so the
// recent-error ring records the code an error answer carried.
type errorCodeContextKey struct{}

// recordAPIErrorCode notes code as the request's API error code.
func recordAPIErrorCode(request *http.Request, code string) {
	if holder, ok := request.Context().Value(errorCodeContextKey{}).(*string); ok && *holder == "" {
		*holder = code
	}
}

type MediaInspectionCapabilities struct {
	Configured                   bool   `json:"configured"`
	Available                    bool   `json:"available"`
	Provider                     string `json:"provider"`
	MaxConcurrency               int    `json:"maxConcurrency"`
	TimeoutSeconds               int64  `json:"timeoutSeconds"`
	HardwareAccelerationRequired bool   `json:"hardwareAccelerationRequired"`
}

type AuthenticationCapabilities struct {
	OIDCIssuer string
	// OIDCClients are the issuer/client pairs the token verifier accepts, primary first.
	OIDCClients           []OIDCProviderConfig
	OIDCConfigured        bool
	DeviceTokenConfigured bool
	DevelopmentAuth       bool
}

// oidcClientCapability tells a native app which issuer its own client ID signs in with.
type oidcClientCapability struct {
	ClientID string `json:"clientId"`
	Issuer   string `json:"issuer"`
}

type DeploymentInfo struct {
	Mode       string `json:"mode"`
	InstanceID string `json:"instanceId,omitempty"`
	CorpusID   string `json:"corpusId,omitempty"`
}

func (handler *Handler) Routes() http.Handler {
	return handler.withRequestContext(handler.newRouting())
}

func (handler *Handler) SetReady(ready bool) {
	handler.ready.Store(ready)
}

func (handler *Handler) unknownOperation(response http.ResponseWriter, request *http.Request) {
	writeAPIError(response, request, http.StatusNotFound, "unknown_operation", "The requested operation does not exist.")
}

func (handler *Handler) health(response http.ResponseWriter, request *http.Request) {
	// Public, non-authorizing identifier for this process. Never publish the LAN address here.
	if handler.mediaLANIPv4 != "" && request.Header.Get("Velvet-LAN-Probe") == "1" {
		response.Header().Set("Cache-Control", "no-store")
		response.Header().Set("Velvet-LAN-Instance", handler.mediaInstance)
	}
	writeJSON(response, http.StatusOK, map[string]string{"status": "ok"})
}

func (handler *Handler) readiness(response http.ResponseWriter, request *http.Request) {
	if !handler.ready.Load() {
		writeJSON(response, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
		return
	}
	for _, check := range handler.readinessChecks {
		if err := check(request.Context()); err != nil {
			writeJSON(response, http.StatusServiceUnavailable, map[string]string{"status": "not_ready"})
			return
		}
	}
	writeJSON(response, http.StatusOK, map[string]string{"status": "ready"})
}

type componentHealthResponse struct {
	Status     string                     `json:"status"`
	Components []componentHealthComponent `json:"components"`
}

type componentHealthComponent struct {
	Name     string `json:"name"`
	Status   string `json:"status"`
	Required bool   `json:"required"`
}

func (handler *Handler) componentHealth(response http.ResponseWriter, request *http.Request) {
	databaseStatus := healthProbeStatus(request.Context(), handler.componentHealthChecks.Database)
	catalogStatus := healthProbeStatus(request.Context(), handler.componentHealthChecks.Catalog)
	scannerStatus := healthProbeStatus(request.Context(), handler.componentHealthChecks.Scanner)
	mediaStatus := healthProbeStatus(request.Context(), handler.componentHealthChecks.MediaRuntime)
	// The media runtime is optional: without FFprobe the server still serves its
	// catalog and playback, so it stays ready and the component reports
	// unavailable.
	status := "ready"
	if !handler.ready.Load() || databaseStatus != "ready" || catalogStatus != "ready" {
		status = "not_ready"
	}
	writeJSON(response, http.StatusOK, componentHealthResponse{Status: status,
		Components: []componentHealthComponent{
			{Name: "liveness", Status: "ready", Required: true},
			{Name: "database", Status: databaseStatus, Required: true},
			{Name: "catalog", Status: catalogStatus, Required: true},
			{Name: "scanner", Status: scannerStatus, Required: false},
			{Name: "media_runtime", Status: mediaStatus, Required: false},
			{Name: "accelerators", Status: healthProbeStatus(request.Context(), handler.componentHealthChecks.Accelerators), Required: false},
			{Name: "stash_adapter", Status: healthProbeStatus(request.Context(), handler.componentHealthChecks.StashAdapter), Required: false},
			{Name: "outbound_metadata", Status: healthProbeStatus(request.Context(), handler.componentHealthChecks.OutboundMetadata), Required: false},
		}})
}

func healthProbeStatus(ctx context.Context, probe ComponentHealthProbe) string {
	if probe.Disabled {
		return "disabled"
	}
	if !probe.Configured {
		return "not_configured"
	}
	if probe.Check != nil {
		if err := probe.Check(ctx); err != nil {
			return "unavailable"
		}
	}
	return "ready"
}

func (handler *Handler) authenticationCapabilities() map[string]any {
	capabilities := map[string]any{
		"methods":                  []string{"oidc_bearer", "device_token"},
		"roles":                    []string{string(RoleUser), string(RoleAdmin)},
		"catalogReadScope":         "catalog:read",
		"catalogWriteScope":        "catalog:write",
		"catalogReadAuthorization": true,
		"commandAuthorization":     true,
		"oidcConfigured":           handler.authentication.OIDCConfigured,
		"deviceTokenConfigured":    handler.authentication.DeviceTokenConfigured,
		"administratorConfigured":  handler.administrator != nil,
		"developmentAuth":          handler.authentication.DevelopmentAuth,
	}
	if handler.administrator != nil {
		capabilities["methods"] = []string{"oidc_bearer", "device_token", "administrator"}
	}
	if handler.authentication.OIDCConfigured && handler.authentication.OIDCIssuer != "" {
		capabilities["oidcIssuer"] = handler.authentication.OIDCIssuer
		if len(handler.authentication.OIDCClients) > 0 {
			clients := make([]oidcClientCapability, 0, len(handler.authentication.OIDCClients))
			for _, client := range handler.authentication.OIDCClients {
				clients = append(clients, oidcClientCapability{ClientID: client.ClientID, Issuer: client.Issuer})
			}
			capabilities["oidcClients"] = clients
		}
	}
	return capabilities
}

func (handler *Handler) systemInfo(response http.ResponseWriter, request *http.Request) {
	uptime := time.Since(handler.startedAt).Truncate(time.Second)
	info := map[string]any{
		"name":       "Velvet Server",
		"apiVersion": apiVersion,
		"api": map[string]any{
			"currentVersion":    apiVersion,
			"supportedVersions": []string{apiVersion},
			"versionHeader":     "Velvet-API-Version",
		},
		"authentication": handler.authenticationCapabilities(),
		"userData":       handler.publicUserDataCapabilities(request.Context()),
		"pagination": map[string]any{
			"style": "cursor", "operations": []string{"listLibraries", "listCanonicalScenes", "listCatalogEntities",
				"listSceneMarkers", "listOperationalJobs", "listCatalogImages", "listCatalogGalleries", "listLibraryFiles", "searchCatalog"},
			"nextCursorNullable": true,
			"defaultPageSize":    50, "maximumPageSize": 200,
		},
		"extensions": map[string]any{
			"contractVersion": apiVersion, "configured": handler.extensions != nil,
			"installedByDefault": false, "execution": "out_of_process", "storage": "namespaced_filesystem",
		},
		"deployment":             handler.deployment,
		"legacyPluginRetirement": pluginretirement.Report(),
		"version":                handler.buildInfo.Version,
		"commit":                 handler.buildInfo.Commit,
		"builtAt":                handler.buildInfo.BuiltAt,
		"uptimeSeconds":          int64(uptime / time.Second),
		"mediaInspection":        handler.mediaInspection,
		"mediaRuntime":           buildinfo.MediaRuntime(),
	}
	// Additive: the product name stays in "name" for older clients.
	if serverName := handler.signedInServerName(response, request); serverName != "" {
		info["serverName"] = serverName
	}
	writeJSON(response, http.StatusOK, info)
}

// withRequestContext applies request correlation, version negotiation, central
// authorization, client policy, and audit from the matched table route.
func (handler *Handler) withRequestContext(routing routing) http.Handler {
	return http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requestID := request.Header.Get("X-Request-ID")
		if !validRequestID(requestID) {
			requestID = newRequestID()
		}
		// Core's own id for this request, whatever the caller sent: the one
		// problem reports name, since a client chooses
		// X-Request-ID and could make it carry anything.
		diagnosticID := newRequestID()
		startedAt := time.Now()
		trackedResponse := &responseStatusWriter{ResponseWriter: response, status: http.StatusOK}
		response = trackedResponse

		response.Header().Set("X-Content-Type-Options", "nosniff")
		response.Header().Set("X-Frame-Options", "DENY")
		response.Header().Set("Referrer-Policy", "no-referrer")
		response.Header().Set("X-Request-ID", requestID)
		response.Header().Set("Velvet-Diagnostic-ID", diagnosticID)
		if isDeviceCredentialPath(request.URL.Path) {
			// Credential answers, refusals included, are never cached.
			response.Header().Set("Cache-Control", "no-store")
		}
		var errorCode string
		requestContext := context.WithValue(request.Context(), requestIDContextKey{}, requestID)
		requestContext = context.WithValue(requestContext, errorCodeContextKey{}, &errorCode)
		request = request.WithContext(requestContext)
		entry, pattern := routing.match(request)
		request, finishSlowRequest := handler.trackSlowAPIRequest(request, entry, startedAt)
		defer finishSlowRequest()
		var principal Principal
		defer func() {
			slog.Info("HTTP request", "request_id", requestID, "diagnostic_id", diagnosticID, "method", request.Method,
				"route", pattern, "status", trackedResponse.status,
				"duration_ms", time.Since(startedAt).Milliseconds())
			// Error answers to an identified caller are kept briefly for
			// problem reports: Core's diagnostic id, route pattern, status and
			// code.
			if trackedResponse.status >= http.StatusBadRequest && trackedResponse.status != statusClientClosedRequest && principal.Subject != "" {
				handler.problemReports.errors.Record(problemreports.ServerError{RequestID: diagnosticID,
					Route: pattern, Status: trackedResponse.status, Code: errorCode, At: time.Now().UTC(),
					OwnerDigest: PrincipalIdentityDigest(principal)})
			}
		}()
		if entry.negotiated {
			response.Header().Set("Velvet-API-Version", apiVersion)
			requestedVersion := strings.TrimSpace(request.Header.Get("Velvet-API-Version"))
			if requestedVersion != "" && requestedVersion != apiVersion {
				writeAPIError(response, request, http.StatusUpgradeRequired, "unsupported_api_version",
					"The requested API version is not supported.")
				return
			}
		}
		command, protected := entry.access.command()
		auditCommand := false
		if protected {
			var err error
			principal, err = handler.authorizePrincipal(request, command)
			if err != nil {
				if !errors.Is(err, ErrUnauthenticated) {
					handler.recordAuthorizationAudit(request, principal, pattern, "denied")
				} else if allowed, suppressed := handler.anonymousDenials.allow(request.RemoteAddr, time.Now()); allowed {
					if suppressed > 0 {
						slog.Warn("suppressed anonymous authorization denials", "count", suppressed, "route", pattern)
					}
					handler.recordAuthorizationAudit(request, principal, pattern, "denied")
				}
				writeAuthorizationError(response, request, err)
				return
			}
			request = request.WithContext(context.WithValue(request.Context(), principalContextKey{}, principal))
			if denied, code := handler.clientPolicyDenied(request, principal, entry.access.policyCapability()); denied {
				// A failed lookup is not a decision. Fail closed and let the
				// normal GET error path distinguish disconnects from outages.
				if code == "client_policy_unavailable" {
					writeAPIError(response, request, http.StatusServiceUnavailable, code, "The effective client policy is unavailable.")
					return
				}
				handler.recordAuthorizationAudit(request, principal, pattern, "policy_denied")
				writeAPIError(response, request, http.StatusForbidden, code,
					"The effective server policy does not allow this operation.")
				return
			}
			auditCommand = command != CommandReadCatalog && request.URL.Path != "/api/v1/audit/events"
			if auditCommand {
				if !handler.recordAuthorizationAudit(request, principal, pattern, "attempted") {
					writeAPIError(response, request, http.StatusServiceUnavailable, "audit_unavailable",
						"The command could not be recorded safely.")
					return
				}
			}
		}
		routing.mux.ServeHTTP(response, request)
		if auditCommand {
			outcome := "succeeded"
			if trackedResponse.status >= http.StatusBadRequest {
				outcome = "failed"
			}
			handler.recordAuthorizationAudit(request, principal, pattern, outcome)
		}
	})
}

type responseStatusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (writer *responseStatusWriter) Unwrap() http.ResponseWriter {
	return writer.ResponseWriter
}

func (writer *responseStatusWriter) WriteHeader(status int) {
	if writer.wroteHeader {
		return
	}
	writer.status = status
	writer.wroteHeader = true
	writer.ResponseWriter.WriteHeader(status)
}

func (writer *responseStatusWriter) Write(value []byte) (int, error) {
	if !writer.wroteHeader {
		writer.WriteHeader(http.StatusOK)
	}
	return writer.ResponseWriter.Write(value)
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json; charset=utf-8")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}

func newRequestID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err == nil {
		return hex.EncodeToString(bytes[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

func validRequestID(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	for _, character := range value {
		if !((character >= 'a' && character <= 'z') || (character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') || strings.ContainsRune("._:-", character)) {
			return false
		}
	}
	return true
}
