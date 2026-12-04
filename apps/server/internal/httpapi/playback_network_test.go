package httpapi_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func networkPlanBody(installationID string, network map[string]any) map[string]any {
	body := directPlayPlanBody("", installationID, nil)
	delete(body, "renditionId")
	if network != nil {
		body["network"] = network
	}
	return body
}

// A buffering report plans under a cap the device keeps; a step up doubles it; a bad report is refused.
func TestPlaybackPlanDownshiftsStepsUpAndRemembersTheCapPerDevice(t *testing.T) {
	database, _, scene := createHTTPCatalogFixture(t)
	work, err := database.ClaimPendingInspection(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(context.Background(), storage.InspectionResult{BlobID: work.BlobID,
		Container: "mov,mp4,m4a,3gp,3g2,mj2", VideoCodec: "hevc", VideoProfile: "Main 10", VideoLevel: "123",
		Width: 1920, Height: 1080, Bitrate: 20_000_000, DurationMS: 60_000,
		Audio: []storage.AudioStream{{Codec: "ac3", Channels: 6}}}); err != nil {
		t.Fatal(err)
	}
	planner := playback.New(database, playbackCapabilityStub{})
	planner.SetDelivery(ownershipDeliveryStarter{})
	routesFor := func(subject, role string) http.Handler {
		return httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, PlaybackSessions: database,
			PlaybackPlanner: planner, ClientPolicies: database, Audit: database,
			Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
				Issuer: "https://issuer.example", Subject: subject, Roles: []string{role}}}}).Routes()
	}
	viewer := routesFor("viewer", "user")
	path := "/api/v1/scenes/" + scene.ID + "/playback-plans"
	const device = "6f9619ff-8b86-4011-b42d-00c04fc964ff"

	first := performJSONRequest(t, viewer, http.MethodPost, path, networkPlanBody(device, nil), http.StatusOK)
	if _, hasCap := first["networkCap"]; first["intent"] != "direct" || hasCap {
		t.Fatalf("first = %#v", first)
	}
	down := performJSONRequest(t, viewer, http.MethodPost, path, networkPlanBody(device, map[string]any{
		"action": "down", "fromSessionId": first["sessionId"], "measuredKbps": 2000}), http.StatusOK)
	capped, _ := down["networkCap"].(map[string]any)
	if planVideoAction(down) != "transcode" || capped["bitrate"] != float64(1_600_000) || capped["canStepUp"] != true ||
		!slices.Contains(planReasons(t, down), "network_downshift") {
		t.Fatalf("down = %#v", down)
	}
	next := performJSONRequest(t, viewer, http.MethodPost, path, networkPlanBody(device, nil), http.StatusOK)
	if stored, _ := next["networkCap"].(map[string]any); stored["bitrate"] != float64(1_600_000) {
		t.Fatalf("the device's next plan = %#v", next)
	}
	otherDevice := performJSONRequest(t, viewer, http.MethodPost, path,
		networkPlanBody("9f9619ff-8b86-4011-b42d-00c04fc964ff", nil), http.StatusOK)
	if _, hasCap := otherDevice["networkCap"]; otherDevice["intent"] != "direct" || hasCap {
		t.Fatalf("another device's plan = %#v", otherDevice)
	}
	up := performJSONRequest(t, viewer, http.MethodPost, path, networkPlanBody(device, map[string]any{
		"action": "up", "fromSessionId": next["sessionId"]}), http.StatusOK)
	if raised, _ := up["networkCap"].(map[string]any); raised["bitrate"] != float64(3_200_000) {
		t.Fatalf("up = %#v", up)
	}
	t.Run("zero measured throughput", func(t *testing.T) {
		invalid := performJSONRequest(t, viewer, http.MethodPost, path, networkPlanBody(device, map[string]any{
			"action": "down", "fromSessionId": up["sessionId"], "measuredKbps": 0}), http.StatusBadRequest)
		if apiError, _ := invalid["error"].(map[string]any); apiError["code"] != "invalid_request" {
			t.Fatalf("zero measured throughput = %#v", invalid)
		}
	})
	performJSONRequest(t, viewer, http.MethodPost, path, networkPlanBody(device, map[string]any{
		"action": "sideways", "fromSessionId": up["sessionId"]}), http.StatusBadRequest)
	badSession := performJSONRequest(t, viewer, http.MethodPost, path, networkPlanBody(device, map[string]any{
		"action": "down", "fromSessionId": "7f9619ff-8b86-4011-b42d-00c04fc964ff"}), http.StatusBadRequest)
	if apiError, _ := badSession["error"].(map[string]any); apiError["code"] != "invalid_request" {
		t.Fatalf("bad session = %#v", badSession)
	}
	performJSONRequest(t, routesFor("operator", "admin"), http.MethodPost, path, networkPlanBody(device, map[string]any{
		"action": "down", "fromSessionId": up["sessionId"]}), http.StatusBadRequest)
}
