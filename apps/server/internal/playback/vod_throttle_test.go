package playback

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// longVODRunner is a 300-segment (10 min) runner with viewer a and a demand
// tracker, its clock at now.
func longVODRunner(t *testing.T, now *time.Time) (*vodRunner, *DemandTracker) {
	t.Helper()
	plan, _ := json.Marshal(transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode},
		ExpectedDurationMS: 600_000})
	demand := NewDemandTracker()
	demand.now = func() time.Time { return *now }
	vod := newVODRunner(t.TempDir(), storage.PlaybackSession{StreamPlanJSON: string(plan)}, vodGridPlan(600_000), demand)
	vod.now = func() time.Time { return *now }
	vod.viewer("a", map[string]namedPlaybackResource{})
	return vod, demand
}

// run starts a run at start that has produced through next.
func (vod *vodRunner) testRun(start, next int) {
	vod.beginRun(start, "run")
	vod.mu.Lock()
	vod.run.next = next
	for index := start; index < next; index++ {
		vod.produced[index] = true
	}
	vod.mu.Unlock()
}

func TestVODSeekWindowFollowsTheEncodeSpeed(t *testing.T) {
	now := time.Unix(10_000, 0)
	vod, _ := longVODRunner(t, &now)
	vod.testRun(0, 0)
	// No speed yet: Silo's two segments.
	vod.mu.Lock()
	window := vod.seekWindowLocked(now)
	vod.mu.Unlock()
	if window != vodSeekSegments {
		t.Fatalf("unknown speed window = %d; want %d", window, vodSeekSegments)
	}
	for _, test := range []struct {
		perSegment time.Duration
		want       int
	}{
		{100 * time.Millisecond, vodFarSegments}, // fast: capped at the old window
		{time.Second, 3},                         // 3 s restart cost / 1 s per segment
		{4 * time.Second, 0},                     // slower than a restart: only the segment in progress waits
	} {
		vod.testRun(0, 10)
		later := now.Add(10 * test.perSegment)
		vod.mu.Lock()
		got := vod.seekWindowLocked(later)
		vod.mu.Unlock()
		if got != test.want {
			t.Fatalf("%s per segment: window %d; want %d", test.perSegment, got, test.want)
		}
	}
}

func TestVODSlowEncodeRestartsAtANearSeek(t *testing.T) {
	now := time.Unix(10_000, 0)
	vod, _ := longVODRunner(t, &now)
	vod.testRun(0, 10)
	now = now.Add(40 * time.Second) // 4 s per segment
	if _, _, err := vod.request("a", 10, now); err != nil || vod.shouldStop() {
		t.Fatalf("the segment in progress restarted the encoder: %v", err)
	}
	if _, _, err := vod.request("a", 12, now); err != nil || !vod.shouldStop() {
		t.Fatalf("a seek two segments past a slow encoder waited: %v", err)
	}
}

func TestVODThrottlesFiveMinutesAheadAndResumesWithinOne(t *testing.T) {
	now := time.Unix(10_000, 0)
	vod, demand := longVODRunner(t, &now)
	demand.SegmentRequested("a", 1) // the viewer is at segment 0
	vod.testRun(0, vodThrottleAhead)
	if vod.shouldStop() {
		t.Fatal("throttled at exactly five minutes ahead")
	}
	vod.testRun(0, vodThrottleAhead+1)
	if !vod.shouldStop() || !vod.takeThrottled() {
		t.Fatal("did not throttle past five minutes ahead")
	}
	next := vodThrottleAhead + 1
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := vod.awaitDemand(ctx, next); err == nil {
		t.Fatal("resumed with the viewer still five minutes behind")
	}
	// The viewer comes within a minute of the first missing segment.
	demand.SegmentRequested("a", next-vodResumeWithin+1)
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := vod.awaitDemand(ctx, next); err != nil {
		t.Fatalf("did not resume: %v", err)
	}
}

func TestVODThrottledRunResumesForAFarSeek(t *testing.T) {
	now := time.Unix(10_000, 0)
	vod, demand := longVODRunner(t, &now)
	demand.SegmentRequested("a", 1)
	vod.testRun(0, vodThrottleAhead+1)
	if !vod.shouldStop() || !vod.takeThrottled() {
		t.Fatal("did not throttle")
	}
	vod.endRun(false)
	if _, _, err := vod.request("a", 250, now); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := vod.awaitDemand(ctx, vodThrottleAhead+1); err != nil {
		t.Fatalf("a far seek did not resume the encoder: %v", err)
	}
	if start, ok := vod.nextStart(); !ok || start != 250 {
		t.Fatalf("resumed at %d %t; want 250", start, ok)
	}
}
