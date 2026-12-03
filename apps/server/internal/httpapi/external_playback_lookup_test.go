package httpapi_test

import (
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Launching a scene in an external player starts playback like a playback
// session does, so it queues the scene's lookup on open too, without
// waiting for it.
func TestExternalPlaybackQueuesLookupOnOpen(t *testing.T) {
	var recorder *sceneOpenRecorder
	host := externalPlayerFixture(t, "", func(dependencies *httpapi.Dependencies, database *storage.Database) {
		service, err := jobservice.New(database)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		recorder = &sceneOpenRecorder{Service: service, calls: make(chan [2]string, 4), release: make(chan struct{})}
		t.Cleanup(func() { close(recorder.release) })
		dependencies.Jobs = recorder
	})
	response := httptest.NewRecorder()
	request := httptest.NewRequest("POST", "/api/v1/scenes/"+host.sceneID+"/external-playback",
		strings.NewReader(`{"targetId":"org.example.fixture-player"}`))
	request.Header.Set("Authorization", "Bearer viewer-credential")
	host.handler.Routes().ServeHTTP(response, request)
	if response.Code != 201 {
		t.Fatalf("launch: %d %s", response.Code, response.Body.String())
	}
	select {
	case call := <-recorder.calls:
		if call[0] != host.sceneID || call[1] == "" || call[1] == "anonymous" {
			t.Fatalf("lookup on external playback = %q", call)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("external playback queued no lookup")
	}
}
