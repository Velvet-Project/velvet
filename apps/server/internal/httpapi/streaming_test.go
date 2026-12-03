package httpapi_test

import (
	"encoding/json"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// TestMediaResponsesMarkStreaming proves the playback signal the pHash
// backfill follows: a media response marks the server as streaming, while
// a descriptor or a launch does not.
func TestMediaResponsesMarkStreaming(t *testing.T) {
	monitor := playback.NewStreamingMonitor(playback.DefaultStreamingWindow)
	host := externalPlayerFixture(t, "", func(deps *httpapi.Dependencies, _ *storage.Database) {
		deps.Streaming = monitor
	})
	call := func(method, path, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		host.handler.Routes().ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader(body)))
		return response
	}
	launch := call("POST", "/api/v1/scenes/"+host.sceneID+"/external-playback", `{"targetId":"org.example.fixture-player"}`)
	if launch.Code != 201 {
		t.Fatalf("launch: %d %s", launch.Code, launch.Body.String())
	}
	var granted struct{ LaunchURL string }
	_ = json.Unmarshal(launch.Body.Bytes(), &granted)
	parsed, _ := url.Parse(strings.TrimPrefix(granted.LaunchURL, "fixtureplayer://"))
	if result := call("GET", parsed.Path, ""); result.Code != 200 || monitor.Streaming() {
		t.Fatalf("descriptor: %d, streaming %t; want 200 and no streaming", result.Code, monitor.Streaming())
	}
	mediaPath := strings.TrimSuffix(parsed.Path, "video.json") + "media.mp4"
	if result := call("GET", mediaPath, ""); result.Code != 200 || !monitor.Streaming() {
		t.Fatalf("media: %d, streaming %t; want 200 while streaming", result.Code, monitor.Streaming())
	}
}
