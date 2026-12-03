package httpapi_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// sceneOpenAssetRecorder records the scene-open generation requests the
// handler makes.
type sceneOpenAssetRecorder struct {
	*jobservice.Service
	calls chan jobservice.SceneOpenAssetRequest
}

func (recorder *sceneOpenAssetRecorder) RequestSceneOpenAssets(_ string, request jobservice.SceneOpenAssetRequest) bool {
	recorder.calls <- request
	return true
}

// Only real playback asks for the played rendition's assets. A
// player's "started" activity does, with the session's library, scene,
// rendition and blob; a progress tick does not; and a scene read (what card
// dwell, lists and the scene page do) never does.
func TestOnlyStartedPlaybackRequestsSceneOpenAssets(t *testing.T) {
	database, _, scene := createHTTPCatalogFixture(t)
	service, err := jobservice.New(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	recorder := &sceneOpenAssetRecorder{Service: service, calls: make(chan jobservice.SceneOpenAssetRequest, 4)}
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"user"}}
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-owned", Status: "ready",
		LibraryID: "library-1", SceneID: "scene-1", RenditionID: "rendition-1", BlobID: "blob-1",
		OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(principal)}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: principal},
		PlaybackSessions: store, Jobs: recorder, JobRecords: database, Scenes: database, Audit: database,
		Catalog: catalogread.New(database), ImageGalleries: database, GeneratedAssetRoot: t.TempDir()})
	serve := func(method, path, body string) {
		t.Helper()
		response := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Velvet-API-Version", "v1")
		handler.Routes().ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("%s %s: code=%d body=%s", method, path, response.Code, response.Body.String())
		}
	}
	none := func(why string) {
		t.Helper()
		select {
		case call := <-recorder.calls:
			t.Fatalf("%s asked for scene-open assets: %+v", why, call)
		case <-time.After(200 * time.Millisecond):
		}
	}

	serve(http.MethodGet, "/api/v1/scenes/"+scene.ID, "")
	none("a scene read")
	// The web client turns its first progress into
	// "started" and keeps the reason, so opening a scene watched before, which
	// seeks to the resume point, posts started/seek without anyone pressing
	// play. Only started with reason play, or protocol (DeoVR, Jellyfin),
	// asks for assets.
	activity := func(sequence int, kind, reason string) {
		t.Helper()
		serve(http.MethodPost, "/api/v1/playback-sessions/session-owned/activity", fmt.Sprintf(
			`{"eventId":"%08d-1111-4111-8111-111111111111","sequence":%d,"kind":"%s","positionMs":5000,"durationMs":10000,"playbackRate":1,"reason":"%s"}`,
			sequence, sequence, kind, reason))
	}
	want := jobservice.SceneOpenAssetRequest{LibraryID: "library-1", SceneID: "scene-1", RenditionID: "rendition-1",
		BlobID: "blob-1"}
	sequence := 0
	for _, reason := range []string{"seek", "ratechange", "pause"} {
		sequence++
		activity(sequence, "started", reason)
		none("started with reason " + reason)
	}
	for _, reason := range []string{"play", "protocol"} {
		sequence++
		activity(sequence, "started", reason)
		select {
		case call := <-recorder.calls:
			if call != want {
				t.Fatalf("started/%s asked for %+v; want %+v", reason, call, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("started/%s did not ask for the played rendition's assets", reason)
		}
	}
	sequence++
	activity(sequence, "progress", "tick")
	none("a progress tick")
}

// An external player's launch asks for the played
// rendition's assets only once the handler accepts it. Four launches are
// granted and each asks once; a fifth, refused by the per-person limit
// (429) after the conversion checks, asks nothing.
func TestOnlyAnAcceptedExternalLaunchRequestsSceneOpenAssets(t *testing.T) {
	recorder := &sceneOpenAssetRecorder{calls: make(chan jobservice.SceneOpenAssetRequest, 8)}
	host := externalPlayerFixture(t, "side_by_side", func(dependencies *httpapi.Dependencies, database *storage.Database) {
		service, err := jobservice.New(database)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		recorder.Service = service
		dependencies.Jobs = recorder
	})
	launch := func() int {
		response := httptest.NewRecorder()
		host.handler.Routes().ServeHTTP(response, httptest.NewRequest("POST", "/api/v1/scenes/"+host.sceneID+
			"/external-playback", strings.NewReader(`{"targetId":"org.example.fixture-player","xrMode":"immersive"}`)))
		return response.Code
	}
	for index := range 4 {
		if code := launch(); code != http.StatusCreated {
			t.Fatalf("launch %d = %d", index+1, code)
		}
		select {
		case call := <-recorder.calls:
			if call.SceneID != host.sceneID || call.RenditionID == "" || call.BlobID == "" || call.LibraryID == "" {
				t.Fatalf("accepted launch asked for %+v", call)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("accepted launch %d asked for nothing", index+1)
		}
	}
	if code := launch(); code != http.StatusTooManyRequests {
		t.Fatalf("fifth launch = %d; want 429", code)
	}
	select {
	case call := <-recorder.calls:
		t.Fatalf("a refused launch asked for scene-open assets: %+v", call)
	case <-time.After(300 * time.Millisecond):
	}
}
