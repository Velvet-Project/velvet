package playback

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// TestOffsetAudioPolicyByChannelLayout: an offset
// session's AAC has an explicit layout and bitrate. Mono and stereo stay; 5.1
// in either order and an unspecified six-channel layout become 5.1; 7.1 and
// an unspecified eight channels stay 7.1; height layouts fold into their bed
// (their matrix is checked channel by channel in
// TestOffsetAudioCarriesEveryChannel). A small client budget caps the audio.
func TestOffsetAudioPolicyByChannelLayout(t *testing.T) {
	for _, test := range []struct {
		name         string
		stream       storage.AudioStream
		maxBitrate   int64
		wantLayout   string
		wantChannels int64
		wantBitrate  int64
		wantSource   string
	}{
		{"mono", storage.AudioStream{Channels: 1, ChannelLayout: "mono"}, 0, "mono", 1, 96_000, ""},
		{"stereo", storage.AudioStream{Channels: 2, ChannelLayout: "stereo"}, 0, "stereo", 2, 160_000, ""},
		{"5.1", storage.AudioStream{Channels: 6, ChannelLayout: "5.1"}, 0, "5.1", 6, 384_000, ""},
		{"5.1(side)", storage.AudioStream{Channels: 6, ChannelLayout: "5.1(side)"}, 0, "5.1", 6, 384_000, ""},
		{"unspecified 6 channels", storage.AudioStream{Channels: 6}, 0, "5.1", 6, 384_000, ""},
		{"7.1", storage.AudioStream{Channels: 8, ChannelLayout: "7.1"}, 0, "7.1", 8, 512_000, ""},
		{"unspecified 8 channels", storage.AudioStream{Channels: 8, ChannelLayout: "8 channels"}, 0, "7.1", 8,
			512_000, ""},
		{"5.1.2", storage.AudioStream{Channels: 8, ChannelLayout: "5.1.2"}, 0, "5.1", 6, 384_000, "5.1.2"},
		{"5.1.4", storage.AudioStream{Channels: 10, ChannelLayout: "5.1.4"}, 0, "5.1", 6, 384_000, "5.1.4"},
		{"7.1.2", storage.AudioStream{Channels: 10, ChannelLayout: "7.1.2"}, 0, "7.1", 8, 512_000, "7.1.2"},
		{"7.1.4", storage.AudioStream{Channels: 12, ChannelLayout: "7.1.4"}, 0, "7.1", 8, 512_000, "7.1.4"},
		{"7.1 within a 1 Mb/s budget", storage.AudioStream{Channels: 8, ChannelLayout: "7.1"}, 1_000_000,
			"7.1", 8, 250_000, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, ok := offsetAudio(test.stream, test.maxBitrate)
			if !ok || got.Layout != test.wantLayout || got.Channels != test.wantChannels ||
				got.Bitrate != test.wantBitrate || got.SourceLayout != test.wantSource {
				t.Fatalf("policy = %+v; want %s, %d channels, %d b/s", got, test.wantLayout, test.wantChannels,
					test.wantBitrate)
			}
		})
	}
}

// audioCatalog is a session catalog that knows its blob's inspected audio.
type audioCatalog struct {
	*countingCatalog
	audio []storage.AudioStream
	known bool
}

func (c audioCatalog) BlobAudioStreams(context.Context, string) ([]storage.AudioStream, bool, error) {
	return c.audio, c.known, nil
}

func resolveOffsetAudio(t *testing.T, audioCodec string, clientAudio []string, audio []storage.AudioStream,
	known bool, startMS int64, configure ...func(*Service)) (Plan, transcode.Plan) {
	t.Helper()
	graph := startOffsetGraph("hevc", 3_600_000)
	graph.Editions[0].Presentations[0].Renditions[0].Rendition.AudioCodec = audioCodec
	catalog := audioCatalog{countingCatalog: &countingCatalog{graph: graph}, audio: audio, known: known}
	planner := New(catalog, playbackCapabilitySourceStub{})
	planner.SetDelivery(&deliveryStarterStub{})
	for _, apply := range configure {
		apply(planner)
	}
	plan, err := planner.Resolve(context.Background(), "scene-1", Request{StartPositionMS: startMS,
		OwnerSubjectDigest: strings.Repeat("d", 64),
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
	if catalog.created.StartPositionMS != plan.StartPositionMS {
		t.Fatalf("session start %d, plan start %d", catalog.created.StartPositionMS, plan.StartPositionMS)
	}
	return plan, stored
}

// TestOffsetPlanConvertsCopiedAudioInThePlan: the AAC an
// offset session produces is in its plan, the stored stream plan (which
// delivery's arguments, validation and package identity read) and the API
// response alike; a session from 0 still copies.
func TestOffsetPlanConvertsCopiedAudioInThePlan(t *testing.T) {
	surround := []storage.AudioStream{{Codec: "ac3", Channels: 6, ChannelLayout: "5.1(side)"}}
	plan, stored := resolveOffsetAudio(t, "ac3", []string{"ac3", "aac"}, surround, true, 600_000)
	if plan.StartPositionMS != 600_000 {
		t.Fatalf("start %d; want 600000", plan.StartPositionMS)
	}
	for name, streams := range map[string]transcode.Plan{"plan": plan.Streams, "stored": stored} {
		if streams.Audio.Action != transcode.ActionTranscode || streams.Audio.OutputCodec != "aac" ||
			streams.ExpectedAudioBitrate != 384_000 || streams.ExpectedAudioChannels != 6 ||
			streams.AudioChannelLayout != "5.1" {
			t.Fatalf("%s audio = %+v, %d b/s, %d channels, %q; want AAC 5.1 at 384k", name, streams.Audio,
				streams.ExpectedAudioBitrate, streams.ExpectedAudioChannels, streams.AudioChannelLayout)
		}
	}
	if !slices.Contains(plan.ReasonCodes, ReasonOffsetAudioConversion) {
		t.Fatalf("reasons %v; want %s", plan.ReasonCodes, ReasonOffsetAudioConversion)
	}

	plan, stored = resolveOffsetAudio(t, "ac3", []string{"ac3", "aac"}, surround, true, 0)
	// From 0 the audio stays copied. ExpectedAudioBitrate there is the delivery's audio
	// share of the budget (the copied track's allowance), never an encode
	// rate: delivery emits -b:a only for a conversion.
	if plan.Streams.Audio.Action != transcode.ActionCopy || stored.Audio.Action != transcode.ActionCopy ||
		len(deliveryAudioArguments(stored)) != 0 {
		t.Fatalf("a session from 0 changed its audio: %+v", stored)
	}
}

// TestOffsetNeedsAACAndKnownAudio: without AAC in the client's
// list, or without an inspected audio layout to plan the conversion from, an
// offset session is not possible: the session starts at 0 and copies, and
// the client seeks, as before offsets existed.
func TestOffsetNeedsAACAndKnownAudio(t *testing.T) {
	stereo := []storage.AudioStream{{Codec: "ac3", Channels: 2, ChannelLayout: "stereo"}}
	for _, test := range []struct {
		name        string
		clientAudio []string
		audio       []storage.AudioStream
		known       bool
		reason      string
	}{
		{"client without AAC", []string{"ac3"}, stereo, true, ReasonOffsetRequiresAAC},
		{"audio not inspected", []string{"ac3", "aac"}, nil, false, ReasonOffsetAudioUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, stored := resolveOffsetAudio(t, "ac3", test.clientAudio, test.audio, test.known, 600_000)
			if plan.StartPositionMS != 0 || stored.Audio.Action != transcode.ActionCopy ||
				!slices.Contains(plan.ReasonCodes, test.reason) {
				t.Fatalf("start %d, audio %+v, reasons %v; want 0, copied, %s", plan.StartPositionMS, stored.Audio,
					plan.ReasonCodes, test.reason)
			}
		})
	}
	// A source without audio needs neither.
	plan, _ := resolveOffsetAudio(t, "", []string{"ac3"}, nil, false, 600_000)
	if plan.StartPositionMS != 600_000 {
		t.Fatalf("a silent source's start = %d; want 600000", plan.StartPositionMS)
	}
}

// TestDeliveryEncodesTheAudioItsPlanSays: delivery follows the
// stored plan (no override of its own): copy stays copy at an offset, and an
// AAC conversion gets its bitrate and layout.
func TestDeliveryEncodesTheAudioItsPlanSays(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(ffmpegPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > "+shellQuote(capturePath)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath}}
	run := func(audio transcode.Stream, bitrate, channels int64, layout string) string {
		t.Helper()
		plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
			Video: transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
			Audio: audio, Subtitle: transcode.Stream{Action: transcode.ActionOmit},
			ExpectedAudioBitrate: bitrate, ExpectedAudioChannels: channels, AudioChannelLayout: layout})
		if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
			Intent: "transcode", StreamPlanJSON: string(plan), StartPositionMS: 600_000}, "software", decodeOnDevice); err != nil {
			t.Fatal(err)
		}
		body, _ := os.ReadFile(capturePath)
		return string(body)
	}
	if arguments := run(transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "ac3", OutputCodec: "ac3"},
		0, 0, ""); !strings.Contains(arguments, "-c:a copy") {
		t.Fatalf("delivery overrode a copy plan: %s", arguments)
	}
	if arguments := run(transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "ac3", OutputCodec: "aac"},
		384_000, 6, "5.1"); !strings.Contains(arguments, "-c:a aac -b:a 384000 -af aformat=channel_layouts=5.1") {
		t.Fatalf("AAC conversion arguments: %s", arguments)
	}
}

// TestOffsetAudioPackagesEndToEnd plans, packages and
// validates offset sessions with the real FFmpeg for the layouts the policy
// handles: the plan comes from Resolve with the source's inspected audio, the
// package passes delivery's validation (which checks codec and channels),
// and every track starts at the offset within one audio frame.
func TestOffsetAudioPackagesEndToEnd(t *testing.T) {
	// Each channel carries its own tone (no channel duplicates another): one
	// sine per channel, joined into the layout. (sine and join are in every
	// FFmpeg build; aevalsrc is not in a minimal one.)
	tones := func(channels int, layout, suffix string) string {
		parts, inputs := make([]string, channels), ""
		for index := range parts {
			parts[index] = fmt.Sprintf("sine=f=%d:sample_rate=48000:d=10[a%d]", 200+100*index, index)
			inputs += fmt.Sprintf("[a%d]", index)
		}
		return strings.Join(parts, ";") + ";" + inputs + fmt.Sprintf("join=inputs=%d:channel_layout=%s", channels,
			layout) + suffix + "[out0]"
	}
	for _, test := range []struct {
		name, codec, source, extension, inspectedLayout string
		wantChannels                                    int64
	}{
		{"stereo AAC", "aac", tones(2, "stereo", ""), "mp4", "stereo", 2},
		{"5.1 AC-3 (side)", "ac3", tones(6, "5.1(side)", ""), "mkv", "5.1(side)", 6},
		{"7.1 FLAC", "flac", tones(8, "7.1", ""), "mkv", "7.1", 8},
		{"unspecified 6 channels", "pcm_s16le",
			tones(6, "5.1", ",pan=6c|c0=c0|c1=c1|c2=c2|c3=c3|c4=c4|c5=c5"), "mkv", "", 6},
		{"7.1.4", "pcm_s24le", tones(12, "7.1.4", ""), "mov", "7.1.4", 8},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newStallFixture(t, "exit 1")
			name := "audio." + test.extension
			source := filepath.Join(fixture.source, name)
			// VELVET_TEST_FIXTURE_FFMPEG makes the sources when the FFmpeg under
			// test is a minimal build (the shipped 8.1.2 has no join filter).
			maker := os.Getenv("VELVET_TEST_FIXTURE_FFMPEG")
			if maker == "" {
				maker = fixture.ffmpeg
			}
			if output, err := exec.Command(maker, "-v", "error", "-f", "lavfi", "-i",
				"testsrc2=size=160x90:rate=24", "-f", "lavfi", "-i", test.source,
				"-t", "10", "-map", "0:v", "-map", "1:a", "-c:v", "libx264", "-g", "240", "-pix_fmt", "yuv420p",
				"-c:a", test.codec, source).CombinedOutput(); err != nil {
				t.Fatalf("create fixture: %v %s", err, output)
			}
			bytes, err := os.ReadFile(source)
			if err != nil {
				t.Fatal(err)
			}
			probe, err := exec.Command(fixture.ffprobe, "-v", "error", "-select_streams", "a:0", "-show_entries",
				"stream=channels", "-of", "csv=p=0", source).Output()
			if err != nil {
				t.Fatal(err)
			}
			channels, _ := strconv.ParseInt(strings.TrimSpace(string(probe)), 10, 64)
			graph := startOffsetGraph("hevc", 10_000)
			rendition := &graph.Editions[0].Presentations[0].Renditions[0]
			rendition.Rendition.AudioCodec, rendition.Rendition.Container = test.codec, test.extension
			rendition.Rendition.Width, rendition.Rendition.Height = 160, 90
			rendition.Availability.SHA256 = fmt.Sprintf("%x", sha256.Sum256(bytes))
			catalog := audioCatalog{countingCatalog: &countingCatalog{graph: graph}, known: true,
				audio: []storage.AudioStream{{Codec: test.codec, Channels: channels, ChannelLayout: test.inspectedLayout}}}
			work := fixture.work
			work.SourceSHA256 = rendition.Availability.SHA256
			work.Locations = []storage.PlaybackLocation{{SourceRoot: fixture.source, RelativePath: name}}
			repository := &resolvedRepository{stallRepository: newStallRepository(work),
				catalog: catalog.countingCatalog, work: work}
			delivery := fixture.service(t, repository, DeliveryConfig{})
			planner := New(catalog, playbackCapabilitySourceStub{})
			planner.SetDelivery(delivery)
			// The client plays the source's codec (copied from 0) where a browser could.
			clientAudio := []string{"aac"}
			if test.codec == "ac3" || test.codec == "flac" {
				clientAudio = append(clientAudio, test.codec)
			}
			plan, err := planner.Resolve(context.Background(), "scene-1", Request{StartPositionMS: 4_000,
				OwnerSubjectDigest: strings.Repeat("d", 64),
				Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
					AudioCodecs: clientAudio, Projections: []string{"rectilinear"},
					StereoLayouts: []string{"mono"}, MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000,
					AllowRemux: true, AllowTranscode: true}})
			if err != nil {
				t.Fatal(err)
			}
			if plan.StartPositionMS != 4_000 || plan.Streams.ExpectedAudioChannels != test.wantChannels {
				t.Fatalf("plan start %d, channels %d; want 4000, %d", plan.StartPositionMS,
					plan.Streams.ExpectedAudioChannels, test.wantChannels)
			}
			final := awaitPackage(t, repository.stallRepository, 60*time.Second)
			var init, segment []byte
			for _, resource := range final {
				if resource.Kind == "init" || (resource.Kind == "segment" && resource.SequenceNumber == 1) {
					body, err := os.ReadFile(filepath.Join(delivery.config.PersistentRoot, resource.StorageKey))
					if err != nil {
						t.Fatal(err)
					}
					if resource.Kind == "init" {
						init = body
					} else {
						segment = body
					}
				}
			}
			starts := mp4TrackStarts(t, init, segment)
			const audioFrame = 1024.0 / 48_000
			for track, start := range starts {
				if len(starts) != 2 || start < 4-audioFrame-0.001 || start > 4+0.001 {
					t.Fatalf("track starts %v; want video and audio at 4 s within one audio frame (track %d)",
						starts, track)
				}
			}
		})
	}
}

// TestValidationChecksTheConvertedChannelCount: a package whose
// AAC does not have the planned channel count is rejected, like a wrong codec.
func TestValidationChecksTheConvertedChannelCount(t *testing.T) {
	plan := transcode.Plan{Intent: transcode.IntentTranscode,
		Video:    transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "ac3", OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedDurationMS: 10_000,
		ExpectedAudioBitrate: 384_000, ExpectedAudioChannels: 6, AudioChannelLayout: "5.1"}
	probe := func(channels int) []byte {
		return []byte(fmt.Sprintf(`{"streams":[{"codec_type":"video","codec_name":"h264","width":160,"height":90},`+
			`{"codec_type":"audio","codec_name":"aac","channels":%d}],"format":{"duration":"10.0"}}`, channels))
	}
	if err := validateHLSStreamGraph(probe(6), plan, string(ViewModeNative), "mono", 2*time.Second, false); err != nil {
		t.Fatalf("5.1 AAC was rejected: %v", err)
	}
	if err := validateHLSStreamGraph(probe(2), plan, string(ViewModeNative), "mono", 2*time.Second, false); err == nil {
		t.Fatal("stereo AAC was accepted for a 5.1 plan")
	}
}
