package httpapi

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/adminauth"
	"github.com/Velvet-Project/velvet-server/internal/assetstore"
	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/devicecredential"
	"github.com/Velvet-Project/velvet-server/internal/filelifecycle"
	"github.com/Velvet-Project/velvet-server/internal/gatewaypeer"
	"github.com/Velvet-Project/velvet-server/internal/localmetadata"
	"github.com/Velvet-Project/velvet-server/internal/mediaruntime"
	"github.com/Velvet-Project/velvet-server/internal/offlineauthorization"
	"github.com/Velvet-Project/velvet-server/internal/personalizationpin"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/problemreports"
	"github.com/Velvet-Project/velvet-server/internal/recommendations"
	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/subtitles"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// Dependencies is everything the handler serves from. New validates the bundle
// once at startup, so request handlers never test for a missing port.
//
// Every interface or pointer field outside "Optional features" is required.
// Optional features may be left nil; the feature then answers through one
// stable "unavailable" path instead of failing at request time.
type Dependencies struct {
	MediaLANIPv4 string
	BuildInfo    buildinfo.Info
	Readiness    []ReadinessCheck
	Deployment   DeploymentInfo

	Identity       IdentityResolver
	Authentication AuthenticationCapabilities
	Audit          AuditStore
	ClientPolicies ClientPolicyStore

	Libraries LibraryStore
	// AccountScope looks up the libraries of scenes and entities that
	// person-scoped answers name, so Core can filter them to the libraries
	// the caller can list (Libraries).
	AccountScope       AccountScopeStore
	LibrarySources     LibrarySourceStore
	LibraryScans       LibraryScanService
	SourceBrowseRoots  []string
	MediaInspection    MediaInspectionCapabilities
	InspectionNotifier func()
	// LibrarySourceRemoved is told a source locator that was deleted or
	// replaced, so the media inspector forgets it.
	LibrarySourceRemoved func(string)
	ComponentHealth      ComponentHealthChecks
	FileLifecycle        *filelifecycle.Service

	Scenes         CanonicalSceneStore
	Catalog        *catalogread.Reader
	TimedActions   TimedActionStore
	Discovery      CatalogDiscoveryStore
	Entities       CatalogEntityStore
	ImageGalleries ImageGalleryStore
	Artwork        ArtworkStore
	StashImports   StashImportService

	// GeneratedAssetRoot may be empty: generated-asset delivery and artwork
	// upload then answer as unavailable.
	GeneratedAssetRoot string
	ManagedAssets      *assetstore.Store

	Metadata MetadataStore
	// MatchReview owns leaving Match Review: candidates, their images and
	// operator decisions.
	MatchReview MatchReviewService
	// MatchEvidence shows what a stash-box run would send for a scene.
	MatchEvidence MatchEvidenceService
	// StudioRefreshes owns forced studio refreshes: provider selection,
	// hourly idempotency and the fan-out.
	StudioRefreshes StudioRefreshService
	// LibraryRefreshes owns library refreshes: which providers each scope
	// covers.
	LibraryRefreshes LibraryRefreshService
	MetadataSetup    MetadataSetupService
	Dedupe           DedupeStore
	DedupeDiscovery  DedupeDiscoveryService
	Jobs             JobService
	JobRecords       JobRecordStore
	Assisted         AssistedService

	PlaybackPlanner  PlaybackPlanner
	PlaybackSessions PlaybackSessionStore
	PlaybackStartup  PlaybackStartupReporter
	// PlaybackDemand, optional, learns how far each viewer has fetched its
	// HLS playlist, for the delivery stall watchdog.
	PlaybackDemand PlaybackDemandReporter
	// HardwareStall, optional, is the GPU stall breaker the processing
	// monitor reports.
	HardwareStall HardwareStallReporter
	// GPUQuarantine, optional, stores the GPU quarantine list administrators
	// review.
	GPUQuarantine GPUQuarantineStore
	// ExternalPlayback.PublicOrigin may be empty, which disables external players.
	ExternalPlayback ExternalPlaybackOptions

	PerformanceJourneys PerformanceJourneyStore
	// DisablePerformanceJourneys turns journey timing collection off
	// (VELVET_PERFORMANCE_JOURNEYS=false); collection is on by default.
	DisablePerformanceJourneys bool
	// PProf mounts net/http/pprof under the administrator-only
	// /api/v1/admin/debug/pprof/ prefix.
	PProf bool

	PluginCatalog       PluginCatalog
	ExtensionProposals  ExtensionProposalStore
	ExtensionExportRoot string

	// Optional features.
	Administrator *adminauth.Service
	// MediaRuntime identifies the FFmpeg in use, the packaged one or one the operator supplied,
	// for the admin media-devices report; nil leaves it out of the report.
	MediaRuntime    func() mediaruntime.Identity
	Recommendations *recommendations.Service
	// OfflineAuthorization is unavailable when no persistent signer is configured.
	OfflineAuthorization *offlineauthorization.Signer
	Subtitles            *subtitles.Service
	Releases             *releases.Service

	// OfflineGrants records offline playback grants; without it (or without
	// OfflineAuthorization) the grant operations answer 503.
	OfflineGrants OfflineGrantStore
	// DeviceDownloads keeps device downloads; without it they answer 503.
	DeviceDownloads DeviceDownloadStore

	// PersonalizationPIN is the deployment-wide personalization PIN; the zero
	// value means none is configured and clients skip the prompt.
	PersonalizationPIN personalizationpin.PIN
	// WebGatewayPeers names the Web gateway as a direct peer (IP addresses,
	// CIDR prefixes or DNS names); its requests are not charged to the
	// per-address personalization PIN budget.
	WebGatewayPeers []string

	// LocalMetadata is absent when no extension host is configured.
	LocalMetadata *localmetadata.Service

	// Extensions is nil when no extension root is configured. Extension
	// management and execution then answer extensions_unavailable.
	Extensions ExtensionStore
	// PluginSetup is nil without an extension host; the first-run plugin step
	// then answers extensions_unavailable.
	PluginSetup PluginSetup
	// HomeRails is nil without an extension host. Home rails and resume then
	// answer user_data_unavailable.
	HomeRails HomeRailsStore
	// PlaybackCancellation is nil without on-demand playback delivery; there is
	// then no packaging work to cancel when a session ends.
	PlaybackCancellation PlaybackCanceller
	// Streaming, when set, is told about every media response so background
	// work can back off while anyone is streaming. Nil records nothing.
	Streaming *playback.StreamingMonitor
	// MetadataInterest is nil when nothing queues website metadata; playback
	// starts and performer pages then record no interest.
	MetadataInterest MetadataInterestStore
	// ScrubberPriority is nil when nothing generates scrubbers; scrubber
	// priority requests then answer scrubber_priority_unavailable.
	ScrubberPriority ScrubberPriorityStore
	// DeviceCredentials is nil without VELVET_DEVICE_CREDENTIAL_KEY: media
	// player credential operations then answer 503 and no credential is
	// accepted.
	DeviceCredentials *devicecredential.Service
	// OIDCLogoutTokens verifies identity provider back-channel logout tokens
	// the gateway relays; nil disables revocation on logout.
	OIDCLogoutTokens OIDCLogoutTokenVerifier
	// ProblemReports stores opt-in problem reports; nil answers
	// problem_reports_unavailable and the status says so.
	ProblemReports ProblemReportStore
	// ServerErrors, when set, keeps recent error responses in memory so a
	// problem report can carry the server's side of the client's errors.
	ServerErrors *problemreports.ErrorRing
	// ServerIdentity keeps the administrator-set server name; nil answers
	// server_identity_unavailable and system info names no server.
	ServerIdentity ServerIdentityStore
}

// MetadataInterestStore queues website metadata for what someone looks at.
type MetadataInterestStore interface {
	RecordSceneMetadataInterest(context.Context, string, time.Time) error
	RecordMetadataInterest(context.Context, []string, time.Time) error
}

var _ MetadataInterestStore = (*storage.Database)(nil)

// PlaybackCanceller stops on-demand packaging for a playback session.
type PlaybackCanceller interface {
	Cancel(sessionID string)
}

// PlaybackSegmentWaiter is a canceller that also encodes on-demand segments
// (playback.DeliveryService.AwaitSegment).
type PlaybackSegmentWaiter interface {
	AwaitSegment(ctx context.Context, sessionID, resourceID string) error
}

// PlaybackMasterWaiter is a canceller whose master requests can wait for a
// session's first publication (playback.DeliveryService.WatchMaster).
type PlaybackMasterWaiter interface {
	WatchMaster(sessionID string) (<-chan struct{}, func())
}

// ErrInvalidDependencies reports a dependency bundle New cannot serve from.
var ErrInvalidDependencies = errors.New("invalid HTTP handler dependencies")

// New builds the handler from one validated dependency bundle.
func New(deps Dependencies) (*Handler, error) {
	if missing := deps.missing(); len(missing) > 0 {
		return nil, fmt.Errorf("%w: missing %s", ErrInvalidDependencies, strings.Join(missing, ", "))
	}
	if deps.Deployment.Mode == "" {
		deps.Deployment.Mode = "production"
	}
	if deps.HomeRails == nil {
		deps.HomeRails = unavailableHomeRails{}
	}
	if deps.PlaybackCancellation == nil {
		deps.PlaybackCancellation = noPlaybackDelivery{}
	}
	gatewayPeers, err := gatewaypeer.Parse(deps.WebGatewayPeers, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: WebGatewayPeers: %w", ErrInvalidDependencies, err)
	}
	handler := &Handler{
		mediaLANIPv4:         deps.MediaLANIPv4,
		mediaInstance:        rand.Text(),
		recommendations:      deps.Recommendations,
		offlineAuthorization: deps.OfflineAuthorization,
		offlineGrants:        deps.OfflineGrants,
		deviceDownloads:      deps.DeviceDownloads,
		offlineGrantIssueLimiter: newPrincipalRateLimiter(offlineGrantIssueBurst, offlineGrantRateRefill,
			maxOfflineGrantRateUsers),
		offlineGrantRevokeLimiter: newPrincipalRateLimiter(offlineGrantRevokeBurst, offlineGrantRateRefill,
			maxOfflineGrantRateUsers),
		personalizationPIN: newPersonalizationPINState(deps.PersonalizationPIN, gatewayPeers),
		buildInfo:          deps.BuildInfo,
		startedAt:          time.Now().UTC(),
		readinessChecks:    deps.Readiness,
		deployment:         deps.Deployment,
		identityResolver:   deps.Identity,

		administrator:              deps.Administrator,
		administratorLoginLimiter:  newPrincipalRateLimiter(10, 15*time.Minute, 10000),
		administratorGlobalLimiter: newPrincipalRateLimiter(100, 15*time.Minute, 1),

		authentication:        deps.Authentication,
		audit:                 deps.Audit,
		anonymousDenials:      newAnonymousAuditSampler(),
		clientPolicies:        deps.ClientPolicies,
		libraries:             deps.Libraries,
		librarySources:        deps.LibrarySources,
		libraryScans:          deps.LibraryScans,
		sourceBrowseRoots:     cleanSourceBrowseRoots(deps.SourceBrowseRoots),
		mediaInspection:       deps.MediaInspection,
		mediaRuntime:          deps.MediaRuntime,
		inspectionNotifier:    deps.InspectionNotifier,
		librarySourceRemoved:  deps.LibrarySourceRemoved,
		componentHealthChecks: deps.ComponentHealth,
		fileLifecycle:         deps.FileLifecycle,
		canonicalScenes:       deps.Scenes,
		catalog:               deps.Catalog,
		timedActions:          deps.TimedActions,
		catalogDiscovery:      deps.Discovery,
		searchLimits:          defaultSearchTimeLimits,
		catalogEntities:       deps.Entities,
		imageGalleries:        deps.ImageGalleries,
		artwork:               deps.Artwork,
		stashImports:          deps.StashImports,
		generatedAssetRoot:    deps.GeneratedAssetRoot,
		managedAssets:         deps.ManagedAssets,
		metadataStore:         deps.Metadata,
		matchReview:           deps.MatchReview,
		matchEvidence:         deps.MatchEvidence,
		studioRefreshes:       deps.StudioRefreshes,
		libraryRefreshes:      deps.LibraryRefreshes,
		metadataSetup:         deps.MetadataSetup,
		dedupeStore:           deps.Dedupe,
		dedupeDiscovery:       deps.DedupeDiscovery,
		jobs:                  deps.Jobs,
		jobRecords:            deps.JobRecords,
		assisted:              deps.Assisted,
		playbackPlanner:       deps.PlaybackPlanner,
		playbackSessions:      deps.PlaybackSessions,
		metadataInterest:      deps.MetadataInterest,
		localMetadata:         deps.LocalMetadata,
		subtitles:             deps.Subtitles,
		releases:              deps.Releases,
		playbackCancellation:  deps.PlaybackCancellation,
		hardwareStall:         deps.HardwareStall,
		gpuQuarantineStore:    deps.GPUQuarantine,
		streaming:             deps.Streaming,
		pluginCatalog:         deps.PluginCatalog,
		pluginSetup:           deps.PluginSetup,
		extensionProposals:    deps.ExtensionProposals,
		extensionExportRoot:   deps.ExtensionExportRoot,
		extensions:            deps.Extensions,
		homeRails:             deps.HomeRails,
		accountScope:          deps.AccountScope,
		performance: performanceState{journeys: deps.PerformanceJourneys,
			journeysEnabled: !deps.DisablePerformanceJourneys, playbackStartup: deps.PlaybackStartup,
			playbackDemand: deps.PlaybackDemand,
			pprofEnabled:   deps.PProf,
			journeyLimiter: newPrincipalRateLimiter(journeyRateBurst, journeyRateRefill, maxJourneyRateClients)},
	}
	handler.deviceCredentials = deps.DeviceCredentials
	handler.scrubberPriority = deps.ScrubberPriority
	handler.scrubberPriorityLimiter = newPrincipalRateLimiter(scrubberPriorityBurst, scrubberPriorityRefill,
		maxScrubberPriorityPrincipal)
	handler.problemReports = newProblemReportState(deps.ProblemReports, deps.ServerErrors)
	handler.serverIdentity = deps.ServerIdentity
	handler.logoutTokens = deps.OIDCLogoutTokens
	handler.deviceCredentialLimiter = newPrincipalRateLimiter(deviceCredentialCreateBurst,
		deviceCredentialCreateRefill, maxDeviceCredentialRateUsers)
	handler.devicePairing = newDevicePairingState(gatewayPeers)
	if handler.protocolHost, err = newProtocolHostState(gatewayPeers); err != nil {
		return nil, fmt.Errorf("%w: protocol host: %w", ErrInvalidDependencies, err)
	}
	if handler.mediaInspection.Provider == "" {
		handler.mediaInspection.Provider = "ffprobe"
	}
	if err := handler.externalPlayback.configure(deps.ExternalPlayback); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDependencies, err)
	}
	handler.timedActionLinks.now = deps.ExternalPlayback.Now
	handler.ready.Store(true)
	return handler, nil
}

// missing names every required dependency the bundle lacks.
func (deps Dependencies) missing() []string {
	required := []struct {
		name    string
		present bool
	}{
		{"Identity", deps.Identity != nil},
		{"Audit", deps.Audit != nil},
		{"ClientPolicies", deps.ClientPolicies != nil},
		{"Libraries", deps.Libraries != nil},
		{"LibrarySources", deps.LibrarySources != nil},
		{"LibraryScans", deps.LibraryScans != nil},
		{"InspectionNotifier", deps.InspectionNotifier != nil},
		{"LibrarySourceRemoved", deps.LibrarySourceRemoved != nil},
		{"FileLifecycle", deps.FileLifecycle != nil},
		{"Scenes", deps.Scenes != nil},
		{"Catalog", deps.Catalog != nil},
		{"TimedActions", deps.TimedActions != nil},
		{"Discovery", deps.Discovery != nil},
		{"Entities", deps.Entities != nil},
		{"AccountScope", deps.AccountScope != nil},
		{"ImageGalleries", deps.ImageGalleries != nil},
		{"Artwork", deps.Artwork != nil},
		{"StashImports", deps.StashImports != nil},
		{"ManagedAssets", deps.ManagedAssets != nil},
		{"Metadata", deps.Metadata != nil},
		{"MatchReview", deps.MatchReview != nil},
		{"MatchEvidence", deps.MatchEvidence != nil},
		{"StudioRefreshes", deps.StudioRefreshes != nil},
		{"LibraryRefreshes", deps.LibraryRefreshes != nil},
		{"MetadataSetup", deps.MetadataSetup != nil},
		{"Dedupe", deps.Dedupe != nil},
		{"DedupeDiscovery", deps.DedupeDiscovery != nil},
		{"Jobs", deps.Jobs != nil},
		{"JobRecords", deps.JobRecords != nil},
		{"Assisted", deps.Assisted != nil},
		{"PlaybackPlanner", deps.PlaybackPlanner != nil},
		{"PlaybackSessions", deps.PlaybackSessions != nil},
		{"PlaybackStartup", deps.PlaybackStartup != nil},
		{"PerformanceJourneys", deps.PerformanceJourneys != nil},
		{"PluginCatalog", deps.PluginCatalog != nil},
		{"ExtensionProposals", deps.ExtensionProposals != nil},
	}
	var missing []string
	for _, dependency := range required {
		if !dependency.present {
			missing = append(missing, dependency.name)
		}
	}
	return missing
}

// extensionsAvailable is the one path for the optional extension host: it
// answers extensions_unavailable when the server runs without one.
func (handler *Handler) extensionsAvailable(response http.ResponseWriter, request *http.Request) bool {
	if handler.extensions != nil {
		return true
	}
	writeAPIError(response, request, http.StatusServiceUnavailable, "extensions_unavailable",
		"Extension management is unavailable.")
	return false
}

// unavailableHomeRails stands in for an absent user-data host. Every
// operation reports the user-data sentinel, which the home-rail error path
// already maps to user_data_unavailable.
type unavailableHomeRails struct{}

func (unavailableHomeRails) Available(context.Context) error { return userdata.ErrUnavailable }

func (unavailableHomeRails) Capabilities(context.Context) userdata.Capabilities {
	return userdata.Capabilities{}
}

func (unavailableHomeRails) Invoke(context.Context, string, string,
	userdata.Request) (userdata.Result, error) {
	return userdata.Result{}, userdata.ErrUnavailable
}

// noPlaybackDelivery stands in when no on-demand packaging runs.
type noPlaybackDelivery struct{}

func (noPlaybackDelivery) Cancel(string) {}
