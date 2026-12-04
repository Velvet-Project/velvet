package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type capturingPlanner struct{ requests []playback.Request }

func (planner *capturingPlanner) Resolve(_ context.Context, _ string, request playback.Request) (playback.Plan, error) {
	planner.requests = append(planner.requests, request)
	return playback.Plan{}, playback.ErrNoPlayableRendition
}

func TestPlaybackPlanForwardsTheHEVCLevel(t *testing.T) {
	planner := &capturingPlanner{}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "fixture-user", Roles: []string{"user"}}},
		Scenes:          canonicalSceneStoreStub{graph: playbackSceneGraphFixture()},
		PlaybackPlanner: planner,
	})
	body := directPlayPlanBody("rendition-flat", "", nil)
	body["capabilities"].(map[string]any)["maxHevcLevel"] = 61
	performJSONRequest(t, handler.Routes(), http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", body,
		http.StatusConflict)
	if len(planner.requests) != 1 || planner.requests[0].Capabilities.MaxHEVCLevel != 61 {
		t.Fatalf("requests = %+v", planner.requests)
	}
}

func TestPlaybackPreviewReturnsAPlanWithoutStartingASession(t *testing.T) {
	var created storage.CreatePlaybackSessionParams
	scene := canonicalSceneStoreStub{graph: playbackSceneGraphFixture()}
	planner := playback.New(surroundSessionStore{canonicalSceneStoreStub: scene, created: &created}, playbackCapabilityStub{})
	planner.SetDelivery(startedDelivery{})
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "fixture-user", Roles: []string{"user"}}},
		Scenes: scene, PlaybackPlanner: planner,
	})
	body := strings.Replace(flatPlanRequest, "{", `{"previewOnly":true,`, 1)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", strings.NewReader(body))
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, request)
	expectPlan(t, response, "playback preview", []string{`"streamPlan":{`, `"sessionId":""`,
		`"expectedWidth":1920`, `"expectedHeight":1080`}, nil)
	if created.RenditionID != "" {
		t.Fatalf("preview created a session for %s", created.RenditionID)
	}
}
