package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// transcodeLimitPolicies is the default policy with an explicit flat limit beside Auto.
type transcodeLimitPolicies struct{ httpapi.ClientPolicyStore }

func (transcodeLimitPolicies) ResolveClientPolicy(_ context.Context,
	policyContext storage.ClientPolicyContext) (storage.EffectiveClientPolicy, error) {
	policy := storage.DefaultClientPolicy(policyContext.Environment, time.Now())
	policy.Rules.MaxTranscodeHeight, policy.Rules.AutoTranscodeHeight = 1440, true
	return policy, nil
}

func TestPlaybackPlanForwardsTheTranscodeLimits(t *testing.T) {
	planner := &capturingPlanner{}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "fixture-user", Roles: []string{"user"}}},
		Scenes:          canonicalSceneStoreStub{graph: playbackSceneGraphFixture()},
		PlaybackPlanner: planner, ClientPolicies: transcodeLimitPolicies{},
	})
	performJSONRequest(t, handler.Routes(), http.MethodPost, "/api/v1/scenes/scene-1/playback-plans",
		directPlayPlanBody("rendition-flat", "", nil), http.StatusConflict)
	if len(planner.requests) != 1 {
		t.Fatalf("requests = %+v", planner.requests)
	}
	capabilities := planner.requests[0].Capabilities
	if capabilities.PolicyMaxTranscodeHeight != 1440 || !capabilities.PolicyTranscodeHeightAuto ||
		capabilities.PolicyMaxVRTranscodeWidth != storage.TranscodeLimitAuto || capabilities.PolicyVRTranscodeWidthAuto {
		t.Fatalf("capabilities = %+v", capabilities)
	}
}

func TestAutoTranscodeLimitExemptsDownloadsAndProtocolPlayback(t *testing.T) {
	fixture := newDeviceDownloadFixture(t)
	ctx := context.Background()
	locations, err := fixture.database.ListFileLocations(ctx, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	graph, err := fixture.database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: fixture.library.ID, Title: "4K conversion", Editions: []storage.CreateEditionParams{{Name: "Original",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Original",
					Container: "mp4", VideoCodec: "hevc", AudioCodec: "ac3", Width: 3840, Height: 2160,
					Bitrate: 18_000_000, DurationMS: 60_000}},
			}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	fixture.sceneID = graph.Scene.ID
	fixture.rendition = graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	request := func(installation string) map[string]any {
		body := deviceRequest(installation, 3840)
		body["capabilities"].(map[string]any)["maxHeight"] = 2160
		return body
	}
	checkTranscodeHeight := func(t *testing.T, sessionID string, wantHeight int64) {
		t.Helper()
		account := httpapi.PrincipalIdentityDigest(fixture.identity.principal)
		session, err := fixture.database.GetPlaybackSession(ctx, sessionID, account, false)
		if err != nil {
			t.Fatal(err)
		}
		var streams transcode.Plan
		if err := json.Unmarshal([]byte(session.StreamPlanJSON), &streams); err != nil {
			t.Fatal(err)
		}
		if streams.Video.Action != transcode.ActionTranscode || streams.ExpectedHeight != wantHeight {
			t.Fatalf("video action = %s, height = %d, want transcode at %dp",
				streams.Video.Action, streams.ExpectedHeight, wantHeight)
		}
	}
	checkDownload := func(t *testing.T, installation string, wantHeight int64) {
		t.Helper()
		created := performJSONRequest(t, fixture.handler, http.MethodPost, fixture.createPath(),
			request(installation), http.StatusAccepted)
		checkTranscodeHeight(t, fixture.record(created["id"].(string)).SessionID, wantHeight)
	}

	t.Run("Auto download", func(t *testing.T) {
		checkDownload(t, downloadInstallation, 2160)
	})
	t.Run("Auto protocol playback", func(t *testing.T) {
		protocol := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set("Velvet-Device-Class", "protocol")
			fixture.handler.ServeHTTP(w, r)
		})
		body := request(downloadInstallation)
		body["renditionId"] = fixture.rendition
		body["capabilities"].(map[string]any)["allowTranscode"] = true
		plan := performJSONRequest(t, protocol, http.MethodPost, "/api/v1/scenes/"+fixture.sceneID+"/playback-plans",
			body, http.StatusOK)
		checkTranscodeHeight(t, plan["sessionId"].(string), 2160)
	})
	t.Run("explicit download limit", func(t *testing.T) {
		height := int64(1080)
		if _, err := fixture.database.UpsertClientPolicyScope(ctx, "production", "library", fixture.library.ID,
			storage.ClientPolicyPatch{MaxTranscodeHeight: &height}, 0); err != nil {
			t.Fatal(err)
		}
		checkDownload(t, otherDownloadInstallation, height)
	})
}
