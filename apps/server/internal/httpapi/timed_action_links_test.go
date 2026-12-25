package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func timedActionLinkFixture(t *testing.T, origin string, now *time.Time,
	configure ...func(*httpapi.Dependencies)) (*playbackSessionStoreStub, http.Handler) {
	t.Helper()
	owner := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "link-owner", Roles: []string{"user"}}
	root := t.TempDir()
	script := `{"inverted":true,"range":100,"actions":[{"at":0,"pos":10},{"at":500,"pos":90}]}`
	if err := os.WriteFile(filepath.Join(root, "script.funscript"), []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-link", Status: "ready",
		LibraryID: "library-link", OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(owner)},
		resources: []storage.PlaybackResource{
			{ID: "segment", SessionID: "session-link", Kind: "segment", StorageKey: "script.funscript"},
			{ID: "script", SessionID: "session-link", Kind: "timed_action", StorageKey: "script.funscript",
				ContentType: "application/prs.funscript+json", ChecksumSHA256: strings.Repeat("b", 64),
				SizeBytes: int64(len(script)), MetadataJSON: `{"assetId":"a","axis":"stroke"}`},
		}}
	deps := httpapi.Dependencies{
		PlaybackSessions:   store,
		GeneratedAssetRoot: root,
		ExternalPlayback:   httpapi.ExternalPlaybackOptions{PublicOrigin: origin, Now: func() time.Time { return *now }},
		Identity:           identityResolverStub{principal: owner},
	}
	for _, change := range configure {
		change(&deps)
	}
	return store, httpapi.NewTestHandler(t, deps).Routes()
}

func mintTimedActionLink(t *testing.T, routes http.Handler, resource string) (*httptest.ResponseRecorder, map[string]string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost,
		"/api/v1/playback-sessions/session-link/resources/"+resource+"/device-link", nil)
	request.Header.Set("Velvet-API-Version", "v1")
	recorder := httptest.NewRecorder()
	routes.ServeHTTP(recorder, request)
	body := map[string]string{}
	_ = json.Unmarshal(recorder.Body.Bytes(), &body)
	return recorder, body
}

func fetchTimedActionLink(routes http.Handler, link string, header http.Header) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, strings.TrimPrefix(link, "https://velvet.example"), nil)
	for key, values := range header {
		request.Header[key] = values
	}
	recorder := httptest.NewRecorder()
	routes.ServeHTTP(recorder, request)
	return recorder
}

func TestTimedActionDeviceLinkServesOneScriptWithoutCredentials(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	store, routes := timedActionLinkFixture(t, "https://velvet.example", &now)
	minted, body := mintTimedActionLink(t, routes, "script")
	if minted.Code != http.StatusCreated || !strings.HasPrefix(body["url"], "https://velvet.example/api/v1/timed-action-links/") ||
		!strings.HasSuffix(body["url"], "/script.funscript") || !strings.HasSuffix(body["csvUrl"], "/script.csv") ||
		minted.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("mint: %d %s", minted.Code, minted.Body.String())
	}
	if strings.Contains(body["url"], "session-link") || strings.Contains(body["url"], "link-owner") {
		t.Fatalf("the link carries a session or account identifier: %s", body["url"])
	}

	// The device sends no cookies, tokens or API version header.
	script := fetchTimedActionLink(routes, body["url"], nil)
	if script.Code != http.StatusOK || script.Header().Get("ETag") != `"`+strings.Repeat("b", 64)+`"` ||
		script.Header().Get("Cache-Control") != "private, no-store" ||
		!strings.Contains(script.Body.String(), `"actions"`) {
		t.Fatalf("script: %d %v %s", script.Code, script.Header(), script.Body.String())
	}
	cached := fetchTimedActionLink(routes, body["url"], http.Header{"If-None-Match": {script.Header().Get("ETag")}})
	if cached.Code != http.StatusNotModified {
		t.Fatalf("revalidation: %d", cached.Code)
	}
	csv := fetchTimedActionLink(routes, body["csvUrl"], nil)
	if csv.Code != http.StatusOK || csv.Body.String() != "0,90\n500,10\n" ||
		!strings.HasPrefix(csv.Header().Get("Content-Type"), "text/csv") ||
		csv.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("csv: %d %q", csv.Code, csv.Body.String())
	}

	if other := fetchTimedActionLink(routes, strings.Replace(body["url"], "script.funscript", "master.m3u8", 1), nil); other.Code != http.StatusNotFound {
		t.Fatalf("the link reached another file: %d", other.Code)
	}
	if segment, _ := mintTimedActionLink(t, routes, "segment"); segment.Code != http.StatusNotFound {
		t.Fatalf("a non-script resource got a link: %d", segment.Code)
	}

	now = now.Add(11 * time.Minute)
	if expired := fetchTimedActionLink(routes, body["url"], nil); expired.Code != http.StatusNotFound {
		t.Fatalf("an expired link still served: %d", expired.Code)
	}
	now = now.Add(-11 * time.Minute)
	_, fresh := mintTimedActionLink(t, routes, "script")
	store.revoked = true
	if revoked := fetchTimedActionLink(routes, fresh["url"], nil); revoked.Code != http.StatusNotFound {
		t.Fatalf("a link outlived its session: %d", revoked.Code)
	}
}

func TestTimedActionDeviceLinkRevokedWithSession(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	_, routes := timedActionLinkFixture(t, "https://velvet.example", &now)
	_, body := mintTimedActionLink(t, routes, "script")
	request := httptest.NewRequest(http.MethodDelete, "/api/v1/playback-sessions/session-link", nil)
	request.Header.Set("Velvet-API-Version", "v1")
	routes.ServeHTTP(httptest.NewRecorder(), request)
	if served := fetchTimedActionLink(routes, body["url"], nil); served.Code != http.StatusNotFound {
		t.Fatalf("revoking the session left its link open: %d", served.Code)
	}
}

func TestTimedActionDeviceLinkNeedsAPublicOrigin(t *testing.T) {
	now := time.Now().UTC()
	_, routes := timedActionLinkFixture(t, "", &now)
	if minted, _ := mintTimedActionLink(t, routes, "script"); minted.Code != http.StatusConflict ||
		!strings.Contains(minted.Body.String(), "device_link_unavailable") {
		t.Fatalf("mint without origin: %d %s", minted.Code, minted.Body.String())
	}
}

func TestSessionScriptDownloadIsVersionedByChecksum(t *testing.T) {
	now := time.Now().UTC()
	_, routes := timedActionLinkFixture(t, "", &now)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/playback-sessions/session-link/resources/script", nil)
	request.Header.Set("Velvet-API-Version", "v1")
	recorder := httptest.NewRecorder()
	routes.ServeHTTP(recorder, request)
	etag := `"` + strings.Repeat("b", 64) + `"`
	if recorder.Code != http.StatusOK || recorder.Header().Get("ETag") != etag ||
		recorder.Header().Get("Cache-Control") != "private, max-age=3600, immutable" {
		t.Fatalf("script download: %d %v", recorder.Code, recorder.Header())
	}
	request.Header.Set("If-None-Match", etag)
	cached := httptest.NewRecorder()
	routes.ServeHTTP(cached, request)
	if cached.Code != http.StatusNotModified {
		t.Fatalf("revalidation: %d", cached.Code)
	}
}

func TestTimedActionDeviceLinkLimitSaysWhenASlotFrees(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	_, routes := timedActionLinkFixture(t, "https://velvet.example", &now)
	if first, _ := mintTimedActionLink(t, routes, "script"); first.Code != http.StatusCreated {
		t.Fatalf("first mint: %d", first.Code)
	}
	now = now.Add(2 * time.Minute)
	for range 7 {
		if minted, _ := mintTimedActionLink(t, routes, "script"); minted.Code != http.StatusCreated {
			t.Fatalf("mint: %d", minted.Code)
		}
	}
	now = now.Add(time.Minute)
	refused, _ := mintTimedActionLink(t, routes, "script")
	// The first link expires seven minutes from now.
	if refused.Code != http.StatusTooManyRequests || refused.Header().Get("Retry-After") != "421" ||
		!strings.Contains(refused.Body.String(), "device_link_limit") {
		t.Fatalf("limit: %d %q %s", refused.Code, refused.Header().Get("Retry-After"), refused.Body.String())
	}
}
