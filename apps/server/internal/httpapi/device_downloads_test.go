package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/offlineauthorization"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const (
	downloadInstallation      = "0c0c0c0c-0000-4000-8000-000000000001"
	otherDownloadInstallation = "0c0c0c0c-0000-4000-8000-000000000002"
)

// policyFailureStore makes the effective policy unavailable on demand.
type policyFailureStore struct {
	*storage.Database
	fail *bool
}

func (store policyFailureStore) ResolveClientPolicy(ctx context.Context, input storage.ClientPolicyContext) (storage.EffectiveClientPolicy, error) {
	if *store.fail {
		return storage.EffectiveClientPolicy{}, errors.New("policy store unavailable")
	}
	return store.Database.ResolveClientPolicy(ctx, input)
}

type deviceDownloadFixture struct {
	t          *testing.T
	handler    http.Handler
	identity   *identityResolverStub
	database   *storage.Database
	library    storage.Library
	sceneID    string
	rendition  string
	root       string
	cancelled  *playbackCancellationStub
	policyDown *bool
}

func newDeviceDownloadFixture(t *testing.T) deviceDownloadFixture {
	t.Helper()
	database, library, scene := createHTTPCatalogFixture(t)
	graph, err := database.GetCanonicalSceneGraph(context.Background(), scene.ID)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := offlineauthorization.Open(filepath.Join(t.TempDir(), "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	planner := playback.New(database, playbackCapabilityStub{})
	planner.SetDelivery(ownershipDeliveryStarter{})
	fixture := deviceDownloadFixture{t: t, database: database, library: library, sceneID: scene.ID,
		rendition: graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID, root: t.TempDir(),
		cancelled: &playbackCancellationStub{}, policyDown: new(bool),
		identity: &identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Issuer: "https://issuer.example", Subject: "download-owner", Roles: []string{"admin"}}}}
	fixture.handler = httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, PlaybackSessions: database,
		PlaybackPlanner: planner, GeneratedAssetRoot: fixture.root, Audit: database, Identity: fixture.identity,
		ClientPolicies: policyFailureStore{Database: database, fail: fixture.policyDown}, DeviceDownloads: database,
		OfflineGrants: database, OfflineAuthorization: signer, PlaybackCancellation: fixture.cancelled}).Routes()
	return fixture
}

// deviceRequest asks for an H.264/AAC copy; the fixture's source is HEVC/AC-3.
func deviceRequest(installation string, maxWidth int) map[string]any {
	return map[string]any{"installationId": installation, "capabilities": map[string]any{
		"devicePresentationClass": "theater_only", "containers": []string{"mp4"},
		"videoCodecs": []string{"h264"}, "audioCodecs": []string{"aac"},
		"maxWidth": maxWidth, "maxHeight": 1080, "maxBitrate": 20_000_000,
		"projections": []string{"rectilinear"}, "stereoLayouts": []string{"mono"},
		"vrViewModes": []string{}, "preferredSourceIds": []string{},
		"allowRemux": false, "allowTranscode": false,
	}}
}

func (fixture deviceDownloadFixture) createPath() string {
	return "/api/v1/scenes/" + fixture.sceneID + "/renditions/" + fixture.rendition + "/device-downloads"
}

func (fixture deviceDownloadFixture) create(installation string, maxWidth, want int) map[string]any {
	fixture.t.Helper()
	return performJSONRequest(fixture.t, fixture.handler, http.MethodPost, fixture.createPath(),
		deviceRequest(installation, maxWidth), want)
}

func (fixture deviceDownloadFixture) record(id string) storage.DeviceDownload {
	fixture.t.Helper()
	state, err := fixture.database.DeviceDownload(context.Background(), "production",
		httpapi.PrincipalIdentityDigest(fixture.identity.principal), id, time.Now())
	if err != nil {
		fixture.t.Fatal(err)
	}
	return state.Download
}

// publish completes a download's package as the packager would: VOD
// playlists naming session resources, an init and two segments.
func (fixture deviceDownloadFixture) publish(sessionID string) map[string]string {
	fixture.t.Helper()
	ctx := context.Background()
	id := func(name string) string {
		digest := sha256.Sum256([]byte(sessionID + name))
		return hex.EncodeToString(digest[:16])
	}
	ids := map[string]string{"master": id("master"), "media": id("media"), "init": id("init"),
		"segment1": id("segment1"), "segment2": id("segment2"), "chapters": id("chapters")}
	base := "/api/v1/playback-sessions/" + sessionID + "/resources/"
	bodies := map[string]string{
		"master": "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-SESSION-DATA:DATA-ID=\"com.apple.hls.chapters\",URI=\"" + base + ids["chapters"] + "\"\n" +
			"#EXT-X-STREAM-INF:BANDWIDTH=1200000,AVERAGE-BANDWIDTH=1000000,CODECS=\"avc1.640028,mp4a.40.2\",RESOLUTION=1920x1080\n" +
			base + ids["media"] + "\n",
		"media": "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-MAP:URI=\"" + base + ids["init"] + "\"\n" +
			"#EXTINF:2.000,\n" + base + ids["segment1"] + "\n#EXTINF:2.000,\n" + base + ids["segment2"] + "\n#EXT-X-ENDLIST\n",
		"init": "init-bytes", "segment1": "first-segment-bytes", "segment2": "second-segment-bytes",
		"chapters": `[{"chapter":1,"start-time":0,"titles":[{"language":"und","title":"Intro"}]}]`,
	}
	kinds := map[string]string{"master": "master", "media": "media", "init": "init", "segment1": "segment", "segment2": "segment",
		"chapters": "chapters"}
	types := map[string]string{"master": "application/vnd.apple.mpegurl", "media": "application/vnd.apple.mpegurl",
		"init": "video/mp4", "segment1": "video/iso.segment", "segment2": "video/iso.segment", "chapters": "application/json"}
	if err := os.MkdirAll(filepath.Join(fixture.root, sessionID), 0o750); err != nil {
		fixture.t.Fatal(err)
	}
	if _, err := fixture.database.ClaimPlaybackSession(ctx, sessionID); err != nil {
		fixture.t.Fatal(err)
	}
	resources := []storage.CreatePlaybackResourceParams{}
	for _, name := range []string{"master", "media", "init", "segment1", "segment2", "chapters"} {
		key := sessionID + "/" + ids[name]
		if err := os.WriteFile(filepath.Join(fixture.root, key), []byte(bodies[name]), 0o600); err != nil {
			fixture.t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(bodies[name]))
		sequence := 0
		if strings.HasPrefix(name, "segment") {
			sequence = int(name[len(name)-1] - '0')
		}
		resources = append(resources, storage.CreatePlaybackResourceParams{ID: ids[name], Kind: kinds[name],
			SequenceNumber: sequence, StorageKey: key, ContentType: types[name], SizeBytes: int64(len(bodies[name])),
			ChecksumSHA256: hex.EncodeToString(digest[:])})
	}
	if _, err := fixture.database.CompletePlaybackSession(ctx, sessionID, resources); err != nil {
		fixture.t.Fatal(err)
	}
	return ids
}

func fetch(t *testing.T, handler http.Handler, method, target string, headers map[string]string, want int) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, nil)
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("%s %s: expected %d, got %d: %s", method, target, want, response.Code, response.Body.String())
	}
	return response
}

func TestDeviceDownloadPackagesACompleteVODStreamBehindItsLink(t *testing.T) {
	fixture := newDeviceDownloadFixture(t)
	created := fixture.create(downloadInstallation, 1920, http.StatusAccepted)
	id, link := created["id"].(string), created["masterPlaylistUrl"].(string)
	if created["state"] != "preparing" || created["intent"] != "transcode" || !strings.HasSuffix(link, "/master.m3u8") ||
		!strings.HasPrefix(link, "/api/v1/device-download-files/") {
		t.Fatalf("created download: %v", created)
	}
	expires, _ := time.Parse(time.RFC3339, created["expiresAt"].(string))
	if lifetime := time.Until(expires); lifetime > 72*time.Hour || lifetime < 71*time.Hour {
		t.Fatalf("link lifetime %v, want 72 hours", lifetime)
	}
	record := fixture.record(id)
	session, err := fixture.database.GetPlaybackSession(context.Background(), record.SessionID, record.AccountID, false)
	if err != nil || session.Purpose != storage.PlaybackPurposeDownload || session.ExpiresAt.Sub(session.CreatedAt) != 72*time.Hour {
		t.Fatalf("package session: %+v, %v", session, err)
	}
	// Not ready yet; the package session is not a streaming session either.
	fetch(t, fixture.handler, http.MethodGet, link, nil, http.StatusTooEarly)
	performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/playback-sessions/"+record.SessionID, nil, http.StatusNotFound)

	ids := fixture.publish(record.SessionID)
	status := performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/device-downloads/"+id, nil, http.StatusOK)
	if status["state"] != "ready" || status["progress"] != float64(1) || len(status["contentSha256"].(string)) != 64 ||
		status["sizeBytes"].(float64) < 1 || status["masterPlaylistUrl"] != nil {
		t.Fatalf("ready download: %v", status)
	}

	// The link alone fetches the package: no account credential.
	fixture.identity.err, fixture.identity.principal = httpapi.ErrUnauthenticated, httpapi.Principal{}
	master := fetch(t, fixture.handler, http.MethodGet, link, nil, http.StatusOK).Body.String()
	if strings.Contains(master, "/api/v1/") || !strings.Contains(master,
		`,CODECS="avc1.640028,mp4a.40.2",RESOLUTION=1920x1080`+"\n"+ids["media"]+"\n") {
		t.Fatalf("master is not relative to the link: %q", master)
	}
	directory := strings.TrimSuffix(link, "master.m3u8")
	media := fetch(t, fixture.handler, http.MethodGet, directory+ids["media"], nil, http.StatusOK)
	body := media.Body.String()
	if !strings.Contains(body, "#EXT-X-PLAYLIST-TYPE:VOD") || !strings.HasSuffix(body, "#EXT-X-ENDLIST\n") ||
		strings.Contains(body, "/api/v1/") || !strings.Contains(body, `URI="`+ids["init"]+`"`) ||
		media.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("media playlist is not a complete relative VOD playlist: %q", body)
	}
	// Chapters ride along, relative to the link like every other file.
	if !strings.Contains(master, `#EXT-X-SESSION-DATA:DATA-ID="com.apple.hls.chapters",URI="`+ids["chapters"]+`"`) {
		t.Fatalf("master lost its chapters: %q", master)
	}
	chapters := fetch(t, fixture.handler, http.MethodGet, directory+ids["chapters"], nil, http.StatusOK)
	if chapters.Header().Get("Content-Type") != "application/json" || !strings.HasPrefix(chapters.Body.String(), `[{"chapter":1`) {
		t.Fatalf("chapters through the link: %v %q", chapters.Header(), chapters.Body.String())
	}
	partial := fetch(t, fixture.handler, http.MethodGet, directory+ids["segment1"], map[string]string{"Range": "bytes=0-4"}, http.StatusPartialContent)
	if partial.Body.String() != "first" {
		t.Fatalf("resumed range: %q", partial.Body.String())
	}
	fetch(t, fixture.handler, http.MethodHead, link, nil, http.StatusOK)
	// Bad and unknown secrets, and another session's file, are not found.
	fetch(t, fixture.handler, http.MethodGet, "/api/v1/device-download-files/short/master.m3u8", nil, http.StatusNotFound)
	fetch(t, fixture.handler, http.MethodGet, "/api/v1/device-download-files/"+strings.Repeat("A", 43)+"/master.m3u8", nil, http.StatusNotFound)
	fetch(t, fixture.handler, http.MethodGet, directory+strings.Repeat("0", 32), nil, http.StatusNotFound)

	// Asking again reuses the download with a new link; the old one stops.
	fixture.identity.err = nil
	fixture.identity.principal = httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer.example",
		Subject: "download-owner", Roles: []string{"admin"}}
	again := fixture.create(downloadInstallation, 1920, http.StatusOK)
	if again["id"] != id || again["masterPlaylistUrl"] == link || again["state"] != "ready" {
		t.Fatalf("reused download: %v", again)
	}
	fetch(t, fixture.handler, http.MethodGet, link, nil, http.StatusNotFound)
	fetch(t, fixture.handler, http.MethodGet, again["masterPlaylistUrl"].(string), nil, http.StatusOK)

	// The link expires with the download.
	token := strings.Split(again["masterPlaylistUrl"].(string), "/")[4]
	digest := sha256.Sum256([]byte(token))
	if _, err := fixture.database.DeviceDownloadByToken(context.Background(), hex.EncodeToString(digest[:]), time.Now().Add(73*time.Hour)); !errors.Is(err, storage.ErrDeviceDownloadNotFound) {
		t.Fatalf("link outlived its expiry: %v", err)
	}
}

func TestDeviceDownloadAuthorityAndPolicy(t *testing.T) {
	fixture := newDeviceDownloadFixture(t)
	owner := fixture.identity.principal
	ctx := context.Background()

	// Anonymous callers authenticate first.
	fixture.identity.principal, fixture.identity.err = httpapi.Principal{}, httpapi.ErrUnauthenticated
	fixture.create(downloadInstallation, 1920, http.StatusUnauthorized)
	fixture.identity.err = nil
	// A user without media:download may not.
	fixture.identity.principal = httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"user"}}
	fixture.create(downloadInstallation, 1920, http.StatusForbidden)
	fixture.identity.principal = owner

	// Original media is not needed for a converted copy.
	no := false
	if _, err := fixture.database.UpsertClientPolicyScope(ctx, "production", "library", fixture.library.ID,
		storage.ClientPolicyPatch{OriginalMediaAllowed: &no}, 0); err != nil {
		t.Fatal(err)
	}
	created := fixture.create(downloadInstallation, 1920, http.StatusAccepted)
	id, link := created["id"].(string), created["masterPlaylistUrl"].(string)
	fixture.publish(fixture.record(id).SessionID)
	performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/device-downloads/"+id, nil, http.StatusOK)
	fetch(t, fixture.handler, http.MethodGet, link, nil, http.StatusOK)

	// Another account sees nothing.
	fixture.identity.principal = httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "someone-else", Roles: []string{"admin"}}
	performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/device-downloads/"+id, nil, http.StatusNotFound)
	performJSONRequest(t, fixture.handler, http.MethodDelete, "/api/v1/device-downloads/"+id, nil, http.StatusNotFound)
	fixture.identity.principal = owner

	// A missing policy fails closed.
	*fixture.policyDown = true
	fetch(t, fixture.handler, http.MethodGet, link, nil, http.StatusServiceUnavailable)
	fixture.create(otherDownloadInstallation, 1920, http.StatusServiceUnavailable)
	*fixture.policyDown = false

	// A policy that stops allowing downloads ends the link at the next fetch.
	revision, err := fixture.database.ListClientPolicyScopes(ctx, "production")
	if err != nil || len(revision) == 0 {
		t.Fatalf("policy scopes: %v, %v", revision, err)
	}
	if _, err := fixture.database.UpsertClientPolicyScope(ctx, "production", "library", fixture.library.ID,
		storage.ClientPolicyPatch{OriginalMediaAllowed: &no, OfflineStorageAllowed: &no}, revision[0].Revision); err != nil {
		t.Fatal(err)
	}
	fetch(t, fixture.handler, http.MethodGet, link, nil, http.StatusForbidden)
	fetch(t, fixture.handler, http.MethodGet, link, nil, http.StatusNotFound)
	if state := performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/device-downloads/"+id, nil, http.StatusOK); state["state"] != "ended" {
		t.Fatalf("policy did not end the download: %v", state)
	}
	fixture.create(otherDownloadInstallation, 1920, http.StatusForbidden)

	// Invalid requests.
	for _, body := range []map[string]any{
		{"installationId": "not-a-uuid", "capabilities": deviceRequest(downloadInstallation, 1)["capabilities"]},
		{"installationId": downloadInstallation},
	} {
		performJSONRequest(t, fixture.handler, http.MethodPost, fixture.createPath(), body, http.StatusBadRequest)
	}
}

func TestDeviceDownloadRevocationCleanupAndConcurrency(t *testing.T) {
	fixture := newDeviceDownloadFixture(t)
	ctx := context.Background()

	// An account prepares at most two at once.
	first := fixture.create(downloadInstallation, 1920, http.StatusAccepted)
	second := fixture.create(downloadInstallation, 1280, http.StatusAccepted)
	limited := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, fixture.createPath(),
		strings.NewReader(`{"installationId":"`+downloadInstallation+`","capabilities":{"containers":[],"videoCodecs":["h264"],"audioCodecs":["aac"],"maxWidth":640,"maxHeight":360,"maxBitrate":0,"projections":["rectilinear"],"stereoLayouts":["mono"],"vrViewModes":[],"preferredSourceIds":[],"allowRemux":false,"allowTranscode":false}}`))
	fixture.handler.ServeHTTP(limited, request)
	if limited.Code != http.StatusTooManyRequests || limited.Header().Get("Retry-After") == "" ||
		!strings.Contains(limited.Body.String(), "device_download_limit") {
		t.Fatalf("third preparing download: %d %s", limited.Code, limited.Body.String())
	}
	// Once one is ready another may start.
	fixture.publish(fixture.record(first["id"].(string)).SessionID)
	third := fixture.create(otherDownloadInstallation, 640, http.StatusAccepted)

	// Deleting ends the link, stops the conversion and expires the package.
	secondSession := fixture.record(second["id"].(string)).SessionID
	performJSONRequest(t, fixture.handler, http.MethodDelete, "/api/v1/device-downloads/"+second["id"].(string), nil, http.StatusNoContent)
	if fixture.cancelled.cancelled != secondSession {
		t.Fatalf("conversion not stopped: %q", fixture.cancelled.cancelled)
	}
	fetch(t, fixture.handler, http.MethodGet, second["masterPlaylistUrl"].(string), nil, http.StatusNotFound)
	if state := performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/device-downloads/"+second["id"].(string), nil, http.StatusOK); state["state"] != "ended" {
		t.Fatalf("deleted download: %v", state)
	}
	expired, err := fixture.database.ListExpiredPlaybackSessions(ctx)
	if err != nil || !containsString(expired, secondSession) {
		t.Fatalf("deleted package is not cleaned up: %v, %v", expired, err)
	}

	// Revoking an installation's grants ends its downloads too.
	performJSONRequest(t, fixture.handler, http.MethodPost, "/api/v1/offline-playback-grants/revoke",
		map[string]any{"scope": "installation", "installationId": otherDownloadInstallation}, http.StatusOK)
	fetch(t, fixture.handler, http.MethodGet, third["masterPlaylistUrl"].(string), nil, http.StatusNotFound)
	fetch(t, fixture.handler, http.MethodGet, first["masterPlaylistUrl"].(string), nil, http.StatusOK)
}

func TestDeviceDownloadOfflineGrantBindsTheConvertedCopy(t *testing.T) {
	fixture := newDeviceDownloadFixture(t)
	ctx := context.Background()
	created := fixture.create(downloadInstallation, 1920, http.StatusAccepted)
	id := created["id"].(string)
	grant := map[string]any{"installationId": downloadInstallation, "sceneId": fixture.sceneID,
		"renditionId": fixture.rendition, "deviceDownloadId": id}
	// Not before the package is ready.
	performJSONRequest(t, fixture.handler, http.MethodPost, "/api/v1/offline-playback-grants", grant, http.StatusForbidden)
	fixture.publish(fixture.record(id).SessionID)
	ready := performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/device-downloads/"+id, nil, http.StatusOK)
	// Only for the installation that made it.
	other := map[string]any{"installationId": otherDownloadInstallation, "sceneId": fixture.sceneID,
		"renditionId": fixture.rendition, "deviceDownloadId": id}
	performJSONRequest(t, fixture.handler, http.MethodPost, "/api/v1/offline-playback-grants", other, http.StatusNotFound)

	no := false
	if _, err := fixture.database.UpsertClientPolicyScope(ctx, "production", "library", fixture.library.ID,
		storage.ClientPolicyPatch{OriginalMediaAllowed: &no}, 0); err != nil {
		t.Fatal(err)
	}
	issued := performJSONRequest(t, fixture.handler, http.MethodPost, "/api/v1/offline-playback-grants", grant, http.StatusOK)
	grantID := issued["grantId"].(string)
	claims := decodeJWTClaims(t, issued["token"].(string))
	if claims["sha256"] != ready["contentSha256"] || claims["sizeBytes"] != ready["sizeBytes"] {
		t.Fatalf("grant does not bind the converted copy: %v, %v", claims, ready)
	}
	status := func() string {
		answer := performJSONRequest(t, fixture.handler, http.MethodPost, "/api/v1/offline-playback-grants/status",
			map[string]any{"installationId": downloadInstallation, "grantIds": []string{grantID}}, http.StatusOK)
		item := answer["grants"].([]any)[0].(map[string]any)
		return fmt.Sprint(item["status"], "/", item["reason"])
	}
	// Active without original media; revoked once offline storage stops.
	if got := status(); got != "active/<nil>" {
		t.Fatalf("converted grant without originals: %s", got)
	}
	scopes, _ := fixture.database.ListClientPolicyScopes(ctx, "production")
	if _, err := fixture.database.UpsertClientPolicyScope(ctx, "production", "library", fixture.library.ID,
		storage.ClientPolicyPatch{OriginalMediaAllowed: &no, OfflineStorageAllowed: &no}, scopes[0].Revision); err != nil {
		t.Fatal(err)
	}
	if got := status(); got != "revoked/policy" {
		t.Fatalf("converted grant under a policy without offline storage: %s", got)
	}
}

// decodeJWTClaims reads a compact JWS payload without verifying it.
func decodeJWTClaims(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("not a compact JWS: %q", token)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	claims := map[string]any{}
	if err != nil || json.Unmarshal(payload, &claims) != nil {
		t.Fatalf("grant payload: %v", err)
	}
	return claims
}

func containsString(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}
