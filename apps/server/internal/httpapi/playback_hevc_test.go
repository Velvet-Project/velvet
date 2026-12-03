package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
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
