package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// TestPlaybackPlanListsAndPicksAudioStreams: the plan lists the rendition's
// audio streams and the one it delivers; audioStreamIndex picks another, which
// remuxes the file; an index past 63 is rejected.
func TestPlaybackPlanListsAndPicksAudioStreams(t *testing.T) {
	graph := playbackSceneGraphFixture()
	for presentation := range graph.Editions[0].Presentations {
		for rendition := range graph.Editions[0].Presentations[presentation].Renditions {
			value := &graph.Editions[0].Presentations[presentation].Renditions[rendition].Rendition
			value.AudioStreams = []storage.AudioStream{
				{Codec: "aac", Channels: 2, ChannelLayout: "stereo", Language: "eng", Default: true},
				{Codec: "ac3", Channels: 6, ChannelLayout: "5.1(side)", Language: "deu", Title: strings.Repeat("é", 150)},
				{Channels: 2},
			}
		}
	}
	store := canonicalSceneStoreStub{graph: graph}
	identity := identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "fixture-user", Roles: []string{"user"},
	}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: &identity, Scenes: store,
		PlaybackPlanner: playback.New(inspectedSceneStore{store}, playbackCapabilityStub{})})
	post := func(index string) *httptest.ResponseRecorder {
		body := `{"xrMode":"theater",` + index + `"capabilities":{
			"devicePresentationClass":"theater_only","containers":["hls","mp4"],"videoCodecs":["h264"],
			"audioCodecs":["aac","ac3"],"maxWidth":1920,"maxHeight":1080,"maxBitrate":20000000,
			"projections":["rectilinear"],"stereoLayouts":["mono"],"vrViewModes":["viewport_2d"],
			"preferredSourceIds":[],"allowRemux":true,"allowTranscode":true}}`
		request := httptest.NewRequest(http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", strings.NewReader(body))
		request.Header.Set("Velvet-API-Version", "v1")
		response := httptest.NewRecorder()
		handler.Routes().ServeHTTP(response, request)
		return response
	}
	type planBody struct {
		Intent       string `json:"intent"`
		AudioStreams []struct {
			Index         int64  `json:"index"`
			Codec         string `json:"codec"`
			Language      string `json:"language"`
			Channels      int64  `json:"channels"`
			ChannelLayout string `json:"channelLayout"`
			Title         string `json:"title"`
			Default       bool   `json:"default"`
		} `json:"audioStreams"`
		AudioStreamIndex *int64 `json:"audioStreamIndex"`
		StreamPlan       struct {
			Audio struct {
				Action      string `json:"action"`
				SourceCodec string `json:"sourceCodec"`
			} `json:"audio"`
		} `json:"streamPlan"`
	}
	decode := func(response *httptest.ResponseRecorder) planBody {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("plan: %d %s", response.Code, response.Body.String())
		}
		var plan planBody
		if err := json.Unmarshal(response.Body.Bytes(), &plan); err != nil {
			t.Fatal(err)
		}
		return plan
	}
	plan := decode(post(""))
	if plan.Intent != "direct" || plan.AudioStreamIndex == nil || *plan.AudioStreamIndex != 0 ||
		len(plan.AudioStreams) != 2 || plan.AudioStreams[1].Index != 1 || plan.AudioStreams[1].Codec != "ac3" ||
		plan.AudioStreams[1].Language != "deu" || plan.AudioStreams[1].Channels != 6 || !plan.AudioStreams[0].Default ||
		len(plan.AudioStreams[1].Title) != 200 {
		t.Fatalf("default plan = %+v", plan)
	}
	plan = decode(post(`"audioStreamIndex":1,`))
	if plan.Intent == "direct" || plan.AudioStreamIndex == nil || *plan.AudioStreamIndex != 1 ||
		plan.StreamPlan.Audio.Action != "copy" || plan.StreamPlan.Audio.SourceCodec != "ac3" {
		t.Fatalf("second stream plan = %+v", plan)
	}
	if response := post(`"audioStreamIndex":64,`); response.Code != http.StatusBadRequest {
		t.Fatalf("index 64: %d %s", response.Code, response.Body.String())
	}
}
