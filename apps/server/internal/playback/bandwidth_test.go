package playback

import (
	"context"
	"encoding/json"
	"regexp"
	"strconv"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// A converted session expects its target plus its audio, never the
// source's bitrate (a derived 2D view of a 46 Mb/s source was declared at
// 46 Mb/s while it delivered about 7).
func TestExpectedBandwidthIsTheOutputs(t *testing.T) {
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video:           transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
		Audio:           transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"},
		ExpectedBitrate: 7_000_000, ExpectedAudioBitrate: 128_000})
	converted := storage.PlaybackSession{Intent: "transcode", Bitrate: 46_182_357, StreamPlanJSON: string(plan)}
	if got := expectedBandwidth(converted); got != 7_128_000 {
		t.Fatalf("converted session expects %d", got)
	}
	copied, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentRemux,
		Video: transcode.Stream{Action: transcode.ActionCopy, OutputCodec: "h264"},
		Audio: transcode.Stream{Action: transcode.ActionCopy, OutputCodec: "aac"}})
	if got := expectedBandwidth(storage.PlaybackSession{Intent: "remux", Bitrate: 8_000_000,
		StreamPlanJSON: string(copied)}); got != 8_000_000 {
		t.Fatalf("copied session expects %d", got)
	}
}

// A finished package's master declares what its segments measure, whatever
// was expected: no segment exceeds BANDWIDTH.
func TestFinishedMasterDeclaresItsSegments(t *testing.T) {
	root := ffmpegStage(t, "-c:v", "libx264", "-pix_fmt", "yuv420p", "-b:v", "400k")
	segments, err := measureHLSSegments(root)
	if err != nil || len(segments) < 3 {
		t.Fatalf("measure fixture: %v %d", err, len(segments))
	}
	var peak float64
	for _, segment := range segments[:len(segments)-1] {
		peak = max(peak, float64(segment.bytes*8)/segment.seconds)
	}
	resources, err := rewritePlaybackPackage(context.Background(), "session", root, 46_182_357)
	if err != nil {
		t.Fatal(err)
	}
	master, _ := resourceOfKind(t, resources, "master")
	match := regexp.MustCompile(`BANDWIDTH=(\d+),AVERAGE-BANDWIDTH=(\d+)`).FindStringSubmatch(readResource(t, root, master))
	if match == nil {
		t.Fatal("master has no stream line")
	}
	declared, _ := strconv.ParseInt(match[1], 10, 64)
	average, _ := strconv.ParseInt(match[2], 10, 64)
	if float64(declared) < peak || declared > 2_000_000 || average > declared || average < 100_000 {
		t.Fatalf("declared %d/%d for segments peaking at %.0f bit/s", declared, average, peak)
	}
}

func TestMasterBandwidthDescribesTheDeliveredOutput(t *testing.T) {
	segment := func(megabits float64, seconds float64) hlsSegment {
		return hlsSegment{bytes: int64(megabits * 1e6 * seconds / 8), seconds: seconds}
	}
	steady := make([]hlsSegment, 0, 20)
	for index := range 20 {
		steady = append(steady, segment(7+float64(index%2), 2))
	}
	for _, test := range []struct {
		name          string
		expected      int64
		segments      []hlsSegment
		complete      bool
		peak, average int64
	}{
		// Two first segments: the expected rate, with headroom over it.
		{"first segments", 7_128_000, steady[:2], false, 8_910_000, 7_128_000},
		{"first segments below the plan", 7_128_000, []hlsSegment{segment(6.5, 2)}, false, 8_910_000, 7_128_000},
		// Enough media: the measured average.
		{"growing", 7_128_000, steady, false, 9_375_000, 7_500_000},
		// Complete: exactly what was delivered; a short tail is not the peak.
		{"complete", 7_128_000, append(steady[:20:20], segment(20, 0.5)), true, 8_000_000, 7_654_321},
		// Nothing expected (an unknown source rate): the measurement.
		{"unknown plan", 0, steady[:1], false, 8_750_000, 7_000_000},
		{"nothing known", 0, nil, false, 1_250_000, 1_000_000},
		// A hardware encoder over its target raises the peak at once.
		{"overshoot", 7_128_000, []hlsSegment{segment(12, 2)}, false, 12_000_000, 7_128_000},
	} {
		got := masterBandwidth(test.expected, test.segments, test.complete)
		if diff := got.peak - test.peak; diff < -1 || diff > 1 {
			t.Fatalf("%s: peak %d, want %d", test.name, got.peak, test.peak)
		}
		if diff := got.average - test.average; diff < -1 || diff > 1 {
			t.Fatalf("%s: average %d, want %d", test.name, got.average, test.average)
		}
	}
}
