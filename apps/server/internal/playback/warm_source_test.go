package playback

import (
	"testing"
	"time"
)

func TestWarmPlaybackLocation(t *testing.T) {
	graph := startOffsetGraph("hevc", 380300)
	check := func(wantBlob, wantLocation string) {
		t.Helper()
		if blob, location := warmPlaybackLocation(graph); blob != wantBlob || location != wantLocation {
			t.Fatalf("selected %q/%q, want %q/%q", blob, location, wantBlob, wantLocation)
		}
	}
	check("", "")
	presentation := &graph.Editions[0].Presentations[0]
	rendition := &presentation.Renditions[0].Rendition
	rendition.Width, rendition.Height = 1214, 2160
	check("blob-1", "location-1")
	rendition.Width = 0
	check("", "")
	rendition.Width, rendition.Height = 1920, 1080
	presentation.Presentation.Kind = "vr"
	check("blob-1", "location-1")
	location := &presentation.Renditions[0].Availability.AvailableLocations[0]
	location.SourceEnabled = false
	check("", "")
	location.SourceEnabled = true
	location.Available = false
	check("", "")
	location.Available = true
	other := presentation.Renditions[0]
	other.Rendition.BlobID = "blob-2"
	presentation.Renditions = append(presentation.Renditions, other)
	check("", "")
}

func TestSourceWarmups(t *testing.T) {
	var warm sourceWarmups
	now := time.Now()
	if !warm.begin("current", now) || warm.begin("current", now) || !warm.begin("next", now) || warm.begin("third", now) {
		t.Fatal("expected two distinct concurrent source lookups")
	}
	warm.finish("next")
	if warm.begin("next", now) || !warm.begin("third", now) {
		t.Fatal("cooldown should only apply to the finished source")
	}
	warm.finish("third")
	later := time.Now().Add(time.Minute)
	if warm.begin("current", later) || !warm.begin("next", later) {
		t.Fatal("in-flight lock must survive expiry of finished lookups")
	}
}
