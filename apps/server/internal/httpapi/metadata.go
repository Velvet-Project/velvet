package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type createMetadataProviderRequest struct {
	Key                  string     `json:"key"`
	Name                 string     `json:"name"`
	Version              string     `json:"version"`
	Endpoint             string     `json:"endpoint"`
	SecretReference      string     `json:"secretReference"`
	Adapter              string     `json:"adapter"`
	PluginID             string     `json:"pluginId"`
	ContentProfile       string     `json:"contentProfile"`
	AllowedFields        []string   `json:"allowedFields"`
	ImageHosts           []string   `json:"imageHosts"`
	TimeoutMS            int64      `json:"timeoutMs"`
	MaxRetries           int        `json:"maxRetries"`
	MaxResultBytes       int64      `json:"maxResultBytes"`
	RequestBudget        int        `json:"requestBudget"`
	AutoGalleryPull      bool       `json:"autoGalleryPull"`
	RefreshIntervalHours int        `json:"refreshIntervalHours"`
	TermsAcceptedAt      *time.Time `json:"termsAcceptedAt"`
}

type metadataProviderSetupRequest struct {
	EditProviderID      string `json:"editProviderId"`
	Provider            string `json:"provider"`
	PluginID            string `json:"pluginId"`
	APIKey              string `json:"apiKey"`
	Endpoint            string `json:"endpoint"`
	AcceptTerms         bool   `json:"acceptTerms"`
	IncludeImages       bool   `json:"includeImages"`
	IncludeFingerprints bool   `json:"includeFingerprints"`
	SearchExisting      bool   `json:"searchExisting"`
	// LocalNetwork confirms a plugin base URL on the local network.
	LocalNetwork      bool     `json:"localNetwork"`
	ConnectionOptions []string `json:"connectionOptions"`
}

type metadataProviderPolicyRequest struct {
	OutboundEnabled      bool   `json:"outboundEnabled"`
	IncludeDrafts        bool   `json:"includeDrafts"`
	IncludeFingerprints  bool   `json:"includeFingerprints"`
	AutoGalleryPull      bool   `json:"autoGalleryPull"`
	RefreshIntervalHours int    `json:"refreshIntervalHours"`
	ContentProfile       string `json:"contentProfile"`
	SearchExisting       bool   `json:"searchExisting"`
}

type metadataDiscoveryQueueResponse struct {
	ProviderID string `json:"providerId"`
	Queued     bool   `json:"queued"`
}

type metadataProviderCredentialResponse struct {
	APIKey string `json:"apiKey"`
}

type metadataProviderRunRequest struct {
	PullGalleries  bool   `json:"pullGalleries"`
	Background     bool   `json:"background"`
	EntityID       string `json:"entityId"`
	IdempotencyKey string `json:"idempotencyKey"`
	SearchQuery    string `json:"searchQuery"`
	ExternalID     string `json:"externalId"`
}

type metadataRefreshRequest struct {
	Scope storage.MetadataRefreshScope `json:"scope"`
}

type metadataOverrideRequest struct {
	Value json.RawMessage `json:"value"`
}

type providerMarkerReviewRequest struct {
	Policy      string   `json:"policy"`
	ExternalIDs []string `json:"externalIds"`
}

type metadataMatchReviewRequest struct {
	Decision string `json:"decision"`
	// EntityID is the local entity a studio or performer tie is matched to.
	EntityID string `json:"entityId"`
}

type sceneMetadataFingerprintEvidenceResponse struct {
	Algorithm        string    `json:"algorithm"`
	AlgorithmVersion string    `json:"algorithmVersion"`
	DurationMS       int64     `json:"durationMs"`
	ObservedAt       time.Time `json:"observedAt"`
}

type sceneMetadataMatchEvidenceResponse struct {
	Processing     storage.SceneProcessingStatus              `json:"processing"`
	TitleHints     []string                                   `json:"titleHints"`
	StudioHints    []string                                   `json:"studioHints"`
	FolderPaths    []string                                   `json:"folderPaths"`
	PathStashDBIDs []string                                   `json:"pathStashDbIds"`
	Fingerprints   []sceneMetadataFingerprintEvidenceResponse `json:"fingerprints"`
	// What each of the scene's provider IDs is.
	AliasDetails           []providerAliasDetailResponse `json:"externalAliasDetails"`
	AliasDetailsIncomplete *bool                         `json:"externalAliasDetailsIncomplete"`
}

func (handler *Handler) getSceneMetadataMatchEvidence(response http.ResponseWriter, request *http.Request) {
	if !handler.metadataSceneBelongsToLibrary(response, request, request.PathValue("sceneId")) {
		return
	}
	evidence, err := handler.matchEvidence.Scene(request.Context(), request.PathValue("libraryId"), request.PathValue("sceneId"))
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	result := sceneMetadataMatchEvidenceResponse{
		Processing: evidence.Processing,
		TitleHints: evidence.TitleHints, StudioHints: evidence.StudioHints, FolderPaths: evidence.FolderPaths,
		PathStashDBIDs: evidence.PathStashDBIDs,
		Fingerprints:   make([]sceneMetadataFingerprintEvidenceResponse, 0, len(evidence.Fingerprints)),
	}
	result.AliasDetails, result.AliasDetailsIncomplete = toProviderAliasDetailResponses(evidence.AliasDetails,
		request.PathValue("libraryId"))
	for _, fingerprint := range evidence.Fingerprints {
		result.Fingerprints = append(result.Fingerprints, sceneMetadataFingerprintEvidenceResponse{
			Algorithm: fingerprint.Algorithm, AlgorithmVersion: fingerprint.AlgorithmVersion,
			DurationMS: fingerprint.DurationMS, ObservedAt: fingerprint.ObservedAt,
		})
	}
	writeJSON(response, http.StatusOK, result)
}

func (handler *Handler) forceSceneFingerprint(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	graph, err := handler.canonicalScenes.GetCanonicalSceneGraph(request.Context(), request.PathValue("sceneId"))
	if err == nil && graph.Scene.LibraryID != request.PathValue("libraryId") {
		err = storage.ErrSceneNotFound
	}
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	var selected *storage.Rendition
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			for _, rendition := range presentation.Renditions {
				available := false
				for _, location := range rendition.Availability.AvailableLocations {
					if location.Available && location.SourceEnabled {
						available = true
						break
					}
				}
				if available && rendition.Rendition.DurationMS > 0 && strings.TrimSpace(rendition.Rendition.VideoCodec) != "" {
					candidate := rendition.Rendition
					selected = &candidate
					break
				}
			}
			if selected != nil {
				break
			}
		}
		if selected != nil {
			break
		}
	}
	if selected == nil {
		writeAPIError(response, request, http.StatusConflict, "fingerprint_source_unavailable", "No available video rendition can be fingerprinted.")
		return
	}
	intervalMS := max(int64(10_000), (selected.DurationMS+9_999)/10_000)
	intervalMS = min(intervalMS, int64(120_000))
	// The fingerprint asks for a stash-box match of this scene once it is
	// ready. The key only deduplicates the request.
	asset, job, created, err := handler.jobs.StartSeekAsset(request.Context(), request.PathValue("libraryId"),
		jobservice.StartSeekAssetParams{BlobID: selected.BlobID, RenditionID: selected.ID,
			Kind: storage.SeekAssetFingerprint, IntervalMS: intervalMS,
			IdempotencyKey: "force-scene-fingerprint:" + graph.Scene.ID, Interactive: true,
			MetadataRefreshSceneID: graph.Scene.ID})
	if err != nil {
		handler.writeGeneratedAssetError(response, request, err)
		return
	}
	if !created && asset.Status != string(storage.GeneratedAssetPending) && asset.Status != string(storage.GeneratedAssetRunning) {
		asset, job, created, err = handler.jobs.RegenerateSceneFingerprint(request.Context(), request.PathValue("libraryId"),
			asset.ID, "force-scene-fingerprint:"+graph.Scene.ID+":"+time.Now().UTC().Format(time.RFC3339Nano), graph.Scene.ID)
		if err != nil {
			handler.writeGeneratedAssetError(response, request, err)
			return
		}
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, map[string]any{"asset": toGeneratedAssetResponse(asset, nil), "job": toJobResponse(job),
		"created": created})
}

type metadataProviderResponse struct {
	ID                   string   `json:"id"`
	LibraryID            string   `json:"libraryId"`
	Key                  string   `json:"key"`
	Name                 string   `json:"name"`
	Version              string   `json:"version"`
	Adapter              string   `json:"adapter"`
	ContentProfile       string   `json:"contentProfile"`
	Endpoint             string   `json:"endpoint"`
	AllowedFields        []string `json:"allowedFields"`
	ImageHosts           []string `json:"imageHosts"`
	Enabled              bool     `json:"enabled"`
	OutboundEnabled      bool     `json:"outboundEnabled"`
	IncludeDrafts        bool     `json:"includeDrafts"`
	IncludeFingerprints  bool     `json:"includeFingerprints"`
	SecretConfigured     bool     `json:"secretConfigured"`
	TimeoutMS            int64    `json:"timeoutMs"`
	MaxRetries           int      `json:"maxRetries"`
	MaxResultBytes       int64    `json:"maxResultBytes"`
	RequestBudget        int      `json:"requestBudget"`
	AutoGalleryPull      bool     `json:"autoGalleryPull"`
	RefreshIntervalHours int      `json:"refreshIntervalHours"`
	RefreshPolicy        string   `json:"refreshPolicy"`
	RetentionPolicy      string   `json:"retentionPolicy"`
	// SceneDiscovery reports the provider's declared scene discovery: it
	// can search existing scenes, and the scanner enrolls new ones for it.
	SceneDiscovery  bool       `json:"sceneDiscovery"`
	TermsAcceptedAt *time.Time `json:"termsAcceptedAt"`
	// HoldUntil is the end of the provider's active Provider Hold, or null
	// when it is not held.
	HoldUntil *time.Time `json:"holdUntil"`
	// LocalNetworkConfirmedAt is when an administrator allowed a local-network base URL.
	LocalNetworkConfirmedAt *time.Time `json:"localNetworkConfirmedAt,omitempty"`
	ConnectionOptions       []string   `json:"connectionOptions"`
	Attribution             string     `json:"attribution"`
	CreatedAt               time.Time  `json:"createdAt"`
	UpdatedAt               time.Time  `json:"updatedAt"`

	// Plugin-backed providers name their plugin and report its readiness;
	// both are null for built-in adapters.
	PluginID *string                         `json:"pluginId"`
	Plugin   *metadataProviderPluginResponse `json:"plugin"`

	// HostGrants lists the provider's endpoint host and image hosts and
	// whether an administrator approved each for a plugin that declares
	// providerEndpointHosts.
	HostGrants []metadataProviderHostGrantResponse `json:"hostGrants"`
}

type metadataProviderHostGrantResponse struct {
	Host       string     `json:"host"`
	Role       string     `json:"role"`
	Approved   bool       `json:"approved"`
	ApprovedAt *time.Time `json:"approvedAt"`
	ApprovedBy *string    `json:"approvedBy"`
}

type metadataProviderHostApprovalRequest struct {
	Hosts []string `json:"hosts"`
}

// metadataProviderPluginResponse is the readiness of a plugin-backed
// provider's plugin. Any state other than ready means the provider needs its
// plugin installed, enabled, or upgraded before it can run.
type metadataProviderPluginResponse struct {
	ID                    string   `json:"id"`
	State                 string   `json:"state"`
	Version               *string  `json:"version"`
	Contracts             []string `json:"contracts"`
	ProviderEndpointHosts bool     `json:"providerEndpointHosts"`
	// HeldSceneCovers counts, while the plugin is not ready, the scenes whose
	// frame-grab cover the provider holds: its searches
	// wait for the plugin, and the frame is the last resort.
	HeldSceneCovers *int64 `json:"heldSceneCovers,omitempty"`
	// HeldSceneCoversFix, with HeldSceneCovers, is the exact fix for the
	// plugin's state.
	HeldSceneCoversFix *heldSceneCoversFixResponse `json:"heldSceneCoversFix,omitempty"`
}

func (handler *Handler) createMetadataProvider(response http.ResponseWriter, request *http.Request) {
	_, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	var body createMetadataProviderRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if !metadataservice.ValidEnvironmentSecretReference(body.SecretReference) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_metadata_request", "The metadata secret reference is not valid.")
		return
	}
	provider, err := handler.metadataStore.CreateMetadataProvider(request.Context(), storage.CreateMetadataProviderParams{
		LibraryID: request.PathValue("libraryId"), Key: body.Key, Name: body.Name, Version: body.Version,
		Endpoint: body.Endpoint, SecretReference: body.SecretReference, AllowedFields: body.AllowedFields,
		ImageHosts: body.ImageHosts,
		Adapter:    body.Adapter, PluginID: legacyAwareID(body.PluginID), ContentProfile: body.ContentProfile, RequestBudget: body.RequestBudget,
		AutoGalleryPull: body.AutoGalleryPull, TermsAcceptedAt: body.TermsAcceptedAt,
		RefreshIntervalHours: body.RefreshIntervalHours,
		Timeout:              time.Duration(body.TimeoutMS) * time.Millisecond, MaxRetries: body.MaxRetries,
		MaxResultBytes: body.MaxResultBytes,
	})
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, handler.metadataProviderResponse(request.Context(), provider))
}

func (handler *Handler) revealMetadataProviderCredential(response http.ResponseWriter, request *http.Request) {
	_, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	provider, err := handler.metadataStore.GetMetadataProvider(request.Context(), request.PathValue("providerId"))
	if err == nil && provider.LibraryID != request.PathValue("libraryId") {
		err = storage.ErrMetadataProviderNotFound
	}
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	credential, err := handler.metadataSetup.RevealCredential(request.Context(), provider)
	if err != nil {
		handler.writeMetadataSetupError(response, request, err)
		return
	}
	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("Pragma", "no-cache")
	response.Header().Set("Referrer-Policy", "no-referrer")
	writeJSON(response, http.StatusOK, metadataProviderCredentialResponse{APIKey: credential})
}

func (handler *Handler) testMetadataProviderSetup(response http.ResponseWriter, request *http.Request) {
	_, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	var body metadataProviderSetupRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if err := handler.metadataSetup.TestCredential(request.Context(), toProviderSetupRequest(body)); err != nil {
		handler.writeMetadataSetupError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"valid": true})
}

func (handler *Handler) setupMetadataProvider(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	var body metadataProviderSetupRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	provider, err := handler.metadataSetup.Create(request.Context(), request.PathValue("libraryId"), toProviderSetupRequest(body), principal.Subject)
	if err != nil {
		handler.writeMetadataSetupError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, handler.metadataProviderResponse(request.Context(), provider))
}

func toProviderSetupRequest(body metadataProviderSetupRequest) metadataservice.ProviderSetupRequest {
	return metadataservice.ProviderSetupRequest{EditProviderID: body.EditProviderID, Preset: metadataservice.ProviderPreset(body.Provider), PluginID: legacyAwareID(body.PluginID),
		APIKey:   body.APIKey,
		Endpoint: body.Endpoint, AcceptTerms: body.AcceptTerms, IncludeImages: body.IncludeImages,
		IncludeFingerprints: body.IncludeFingerprints, SearchExisting: body.SearchExisting,
		LocalNetwork: body.LocalNetwork, Options: body.ConnectionOptions}
}

func (handler *Handler) writeMetadataSetupError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, metadataservice.ErrProviderSetupInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_metadata_setup", "The provider setup is not valid.")
	case errors.Is(err, metadataservice.ErrCredentialRejected):
		writeAPIError(response, request, http.StatusBadGateway, "metadata_credentials_rejected", "The provider did not accept those credentials.")
	case errors.Is(err, metadataservice.ErrProviderUnreachable):
		writeAPIError(response, request, http.StatusBadGateway, "metadata_provider_unreachable",
			"The provider could not be reached. Check the endpoint and the server's network, then try again.")
	case errors.Is(err, metadataservice.ErrPluginUpdateApprovalRequired):
		writeAPIError(response, request, http.StatusServiceUnavailable, "metadata_plugin_update_required",
			"This provider's API Key needs its plugin's update. Approve the update in Plugins.")
	case errors.Is(err, metadataservice.ErrPluginUnavailable):
		writeAPIError(response, request, http.StatusServiceUnavailable, "metadata_plugin_unavailable",
			"This provider needs its plugin installed and enabled.")
	case errors.Is(err, metadataservice.ErrSecretUnavailable):
		writeAPIError(response, request, http.StatusServiceUnavailable, "metadata_credential_storage_unavailable", "Secure provider credential storage is unavailable.")
	default:
		handler.writeMetadataError(response, request, err)
	}
}

func (handler *Handler) listMetadataProviders(response http.ResponseWriter, request *http.Request) {
	_, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	providers, err := handler.metadataStore.ListMetadataProviders(request.Context(), request.PathValue("libraryId"))
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	result := make([]metadataProviderResponse, len(providers))
	for index, provider := range providers {
		result[index] = handler.metadataProviderResponse(request.Context(), provider)
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": result})
}

func (handler *Handler) updateMetadataProviderPolicy(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) {
		return
	}
	var body metadataProviderPolicyRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	provider, err := handler.metadataStore.UpdateMetadataProviderPolicy(request.Context(), request.PathValue("providerId"),
		storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: body.OutboundEnabled,
			IncludeDrafts: body.IncludeDrafts, IncludeFingerprints: body.IncludeFingerprints,
			AutoGalleryPull: body.AutoGalleryPull, RefreshIntervalHours: body.RefreshIntervalHours,
			ContentProfile: body.ContentProfile, SearchExisting: body.SearchExisting}, principal.Subject)
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, handler.metadataProviderResponse(request.Context(), provider))
}

// queueMetadataProviderDiscovery is the Search existing scenes action: it
// queues the provider's search of its library's existing scenes, the same
// search enabling with searchExisting queues. Storage refuses a provider
// without scene discovery or one that is not enabled.
func (handler *Handler) queueMetadataProviderDiscovery(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) {
		return
	}
	providerID := request.PathValue("providerId")
	queued, err := handler.metadataStore.QueueMetadataProviderDiscovery(request.Context(), providerID, principal.Subject)
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusAccepted, metadataDiscoveryQueueResponse{ProviderID: providerID, Queued: queued})
}

// approveMetadataProviderHosts replaces the provider's host approvals with
// the hosts the administrator approved.
func (handler *Handler) approveMetadataProviderHosts(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) {
		return
	}
	var body metadataProviderHostApprovalRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if body.Hosts == nil {
		body.Hosts = []string{}
	}
	provider, err := handler.metadataStore.SetMetadataProviderHostApprovals(request.Context(), request.PathValue("providerId"),
		body.Hosts, principal.Subject)
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, handler.metadataProviderResponse(request.Context(), provider))
}

// clearMetadataProviderHold ends the provider's Provider Hold early, for an
// administrator, so it runs again at once. Central authorization audits the
// command; storage records the cleared hold among the provider's events.
func (handler *Handler) clearMetadataProviderHold(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) {
		return
	}
	provider, err := handler.metadataStore.ClearMetadataProviderHold(request.Context(),
		request.PathValue("providerId"), principal.Subject)
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, handler.metadataProviderResponse(request.Context(), provider))
}

func (handler *Handler) listMetadataProviderEvents(response http.ResponseWriter, request *http.Request) {
	_, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) {
		return
	}
	events, err := handler.metadataStore.ListMetadataProviderEvents(request.Context(), request.PathValue("providerId"), 100, request.URL.Query().Get("entityId"))
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	items := make([]map[string]any, len(events))
	for index, event := range events {
		items[index] = map[string]any{"id": event.ID, "providerId": event.ProviderID, "libraryId": event.LibraryID,
			"action": event.Action, "actor": event.Actor, "entityId": stringPointerOrNil(event.EntityID),
			"detail": event.DetailJSON, "occurredAt": event.OccurredAt}
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *Handler) queueMetadataProviderRefresh(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	var body metadataRefreshRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	result, err := handler.libraryRefreshes.Queue(request.Context(), metadataservice.LibraryRefreshRequest{
		LibraryID: request.PathValue("libraryId"), Scope: body.Scope, Actor: principal.Subject,
	})
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusAccepted, map[string]any{
		"scope": result.Scope, "providerCount": result.ProviderCount,
	})
}

// forceStudioMetadataRefresh forces a metadata refresh of a studio and its scenes.
// The metadata module chooses the providers and queues the runs.
func (handler *Handler) forceStudioMetadataRefresh(response http.ResponseWriter, request *http.Request) {
	handler.forceEntityMetadataRefresh(response, request, storage.CatalogEntityStudio)
}

// forcePerformerMetadataRefresh forces a metadata refresh of a performer and
// their scenes, as a studio's is forced.
func (handler *Handler) forcePerformerMetadataRefresh(response http.ResponseWriter, request *http.Request) {
	handler.forceEntityMetadataRefresh(response, request, storage.CatalogEntityPerformer)
}

// entityRoute names a studio or performer route's path value and response key.
func entityRoute(kind storage.CatalogEntityKind) (pathValue, responseKey string) {
	if kind == storage.CatalogEntityPerformer {
		return "performerId", "performerId"
	}
	return "studioId", "studioId"
}

func (handler *Handler) forceEntityMetadataRefresh(response http.ResponseWriter, request *http.Request,
	kind storage.CatalogEntityKind) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	pathValue, responseKey := entityRoute(kind)
	entityID := request.PathValue(pathValue)
	result, err := handler.studioRefreshes.Force(request.Context(), metadataservice.StudioRefreshRequest{
		LibraryID: request.PathValue("libraryId"), StudioID: entityID, Kind: kind, Actor: principal.Subject})
	if errors.Is(err, metadataservice.ErrProviderRunNotQueued) {
		handler.writeJobError(response, request, err)
		return
	}
	if kind == storage.CatalogEntityPerformer && errors.Is(err, storage.ErrStudioMetadataRefreshTooLarge) {
		writeAPIError(response, request, http.StatusUnprocessableEntity, "performer_refresh_too_large",
			"This performer has too many scenes to force-refresh at once.")
		return
	}
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusAccepted, map[string]any{
		responseKey: entityID, "providerCount": result.ProviderCount, "entityCount": result.EntityCount,
		"queued": result.Queued,
	})
}

// studioFingerprintCounts is what one forced studio fingerprint did, one
// count per outcome, with the scene generation batch's meaning:
// a request that made a job counts as queued, or as promoted when it moved
// queued work to the front; otherwise the asset it returned says what was
// already there.
type studioFingerprintCounts struct {
	queued, promoted, alreadyQueued, running, ready int
}

func (counts *studioFingerprintCounts) count(asset storage.GeneratedAsset, created, promotion bool) {
	switch {
	case created && promotion:
		counts.promoted++
	case created:
		counts.queued++
	case asset.Status == string(storage.GeneratedAssetReady):
		counts.ready++
	case asset.Status == string(storage.GeneratedAssetRunning):
		counts.running++
	default:
		counts.alreadyQueued++
	}
}

// forceStudioFingerprints asks, at a person's priority, for the pHash of
// every studio scene without one (forceEntityFingerprints).
func (handler *Handler) forceStudioFingerprints(response http.ResponseWriter, request *http.Request) {
	handler.forceEntityFingerprints(response, request, storage.CatalogEntityStudio)
}

// forcePerformerFingerprints does the same for a performer's scenes.
func (handler *Handler) forcePerformerFingerprints(response http.ResponseWriter, request *http.Request) {
	handler.forceEntityFingerprints(response, request, storage.CatalogEntityPerformer)
}

// forceEntityFingerprints asks, at a person's priority, for the pHash of
// every scene of a studio or performer without one: missing work is queued,
// queued work moved to the front, a retryable failure queued again. Running,
// finished and permanently failed work is counted and left alone, so a second
// request queues nothing twice. It never changes how a pHash is computed.
func (handler *Handler) forceEntityFingerprints(response http.ResponseWriter, request *http.Request,
	kind storage.CatalogEntityKind) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	pathValue, responseKey := entityRoute(kind)
	libraryID := request.PathValue("libraryId")
	entityID := request.PathValue(pathValue)
	listed, err := handler.metadataStore.ListEntityMissingFingerprintTargets(request.Context(), libraryID, entityID, kind)
	if kind == storage.CatalogEntityPerformer && errors.Is(err, storage.ErrStudioFingerprintTooLarge) {
		writeAPIError(response, request, http.StatusUnprocessableEntity, "performer_fingerprint_too_large",
			"This performer has too many scenes missing fingerprints to queue at once.")
		return
	}
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	var counts studioFingerprintCounts
	counts.running, counts.ready = listed.Running, listed.Ready
	// A regeneration key is one job for good, so each request
	// takes its own: a repeated request still finds queued work by its state.
	requestKey := time.Now().UTC().Format(time.RFC3339Nano)
	keyPrefix := "force-" + string(kind) + "-fingerprint:" + entityID + ":"
	for _, target := range listed.Targets {
		var asset storage.GeneratedAsset
		var created bool
		var startErr error
		if target.AssetID != "" {
			asset, _, created, startErr = handler.jobs.RegenerateThumbnail(request.Context(), libraryID, target.AssetID,
				keyPrefix+target.BlobID+":"+requestKey)
		} else {
			intervalMS := storage.FingerprintIntervalMS(target.DurationMS)
			asset, _, created, startErr = handler.jobs.StartSeekAsset(request.Context(), libraryID,
				jobservice.StartSeekAssetParams{BlobID: target.BlobID, RenditionID: target.RenditionID,
					Kind: storage.SeekAssetFingerprint, IntervalMS: intervalMS, Interactive: true,
					IdempotencyKey: keyPrefix + target.BlobID})
		}
		if startErr != nil {
			handler.writeGeneratedAssetError(response, request, startErr)
			return
		}
		counts.count(asset, created, target.State == storage.StudioFingerprintQueued)
	}
	writeJSON(response, http.StatusAccepted, map[string]any{
		responseKey: entityID, "targetCount": len(listed.Targets), "queued": counts.queued,
		"promoted": counts.promoted, "alreadyQueued": counts.alreadyQueued, "running": counts.running,
		"ready": counts.ready, "failed": listed.Failed, "damaged": listed.Damaged, "unavailable": listed.Unavailable,
	})
}

func (handler *Handler) runMetadataProvider(response http.ResponseWriter, request *http.Request) {
	// Foundation serializes UUIDs in uppercase. Compare and enqueue the
	// canonical database IDs without folding provider-owned identifiers.
	for _, key := range []string{"libraryId", "providerId"} {
		if id := request.PathValue(key); validUUIDText(id) {
			request.SetPathValue(key, strings.ToLower(id))
		}
	}
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	provider, ok := handler.metadataProviderInLibrary(response, request)
	if !ok {
		return
	}
	var body metadataProviderRunRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if validUUIDText(body.EntityID) {
		body.EntityID = strings.ToLower(body.EntityID)
	}
	if !handler.metadataTargetBelongsToLibrary(response, request, provider, body.EntityID) {
		return
	}
	if strings.TrimSpace(body.IdempotencyKey) == "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_job_request", "An idempotency key is required.")
		return
	}
	options, err := metadataservice.ValidateRunRequest(metadataservice.RunRequest{SearchQuery: body.SearchQuery,
		ExternalID: body.ExternalID, PullGalleries: body.PullGalleries, Background: body.Background})
	if errors.Is(err, metadataservice.ErrRunGalleryPullCombined) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_job_request",
			"Gallery pulls cannot be combined with a search, an external ID, or background mode.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_job_request",
			"Provide either a search query or an external ID, not both.")
		return
	}
	job, created, err := handler.jobs.StartMetadataProvider(request.Context(), request.PathValue("libraryId"),
		jobservice.StartMetadataProviderParams{ProviderID: request.PathValue("providerId"), EntityID: body.EntityID,
			IdempotencyKey: body.IdempotencyKey, Actor: principal.Subject,
			SearchQuery: options.SearchQuery, ExternalID: options.ExternalID, Background: options.Background,
			PullGalleries: options.PullGalleries})
	var held *metadataservice.ProviderHeldError
	if errors.As(err, &held) {
		writeProviderHeld(response, request, held.Until)
		return
	}
	if err != nil {
		handler.writeJobError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, toJobResponse(job))
}

func (handler *Handler) listProviderMarkers(response http.ResponseWriter, request *http.Request) {
	_, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) ||
		!handler.metadataSceneBelongsToLibrary(response, request, request.PathValue("sceneId")) {
		return
	}
	limit, err := parseCatalogLimit(request.URL.Query().Get("limit"))
	if err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_metadata_request", "The marker review page size is not valid.")
		return
	}
	items, err := handler.metadataStore.ListProviderMarkers(request.Context(), request.PathValue("providerId"),
		request.PathValue("sceneId"), strings.TrimSpace(request.URL.Query().Get("status")), limit)
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *Handler) listMetadataMatchCandidates(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) {
		return
	}
	entityID := strings.TrimSpace(request.URL.Query().Get("entityId"))
	if entityID == "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_metadata_request", "An entity ID is required.")
		return
	}
	items, err := handler.matchReview.Candidates(request.Context(), metadataservice.CandidateQuery{
		ProviderID: request.PathValue("providerId"), EntityID: entityID,
		Status: strings.TrimSpace(request.URL.Query().Get("status")),
		Kind:   strings.TrimSpace(request.URL.Query().Get("kind")),
	})
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	for index := range items {
		setReviewLinkSourcesForRequest(request, &items[index], isAdministrativePrincipal(principal))
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func setReviewLinkSourcesForRequest(request *http.Request, item *metadataservice.ReviewCandidate, admin bool) {
	for index := range item.LocalEntities {
		entity := &item.LocalEntities[index]
		if !admin {
			entity.LinkSource = nil
		} else if entity.LinkSource != nil {
			entity.LinkSource = sceneLinkSourceForRequest(request, *entity.LinkSource)
		}
	}
}

func (handler *Handler) getMetadataMatchCandidateImage(response http.ResponseWriter, request *http.Request) {
	_, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) {
		return
	}
	image, err := handler.matchReview.CandidateImage(request.Context(), request.PathValue("providerId"),
		request.PathValue("candidateId"))
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	response.Header().Set("Content-Type", image.ContentType)
	response.Header().Set("Cache-Control", "private, max-age=300")
	response.Header().Set("X-Content-Type-Options", "nosniff")
	response.WriteHeader(http.StatusOK)
	_, _ = response.Write(image.Data)
}

func (handler *Handler) reviewMetadataMatchCandidate(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) {
		return
	}
	var body metadataMatchReviewRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	item, err := handler.matchReview.Decide(request.Context(), metadataservice.ReviewDecision{
		ProviderID: request.PathValue("providerId"), CandidateID: request.PathValue("candidateId"),
		Decision: body.Decision, EntityID: body.EntityID, Actor: principal.Subject,
	})
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	setReviewLinkSourcesForRequest(request, &item, isAdministrativePrincipal(principal))
	writeJSON(response, http.StatusOK, item)
}

func (handler *Handler) reviewProviderMarkers(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.metadataProviderBelongsToLibrary(response, request) ||
		!handler.metadataSceneBelongsToLibrary(response, request, request.PathValue("sceneId")) {
		return
	}
	var body providerMarkerReviewRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	items, err := handler.metadataStore.ReviewProviderMarkers(request.Context(), storage.ReviewProviderMarkersParams{
		ProviderID: request.PathValue("providerId"), SceneID: request.PathValue("sceneId"), Policy: body.Policy,
		ExternalIDs: body.ExternalIDs, Actor: principal.Subject,
	})
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *Handler) getEntityMetadata(response http.ResponseWriter, request *http.Request) {
	_, ok := handler.requireMetadata(response, request, CommandReadCatalogScene)
	if !ok || !handler.catalogEntityBelongsToLibrary(response, request, request.PathValue("entityId")) {
		return
	}
	field := strings.TrimSpace(request.URL.Query().Get("field"))
	if field == "" || len(field) > 80 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_metadata_request", "A valid metadata field is required.")
		return
	}
	claims, err := handler.metadataStore.ListMetadataClaims(request.Context(), request.PathValue("entityId"), field)
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	resolution, err := handler.metadataStore.ResolveMetadataField(request.Context(), request.PathValue("entityId"), field)
	var resolutionResponse any
	if errors.Is(err, storage.ErrMetadataResolutionNotFound) {
		resolutionResponse = nil
	} else if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	} else {
		resolutionResponse = toMetadataResolutionResponse(resolution)
	}
	history, err := handler.metadataStore.ListMetadataOverrideHistory(request.Context(), request.PathValue("entityId"), field)
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	claimResponses := make([]metadataClaimResponse, len(claims))
	for index, claim := range claims {
		claimResponses[index] = toMetadataClaimResponse(claim)
	}
	overrides := make([]map[string]any, len(history))
	for index, override := range history {
		overrides[index] = map[string]any{"id": override.ID, "field": override.Field, "value": override.ValueJSON,
			"actor": override.Actor, "createdAt": override.CreatedAt, "clearedAt": override.ClearedAt,
			"clearedBy": stringPointerOrNil(override.ClearedBy)}
	}
	writeJSON(response, http.StatusOK, map[string]any{"claims": claimResponses,
		"resolution": resolutionResponse, "overrideHistory": overrides})
}

func (handler *Handler) setEntityMetadataOverride(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.catalogEntityBelongsToLibrary(response, request, request.PathValue("entityId")) {
		return
	}
	var body metadataOverrideRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	_, resolution, err := handler.metadataStore.SetMetadataOverride(request.Context(), storage.SetMetadataOverrideParams{
		EntityID: request.PathValue("entityId"), Field: request.PathValue("field"), ValueJSON: body.Value,
		Actor: principal.Subject,
	})
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toMetadataResolutionResponse(resolution))
}

func (handler *Handler) clearEntityMetadataOverride(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireMetadata(response, request, CommandManageCatalog)
	if !ok || !handler.catalogEntityBelongsToLibrary(response, request, request.PathValue("entityId")) {
		return
	}
	resolution, err := handler.metadataStore.ClearMetadataOverride(request.Context(), request.PathValue("entityId"),
		request.PathValue("field"), principal.Subject)
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return
	}
	if resolution == nil {
		// Cleared, and no eligible provider claim resolves the field.
		response.WriteHeader(http.StatusNoContent)
		return
	}
	writeJSON(response, http.StatusOK, toMetadataResolutionResponse(*resolution))
}

func (handler *Handler) requireMetadata(response http.ResponseWriter, request *http.Request, command Command) (Principal, bool) {
	principal, err := handler.authorizePrincipal(request, command)
	if err != nil {
		writeAuthorizationError(response, request, err)
		return Principal{}, false
	}
	return principal, true
}

func (handler *Handler) metadataProviderBelongsToLibrary(response http.ResponseWriter, request *http.Request) bool {
	_, ok := handler.metadataProviderInLibrary(response, request)
	return ok
}

func (handler *Handler) metadataProviderInLibrary(response http.ResponseWriter, request *http.Request) (storage.MetadataProvider, bool) {
	provider, err := handler.metadataStore.GetMetadataProvider(request.Context(), request.PathValue("providerId"))
	if err == nil && provider.LibraryID != request.PathValue("libraryId") {
		err = storage.ErrMetadataProviderNotFound
	}
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return storage.MetadataProvider{}, false
	}
	return provider, true
}

func (handler *Handler) catalogEntityBelongsToLibrary(response http.ResponseWriter, request *http.Request, entityID string) bool {
	graph, err := handler.catalogEntities.GetCatalogEntityGraph(request.Context(), entityID)
	if err == nil && graph.Entity.LibraryID != request.PathValue("libraryId") {
		err = storage.ErrCatalogEntityNotFound
	}
	if err != nil {
		handler.writeMetadataError(response, request, err)
		return false
	}
	return true
}

func (handler *Handler) metadataTargetBelongsToLibrary(response http.ResponseWriter, request *http.Request, provider storage.MetadataProvider, targetID string) bool {
	graph, err := handler.catalogEntities.GetCatalogEntityGraph(request.Context(), targetID)
	if err == nil {
		if graph.Entity.LibraryID == request.PathValue("libraryId") {
			if provider.RequiresFilm() && !provider.IsTMDBPerson(string(graph.Entity.Kind)) {
				writeAPIError(response, request, http.StatusBadRequest, "invalid_job_request", "TMDB metadata is available only for films and performers.")
				return false
			}
			return true
		}
		writeAPIError(response, request, http.StatusNotFound, "metadata_not_found", "The requested metadata resource was not found.")
		return false
	}
	if !errors.Is(err, storage.ErrCatalogEntityNotFound) {
		handler.writeMetadataError(response, request, err)
		return false
	}
	scene, ok := handler.metadataSceneInLibrary(response, request, targetID)
	if ok && provider.RequiresFilm() && scene.Scene.ContentType != "film" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_job_request", "TMDB metadata is available only for films and performers.")
		return false
	}
	return ok
}

func (handler *Handler) metadataSceneBelongsToLibrary(response http.ResponseWriter, request *http.Request, sceneID string) bool {
	_, ok := handler.metadataSceneInLibrary(response, request, sceneID)
	return ok
}

func (handler *Handler) metadataSceneInLibrary(response http.ResponseWriter, request *http.Request, sceneID string) (storage.CanonicalSceneGraph, bool) {
	graph, err := handler.canonicalScenes.GetCanonicalSceneGraph(request.Context(), sceneID)
	if err == nil && graph.Scene.LibraryID != request.PathValue("libraryId") {
		err = storage.ErrSceneNotFound
	}
	if err != nil {
		if errors.Is(err, storage.ErrSceneNotFound) {
			writeAPIError(response, request, http.StatusNotFound, "metadata_not_found", "The requested metadata resource was not found.")
		} else {
			handler.writeMetadataError(response, request, err)
		}
		return storage.CanonicalSceneGraph{}, false
	}
	return graph, true
}

func (handler *Handler) writeMetadataError(response http.ResponseWriter, request *http.Request, err error) {
	if writePerformerIdentityConflict(response, request, err) {
		return
	}
	switch {
	case errors.Is(err, storage.ErrMetadataProviderNotFound), errors.Is(err, storage.ErrMetadataResolutionNotFound),
		errors.Is(err, storage.ErrMetadataOverrideNotFound), errors.Is(err, storage.ErrMetadataMatchNotFound),
		errors.Is(err, storage.ErrCatalogEntityNotFound), errors.Is(err, metadataservice.ErrMatchCandidateNotFound):
		writeAPIError(response, request, http.StatusNotFound, "metadata_not_found", "The requested metadata resource was not found.")
	case errors.Is(err, storage.ErrMetadataProviderInvalid), errors.Is(err, storage.ErrMetadataClaimInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_metadata_request", "The metadata request is not valid.")
	case errors.Is(err, storage.ErrStudioMetadataRefreshTooLarge):
		writeAPIError(response, request, http.StatusUnprocessableEntity, "studio_refresh_too_large", "This studio has too many scenes to force-refresh at once.")
	case errors.Is(err, storage.ErrStudioFingerprintTooLarge):
		writeAPIError(response, request, http.StatusUnprocessableEntity, "studio_fingerprint_too_large", "This studio has too many scenes missing fingerprints to queue at once.")
	case errors.Is(err, storage.ErrMetadataDiscoveryUnsupported):
		writeAPIError(response, request, http.StatusUnprocessableEntity, "metadata_discovery_unsupported",
			"This provider does not search for scenes.")
	case errors.Is(err, storage.ErrMetadataProviderNotEnabled):
		writeAPIError(response, request, http.StatusConflict, "metadata_provider_not_enabled",
			"Enable this provider and its outbound access before searching existing scenes.")
	case errors.Is(err, storage.ErrMetadataMatchOwned):
		writeAPIError(response, request, http.StatusConflict, "metadata_match_owned", "This provider result is already matched to another entity.")
	case errors.Is(err, storage.ErrMetadataMatchStale):
		writeAPIError(response, request, http.StatusConflict, "metadata_match_stale",
			"This scene's studio changed since the review was recorded. Check the scene's studio, then decide again.")
	case errors.Is(err, storage.ErrMetadataMatchAmbiguous):
		writeAPIError(response, request, http.StatusConflict, "metadata_match_ambiguous",
			"Several local studios have this name. Merge them, or set the scene's studio directly.")
	case errors.Is(err, metadataservice.ErrOutboundDisabled):
		writeAPIError(response, request, http.StatusConflict, "metadata_outbound_disabled", "Outbound access is disabled for this provider.")
	case errors.Is(err, metadataservice.ErrAmbiguousMatch):
		writeAPIError(response, request, http.StatusConflict, "metadata_match_review_required", "The provider returned an ambiguous match that requires review.")
	case errors.Is(err, metadataservice.ErrContentIneligible), errors.Is(err, metadataservice.ErrUnsupportedDefinition):
		writeAPIError(response, request, http.StatusUnprocessableEntity, "metadata_provider_ineligible", "This provider cannot process the requested content.")
	case errors.Is(err, metadataservice.ErrPluginUpgradeRequired):
		writeAPIError(response, request, http.StatusServiceUnavailable, "metadata_plugin_upgrade_required",
			"This provider's plugin must be upgraded before it can do this.")
	case errors.Is(err, metadataservice.ErrPluginUpdateApprovalRequired):
		writeAPIError(response, request, http.StatusServiceUnavailable, "metadata_plugin_update_required",
			"This provider's API Key needs its plugin's update. Approve the update in Plugins.")
	case errors.Is(err, metadataservice.ErrPluginUnavailable):
		writeAPIError(response, request, http.StatusServiceUnavailable, "metadata_plugin_unavailable",
			"This provider needs its plugin installed and enabled.")
	case errors.Is(err, metadataservice.ErrResultTooLarge), errors.Is(err, metadataservice.ErrInvalidResult),
		errors.Is(err, metadataservice.ErrProviderFailed):
		writeAPIError(response, request, http.StatusBadGateway, "metadata_provider_failed", "The metadata provider did not return a usable result.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The metadata operation could not be completed.")
	}
}

// metadataProviderResponse adds the plugin readiness a plugin-backed provider
// needs. A provider reports a plugin exactly when it names one (storage gives
// only plugin-backed providers a plugin ID). A failed or empty readiness
// lookup reports the plugin as not installed rather than hiding the provider.
func (handler *Handler) metadataProviderResponse(ctx context.Context, provider storage.MetadataProvider) metadataProviderResponse {
	value := toMetadataProviderResponse(provider)
	if value.PluginID == nil {
		return value
	}
	value.Plugin = &metadataProviderPluginResponse{ID: provider.PluginID, State: extensions.MetadataPluginNotInstalled,
		Contracts: []string{}}
	status, err := handler.metadataSetup.PluginStatus(ctx, provider)
	if err == nil && status != nil {
		value.Plugin.State, value.Plugin.Version = status.State, stringPointerOrNil(status.Version)
		value.Plugin.Contracts = append([]string{}, status.Contracts...)
		value.Plugin.ProviderEndpointHosts = status.ProviderEndpointHosts
	}
	if counter, ok := handler.metadataStore.(sceneCoverHoldCounter); ok &&
		value.Plugin.State != extensions.MetadataPluginReady {
		if held, err := counter.CountSceneCoversHeldByProvider(ctx, provider.ID); err == nil && held > 0 {
			value.Plugin.HeldSceneCovers = &held
			value.Plugin.HeldSceneCoversFix = heldSceneCoversFix(provider.Name, provider.PluginID,
				value.Plugin.State, held)
		}
	}
	return value
}

// sceneCoverHoldCounter counts the scenes a provider's frame-cover hold
// keeps waiting (storage.Database).
type sceneCoverHoldCounter interface {
	CountSceneCoversHeldByProvider(ctx context.Context, providerID string) (int64, error)
}

func toMetadataProviderResponse(provider storage.MetadataProvider) metadataProviderResponse {
	return metadataProviderResponse{ID: provider.ID, LibraryID: provider.LibraryID, Key: provider.Key,
		Name: provider.Name, Version: provider.Version, Endpoint: provider.Endpoint, Adapter: provider.Adapter,
		PluginID:       stringPointerOrNil(provider.PluginID),
		ContentProfile: provider.ContentProfile, ImageHosts: append([]string{}, provider.ImageHosts...),
		AllowedFields: append([]string(nil), provider.AllowedFields...), Enabled: provider.Enabled,
		OutboundEnabled: provider.OutboundEnabled, IncludeDrafts: provider.IncludeDrafts,
		IncludeFingerprints: provider.IncludeFingerprints, SecretConfigured: provider.SecretReference != "",
		TimeoutMS: provider.Timeout.Milliseconds(), MaxRetries: provider.MaxRetries,
		MaxResultBytes: provider.MaxResultBytes, RequestBudget: provider.RequestBudget,
		AutoGalleryPull: provider.AutoGalleryPull, RefreshIntervalHours: provider.RefreshIntervalHours,
		RefreshPolicy:   provider.RefreshPolicy,
		RetentionPolicy: "permanent", TermsAcceptedAt: provider.TermsAcceptedAt,
		SceneDiscovery:          provider.Capabilities().SceneDiscovery,
		HoldUntil:               activeProviderHold(provider.HoldUntil, time.Now()),
		LocalNetworkConfirmedAt: provider.Connection.LocalNetworkConfirmedAt,
		ConnectionOptions:       append([]string{}, provider.Connection.Options...),
		Attribution:             provider.Attribution(), HostGrants: metadataProviderHostGrants(provider),
		CreatedAt: provider.CreatedAt, UpdatedAt: provider.UpdatedAt}
}

// activeProviderHold is the hold's end while it is in force, else nil.
func activeProviderHold(until *time.Time, now time.Time) *time.Time {
	if until == nil || !until.After(now) {
		return nil
	}
	value := until.UTC()
	return &value
}

func metadataProviderHostGrants(provider storage.MetadataProvider) []metadataProviderHostGrantResponse {
	grants := []metadataProviderHostGrantResponse{}
	for _, candidate := range provider.ProviderHostCandidates() {
		grant := metadataProviderHostGrantResponse{Host: candidate.Host, Role: candidate.Role}
		for _, approval := range provider.HostApprovals {
			if approval.Host == candidate.Host && approval.Role == candidate.Role {
				approvedAt, approvedBy := approval.ApprovedAt, approval.ApprovedBy
				grant.Approved, grant.ApprovedAt, grant.ApprovedBy = true, &approvedAt, &approvedBy
			}
		}
		grants = append(grants, grant)
	}
	return grants
}

func toMetadataResolutionResponse(resolution storage.MetadataResolution) map[string]any {
	return map[string]any{"entityId": resolution.EntityID, "field": resolution.Field,
		"source": resolution.Source, "providerKey": resolution.ProviderKey,
		"providerVersion": resolution.ProviderVersion, "claimId": resolution.ClaimID,
		"overrideId": resolution.OverrideID, "value": resolution.ValueJSON,
		"confidence": resolution.Confidence, "authority": resolution.Authority,
		"candidateCount": resolution.CandidateCount, "observedAt": resolution.ObservedAt,
		"reason": resolution.Reason}
}

func stringPointerOrNil(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// writeProviderHeld refuses a run for a held provider and says, in
// Retry-After, how long the hold has left.
func writeProviderHeld(response http.ResponseWriter, request *http.Request, until time.Time) {
	seconds := int64(math.Ceil(time.Until(until).Seconds()))
	response.Header().Set("Retry-After", strconv.FormatInt(max(seconds, 1), 10))
	writeAPIError(response, request, http.StatusServiceUnavailable, "metadata_provider_held",
		"The metadata provider asked Core to wait. Try again after "+until.UTC().Format(time.RFC3339)+".")
}

// heldSceneCoversFixResponse is the fix for a provider whose plugin is not
// ready while it holds scene covers: a stable code
// for clients to word, and the message in English naming the provider.
type heldSceneCoversFixResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func heldSceneCoversFix(providerName, pluginID, state string, held int64) *heldSceneCoversFixResponse {
	covers, them := strconv.FormatInt(held, 10)+" scene covers", "them"
	if held == 1 {
		covers, them = "1 scene cover", "it"
	}
	holds := providerName + " holds " + covers + " because its plugin " + pluginID
	releases := " Turning " + providerName + " off also releases " + them + "."
	switch state {
	case extensions.MetadataPluginNotInstalled:
		return &heldSceneCoversFixResponse{Code: "reinstall_plugin_or_turn_off_provider",
			Message: holds + " is not installed. Reinstall the plugin, or turn " + providerName + " off to release " +
				them + "."}
	case extensions.MetadataPluginDisabled:
		return &heldSceneCoversFixResponse{Code: "enable_plugin",
			Message: holds + " is disabled. Enable the plugin." + releases}
	case extensions.MetadataPluginIncompatible:
		return &heldSceneCoversFixResponse{Code: "grant_http_fetch_or_update_plugin",
			Message: holds + " cannot fetch metadata. Grant it http.fetch, or update or replace the plugin." + releases}
	}
	return nil
}
