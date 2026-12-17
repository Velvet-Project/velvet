package playback

import (
	"testing"
	"time"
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
