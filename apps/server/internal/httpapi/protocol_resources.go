package httpapi

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
)

// Protocol resources: images and media a protocol request names, which Core
// streams itself, with byte ranges and Core's own validators, through its
// own routes and as the request's device principal, so every policy those
// routes apply (images, original media, downloads, playback limits) applies
// unchanged. They are never passed through the plugin.

// protocolResourceTarget names one resource: a scene, or a playback
// session (by its Core-signed token) and one of its resources.
type protocolResourceTarget struct {
	SceneID    string `json:"sceneId,omitempty"`
	Session    string `json:"session,omitempty"`
	ResourceID string `json:"resourceId,omitempty"`
}

// mediaRequestHeaders are the request headers a resource read forwards.
var mediaRequestHeaders = []string{"Range", "If-Range", "If-None-Match", "If-Modified-Since", "If-Match", "If-Unmodified-Since"}

// mediaResponseHeaders are the response headers a resource answer keeps.
var mediaResponseHeaders = []string{"Accept-Ranges", "Cache-Control", "Content-Disposition", "Content-Length", "Content-Range",
	"Content-Type", "ETag", "Last-Modified"}

// canonicalVelvetID reads a Velvet ID written as a UUID, with or without
// dashes, in either case, and returns it in Core's form.
func canonicalVelvetID(value string) (string, bool) {
	value = strings.ToLower(value)
	if len(value) == 36 {
		if value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
			return "", false
		}
		value = strings.ReplaceAll(value, "-", "")
	}
	if len(value) != 32 || !isLowerHex(value) {
		return "", false
	}
	return value[:8] + "-" + value[8:12] + "-" + value[12:16] + "-" + value[16:20] + "-" + value[20:], true
}

func isLowerHex(value string) bool {
	for _, character := range value {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}

// serveProtocolFastPath serves a fast path's resource, or reports false
// without writing anything when the plugin should answer instead.
func (handler *Handler) serveProtocolFastPath(response http.ResponseWriter, request *http.Request, host extensions.ProtocolHost,
	principal Principal, kind string, parameters map[string]string) bool {
	target := protocolResourceTarget{Session: parameters["session"], ResourceID: parameters["resourceId"]}
	if item, ok := parameters["itemId"]; ok {
		sceneID, valid := canonicalVelvetID(item)
		if !valid {
			return false
		}
		target.SceneID = sceneID
	}
	return handler.serveProtocolResource(response, request, host, principal, kind, target, false)
}

// serveProtocolResource streams one resource. It writes nothing and reports
// false when Core cannot serve it: an unknown or unsigned target, or a Core
// answer of 401, 403 or 404 (which the protocol answers in its own terms).
func (handler *Handler) serveProtocolResource(response http.ResponseWriter, request *http.Request, host extensions.ProtocolHost,
	principal Principal, kind string, target protocolResourceTarget, _ bool) bool {
	path, ok := handler.protocolResourcePath(request.Context(), request, host, principal, kind, target)
	if !ok {
		return false
	}
	method := http.MethodGet
	if request.Method == http.MethodHead {
		method = http.MethodHead
	}
	inner, err := http.NewRequestWithContext(request.Context(), method, path, nil)
	if err != nil {
		return false
	}
	inner.RemoteAddr = request.RemoteAddr
	for _, name := range mediaRequestHeaders {
		if value := request.Header.Values(name); len(value) > 0 {
			inner.Header[name] = append([]string(nil), value...)
		}
	}
	writer := &protocolResourceWriter{target: response}
	handler.internalCall(inner, principal).ServeHTTP(writer, inner)
	if !writer.wroteHeader {
		writer.WriteHeader(http.StatusOK)
	}
	return !writer.missed
}

// protocolResourcePath maps a resource to the Core route that serves it.
func (handler *Handler) protocolResourcePath(ctx context.Context, request *http.Request, host extensions.ProtocolHost,
	principal Principal, kind string, target protocolResourceTarget) (string, bool) {
	switch kind {
	case extensions.ProtocolResourceHLSMaster, extensions.ProtocolResourceHLSResource:
		sessionID, ok := handler.openProtocolSessionToken(target.Session, host.ExtensionID, principal.CredentialID)
		if !ok {
			return "", false
		}
		if kind == extensions.ProtocolResourceHLSMaster {
			return "/api/v1/playback-sessions/" + sessionID + "/master.m3u8", true
		}
		if _, valid := canonicalVelvetID(target.ResourceID); !valid {
			return "", false
		}
		return "/api/v1/playback-sessions/" + sessionID + "/resources/" + strings.ToLower(target.ResourceID), true
	case extensions.ProtocolResourceImage, extensions.ProtocolResourceOriginal, extensions.ProtocolResourceDownload:
		sceneID, valid := canonicalVelvetID(target.SceneID)
		if !valid {
			return "", false
		}
		scene, ok := handler.protocolScene(ctx, request, principal, sceneID)
		if !ok {
			return "", false
		}
		if kind == extensions.ProtocolResourceImage {
			artwork, err := url.Parse(scene.ArtworkURL)
			if scene.ArtworkURL == "" || err != nil || artwork.IsAbs() || !strings.HasPrefix(artwork.Path, "/api/v1/") {
				return "", false
			}
			return artwork.RequestURI(), true
		}
		rendition := primaryRendition(scene)
		if rendition == "" {
			return "", false
		}
		suffix := "/media"
		if kind == extensions.ProtocolResourceDownload {
			suffix = "/original"
		}
		return "/api/v1/scenes/" + sceneID + "/renditions/" + rendition + suffix, true
	}
	return "", false
}

// protocolScene reads one scene as the principal.
func (handler *Handler) protocolScene(ctx context.Context, request *http.Request, principal Principal, sceneID string) (canonicalSceneResponse, bool) {
	result, err := handler.internalJSON(ctx, request.RemoteAddr, principal, http.MethodGet, "/api/v1/scenes/"+sceneID, nil, nil)
	var scene canonicalSceneResponse
	if err != nil || result.Status != http.StatusOK || json.Unmarshal(result.Body, &scene) != nil {
		return canonicalSceneResponse{}, false
	}
	return scene, true
}

// primaryRendition is the scene's first rendition of its first presentation
// of its first edition, by position.
func primaryRendition(scene canonicalSceneResponse) string {
	editions := append([]canonicalEditionResponse(nil), scene.Editions...)
	sort.SliceStable(editions, func(i, j int) bool { return editions[i].Position < editions[j].Position })
	for _, edition := range editions {
		presentations := append([]canonicalPresentationResponse(nil), edition.Presentations...)
		sort.SliceStable(presentations, func(i, j int) bool { return presentations[i].Position < presentations[j].Position })
		for _, presentation := range presentations {
			renditions := append([]canonicalRenditionResponse(nil), presentation.Renditions...)
			sort.SliceStable(renditions, func(i, j int) bool { return renditions[i].Position < renditions[j].Position })
			if len(renditions) > 0 {
				return renditions[0].ID
			}
		}
	}
	return ""
}

// protocolResourceWriter passes a resource answer through with only media
// headers, unless Core refused it (401, 403, 404), which it swallows.
type protocolResourceWriter struct {
	target      http.ResponseWriter
	header      http.Header
	wroteHeader bool
	missed      bool
}

func (writer *protocolResourceWriter) Header() http.Header {
	if writer.header == nil {
		writer.header = http.Header{}
	}
	return writer.header
}

func (writer *protocolResourceWriter) WriteHeader(status int) {
	if writer.wroteHeader {
		return
	}
	writer.wroteHeader = true
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound {
		writer.missed = true
		return
	}
	outer := writer.target.Header()
	for _, name := range mediaResponseHeaders {
		if values := writer.Header().Values(name); len(values) > 0 {
			outer[name] = append([]string(nil), values...)
		}
	}
	writer.target.WriteHeader(status)
}

func (writer *protocolResourceWriter) Write(payload []byte) (int, error) {
	if !writer.wroteHeader {
		writer.WriteHeader(http.StatusOK)
	}
	if writer.missed {
		return len(payload), nil
	}
	return writer.target.Write(payload)
}

func (writer *protocolResourceWriter) Flush() {
	if flusher, ok := writer.target.(http.Flusher); ok && !writer.missed {
		flusher.Flush()
	}
}

// internalCall dispatches a request through Core's own routes as principal:
// central authorization, client policy and audit apply as for any request.
// The principal is attached in process; no credential is sent.
func (handler *Handler) internalCall(request *http.Request, principal Principal) http.Handler {
	handler.internalOnce.Do(func() { handler.internal = handler.withRequestContext(handler.newRouting()) })
	request.Header.Set(clientDeviceClassHeader, "protocol")
	*request = *request.WithContext(context.WithValue(request.Context(), principalContextKey{}, principal))
	return handler.internal
}

// internalResult is a buffered internal answer.
type internalResult struct {
	Status int
	Header http.Header
	Body   []byte
}

// errInternalTooLarge is an internal answer over its limit.
var errInternalTooLarge = errors.New("internal answer exceeds its limit")

// internalJSON runs one internal call with an optional JSON body and
// buffers its answer, up to 4 MiB.
func (handler *Handler) internalJSON(ctx context.Context, remoteAddr string, principal Principal, method, path string,
	query url.Values, body any) (internalResult, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return internalResult{}, err
		}
		reader = bytes.NewReader(encoded)
	}
	target := path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	request, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return internalResult{}, err
	}
	request.RemoteAddr = remoteAddr
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Accept", "application/json")
	recorder := &bufferedWriter{header: http.Header{}, limit: maximumProtocolResponseBody}
	handler.internalCall(request, principal).ServeHTTP(recorder, request)
	if recorder.overflow {
		return internalResult{}, errInternalTooLarge
	}
	if recorder.status == 0 {
		recorder.status = http.StatusOK
	}
	return internalResult{Status: recorder.status, Header: recorder.header, Body: recorder.body.Bytes()}, nil
}

type bufferedWriter struct {
	header   http.Header
	status   int
	body     bytes.Buffer
	limit    int
	overflow bool
}

func (writer *bufferedWriter) Header() http.Header { return writer.header }
func (writer *bufferedWriter) WriteHeader(status int) {
	if writer.status == 0 {
		writer.status = status
	}
}
func (writer *bufferedWriter) Write(payload []byte) (int, error) {
	if writer.status == 0 {
		writer.status = http.StatusOK
	}
	if writer.body.Len()+len(payload) > writer.limit {
		writer.overflow = true
		return 0, errInternalTooLarge
	}
	return writer.body.Write(payload)
}

// Session tokens: `<session ID>.<proof>`, the proof a 43-character
// base64url HMAC over the plugin, the credential and the session, so a
// token works only for the plugin and player it was issued to.
func (handler *Handler) protocolSessionToken(extensionID, credentialID, sessionID string) string {
	return sessionID + "." + handler.protocolProof("session", extensionID, credentialID, sessionID)
}

func (handler *Handler) openProtocolSessionToken(token, extensionID, credentialID string) (string, bool) {
	sessionID, proof, found := strings.Cut(token, ".")
	if !found || len(proof) != 43 || credentialID == "" {
		return "", false
	}
	canonical, valid := canonicalVelvetID(sessionID)
	if !valid || canonical != strings.ToLower(sessionID) {
		return "", false
	}
	expected := handler.protocolProof("session", extensionID, credentialID, canonical)
	if !hmac.Equal([]byte(proof), []byte(expected)) {
		return "", false
	}
	return canonical, true
}

func (handler *Handler) protocolProof(label string, parts ...string) string {
	mac := hmac.New(sha256.New, handler.protocolHost.sessionKey)
	_, _ = mac.Write([]byte("velvet-protocol-" + label))
	for _, part := range parts {
		_, _ = mac.Write([]byte{0})
		_, _ = mac.Write([]byte(part))
	}
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// Resource grants back redirect-resource: a short-lived, process-local
// capability URL under /api/v1/protocol-resources for a player that follows
// a redirect. A grant works only while its plugin stays enabled at the same
// package and its credential stays usable.
const (
	protocolGrantLifetime   = 6 * time.Hour
	maxProtocolGrants       = 4096
	protocolGrantRecheck    = time.Minute
	maxProtocolGrantsPerKey = 16
)

type protocolGrant struct {
	extensionID, digest string
	principal           Principal
	kind                string
	target              protocolResourceTarget
	expiresAt           time.Time
	checkedAt           time.Time
}

type protocolGrants struct {
	mu     *sync.Mutex
	grants map[[32]byte]*protocolGrant
}

func newProtocolGrants() protocolGrants {
	return protocolGrants{mu: &sync.Mutex{}, grants: map[[32]byte]*protocolGrant{}}
}

func (handler *Handler) protocolResourceGrant(request *http.Request, host extensions.ProtocolHost, principal Principal,
	directive protocolDirective) (string, error) {
	if directive.Kind != extensions.ProtocolResourceOriginal && directive.Kind != extensions.ProtocolResourceDownload &&
		directive.Kind != extensions.ProtocolResourceImage {
		return "", errDirectiveRefused
	}
	target := protocolResourceTarget{SceneID: directive.ID}
	// The resource must be one the principal can read now.
	if _, ok := handler.protocolResourcePath(request.Context(), request, host, principal, directive.Kind, target); !ok {
		return "", errDirectiveRefused
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(secret)
	digest := sha256.Sum256([]byte(token))
	now := time.Now()
	state := handler.protocolHost.grants
	state.mu.Lock()
	defer state.mu.Unlock()
	owned := 0
	for key, grant := range state.grants {
		if !grant.expiresAt.After(now) {
			delete(state.grants, key)
		} else if grant.principal.CredentialID == principal.CredentialID {
			owned++
		}
	}
	if owned >= maxProtocolGrantsPerKey || len(state.grants) >= maxProtocolGrants {
		return "", errDirectiveRefused
	}
	state.grants[digest] = &protocolGrant{extensionID: host.ExtensionID, digest: host.Digest, principal: principal,
		kind: directive.Kind, target: target, expiresAt: now.Add(protocolGrantLifetime), checkedAt: now}
	return "/api/v1/protocol-resources/" + token, nil
}

// serveProtocolGrant streams the resource a redirect-resource grant names.
func (handler *Handler) serveProtocolGrant(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Referrer-Policy", "no-referrer")
	token := request.PathValue("grant")
	digest := sha256.Sum256([]byte(token))
	state := handler.protocolHost.grants
	state.mu.Lock()
	grant, ok := state.grants[digest]
	var copied protocolGrant
	if ok {
		copied = *grant
	}
	state.mu.Unlock()
	now := time.Now()
	if len(token) != 43 || !ok || !copied.expiresAt.After(now) {
		writeAPIError(response, request, http.StatusNotFound, "protocol_resource_not_found", "The resource link is unavailable.")
		return
	}
	hosts, err := handler.protocolHosts(request.Context())
	var host extensions.ProtocolHost
	enabled := false
	for _, candidate := range hosts {
		if candidate.ExtensionID == copied.extensionID && candidate.Digest == copied.digest {
			host, enabled = candidate, true
		}
	}
	usable := err == nil && enabled
	if usable && now.Sub(copied.checkedAt) > protocolGrantRecheck {
		usable = handler.protocolCredentialUsable(request, copied.principal)
		if usable {
			state.mu.Lock()
			if current, exists := state.grants[digest]; exists {
				current.checkedAt = now
			}
			state.mu.Unlock()
		}
	}
	if !usable {
		state.mu.Lock()
		delete(state.grants, digest)
		state.mu.Unlock()
		writeAPIError(response, request, http.StatusNotFound, "protocol_resource_not_found", "The resource link is unavailable.")
		return
	}
	if !handler.serveProtocolResource(response, request, host, copied.principal, copied.kind, copied.target, true) {
		writeAPIError(response, request, http.StatusNotFound, "protocol_resource_not_found", "The resource link is unavailable.")
	}
}

// protocolCredentialUsable reports whether a device credential is still
// listed for its account and not revoked.
func (handler *Handler) protocolCredentialUsable(request *http.Request, principal Principal) bool {
	if handler.deviceCredentials == nil {
		return false
	}
	credentials, err := handler.deviceCredentials.List(request.Context(), PrincipalIdentityDigest(principal))
	if err != nil {
		return false
	}
	for _, credential := range credentials {
		if credential.ID == principal.CredentialID {
			return credential.RevokedAt.IsZero() && (credential.ExpiresAt.IsZero() || credential.ExpiresAt.After(time.Now()))
		}
	}
	return false
}

// protocolGrantID is a grant's non-secret handle, for logs.
func protocolGrantID(token string) string {
	digest := sha256.Sum256([]byte(token))
	return hex.EncodeToString(digest[:8])
}
