package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// failingMidRequestStore fails its session with playback_restart_required
// between the request's session read and its resource lookup, the way a
// stall that lands mid-request does: the lookup then misses.
type failingMidRequestStore struct{ playbackSessionStoreStub }

func (store *failingMidRequestStore) GetPlaybackResource(context.Context, string, string, string,
	bool) (storage.PlaybackResource, error) {
	store.session.Status, store.session.FailureCode = "failed", "playback_restart_required"
	return storage.PlaybackResource{}, storage.ErrPlaybackSessionNotFound
}

// TestSessionFailingMidRequestStillAnswersRestartRequired re-reads the
// session when a resource lookup misses, so a failure that lands between
// the two reads answers 409 playback_restart_required, not 404.
func TestSessionFailingMidRequestStillAnswersRestartRequired(t *testing.T) {
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	store := &failingMidRequestStore{playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1",
		Status: "running", OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(principal)}}}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: t.TempDir(), PlaybackSessions: store,
		Identity: identityResolverStub{principal: principal}}).Routes()
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-1/resources/segment-9", nil))
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "playback_restart_required") {
		t.Fatalf("resource of a session that failed mid-request = %d %s; want 409 playback_restart_required",
			response.Code, response.Body.String())
	}
}

// TestGapSegmentAnswers404WithoutCaching: the gap URI of an offset session
// is never a resource. A player that loads it anyway gets 404, and
// the answer is not cached, so a cache never keeps a stale miss for it.
func TestGapSegmentAnswers404WithoutCaching(t *testing.T) {
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1", Status: "running",
		OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(principal)}}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: t.TempDir(), PlaybackSessions: store,
		Identity: identityResolverStub{principal: principal}}).Routes()
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-1/resources/gap", nil))
	if response.Code != http.StatusNotFound || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("gap = %d, Cache-Control %q; want 404 no-store", response.Code, response.Header().Get("Cache-Control"))
	}
}

// TestRestartRequiredSessionAnswers409WithItsCode is the client contract:
// a session ended because its GPU stalled mid-stream (or its software
// fallback failed) answers its master and every resource with 409
// playback_restart_required, so the player starts a new session at its
// position instead of showing a generic failure.
func TestRestartRequiredSessionAnswers409WithItsCode(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "playback", "session-1"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"master.m3u8": "#EXTM3U\n", "segment.m4s": "0123456789"} {
		if err := os.WriteFile(filepath.Join(root, "playback", "session-1", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	resources := []storage.PlaybackResource{
		{ID: "master-1", SessionID: "session-1", Kind: "master", StorageKey: "playback/session-1/master.m3u8",
			ContentType: "application/vnd.apple.mpegurl", SizeBytes: 8, ChecksumSHA256: strings.Repeat("a", 64)},
		{ID: "segment-1", SessionID: "session-1", Kind: "segment", SequenceNumber: 1,
			StorageKey: "playback/session-1/segment.m4s", ContentType: "video/iso.segment", SizeBytes: 10,
			ChecksumSHA256: strings.Repeat("b", 64)},
	}
	for _, test := range []struct {
		name, failureCode, wantCode string
		resourceStatus              int
	}{
		{"restart required", "playback_restart_required", "playback_restart_required", http.StatusConflict},
		{"plain failure", "", "playback_failed", http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1", Status: "failed",
				FailureCode: test.failureCode, OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(principal)},
				resources: resources}
			routes := httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: root, PlaybackSessions: store,
				Identity: identityResolverStub{principal: principal}}).Routes()
			for _, target := range []string{"/api/v1/playback-sessions/session-1/master.m3u8",
				"/api/v1/playback-sessions/session-1/resources/segment-1"} {
				for _, method := range []string{http.MethodGet, http.MethodHead} {
					response := httptest.NewRecorder()
					routes.ServeHTTP(response, httptest.NewRequest(method, target, nil))
					want := http.StatusConflict
					if strings.Contains(target, "/resources/") {
						want = test.resourceStatus
					}
					if response.Code != want {
						t.Fatalf("%s %s = %d %s; want %d", method, target, response.Code, response.Body.String(), want)
					}
					if want != http.StatusConflict || method == http.MethodHead {
						continue
					}
					var body struct {
						Code  string `json:"code"`
						Error struct {
							Code string `json:"code"`
						} `json:"error"`
					}
					_ = json.Unmarshal(response.Body.Bytes(), &body)
					if body.Code != test.wantCode && body.Error.Code != test.wantCode {
						t.Fatalf("%s %s body = %s; want code %s", method, target, response.Body.String(), test.wantCode)
					}
				}
			}
		})
	}
}

// A session that found every encoder slot busy ends with playback_busy: its
// manifest and resources answer 503 with Retry-After, never 425 again.
func TestBusySessionAnswers503PlaybackBusy(t *testing.T) {
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1", Status: "failed",
		FailureCode: "playback_busy", OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(principal)}}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: t.TempDir(), PlaybackSessions: store,
		Identity: identityResolverStub{principal: principal}}).Routes()
	for _, target := range []string{"/api/v1/playback-sessions/session-1/master.m3u8",
		"/api/v1/playback-sessions/session-1/master.m3u8?wait=1",
		"/api/v1/playback-sessions/session-1/resources/segment-1"} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			response := httptest.NewRecorder()
			routes.ServeHTTP(response, httptest.NewRequest(method, target, nil))
			if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "30" {
				t.Fatalf("%s %s = %d (Retry-After %q) %s", method, target, response.Code,
					response.Header().Get("Retry-After"), response.Body.String())
			}
			if method == http.MethodGet && !strings.Contains(response.Body.String(), `"playback_busy"`) {
				t.Fatalf("%s %s body %s", method, target, response.Body.String())
			}
		}
	}
}

// The JSON session manifest names why a failed session ended, so a client
// polling it tells a busy server from a failure without asking the master
// playlist; a failed session without a code answers as before.
func TestSessionManifestNamesTheFailureCode(t *testing.T) {
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	for _, test := range []struct {
		status, code, want string
	}{
		{"failed", "playback_busy", "playback_busy"},
		{"failed", "playback_restart_required", "playback_restart_required"},
		{"failed", "", ""},
		{"failed", "diagnostic_only", ""},
		{"revoked", "playback_busy", ""},
	} {
		store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1", Status: test.status,
			FailureCode: test.code, OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(principal)}}
		routes := httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: t.TempDir(), PlaybackSessions: store,
			Identity: identityResolverStub{principal: principal}}).Routes()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/playback-sessions/session-1", nil)
		request.Header.Set("Velvet-API-Version", "v1")
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s/%s: %d %s", test.status, test.code, response.Code, response.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		code, present := body["failureCode"]
		if test.want == "" && present || test.want != "" && code != test.want || body["status"] != test.status {
			t.Fatalf("%s/%s: %s", test.status, test.code, response.Body.String())
		}
	}
}
