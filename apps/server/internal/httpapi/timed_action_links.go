package httpapi

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/confinedfile"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Device links grant access to one session script and expire on restart.
const (
	timedActionLinkLifetime  = 10 * time.Minute
	timedActionLinksPerOwner = 8
	timedActionLinksMaximum  = 1024
	timedActionLinkMaxBytes  = 8 << 20
)

type timedActionLinkState struct {
	mu    sync.Mutex
	links map[[32]byte]timedActionLink
	now   func() time.Time
}

type timedActionLink struct {
	sessionID, resourceID, deviceClass string
	principal                          Principal
	expiresAt                          time.Time
}

type timedActionLinkResponse struct {
	URL       string    `json:"url"`
	CSVURL    string    `json:"csvUrl"`
	ExpiresAt time.Time `json:"expiresAt"`
}

func (state *timedActionLinkState) clock() time.Time {
	if state.now != nil {
		return state.now().UTC()
	}
	return time.Now().UTC()
}

func (state *timedActionLinkState) revokeSession(sessionID string) {
	state.mu.Lock()
	defer state.mu.Unlock()
	for key, link := range state.links {
		if link.sessionID == sessionID {
			delete(state.links, key)
		}
	}
}

func (handler *Handler) createTimedActionLink(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "private, no-store")
	principal, authorized := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !authorized {
		return
	}
	session, ownerDigest, allowAnyOwner, err := handler.visiblePlaybackSession(request.Context(), principal,
		request.PathValue("sessionId"))
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback resource was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback resource could not be resolved.")
		return
	}
	if !handler.requirePlaybackSessionPolicy(response, request, principal, session) {
		return
	}
	resource, err := handler.playbackSessions.GetPlaybackResource(request.Context(), session.ID,
		request.PathValue("resourceId"), ownerDigest, allowAnyOwner)
	if err != nil || resource.Kind != "timed_action" || (session.Status != "ready" && session.Status != "running") {
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback resource was not found.")
		return
	}
	policy, err := handler.resolveClientPolicy(request, principal, session.LibraryID, "")
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "The effective client policy is unavailable.")
		return
	}
	if !policy.Rules.InteractiveDevicesAllowed {
		writeAPIError(response, request, http.StatusForbidden, "interactive_devices_disabled_by_policy", "The effective server policy does not allow interactive-device resources.")
		return
	}
	handler.externalPlayback.mu.Lock()
	origin := handler.externalPlayback.origin
	handler.externalPlayback.mu.Unlock()
	if origin == "" {
		writeAPIError(response, request, http.StatusConflict, "device_link_unavailable", "This server has no public address for device links.")
		return
	}
	var secret [32]byte
	if _, err := rand.Read(secret[:]); err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_link_unavailable", "Device links are unavailable.")
		return
	}
	token := base64.RawURLEncoding.EncodeToString(secret[:])
	digest := sha256.Sum256([]byte(token))
	state := &handler.timedActionLinks
	now := state.clock()
	link := timedActionLink{sessionID: session.ID, resourceID: resource.ID, principal: principal,
		deviceClass: request.Header.Get(clientDeviceClassHeader), expiresAt: now.Add(timedActionLinkLifetime)}
	state.mu.Lock()
	if state.links == nil {
		state.links = make(map[[32]byte]timedActionLink)
	}
	owned := 0
	// The soonest expiry that frees a slot: the owner's own when the owner is
	// at the limit, else any link's.
	var ownFreed, anyFreed time.Time
	for key, item := range state.links {
		if !item.expiresAt.After(now) {
			delete(state.links, key)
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
	if owned >= timedActionLinksPerOwner || len(state.links) >= timedActionLinksMaximum {
		state.mu.Unlock()
		freed := anyFreed
		if owned >= timedActionLinksPerOwner {
			freed = ownFreed
		}
		writeRetryAfter(response, freed.Sub(now))
		writeAPIError(response, request, http.StatusTooManyRequests, "device_link_limit", "Too many device links are open. Try again in a few minutes.")
		return
	}
	state.links[digest] = link
	state.mu.Unlock()
	base := origin + "/api/v1/timed-action-links/" + token
	writeJSON(response, http.StatusCreated, timedActionLinkResponse{URL: base + "/script.funscript",
		CSVURL: base + "/script.csv", ExpiresAt: link.expiresAt})
}

func (handler *Handler) serveTimedActionLink(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Referrer-Policy", "no-referrer")
	response.Header().Set("X-Content-Type-Options", "nosniff")
	notFound := func() {
		response.Header().Set("Cache-Control", "no-store")
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The device link is unavailable.")
	}
	token := request.PathValue("token")
	format := request.PathValue("file")
	if len(token) != 43 || (format != "script.funscript" && format != "script.csv") ||
		strings.TrimSpace(handler.generatedAssetRoot) == "" {
		notFound()
		return
	}
	digest := sha256.Sum256([]byte(token))
	state := &handler.timedActionLinks
	state.mu.Lock()
	link, ok := state.links[digest]
	if ok && !link.expiresAt.After(state.clock()) {
		delete(state.links, digest)
		ok = false
	}
	state.mu.Unlock()
	if !ok {
		notFound()
		return
	}
	digestOwner, allowAnyOwner := playbackOwnerPolicy(link.principal)
	session, err := handler.playbackSessions.GetPlaybackSession(request.Context(), link.sessionID, digestOwner, allowAnyOwner)
	var resource storage.PlaybackResource
	if err == nil && (session.Status == "ready" || session.Status == "running") {
		resource, err = handler.playbackSessions.GetPlaybackResource(request.Context(), link.sessionID,
			link.resourceID, digestOwner, allowAnyOwner)
	} else if err == nil {
		err = storage.ErrPlaybackSessionNotFound
	}
	allowed := false
	if err == nil && resource.Kind == "timed_action" {
		var policy storage.EffectiveClientPolicy
		policy, err = handler.resolveClientPolicy(request, link.principal, session.LibraryID, link.deviceClass)
		allowed = err == nil && policy.Rules.InteractiveDevicesAllowed
	}
	if err != nil && !errors.Is(err, storage.ErrPlaybackSessionNotFound) && clientClosedRequest(request) {
		response.Header().Set("Cache-Control", "no-store")
		writeClientClosedRequest(response, request)
		return
	}
	if !allowed {
		state.mu.Lock()
		delete(state.links, digest)
		state.mu.Unlock()
		notFound()
		return
	}
	if format == "script.funscript" {
		handler.serveResolvedPlaybackResource(response, request, resource, deviceLinkCacheControl)
		return
	}
	handler.serveTimedActionCSV(response, request, resource)
}

// Links expire in minutes and can be revoked, so devices must not keep a copy.
const deviceLinkCacheControl = "private, no-store"

func (handler *Handler) serveTimedActionCSV(response http.ResponseWriter, request *http.Request,
	resource storage.PlaybackResource) {
	etag := `"csv-` + resource.ChecksumSHA256 + `"`
	response.Header().Set("Content-Type", "text/csv; charset=utf-8")
	response.Header().Set("ETag", etag)
	response.Header().Set("Cache-Control", deviceLinkCacheControl)
	if etagMatches(request.Header.Get("If-None-Match"), etag) {
		response.WriteHeader(http.StatusNotModified)
		return
	}
	payload, err := readConfinedTimedAction(handler.generatedAssetRoot, resource.StorageKey)
	if err != nil {
		response.Header().Set("Cache-Control", "no-store")
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
		return
	}
	csv, err := timedActionCSV(payload)
	if err != nil {
		response.Header().Set("Cache-Control", "no-store")
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Media content was not found.")
		return
	}
	response.Header().Set("Content-Length", strconv.Itoa(len(csv)))
	response.WriteHeader(http.StatusOK)
	if request.Method != http.MethodHead {
		_, _ = response.Write(csv)
	}
}

func readConfinedTimedAction(rootPath, relativePath string) ([]byte, error) {
	root, err := confinedfile.OpenRoot(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, info, err := confinedfile.OpenRegular(root, filepath.FromSlash(relativePath))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info.Size() > timedActionLinkMaxBytes {
		return nil, errors.New("timed-action resource exceeds its bounds")
	}
	return io.ReadAll(io.LimitReader(file, timedActionLinkMaxBytes+1))
}

func timedActionCSV(payload []byte) ([]byte, error) {
	var script struct {
		Inverted bool `json:"inverted"`
		Actions  []struct {
			At  int64 `json:"at"`
			Pos int   `json:"pos"`
		} `json:"actions"`
	}
	if err := json.Unmarshal(payload, &script); err != nil || len(script.Actions) == 0 {
		return nil, errors.New("timed-action resource is invalid")
	}
	var output bytes.Buffer
	for _, action := range script.Actions {
		position := min(100, max(0, action.Pos))
		if script.Inverted {
			position = 100 - position
		}
		output.WriteString(strconv.FormatInt(action.At, 10))
		output.WriteByte(',')
		output.WriteString(strconv.Itoa(position))
		output.WriteByte('\n')
	}
	return output.Bytes(), nil
}
