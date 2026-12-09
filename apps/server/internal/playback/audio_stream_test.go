package playback

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscode"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// audioStreamGraph is a direct-playable MP4 with English AAC and a
// commentary in codec (the second stream).
func audioStreamGraph(codec string) storage.CanonicalSceneGraph {
	graph := startOffsetGraph("h264", 600_000)
	rendition := &graph.Editions[0].Presentations[0].Renditions[0].Rendition
	rendition.AudioStreams = []storage.AudioStream{
		{Codec: "aac", Channels: 2, ChannelLayout: "stereo", Language: "eng", Default: true},
		{Codec: codec, Channels: 6, ChannelLayout: "5.1(side)", Language: "eng", Title: "Commentary"},
	}
	return graph
}

func resolveAudioStream(t *testing.T, graph storage.CanonicalSceneGraph, index int64, clientAudio ...string) (
	Plan, transcode.Plan) {
	t.Helper()
	catalog := audioCatalog{countingCatalog: &countingCatalog{graph: graph},
		audio: graph.Editions[0].Presentations[0].Renditions[0].Rendition.AudioStreams, known: true}
	service := New(catalog, playbackCapabilitySourceStub{})
	service.SetDelivery(&deliveryStarterStub{})
	plan, err := service.Resolve(context.Background(), "scene-1", Request{AudioStreamIndex: index,
		Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
			AudioCodecs: clientAudio, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
			MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true}})
	if err != nil {
		t.Fatal(err)
	}
	var stored transcode.Plan
	if err := json.Unmarshal([]byte(catalog.created.StreamPlanJSON), &stored); err != nil {
		t.Fatal(err)
	}
	return plan, stored
}

// TestAudioStreamIndexPicksTheDeliveredStream: the first stream plays
// directly; another one is remuxed with that stream (copied when the client
// plays it, converted otherwise) and stored for delivery; a stream the
// rendition lacks plays the first.
func TestAudioStreamIndexPicksTheDeliveredStream(t *testing.T) {
	t.Parallel()
	plan, stored := resolveAudioStream(t, audioStreamGraph("ac3"), 0, "aac", "ac3")
	if plan.Intent != IntentDirect || stored.AudioStreamIndex != 0 || len(plan.AudioStreams) != 2 {
		t.Fatalf("first stream: %s %+v", plan.Intent, stored)
	}
	plan, stored = resolveAudioStream(t, audioStreamGraph("ac3"), 1, "aac", "ac3")
	if plan.Intent != IntentRemux || stored.AudioStreamIndex != 1 || plan.Streams.AudioStreamIndex != 1 ||
		stored.Audio.Action != transcode.ActionCopy || stored.Audio.SourceCodec != "ac3" ||
		!slices.Contains(plan.ReasonCodes, transcode.ReasonAudioStreamSelected) {
		t.Fatalf("second stream: %s %v %+v", plan.Intent, plan.ReasonCodes, stored)
	}
	plan, stored = resolveAudioStream(t, audioStreamGraph("dts"), 1, "aac")
	if stored.AudioStreamIndex != 1 || stored.Audio.Action != transcode.ActionTranscode ||
		stored.Audio.OutputCodec != "aac" || stored.Video.Action != transcode.ActionCopy {
		t.Fatalf("unplayable second stream: %s %+v", plan.Intent, stored)
	}
	plan, stored = resolveAudioStream(t, audioStreamGraph("ac3"), 5, "aac", "ac3")
	if plan.Intent != IntentDirect || stored.AudioStreamIndex != 0 {
		t.Fatalf("missing stream: %s %+v", plan.Intent, stored)
	}
	if _, err := New(audioCatalog{countingCatalog: &countingCatalog{graph: audioStreamGraph("ac3")}},
		playbackCapabilitySourceStub{}).Resolve(context.Background(), "scene-1",
		Request{AudioStreamIndex: MaxAudioStreamIndex + 1}); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("index past the bound: %v", err)
	}
}

// TestOffsetAudioReadsThePickedStream: a later start plans its AAC from the
// picked stream's layout, not the first's.
func TestOffsetAudioReadsThePickedStream(t *testing.T) {
	t.Parallel()
	graph := audioStreamGraph("ac3")
	rendition := &graph.Editions[0].Presentations[0].Renditions[0].Rendition
	rendition.VideoCodec = "hevc"
	catalog := audioCatalog{countingCatalog: &countingCatalog{graph: graph}, audio: rendition.AudioStreams, known: true}
	service := New(catalog, playbackCapabilitySourceStub{})
	service.SetDelivery(&deliveryStarterStub{})
	plan, err := service.Resolve(context.Background(), "scene-1", Request{AudioStreamIndex: 1, StartPositionMS: 60_000,
		Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
			AudioCodecs: []string{"aac", "ac3"}, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
			MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.StartPositionMS == 0 || plan.Streams.AudioStreamIndex != 1 || plan.Streams.ExpectedAudioChannels != 6 {
		t.Fatalf("offset audio: start %d %+v", plan.StartPositionMS, plan.Streams)
	}
}

// TestDeliveryMapsThePickedAudioStream: the package maps the stored stream,
// and a remote worker accepts it.
func TestDeliveryMapsThePickedAudioStream(t *testing.T) {
	t.Parallel()
	for _, index := range []int64{0, 1, 63} {
		args := recordedRemoteArguments(t, transcode.Plan{
			Video:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
			Audio:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "ac3", OutputCodec: "ac3"},
			Subtitle: transcode.Stream{Action: transcode.ActionOmit}, AudioStreamIndex: index,
			SourceWidth: 1920, SourceHeight: 1080, ExpectedWidth: 1280, ExpectedHeight: 720, ExpectedBitrate: 4_000_000,
			ExpectedDurationMS: 6000,
		})
		want := "0:a:" + map[int64]string{0: "0", 1: "1", 63: "63"}[index]
		position := slices.Index(args, want)
		if position < 1 || args[position-1] != "-map" {
			t.Fatalf("index %d: no -map %s in %q", index, want, args)
		}
		if _, err := mediaexec.RemoteFFmpegArgs(args, "http://127.0.0.1:41234/source"); err != nil {
			t.Fatalf("index %d: worker rejected: %v", index, err)
		}
	}
	accepted := slices.Clone(recordedRemoteArguments(t, transcode.Plan{
		Video:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "ac3", OutputCodec: "ac3"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}, AudioStreamIndex: 1,
		SourceWidth: 1920, SourceHeight: 1080, ExpectedWidth: 1280, ExpectedHeight: 720, ExpectedBitrate: 4_000_000,
		ExpectedDurationMS: 6000,
	}))
	mapped := slices.Index(accepted, "0:a:1")
	for _, value := range []string{"0:a:64", "0:a:01", "0:a", "0:s:0"} {
		accepted[mapped] = value
		if _, err := mediaexec.RemoteFFmpegArgs(accepted, "http://127.0.0.1:41234/source"); err == nil {
			t.Fatalf("worker accepted -map %s", value)
		}
	}
}

// recordedRemoteArguments are the arguments a remote software run of plan gets.
func recordedRemoteArguments(t *testing.T, plan transcode.Plan) []string {
	t.Helper()
	return recordedRemoteArgumentsWith(t, plan, DeliveryConfig{})
}

// recordedRemoteArgumentsWith are the arguments a remote software run of plan
// gets from a delivery service with config (its Remote is replaced).
func recordedRemoteArgumentsWith(t *testing.T, plan transcode.Plan, config DeliveryConfig) []string {
	t.Helper()
	planJSON, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	session := storage.PlaybackSession{Executor: "software", ExecutorDevice: "remote:w1:", StreamPlanJSON: string(planJSON)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner := &fakeRemoteRunner{
		softwareWorker: func() (string, int, bool) { return "w1", 4, true },
		start: func(context.Context, remotetranscode.Job) (*hardwarestall.Command, error) {
			cancel()
			return nil, context.Canceled
		},
	}
	config.Remote = runner
	service := DeliveryService{config: config}
	root := t.TempDir()
	defer forgetStage(root)
	err = service.invokeFFmpegExecutor(ctx, "source.mp4", root, session, "software", decodeSite(0), nil)
	jobs := runner.recorded()
	if !errors.Is(err, context.Canceled) || len(jobs) != 1 {
		t.Fatalf("expected one remote attempt, got %d and %v", len(jobs), err)
	}
	return jobs[0].Arguments
}

// TestPickedAudioStreamFallsBackToTheFirst: a version that a picked stream
// would make unplayable (no remux and no conversion allowed) plays its first.
func TestPickedAudioStreamFallsBackToTheFirst(t *testing.T) {
	t.Parallel()
	graph := audioStreamGraph("ac3")
	catalog := audioCatalog{countingCatalog: &countingCatalog{graph: graph},
		audio: graph.Editions[0].Presentations[0].Renditions[0].Rendition.AudioStreams, known: true}
	service := New(catalog, playbackCapabilitySourceStub{})
	service.SetDelivery(&deliveryStarterStub{})
	plan, err := service.Resolve(context.Background(), "scene-1", Request{AudioStreamIndex: 1,
		Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
			AudioCodecs: []string{"aac", "ac3"}, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
			MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000}})
	if err != nil || plan.Intent != IntentDirect || plan.Streams.AudioStreamIndex != 0 {
		t.Fatalf("plan = %s %+v, %v", plan.Intent, plan.Streams, err)
	}
}
