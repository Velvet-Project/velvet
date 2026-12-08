package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func policyPatchMaxWidth(width, height int64) storage.ClientPolicyPatch {
	return storage.ClientPolicyPatch{MaxPlaybackWidth: &width, MaxPlaybackHeight: &height}
}

func directPlayPlanBody(renditionID, installationID string, failed map[string]any) map[string]any {
	body := map[string]any{"renditionId": renditionID, "capabilities": map[string]any{
		"containers": []string{"mp4", "hls"}, "videoCodecs": []string{"h264", "hevc"}, "audioCodecs": []string{"aac", "ac3"},
		"maxWidth": 0, "maxHeight": 0, "maxBitrate": 0, "projections": []string{"rectilinear"},
		"stereoLayouts": []string{"mono"}, "vrViewModes": []string{}, "preferredSourceIds": []string{},
		"allowRemux": true, "allowTranscode": true,
	}}
	if installationID != "" {
		body["installationId"] = installationID
	}
	if failed != nil {
		body["directPlayFailed"] = failed
	}
	return body
}

func planReasons(t *testing.T, plan map[string]any) []string {
	t.Helper()
	values, _ := plan["reasonCodes"].([]any)
	reasons := make([]string, 0, len(values))
	for _, value := range values {
		reasons = append(reasons, value.(string))
	}
	return reasons
}

func planVideoAction(plan map[string]any) any {
	return plan["streamPlan"].(map[string]any)["video"].(map[string]any)["action"]
}

// A direct-play failure plans the next option for that
// session, is remembered for that device only, shows in the admin share, and
// an administrator can clear it.
func TestDirectPlayFailedFallsBackIsRememberedPerDeviceAndAdminClearable(t *testing.T) {
	database, _, scene := createHTTPCatalogFixture(t)
	// Only an inspected file (known profile and level) is remembered.
	work, err := database.ClaimPendingInspection(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(context.Background(), storage.InspectionResult{BlobID: work.BlobID,
		Container: "mov,mp4,m4a,3gp,3g2,mj2", VideoCodec: "hevc", VideoProfile: "Main 10", VideoLevel: "123",
		Width: 1920, Height: 1080, DurationMS: 60_000, Audio: []storage.AudioStream{{Codec: "ac3", Channels: 6}}}); err != nil {
		t.Fatal(err)
	}
	graph, err := database.GetCanonicalSceneGraph(context.Background(), scene.ID)
	if err != nil {
		t.Fatal(err)
	}
	renditionID := graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	if profile := graph.Editions[0].Presentations[0].Renditions[0].Rendition.VideoProfile; profile != "Main 10" {
		t.Fatalf("fixture rendition profile = %q", profile)
	}
	planner := playback.New(database, playbackCapabilityStub{})
	planner.SetDelivery(ownershipDeliveryStarter{})
	user := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer.example", Subject: "viewer",
		Roles: []string{"user"}}
	admin := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer.example", Subject: "operator",
		Roles: []string{"admin"}}
	routesFor := func(principal httpapi.Principal) http.Handler {
		return httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, PlaybackSessions: database,
			PlaybackPlanner: planner, ClientPolicies: database, Audit: database,
			Identity: identityResolverStub{principal: principal}}).Routes()
	}
	viewer, operator := routesFor(user), routesFor(admin)
	path := "/api/v1/scenes/" + scene.ID + "/playback-plans"
	const deviceA, deviceB = "6f9619ff-8b86-4011-b42d-00c04fc964ff", "7f9619ff-8b86-4011-b42d-00c04fc964ff"

	first := performJSONRequest(t, viewer, http.MethodPost, path, directPlayPlanBody(renditionID, deviceA, nil), http.StatusOK)
	if first["intent"] != "direct" {
		t.Fatalf("unknown limits did not try direct: %#v", first)
	}
	fallback := performJSONRequest(t, viewer, http.MethodPost, path, directPlayPlanBody(renditionID, deviceA,
		map[string]any{"reason": "decode_error"}), http.StatusOK)
	if planVideoAction(fallback) != "transcode" || !slices.Contains(planReasons(t, fallback), "client_requested") ||
		!slices.Contains(planReasons(t, fallback), "direct_play_failed_reported") {
		t.Fatalf("fallback did not convert the video: %#v", fallback)
	}
	remembered := performJSONRequest(t, viewer, http.MethodPost, path, directPlayPlanBody(renditionID, deviceA, nil), http.StatusOK)
	if planVideoAction(remembered) != "transcode" ||
		!slices.Contains(planReasons(t, remembered), "direct_play_failure_remembered") {
		t.Fatalf("the device's failure was not remembered: %#v", remembered)
	}
	otherDevice := performJSONRequest(t, viewer, http.MethodPost, path, directPlayPlanBody(renditionID, deviceB, nil), http.StatusOK)
	if otherDevice["intent"] != "direct" {
		t.Fatalf("another device was blocked: %#v", otherDevice)
	}
	otherAccount := performJSONRequest(t, operator, http.MethodPost, path, directPlayPlanBody(renditionID, deviceA, nil), http.StatusOK)
	if otherAccount["intent"] != "direct" {
		t.Fatalf("another account's same installation id was blocked: %#v", otherAccount)
	}

	summary := performJSONRequest(t, operator, http.MethodGet, "/api/v1/performance/playback-delivery", nil, http.StatusOK)
	if summary["rememberedDirectPlayFailures"] != float64(1) {
		t.Fatalf("summary = %#v", summary)
	}
	windows := summary["windows"].([]any)
	day := windows[0].(map[string]any)
	all := day["all"].(map[string]any)
	if day["window"] != "24h" || all["total"] != float64(5) || all["direct"] != float64(3) ||
		all["videoTranscode"] != float64(2) || day["directPlayFallbacks"] != float64(2) {
		t.Fatalf("24h window = %#v", day)
	}
	reasons := day["topReasons"].([]any)
	if len(reasons) == 0 || reasons[0].(map[string]any)["code"] != "client_requested" {
		t.Fatalf("top reasons = %#v", reasons)
	}
	performJSONRequest(t, viewer, http.MethodGet, "/api/v1/performance/playback-delivery", nil, http.StatusForbidden)
	performJSONRequest(t, viewer, http.MethodDelete, "/api/v1/admin/playback/direct-play-failures", nil, http.StatusForbidden)

	// Clearing the encoders' memory leaves the devices' failures.
	encoders := performJSONRequest(t, operator, http.MethodDelete,
		"/api/v1/admin/playback/direct-play-failures?scope=encoders", nil, http.StatusOK)
	if encoders["cleared"] != float64(0) {
		t.Fatalf("an encoder clear removed a device failure: %#v", encoders)
	}
	performJSONRequest(t, operator, http.MethodDelete, "/api/v1/admin/playback/direct-play-failures?scope=everything",
		nil, http.StatusBadRequest)
	cleared := performJSONRequest(t, operator, http.MethodDelete,
		"/api/v1/admin/playback/direct-play-failures?scope=clients", nil, http.StatusOK)
	if cleared["cleared"] != float64(1) {
		t.Fatalf("cleared = %#v", cleared)
	}
	again := performJSONRequest(t, viewer, http.MethodPost, path, directPlayPlanBody(renditionID, deviceA, nil), http.StatusOK)
	if again["intent"] != "direct" {
		t.Fatalf("a cleared failure still blocked direct play: %#v", again)
	}
	events, err := database.ListAuthorizationAuditEvents(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	audited := false
	for _, event := range events {
		audited = audited || event.Action == "playback.direct_play_failures.clear"
	}
	if !audited {
		t.Fatalf("clearing remembered failures was not audited: %#v", events)
	}
}

func TestDirectPlayFailedRequestsAreValidated(t *testing.T) {
	for _, test := range []struct {
		name string
		body map[string]any
	}{
		{"installation id is not a UUID", directPlayPlanBody("rendition-flat", "my-phone", nil)},
		{"unknown reason", directPlayPlanBody("rendition-flat", "", map[string]any{"reason": "bored"})},
		{"no rendition", func() map[string]any {
			body := directPlayPlanBody("", "", map[string]any{"reason": "stalled"})
			delete(body, "renditionId")
			return body
		}()},
	} {
		t.Run(test.name, func(t *testing.T) {
			handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
				Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
					Subject: "fixture-user", Roles: []string{"user"}}},
				Scenes:          canonicalSceneStoreStub{graph: playbackSceneGraphFixture()},
				PlaybackPlanner: playback.New(canonicalSceneStoreStub{graph: playbackSceneGraphFixture()}, playbackCapabilityStub{}),
			})
			performJSONRequest(t, handler.Routes(), http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", test.body,
				http.StatusBadRequest)
		})
	}
}

func TestPlaybackPlanNamesThePolicyWhenServerPolicyLimitsTheFrame(t *testing.T) {
	database, _, scene := createHTTPCatalogFixture(t)
	if _, err := database.UpsertClientPolicyScope(context.Background(), "production", "installation", "default",
		policyPatchMaxWidth(1280, 720), 0); err != nil {
		t.Fatal(err)
	}
	planner := playback.New(database, playbackCapabilityStub{})
	planner.SetDelivery(ownershipDeliveryStarter{})
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, PlaybackSessions: database,
		PlaybackPlanner: planner, ClientPolicies: database, Audit: database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "viewer", Roles: []string{"user"}}}})
	plan := performJSONRequest(t, handler.Routes(), http.MethodPost, "/api/v1/scenes/"+scene.ID+"/playback-plans",
		directPlayPlanBody("", "", nil), http.StatusOK)
	if planVideoAction(plan) != "transcode" || !slices.Contains(planReasons(t, plan), "resolution_exceeds_policy") ||
		slices.Contains(planReasons(t, plan), "resolution_exceeds_client") {
		t.Fatalf("policy limit not named: %#v", plan["reasonCodes"])
	}
	// The conversion fits the policy, so the session it created stays allowed.
	performJSONRequest(t, handler.Routes(), http.MethodGet, "/api/v1/playback-sessions/"+plan["sessionId"].(string),
		nil, http.StatusOK)
}

type budgetPlanner struct{ reason string }

func (planner budgetPlanner) Resolve(context.Context, string, playback.Request) (playback.Plan, error) {
	return playback.Plan{}, &playback.BitrateBudgetError{Reason: planner.reason}
}

func TestPlaybackPlanNamesWhoseBitrateLimitWasMissed(t *testing.T) {
	for _, reason := range []string{"bitrate_exceeds_client", "bitrate_exceeds_policy"} {
		t.Run(reason, func(t *testing.T) {
			handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
				Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
					Subject: "fixture-user", Roles: []string{"user"}}},
				Scenes:          canonicalSceneStoreStub{graph: playbackSceneGraphFixture()},
				PlaybackPlanner: budgetPlanner{reason: reason},
			})
			response := performJSONRequest(t, handler.Routes(), http.MethodPost, "/api/v1/scenes/scene-1/playback-plans",
				directPlayPlanBody("rendition-flat", "", nil), http.StatusConflict)
			if response["error"].(map[string]any)["code"] != reason {
				t.Fatalf("409 code = %#v, want %s", response["error"], reason)
			}
		})
	}
}

// errorPlanner fails every plan, cancelling the request first when cancel is
// set (the client stopped waiting).
type errorPlanner struct{ cancel context.CancelFunc }

func (planner errorPlanner) Resolve(ctx context.Context, _ string, _ playback.Request) (playback.Plan, error) {
	if planner.cancel != nil {
		planner.cancel()
		return playback.Plan{}, fmt.Errorf("create opaque playback session: %w", ctx.Err())
	}
	return playback.Plan{}, errors.New("plan store unavailable")
}

func TestPlaybackPlanTellsAClientCloseFromAServerFailure(t *testing.T) {
	for _, test := range []struct {
		name   string
		cancel bool
		status int
		code   string
	}{
		{"client closed", true, 499, "client_closed_request"},
		{"server failure", false, http.StatusInternalServerError, "internal_error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			planner := errorPlanner{}
			if test.cancel {
				planner.cancel = cancel
			}
			handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
				Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
					Subject: "fixture-user", Roles: []string{"user"}}},
				Scenes:          canonicalSceneStoreStub{graph: playbackSceneGraphFixture()},
				PlaybackPlanner: planner,
			})
			body, _ := json.Marshal(directPlayPlanBody("rendition-flat", "", nil))
			request := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/scenes/scene-1/playback-plans",
				bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			request.Header.Set("Velvet-API-Version", "v1")
			response := httptest.NewRecorder()
			handler.Routes().ServeHTTP(response, request)
			if response.Code != test.status || !strings.Contains(response.Body.String(), `"`+test.code+`"`) {
				t.Fatalf("%d %s; want %d %s", response.Code, response.Body.String(), test.status, test.code)
			}
		})
	}
}
