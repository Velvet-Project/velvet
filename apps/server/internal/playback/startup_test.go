package playback

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"
)

type startupClock struct{ now time.Time }

func (clock *startupClock) advance(duration time.Duration) { clock.now = clock.now.Add(duration) }

func newTestStartupTracker(t *testing.T) (*StartupTracker, *startupClock, *bytes.Buffer) {
	t.Helper()
	clock := &startupClock{now: time.Unix(1_700_000_000, 0)}
	logs := &bytes.Buffer{}
	tracker := NewStartupTracker()
	tracker.now = func() time.Time { return clock.now }
	tracker.logger = slog.New(slog.NewJSONHandler(logs, nil))
	return tracker, clock, logs
}

func TestStartupTrackerLogsStageDurationsOnceWhenFirstSegmentIsServed(t *testing.T) {
	tracker, clock, logs := newTestStartupTracker(t)
	tracker.sessionCreated("opaque-1", "video_transcode")
	clock.advance(40 * time.Millisecond)
	tracker.PipelineStarted("opaque-1", "transcode")
	tracker.detail("opaque-1", "session_to_launch_ms", nil)
	tracker.detail("opaque-1", "slot_wait_ms", int64(14))
	clock.advance(2 * time.Second)
	tracker.detail("opaque-1", "session_to_launch_ms", nil)
	tracker.FirstSegmentPublished("opaque-1")
	tracker.FirstSegmentPublished("opaque-1") // later revisions do not move the mark
	clock.advance(150 * time.Millisecond)
	tracker.FirstSegmentServed("opaque-1")
	clock.advance(time.Second)
	tracker.FirstSegmentServed("opaque-1") // later segments are not first segments

	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected exactly one startup log line, got %d: %s", len(lines), logs.String())
	}
	var entry map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &entry); err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{"slot_wait_ms": 14, "session_to_launch_ms": 40, "session_to_pipeline_ms": 40, "pipeline_to_first_segment_ms": 2000,
		"first_segment_to_served_ms": 150, "session_to_first_served_ms": 2190}
	if entry["msg"] != "playback startup" || entry["mode"] != "transcode" || entry["delivery"] != "video_transcode" || entry["session_id"] != "opaque-1" {
		t.Fatalf("unexpected startup log: %v", entry)
	}
	for key, value := range want {
		if entry[key] != value {
			t.Fatalf("%s = %v, want %v (%v)", key, entry[key], value, entry)
		}
	}
	allowed := map[string]bool{"time": true, "level": true, "msg": true, "session_id": true, "mode": true, "delivery": true}
	for key := range want {
		allowed[key] = true
	}
	for key := range entry {
		if !allowed[key] {
			t.Fatalf("startup log leaked unexpected attribute %q", key)
		}
	}
}

func TestStartupTrackerSummaryHidesPercentilesBelowFiveSamples(t *testing.T) {
	tracker, clock, _ := newTestStartupTracker(t)
	record := func(id string, pipeline, publish, serve time.Duration) {
		tracker.SessionCreated(id)
		clock.advance(pipeline)
		tracker.PipelineStarted(id, "copy")
		clock.advance(publish)
		tracker.FirstSegmentPublished(id)
		clock.advance(serve)
		tracker.FirstSegmentServed(id)
	}
	for index := range 4 {
		record("a"+strconv.Itoa(index), time.Millisecond, time.Second, time.Millisecond)
	}
	summary := tracker.Summary()
	if summary.Capacity != startupSampleCapacity || summary.SampleCount != 4 || len(summary.Stages) != 4 {
		t.Fatalf("summary = %#v", summary)
	}
	for _, stage := range summary.Stages {
		if stage.Count != 4 || stage.P50MS != nil || stage.P75MS != nil || stage.P95MS != nil {
			t.Fatalf("stage %s exposed percentiles below threshold: %#v", stage.Stage, stage)
		}
	}
	for index := range 16 {
		record("e"+strconv.Itoa(index), time.Duration(index+1)*time.Millisecond, time.Second, time.Millisecond)
	}
	summary = tracker.Summary()
	first := summary.Stages[0]
	if first.Stage != "session_to_pipeline" || first.Count != 20 || first.P50MS == nil {
		t.Fatalf("first stage = %#v", first)
	}
	// Twenty samples: four at 1 ms, then 1..16 ms. Sorted nearest rank 10 = 6 ms, 15 = 11 ms, 19 = 15 ms.
	if *first.P50MS != 6 || *first.P75MS != 11 || *first.P95MS != 15 {
		t.Fatalf("session_to_pipeline percentiles = %v/%v/%v", *first.P50MS, *first.P75MS, *first.P95MS)
	}
}

func TestStartupTrackerBoundsPendingSessionsAndSamples(t *testing.T) {
	tracker, clock, logs := newTestStartupTracker(t)
	tracker.logger = slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))
	for index := range maxPendingStartups + 50 {
		tracker.SessionCreated("pending-" + strconv.Itoa(index))
		clock.advance(time.Microsecond)
	}
	if len(tracker.pending) > maxPendingStartups {
		t.Fatalf("pending sessions unbounded: %d", len(tracker.pending))
	}
	for index := range startupSampleCapacity + 25 {
		id := "done-" + strconv.Itoa(index)
		tracker.SessionCreated(id)
		tracker.PipelineStarted(id, "cached")
		tracker.FirstSegmentPublished(id)
		tracker.FirstSegmentServed(id)
	}
	if summary := tracker.Summary(); summary.SampleCount != startupSampleCapacity {
		t.Fatalf("sample window = %d, want %d", summary.SampleCount, startupSampleCapacity)
	}
	clock.advance(pendingStartupTTL + time.Second)
	tracker.SessionCreated("fresh")
	if len(tracker.pending) != 1 {
		t.Fatalf("expired pending sessions were retained: %d", len(tracker.pending))
	}
	_ = logs
}

func TestNilStartupTrackerIsInert(t *testing.T) {
	var tracker *StartupTracker
	tracker.SessionCreated("x")
	tracker.PipelineStarted("x", "copy")
	tracker.FirstSegmentPublished("x")
	tracker.FirstSegmentServed("x")
	if summary := tracker.Summary(); summary.SampleCount != 0 || len(summary.Stages) != 4 {
		t.Fatalf("nil tracker summary = %#v", summary)
	}
}
