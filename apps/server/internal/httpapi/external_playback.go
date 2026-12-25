package httpapi

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const externalPlayerTask = "external-player"

// Deliberately expose only catalog reads to the planner: external direct-file
// grants do not enqueue HLS packaging or create a browser playback session.
type externalPlaybackCatalog struct{ playback.Catalog }

// Capability links are intentionally process-local: restarting fails closed.
// Only digests index grants; neither tokens nor URLs are logged or persisted.
type externalPlaybackState struct {
	mu     sync.Mutex
	origin string
	grants map[[32]byte]externalPlaybackGrant
	now    func() time.Time
}

// ExternalPlaybackOptions configures the host at startup. Now is an optional
// clock boundary for deterministic expiry verification; production uses UTC time.
type ExternalPlaybackOptions struct {
	PublicOrigin string
	Now          func() time.Time
}
type externalPlaybackGrant struct {
	id, targetID, targetRevision, libraryID, sceneID, renditionID, blobID, xrMode string
	principal                                                                     Principal
	plan                                                                          playback.Plan
	descriptor                                                                    json.RawMessage
	expiresAt                                                                     time.Time
}
type playbackTarget struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}
type externalPlayerProfile struct {
	Name         string                      `json:"name"`
	Scheme       string                      `json:"scheme"`
	Capabilities playbackCapabilitiesRequest `json:"capabilities"`
}

// configure accepts only an administrator-configured HTTPS origin. Empty
// disables this host capability. Host and forwarded headers are never trusted.
func (state *externalPlaybackState) configure(options ExternalPlaybackOptions) error {
	origin := options.PublicOrigin
	if origin != "" {
		parsed, err := url.Parse(origin)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" || parsed.User != nil ||
			(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
			return errors.New("external playback requires an HTTPS public origin without credentials, path, query or fragment")
		}
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	state.origin = strings.TrimSuffix(origin, "/")
	state.grants = make(map[[32]byte]externalPlaybackGrant)
	state.now = options.Now
	if state.now == nil {
		state.now = time.Now
	}
	return nil
}

func externalTargetRevision(item extensions.Installation) string {
	return item.Digest + ":" + item.UpdatedAt.Format(time.RFC3339Nano)
}

func (handler *Handler) externalTargets(request *http.Request) ([]extensions.Installation, error) {
	items := []extensions.Installation{}
	if handler.extensions == nil || handler.externalPlayback.origin == "" {
		return items, nil
	}
	installed, err := handler.extensions.List(request.Context())
	if err != nil {
		return nil, err
	}
	for _, item := range installed {
		if item.State == extensions.StateEnabled && containsValue(item.Manifest.Tasks, externalPlayerTask) &&
			containsExternalPermission(item.GrantedPermissions, extensions.PermissionTasksRun) {
			items = append(items, item)
		}
	}
	return items, nil
}

func containsExternalPermission(values []extensions.Permission, wanted extensions.Permission) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func (handler *Handler) invokeExternalPlayer(request *http.Request, id string, principal Principal, payload any) (json.RawMessage, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	role := "user"
	if isAdministrativePrincipal(principal) {
		role = "admin"
	}
	result, err := handler.extensions.InvokeCapability(request.Context(), id, "task", externalPlayerTask,
		extensions.Invocation{Method: http.MethodPost, Subject: principal.Subject, Role: role, Payload: encoded})
	if err != nil || !result.OK || !json.Valid(result.Payload) || len(result.Payload) > 65536 {
		return nil, errors.New("external player unavailable")
	}
	return result.Payload, nil
}

func (handler *Handler) listPlaybackTargets(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "private, no-store")
	installed, err := handler.externalTargets(request)
	if err != nil {
		writeAPIError(response, request, 503, "external_player_unavailable", "External players could not be loaded.")
		return
	}
	items := []playbackTarget{}
	for _, item := range installed {
		items = append(items, playbackTarget{ID: item.Manifest.ID, Name: item.Manifest.Name})
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

var externalSchemePattern = regexp.MustCompile(`^[a-z][a-z0-9+.-]{1,30}$`)

func (handler *Handler) createExternalPlayback(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "private, no-store")
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return
	}
	// A copied device token is not exchanged for an anonymous grant. Native API clients
	// retain their existing authenticated playback flow.
	if !isAccountSession(principal) {
		writeAPIError(response, request, 403, "external_playback_denied", "Sign in to launch an external player.")
		return
	}
	var input struct {
		TargetID       string `json:"targetId"`
		EditionID      string `json:"editionId"`
		PresentationID string `json:"presentationId"`
		RenditionID    string `json:"renditionId"`
		XRMode         string `json:"xrMode"`
	}
	if decodeJSONBody(response, request, &input) != nil || (input.XRMode != "" && input.XRMode != "theater" && input.XRMode != "immersive") {
		writeAPIError(response, request, 400, "invalid_request", "The external playback request is invalid.")
		return
	}
	// Clients from before the plugin ID move name the target by its legacy ID.
	input.TargetID = handler.resolvePluginID(request.Context(), input.TargetID)
	items, err := handler.externalTargets(request)
	if err != nil {
		writeAPIError(response, request, 503, "external_player_unavailable", "External playback is unavailable.")
		return
	}
	var selected *extensions.Installation
	for i := range items {
		if items[i].Manifest.ID == input.TargetID {
			selected = &items[i]
			break
		}
	}
	if selected == nil {
		writeAPIError(response, request, 404, "external_player_not_found", "The external player is not enabled.")
		return
	}
	payload, err := handler.invokeExternalPlayer(request, input.TargetID, principal, map[string]string{"operation": "describe"})
	var profile externalPlayerProfile
	if err != nil || json.Unmarshal(payload, &profile) != nil || !externalSchemePattern.MatchString(profile.Scheme) ||
		containsValue([]string{"javascript", "data", "vbscript", "file", "http", "https", "intent", "blob"}, profile.Scheme) {
		writeAPIError(response, request, 409, "external_player_unsupported", "The external player returned an unsupported launch profile.")
		return
	}
	profile.Capabilities.AllowTranscode, profile.Capabilities.AllowRemux = false, false
	// Apply protocol-device policy, not the browser's device-class header.
	request = request.Clone(request.Context())
	request.Header.Set(clientDeviceClassHeader, "protocol")
	plan, ok := handler.resolvePlaybackInput(response, request, principal, playbackPlanRequest{
		EditionID: input.EditionID, PresentationID: input.PresentationID, RenditionID: input.RenditionID,
		DeliveryMode: "external", RenditionClass: "stream", XRMode: input.XRMode, Capabilities: &profile.Capabilities,
	}, playback.New(externalPlaybackCatalog{handler.canonicalScenes}, nil))
	if !ok {
		return
	}
	handler.queueSceneOpenLookups(request, plan.SceneID)
	// Native adapters receive an unchanged file, never a transformed/derived plan.
	defaultRendering := storage.NormalizePresentationRendering(storage.Presentation{Projection: plan.Presentation.Projection,
		StereoLayout: plan.Presentation.StereoLayout, EyeOrder: plan.Presentation.EyeOrder, LensProfile: plan.Presentation.LensProfile,
		HorizontalFOV: plan.Presentation.HorizontalFOV, VerticalFOV: plan.Presentation.VerticalFOV})
	if plan.Intent != playback.IntentDirect || plan.Rendition.Container != "mp4" ||
		(plan.Presentation.ViewMode != playback.ViewModeNative && plan.Presentation.ViewMode != playback.ViewModeImmersive) ||
		!reflect.DeepEqual(plan.Presentation.Rendering, defaultRendering) {
		writeAPIError(response, request, 409, "external_media_unsupported", "This media needs conversion. Use Web playback.")
		return
	}
	graph, err := handler.canonicalScenes.GetCanonicalSceneGraph(request.Context(), plan.SceneID)
	if err != nil {
		writeAPIError(response, request, 404, "scene_not_found", "The scene was not found.")
		return
	}
	location, err := handler.playbackSessions.ResolveRenditionOriginal(request.Context(), plan.SceneID, plan.Rendition.ID)
	if err != nil {
		writeAPIError(response, request, 404, "media_not_found", "Media content was not found.")
		return
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		writeAPIError(response, request, 503, "external_player_unavailable", "External playback is unavailable.")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	digest := sha256.Sum256([]byte(token))
	id := hex.EncodeToString(digest[:16])
	base := handler.externalPlayback.origin + "/api/v1/playback-grants/" + token
	converted := toPlaybackPlanResponse(plan)
	descriptor, err := handler.invokeExternalPlayer(request, input.TargetID, principal, map[string]any{
		"operation": "descriptor", "sceneId": plan.SceneID, "title": graph.Scene.Title, "mediaUrl": base + "/media.mp4",
		// The scene's stable number, so a DeoVR plugin sends the id the DeoVR library does.
		"numericId":    handler.sceneNumericID(request.Context(), plan.SceneID),
		"presentation": converted.Presentation, "rendition": converted.Rendition,
	})
	if err != nil {
		writeAPIError(response, request, 409, "external_media_unsupported", "This media is not supported by the external player. Use Web playback.")
		return
	}
	now := handler.externalPlayback.now().UTC()
	lifetime := max(time.Hour, time.Duration(plan.Rendition.DurationMS)*time.Millisecond+30*time.Minute)
	lifetime = min(lifetime, 6*time.Hour)
	xrMode := input.XRMode
	if xrMode == "" {
		xrMode = "theater"
	}
	grant := externalPlaybackGrant{id: id, targetID: input.TargetID, targetRevision: externalTargetRevision(*selected),
		libraryID: graph.Scene.LibraryID, sceneID: plan.SceneID, renditionID: plan.Rendition.ID, blobID: location.BlobID,
		xrMode: xrMode, principal: principal, plan: plan, descriptor: descriptor, expiresAt: now.Add(lifetime)}
	handler.externalPlayback.mu.Lock()
	owned := 0
	// The soonest expiry that frees a slot, as for device links.
	var ownFreed, anyFreed time.Time
	for key, item := range handler.externalPlayback.grants {
		if !item.expiresAt.After(now) {
			delete(handler.externalPlayback.grants, key)
			continue
		}
		if anyFreed.IsZero() || item.expiresAt.Before(anyFreed) {
			anyFreed = item.expiresAt
		}
		if item.principal.Subject == principal.Subject {
			owned++
			if ownFreed.IsZero() || item.expiresAt.Before(ownFreed) {
				ownFreed = item.expiresAt
			}
		}
	}
	if owned >= 4 || len(handler.externalPlayback.grants) >= 1024 {
		handler.externalPlayback.mu.Unlock()
		freed := anyFreed
		if owned >= 4 {
			freed = ownFreed
		}
		writeRetryAfter(response, freed.Sub(now))
		writeAPIError(response, request, 429, "external_playback_limit", "Stop an existing external playback session before starting another.")
		return
	}
	handler.externalPlayback.grants[digest] = grant
	handler.externalPlayback.mu.Unlock()
	// Accepted: the played rendition gets its preview, scrubber and cover.
	// A launch refused above, for conversion or a limit,
	// asks for nothing.
	handler.requestSceneOpenAssets(request, jobservice.SceneOpenAssetRequest{LibraryID: grant.libraryID,
		SceneID: grant.sceneID, RenditionID: grant.renditionID, BlobID: grant.blobID})
	writeJSON(response, http.StatusCreated, map[string]any{"id": id, "launchUrl": profile.Scheme + "://" + base + "/video.json", "expiresAt": grant.expiresAt})
}

func (handler *Handler) externalGrant(response http.ResponseWriter, request *http.Request) (externalPlaybackGrant, bool) {
	response.Header().Set("Cache-Control", "private, no-store")
	response.Header().Set("Referrer-Policy", "no-referrer")
	token := request.PathValue("grant")
	digest := sha256.Sum256([]byte(token))
	handler.externalPlayback.mu.Lock()
	grant, ok := handler.externalPlayback.grants[digest]
	handler.externalPlayback.mu.Unlock()
	if len(token) != 43 || !ok || !grant.expiresAt.After(handler.externalPlayback.now()) {
		writeAPIError(response, request, 404, "playback_not_found", "The playback link is unavailable. Launch again from the scene page.")
		return externalPlaybackGrant{}, false
	}
	items, err := handler.externalTargets(request)
	enabled := false
	for _, item := range items {
		if item.Manifest.ID == grant.targetID && externalTargetRevision(item) == grant.targetRevision {
			enabled = true
			break
		}
	}
	request.Header.Set(clientDeviceClassHeader, "protocol")
	policy, policyErr := handler.resolveClientPolicy(request, grant.principal, grant.libraryID, "protocol")
	if (err != nil || enabled && policyErr != nil) && clientClosedRequest(request) {
		writeClientClosedRequest(response, request)
		return externalPlaybackGrant{}, false
	}
	if err != nil || !enabled || policyErr != nil || !policy.Rules.ExternalPlaybackAllowed ||
		!containsValue(policy.Rules.AllowedRenditionClasses, "stream") || !clientXRModeAllowed(grant.xrMode, policy.Rules) ||
		grant.plan.Rendition.Width > policy.Rules.MaxPlaybackWidth || grant.plan.Rendition.Height > policy.Rules.MaxPlaybackHeight ||
		grant.plan.Rendition.Bitrate > policy.Rules.MaxPlaybackBitrate {
		handler.externalPlayback.mu.Lock()
		delete(handler.externalPlayback.grants, digest)
		handler.externalPlayback.mu.Unlock()
		writeAPIError(response, request, 404, "playback_not_found", "The playback link is unavailable. Launch again from the scene page.")
		return externalPlaybackGrant{}, false
	}
	return grant, true
}

func (handler *Handler) serveExternalDescriptor(response http.ResponseWriter, request *http.Request) {
	grant, ok := handler.externalGrant(response, request)
	if !ok {
		return
	}
	response.Header().Set("Content-Type", "application/json")
	if request.Method != http.MethodHead {
		_, _ = response.Write(grant.descriptor)
	}
}

func (handler *Handler) serveExternalMedia(response http.ResponseWriter, request *http.Request) {
	grant, ok := handler.externalGrant(response, request)
	if !ok {
		return
	}
	location, err := handler.playbackSessions.ResolveRenditionOriginal(request.Context(), grant.sceneID, grant.renditionID)
	if err != nil || location.BlobID != grant.blobID {
		writeAPIError(response, request, 404, "media_not_found", "Media content was not found.")
		return
	}
	response.Header().Set("Content-Type", "video/mp4")
	response.Header().Set("Content-Disposition", `inline; filename="video.mp4"`)
	handler.serveMedia(func() {
		handler.servePrivateRootFileVersion(response, request, location.SourceRoot, location.RelativePath, &location)
	})
}

func (handler *Handler) revokeExternalPlayback(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return
	}
	if !isAccountSession(principal) {
		writeAPIError(response, request, 403, "external_playback_denied", "Sign in to manage external playback.")
		return
	}
	response.Header().Set("Cache-Control", "private, no-store")
	handler.externalPlayback.mu.Lock()
	defer handler.externalPlayback.mu.Unlock()
	for key, grant := range handler.externalPlayback.grants {
		if grant.id == request.PathValue("grantId") && grant.principal.Subject == principal.Subject {
			delete(handler.externalPlayback.grants, key)
			response.WriteHeader(http.StatusNoContent)
			return
		}
	}
	writeAPIError(response, request, 404, "playback_not_found", "The external playback session was not found.")
}

// Only non-secret handles are discoverable. A viewer can revoke grants after
// navigation or refresh without persisting/recovering any bearer URL in Web.
func (handler *Handler) listExternalPlayback(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return
	}
	if !isAccountSession(principal) {
		writeAPIError(response, request, 403, "external_playback_denied", "Sign in to manage external playback.")
		return
	}
	response.Header().Set("Cache-Control", "private, no-store")
	type handle struct {
		ID        string    `json:"id"`
		TargetID  string    `json:"targetId"`
		SceneID   string    `json:"sceneId"`
		ExpiresAt time.Time `json:"expiresAt"`
	}
	items := []handle{}
	handler.externalPlayback.mu.Lock()
	for digest, grant := range handler.externalPlayback.grants {
		if !grant.expiresAt.After(handler.externalPlayback.now()) {
			delete(handler.externalPlayback.grants, digest)
		} else if grant.principal.Subject == principal.Subject {
			items = append(items, handle{grant.id, grant.targetID, grant.sceneID, grant.expiresAt})
		}
	}
	handler.externalPlayback.mu.Unlock()
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}
