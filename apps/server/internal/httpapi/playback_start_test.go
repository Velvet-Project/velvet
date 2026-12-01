package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// TestPlaybackPlanStartsATranscodeAtTheRequestedPosition: the plan
// request's startPositionMs reaches the planner, and a transcoded plan says
// where its stream starts; a negative start is rejected.
func TestPlaybackPlanStartsATranscodeAtTheRequestedPosition(t *testing.T) {
	graph := playbackSceneGraphFixture()
	for presentation := range graph.Editions[0].Presentations {
		for rendition := range graph.Editions[0].Presentations[presentation].Renditions {
			value := &graph.Editions[0].Presentations[presentation].Renditions[rendition].Rendition
			value.VideoCodec, value.DurationMS = "hevc", 3_600_000
		}
	}
	store := canonicalSceneStoreStub{graph: graph}
	identity := identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "fixture-user", Roles: []string{"user"},
	}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: &identity, Scenes: store,
		PlaybackPlanner: playback.New(inspectedSceneStore{store}, playbackCapabilityStub{})})
	post := func(start string) *httptest.ResponseRecorder {
		body := `{"xrMode":"theater","startPositionMs":` + start + `,"capabilities":{
			"devicePresentationClass":"theater_only","containers":["hls","mp4"],"videoCodecs":["h264"],
			"audioCodecs":["aac"],"maxWidth":1920,"maxHeight":1080,"maxBitrate":20000000,
			"projections":["rectilinear"],"stereoLayouts":["mono"],"vrViewModes":["viewport_2d"],
			"preferredSourceIds":[],"allowRemux":true,"allowTranscode":true}}`
		request := httptest.NewRequest(http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", strings.NewReader(body))
		request.Header.Set("Velvet-API-Version", "v1")
		response := httptest.NewRecorder()
		handler.Routes().ServeHTTP(response, request)
		return response
	}
	response := post("1801500")
	if response.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", response.Code, response.Body.String())
	}
	var plan struct {
		Intent                 string `json:"intent"`
		StartPositionMS        int64  `json:"startPositionMs"`
		StartPositionSupported *bool  `json:"startPositionSupported"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &plan); err != nil {
		t.Fatal(err)
	}
	if plan.Intent != "transcode" || plan.StartPositionMS != 1_800_000 || plan.StartPositionSupported == nil ||
		!*plan.StartPositionSupported {
		t.Fatalf("plan = %+v; want a transcode starting at 30:00", plan)
	}
	if response := post("-1"); response.Code != http.StatusBadRequest {
		t.Fatalf("negative start: %d %s", response.Code, response.Body.String())
	}
	if response := post("86400001"); response.Code != http.StatusBadRequest {
		t.Fatalf("start past 24 hours: %d %s", response.Code, response.Body.String())
	}
}

// inspectedSceneStore knows its blobs' audio (AAC stereo), as an inspected
// library does: an offset session plans its AAC from it.
type inspectedSceneStore struct{ canonicalSceneStoreStub }

func (inspectedSceneStore) BlobAudioStreams(context.Context, string) ([]storage.AudioStream, bool, error) {
	return []storage.AudioStream{{Codec: "aac", Channels: 2, ChannelLayout: "stereo"}}, true, nil
}
