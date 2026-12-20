package playback

import (
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestStreamingMonitorCountsResponsesInFlightAndWithinTheWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	monitor := NewStreamingMonitor(time.Minute)
	monitor.now = func() time.Time { return now }
	if monitor.Streaming() {
		t.Fatal("a new monitor reports streaming")
	}
	end := monitor.Begin()
	now = now.Add(10 * time.Minute)
	if !monitor.Streaming() {
		t.Fatal("a long response in flight is not streaming")
	}
	end()
	end()
	now = now.Add(59 * time.Second)
	if !monitor.Streaming() {
		t.Fatal("a response that ended within the window is not streaming")
	}
	now = now.Add(2 * time.Second)
	if monitor.Streaming() {
		t.Fatal("streaming outlived the window")
	}
	var missing *StreamingMonitor
	missing.Begin()()
	if missing.Streaming() || (&StreamingMonitor{}).Streaming() {
		t.Fatal("a nil or zero monitor reports streaming")
	}
	if NewStreamingMonitor(0).window != DefaultStreamingWindow {
		t.Fatal("a zero window does not use the default")
	}
}

func TestStartupPriorityIsBoundedAcrossRetries(t *testing.T) {
	now := time.Unix(1800000000, 0)
	monitor := NewStreamingMonitor(time.Minute)
	monitor.now = func() time.Time { return now }
	if monitor.StartupRemaining() != 0 {
		t.Fatal("idle scanner paused")
	}
	monitor.prioritizeStartup()
	now = now.Add(8 * time.Second)
	monitor.prioritizeStartup()
	if left := monitor.StartupRemaining(); left != 4*time.Second {
		t.Fatalf("retry extended pause: %v", left)
	}
	now = now.Add(5 * time.Second)
	monitor.prioritizeStartup()
	if monitor.StartupRemaining() != 0 {
		t.Fatal("no recovery window for scanning")
	}
	now = now.Add(17 * time.Second)
	monitor.prioritizeStartup()
	if monitor.StartupRemaining() != 12*time.Second {
		t.Fatal("subsequent playback did not get priority")
	}
}

func TestAdaptiveBackgroundPlayback(t *testing.T) {
	now := time.Unix(1800000000, 0)
	monitor := NewStreamingMonitor(time.Minute)
	monitor.now = func() time.Time { return now }
	check := func(want int) {
		t.Helper()
		if got := monitor.BackgroundMediaLimit(); got != want {
			t.Fatalf("background limit at %v = %d, want %d", now, got, want)
		}
	}
	end := monitor.Begin()
	defer end()
	monitor.prioritizeStartup()
	watch := stallWatch{started: now, ffmpegWatch: ffmpegWatch{publisher: &packagePublisher{}}}
	now = now.Add(1250 * time.Millisecond)
	watch.protectPlayback(now, monitor)
	check(-1)
	now = now.Add(250 * time.Millisecond)
	watch.protectPlayback(now, monitor)
	check(0)
	now = now.Add(2500 * time.Millisecond)
	watch.protectPlayback(now, monitor)
	check(1)
	if left := monitor.StartupRemaining(); left != 8*time.Second {
		t.Fatalf("slow opening extended the read pause: %v", left)
	}
	watch.publisher.started = true
	now = now.Add(10 * time.Second)
	watch.protectPlayback(now, monitor)
	check(2)
	now = now.Add(10 * time.Second)
	watch.protectPlayback(now, monitor)
	check(-1)
	// The same viewer can still be streaming throughout recovery.
	if !monitor.Streaming() {
		t.Fatal("lost streaming activity")
	}
}

func TestAdaptiveBackgroundPendingSegment(t *testing.T) {
	now := time.Unix(1800000000, 0)
	monitor := NewStreamingMonitor(time.Minute)
	monitor.now = func() time.Time { return now }
	vod := &vodRunner{}
	watch := stallWatch{started: now.Add(-time.Minute), ffmpegWatch: ffmpegWatch{publisher: &packagePublisher{started: true}, vod: vod}}
	vod.reading.Store(1)
	for range 5 {
		watch.protectPlayback(now, monitor)
		now = now.Add(time.Second)
		vod.run.next++
	}
	vod.reading.Store(0)
	watch.protectPlayback(now, monitor)
	now = now.Add(time.Minute)
	vod.reading.Store(1)
	watch.protectPlayback(now, monitor)
	if monitor.BackgroundMediaLimit() != -1 {
		t.Fatal("successive short reads or an idle gap reported pressure")
	}
	now = now.Add(1500 * time.Millisecond)
	watch.protectPlayback(now, monitor)
	if monitor.BackgroundMediaLimit() != 0 || monitor.StartupRemaining() != 12*time.Second {
		t.Fatal("stuck segment did not get a bounded read pause")
	}
	for second := 1; second < 30; second++ {
		now = now.Add(time.Second)
		watch.protectPlayback(now, monitor)
		if second >= 4 && monitor.BackgroundMediaLimit() != 1 {
			t.Fatal("continuous pressure starved background work")
		}
		if second >= 12 && monitor.StartupRemaining() != 0 {
			t.Fatal("continuous pressure starved Ceph scans")
		}
	}
	vod.reading.Store(0)
	now = now.Add(21 * time.Second)
	watch.protectPlayback(now, monitor)
	if monitor.BackgroundMediaLimit() != -1 {
		t.Fatal("cancelled read kept background work limited")
	}
}

func TestAdaptiveBackgroundIgnoresNonViewerRuns(t *testing.T) {
	now := time.Unix(1800000000, 0)
	monitor := NewStreamingMonitor(time.Minute)
	monitor.now = func() time.Time { return now }
	for _, run := range []ffmpegWatch{
		{},
		{publisher: &packagePublisher{}, remote: &remoteRun{}},
		{publisher: &packagePublisher{}, session: storage.PlaybackSession{Purpose: storage.PlaybackPurposeDownload}},
	} {
		watch := stallWatch{started: now.Add(-time.Minute), ffmpegWatch: run}
		watch.protectPlayback(now, monitor)
	}
	var absent *StreamingMonitor
	if monitor.BackgroundMediaLimit() != -1 || monitor.StartupRemaining() != 0 ||
		absent.BackgroundMediaLimit() != -1 || absent.slowPlayback() || (&StreamingMonitor{}).BackgroundMediaLimit() != -1 {
		t.Fatal("unexpected playback pressure")
	}
}
