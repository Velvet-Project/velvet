package playback

import (
	"context"
	"os"
	"testing"
	"testing/synctest"
	"time"
)

func TestWarmPlaybackLocation(t *testing.T) {
	graph := startOffsetGraph("hevc", 380300)
	check := func(wantBlob, wantLocation string) {
		t.Helper()
		if blob, location, _, _ := warmPlaybackLocation(graph, false); blob != wantBlob || location != wantLocation {
			t.Fatalf("selected %q/%q, want %q/%q", blob, location, wantBlob, wantLocation)
		}
	}
	check("blob-1", "location-1")
	presentation := &graph.Editions[0].Presentations[0]
	rendition := &presentation.Renditions[0].Rendition
	rendition.Width, rendition.Height = 1214, 2160
	check("blob-1", "location-1")
	rendition.Width = 0
	check("", "")
	rendition.Width, rendition.Height = 3840, 2160
	check("blob-1", "location-1")
	rendition.Width, rendition.Height = 1280, 720
	check("", "")
	rendition.Width, rendition.Height = 1920, 1080
	check("blob-1", "location-1")
	rendition.Width, rendition.Height = 1280, 720
	if blob, _, _, _ := warmPlaybackLocation(graph, true); blob != "blob-1" {
		t.Fatal("authorized resume should warm the 720p source")
	}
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
	synctest.Test(t, func(t *testing.T) {
		var w sourceWarmups
		newItem := func(id string) *sourceIntent {
			return &sourceIntent{owner: "viewer", blob: id, run: func(ctx context.Context, item *sourceIntent) { <-ctx.Done() }}
		}
		first := newItem("one")
		w.schedule(t.Context(), first)
		resume := newItem("one")
		resume.position.Store(60000)
		w.schedule(t.Context(), resume)
		if first.position.Load() != 60000 {
			t.Fatal("resume did not upgrade the in-flight read")
		}
		w.schedule(t.Context(), newItem("two"))
		synctest.Wait()
		if w.current == nil || w.current.blob != "two" {
			t.Fatal("did not replace obsolete read")
		}
		w.prioritize("other", "three")
		synctest.Wait()
		if w.current == nil {
			t.Fatal("another viewer cancelled this read")
		}
		w.prioritize("viewer", "three")
		synctest.Wait()
		if w.current != nil {
			t.Fatal("real play did not preempt speculation")
		}
		w.schedule(t.Context(), newItem("four"))
		time.Sleep(5 * time.Second)
		synctest.Wait()
		if w.current != nil {
			t.Fatal("no timeout")
		}
	})
}

func TestQueuedHintRequiresCompletedUnchangedSource(t *testing.T) {
	path := t.TempDir() + "/video"
	write := func(content string) os.FileInfo {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	initial := write("start")
	done := make(chan os.FileInfo, 1)
	if queuedHintMatches(nil, initial) || queuedHintMatches(done, initial) {
		t.Fatal("missing hint suppressed active read")
	}
	done <- initial
	if !queuedHintMatches(done, initial) {
		t.Fatal("completed hint ignored")
	}
	done <- initial
	if queuedHintMatches(done, write("changed")) {
		t.Fatal("stale hint reused")
	}
	close(done)
	if queuedHintMatches(done, initial) {
		t.Fatal("failed hint reused")
	}
}
