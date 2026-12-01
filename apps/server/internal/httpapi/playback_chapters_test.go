package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The chapter document is a playback resource like any other: owner-scoped,
// HEAD and GET, immutable under its opaque ID.
func TestChaptersResourceUsesPlaybackAuthorization(t *testing.T) {
	root := t.TempDir()
	body := `[{"chapter":1,"start-time":0,"titles":[{"language":"und","title":"Intro"}]}]`
	if err := os.MkdirAll(filepath.Join(root, "playback", "session-1"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "playback", "session-1", "chapters.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	owner := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1", Status: "running",
		OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(owner)},
		resources: []storage.PlaybackResource{{ID: "chapters-1", SessionID: "session-1", Kind: "chapters",
			StorageKey: "playback/session-1/chapters.json", ContentType: "application/json",
			SizeBytes: int64(len(body)), ChecksumSHA256: strings.Repeat("a", 64)}}}
	handler := func(identity identityResolverStub) http.Handler {
		return httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: root, PlaybackSessions: store,
			Identity: identity}).Routes()
	}
	const path = "/api/v1/playback-sessions/session-1/resources/chapters-1"
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		response := httptest.NewRecorder()
		handler(identityResolverStub{principal: owner}).ServeHTTP(response, httptest.NewRequest(method, path, nil))
		wantBody := body
		if method == http.MethodHead {
			wantBody = ""
		}
		if response.Code != http.StatusOK || response.Body.String() != wantBody ||
			response.Header().Get("Content-Type") != "application/json" ||
			response.Header().Get("Cache-Control") != "private, max-age=3600, immutable" {
			t.Fatalf("%s chapters: code=%d headers=%v body=%q", method, response.Code, response.Header(),
				response.Body.String())
		}
	}
	other := httptest.NewRecorder()
	handler(identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-2",
		Roles: []string{"user"}}}).ServeHTTP(other, httptest.NewRequest(http.MethodGet, path, nil))
	if other.Code != http.StatusNotFound {
		t.Fatalf("another user read the chapters: %d", other.Code)
	}
	anonymous := httptest.NewRecorder()
	handler(identityResolverStub{err: httpapi.ErrUnauthenticated}).ServeHTTP(anonymous,
		httptest.NewRequest(http.MethodGet, path, nil))
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("an anonymous request read the chapters: %d", anonymous.Code)
	}
}
