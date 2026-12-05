package playback

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// TestOnViewedWaitsForAViewerRequest: the call runs once, on the session's
// first media playlist or segment request, at once for a viewed session, and
// never after cancel or for another session.
func TestOnViewedWaitsForAViewerRequest(t *testing.T) {
	t.Parallel()
	tracker := NewDemandTracker()
	calls := make(chan string, 8)
	call := func(name string) func() { return func() { calls <- name } }
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-calls:
			if got != want {
				t.Fatalf("called %q, want %q", got, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%q was not called", want)
		}
	}
	quiet := func() {
		t.Helper()
		select {
		case got := <-calls:
			t.Fatalf("%q was called", got)
		case <-time.After(20 * time.Millisecond):
		}
	}
	tracker.OnViewed("playlist", call("playlist"))
	tracker.OnViewed("segment", call("segment"))
	cancel := tracker.OnViewed("cancelled", call("cancelled"))
	tracker.PlaylistRequested("other")
	quiet()
	tracker.PlaylistRequested("playlist")
	expect("playlist")
	tracker.PlaylistRequested("playlist")
	tracker.SegmentRequested("segment", 1)
	expect("segment")
	cancel()
	tracker.SegmentRequested("cancelled", 1)
	quiet()
	tracker.OnViewed("playlist", call("viewed"))
	expect("viewed")
	var none *DemandTracker
	none.OnViewed("playlist", call("nil"))()
	quiet()
}

// TestWarmCopyStartsNoFullRead: a copied-video session whose audio converts
// reads a non-MP4 source whole only once a viewer requests its media
// playlist; a warm session that is only probed starts no read.
func TestWarmCopyStartsNoFullRead(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	fake := filepath.Join(dir, "ffmpeg")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ntouch "+shellQuote(marker)+"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	input := filepath.Join(dir, "source.mkv")
	if err := os.WriteFile(input, []byte{0x1a, 0x45, 0xdf, 0xa3}, 0o600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(transcode.Plan{Video: transcode.Stream{Action: transcode.ActionCopy},
		Audio: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"}, ExpectedDurationMS: 60_000})
	session := storage.PlaybackSession{ID: "warm", StreamPlanJSON: string(body)}
	tracker := NewDemandTracker()
	service := &DeliveryService{config: DeliveryConfig{VOD: true, FFmpegPath: fake, Demand: tracker}}
	ran := func() bool {
		_, err := os.Stat(marker)
		return err == nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, ok := service.vodPlanFor(ctx, session, input); ok {
		t.Fatal("an unindexed copy was on demand")
	}
	time.Sleep(50 * time.Millisecond)
	if ran() {
		t.Fatal("a warm session read its source")
	}
	tracker.PlaylistRequested(session.ID)
	deadline := time.Now().Add(10 * time.Second)
	for !ran() {
		if time.Now().After(deadline) {
			t.Fatal("a viewed session did not read its source")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// A session that ended before a viewer came never reads.
	ended, end := context.WithCancel(context.Background())
	other := filepath.Join(dir, "other.mkv")
	if err := os.WriteFile(other, []byte{0x1a, 0x45, 0xdf, 0xa3}, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	session.ID = "ended"
	service.vodPlanFor(ended, session, other)
	end()
	time.Sleep(20 * time.Millisecond)
	tracker.PlaylistRequested(session.ID)
	time.Sleep(50 * time.Millisecond)
	service.keyframes.fullRead.Lock()
	service.keyframes.fullRead.Unlock()
	if ran() {
		t.Fatal("an ended session read its source")
	}
}
