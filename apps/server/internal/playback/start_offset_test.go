package playback

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

func startOffsetGraph(videoCodec string, durationMS int64) storage.CanonicalSceneGraph {
	return storage.CanonicalSceneGraph{Scene: storage.Scene{ID: "scene-1", LibraryID: "library-1"},
		Editions: []storage.EditionGraph{{Edition: storage.Edition{ID: "edition-1"},
			Presentations: []storage.PresentationGraph{{Presentation: storage.Presentation{ID: "presentation-1",
				Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable"},
				Renditions: []storage.RenditionGraph{{Rendition: storage.Rendition{ID: "rendition-1", BlobID: "blob-1",
					Container: "mp4", VideoCodec: videoCodec, AudioCodec: "aac", Width: 1920, Height: 1080,
					Bitrate: 8_000_000, DurationMS: durationMS},
					Availability: storage.BlobAvailability{AvailableLocations: []storage.AvailableLocation{{ID: "location-1",
						SourceID: "source-1", SourceName: "Primary", SourceKind: storage.LibrarySourceKindFilesystem,
						Available: true, SourceEnabled: true}}}}}}}}}}
}

func resolveWithStart(t *testing.T, videoCodec string, durationMS, startMS int64) (Plan, storage.CreatePlaybackSessionParams) {
	t.Helper()
	// The source's AAC stereo is inspected, so an offset session can plan its audio.
	catalog := audioCatalog{countingCatalog: &countingCatalog{graph: startOffsetGraph(videoCodec, durationMS)},
		audio: []storage.AudioStream{{Codec: "aac", Channels: 2, ChannelLayout: "stereo"}}, known: true}
	service := New(catalog, playbackCapabilitySourceStub{})
	service.SetDelivery(&deliveryStarterStub{})
	plan, err := service.Resolve(context.Background(), "scene-1", Request{StartPositionMS: startMS,
		Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
			AudioCodecs: []string{"aac"}, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
			MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true}})
	if err != nil {
		t.Fatal(err)
	}
	return plan, catalog.created
}

// TestTranscodedPlanStartsAtTheSegmentBeforeTheRequestedPosition:
// a transcode starts at the 2 s segment boundary at or before the requested
// position, so a resume or a restart at 30:00 does not re-encode 30 minutes.
// Direct play starts on a keyframe instead (copy_start_test.go; without a
// keyframe lookup at 0), and a start too close to the end keeps the last two
// segments.
func TestTranscodedPlanStartsAtTheSegmentBeforeTheRequestedPosition(t *testing.T) {
	for _, test := range []struct {
		name, codec         string
		durationMS, startMS int64
		wantStart           int64
	}{
		{"resume at 30:01.5 of an hour", "hevc", 3_600_000, 1_801_500, 1_800_000},
		{"no start", "hevc", 3_600_000, 0, 0},
		{"within the first segment", "hevc", 3_600_000, 1_999, 0},
		{"at the very end keeps the last two segments", "hevc", 3_600_000, 3_599_900, 3_596_000},
		{"unknown duration", "hevc", 0, 61_000, 60_000},
		{"direct play without a keyframe lookup", "h264", 3_600_000, 1_801_500, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, created := resolveWithStart(t, test.codec, test.durationMS, test.startMS)
			if plan.StartPositionMS != test.wantStart || created.StartPositionMS != test.wantStart {
				t.Fatalf("start = plan %d, session %d; want %d (intent %s)", plan.StartPositionMS,
					created.StartPositionMS, test.wantStart, plan.Intent)
			}
		})
	}
	if err := validateRequest("scene", Request{StartPositionMS: -1, Capabilities: ClientCapabilities{
		MaxWidth: 1, MaxHeight: 1, MaxBitrate: 1}}); err == nil {
		t.Fatal("a negative start position was accepted")
	}
	// An unknown duration does not bound the start, so the request does: at
	// most 24 hours.
	for start, accepted := range map[int64]bool{maxStartPositionMS: true, maxStartPositionMS + 1: false} {
		err := validateRequest("scene", Request{StartPositionMS: start, Capabilities: ClientCapabilities{
			MaxWidth: 1, MaxHeight: 1, MaxBitrate: 1}})
		if (err == nil) != accepted {
			t.Fatalf("start %d: accepted %v, want %v", start, err == nil, accepted)
		}
	}
}

// TestStartOffsetIsPartOfThePackageIdentity keeps packages of different
// start offsets apart, and leaves the identity of a package from 0
// unchanged.
func TestStartOffsetIsPartOfThePackageIdentity(t *testing.T) {
	work := storage.PlaybackSessionWork{SourceSHA256: strings.Repeat("a", 64),
		Session: storage.PlaybackSession{Executor: "software", ViewMode: "native"}}
	atZero := playbackPackageKey(work)
	work.Session.StartPositionMS = 1_800_000
	atThirty := playbackPackageKey(work)
	work.Session.StartPositionMS = 600_000
	atTen := playbackPackageKey(work)
	if atZero == "" || atZero == atThirty || atThirty == atTen {
		t.Fatalf("keys: 0 %s, 30:00 %s, 10:00 %s", atZero, atThirty, atTen)
	}
	work.Session.StartPositionMS = 0
	if playbackPackageKey(work) != atZero {
		t.Fatal("the key of a package from 0 is not stable")
	}
}

// TestOffsetTranscodeSeeksTheInputAndKeepsSceneTime checks the FFmpeg
// arguments: an input seek, source timestamps kept (so segments carry scene
// time), and keyframes every 2 s (t counts from the first output frame).
func TestOffsetTranscodeSeeksTheInputAndKeepsSceneTime(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(ffmpegPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > "+shellQuote(capturePath)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "hevc", OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "aac", OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}})
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath}}
	for _, executor := range []string{"software", "vaapi"} {
		if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
			Intent: "transcode", StreamPlanJSON: string(plan), ExecutorDevice: "/dev/dri/renderD128",
			StartPositionMS: 1_800_000}, executor, decodeOnDevice); err != nil {
			t.Fatal(err)
		}
		body, _ := os.ReadFile(capturePath)
		arguments := string(body)
		if !strings.Contains(arguments, "-ss 1800.000 -protocol_whitelist file,crypto,data -i input.mp4") ||
			!strings.Contains(arguments, "-copyts -force_key_frames expr:gte(t,n_forced*2)") ||
			!strings.Contains(arguments, "-hls_segment_options movflags=+frag_discont") {
			t.Fatalf("%s offset arguments: %s", executor, arguments)
		}
	}
	if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
		Intent: "transcode", StreamPlanJSON: string(plan)}, "software", decodeOnDevice); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(capturePath)
	if strings.Contains(string(body), "-ss ") || strings.Contains(string(body), "-copyts") ||
		strings.Contains(string(body), "frag_discont") ||
		!strings.Contains(string(body), "expr:gte(t,n_forced*2)") {
		t.Fatalf("a package from 0 changed its arguments: %s", body)
	}
}

// TestOffsetPackageIsValidAndOnSceneTime runs the real FFmpeg and FFprobe:
// a session starting at 4 s publishes a playlist on scene time (two gap
// segments for 0-4 s that clients never load, EXT-X-START at 4 s, real
// segments from 4 s with timestamps from 4 s) that validation accepts.
func TestOffsetPackageIsValidAndOnSceneTime(t *testing.T) {
	fixture := newStallFixture(t, "exit 1")
	fixture.work.Session.Executor, fixture.work.Session.ExecutorDevice = "software", ""
	fixture.work.Session.StartPositionMS = 4_000
	repository := newStallRepository(fixture.work)
	service := fixture.service(t, repository, DeliveryConfig{})
	if err := service.Start(context.Background(), "offset-session"); err != nil {
		t.Fatal(err)
	}
	final := awaitPackage(t, repository, 30*time.Second)
	var media, init, segment storage.CreatePlaybackResourceParams
	segments := 0
	for _, resource := range final {
		switch resource.Kind {
		case "media":
			media = resource
		case "init":
			init = resource
		case "segment":
			segments++
			if resource.SequenceNumber == 1 {
				segment = resource
			}
		}
	}
	body, err := os.ReadFile(filepath.Join(service.config.PersistentRoot, media.StorageKey))
	if err != nil {
		t.Fatal(err)
	}
	playlist := string(body)
	if segments != 2 || strings.Count(playlist, "#EXT-X-GAP") != 2 ||
		!strings.Contains(playlist, "#EXT-X-START:TIME-OFFSET=4.000,PRECISE=YES") ||
		strings.Count(playlist, "#EXTINF:") != 4 || !strings.Contains(playlist, "#EXT-X-ENDLIST") {
		t.Fatalf("offset playlist (%d real segments):\n%s", segments, playlist)
	}
	if gap := strings.Index(playlist, "#EXT-X-GAP"); gap < 0 || gap > strings.Index(playlist, "/resources/"+segment.ID) {
		t.Fatalf("the gaps do not come before the first real segment:\n%s", playlist)
	}
	initBytes, _ := os.ReadFile(filepath.Join(service.config.PersistentRoot, init.StorageKey))
	segmentBytes, _ := os.ReadFile(filepath.Join(service.config.PersistentRoot, segment.StorageKey))
	probe := filepath.Join(t.TempDir(), "first.mp4")
	if err := os.WriteFile(probe, append(initBytes, segmentBytes...), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(fixture.ffprobe, "-v", "error", "-select_streams", "v", "-show_entries",
		"packet=pts_time", "-of", "csv=p=0", probe).CombinedOutput()
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(output)), "4.000000") {
		t.Fatalf("first real segment timestamps = %q, %v; want scene time from 4 s", output, err)
	}
}

// TestOffsetSessionCaptionsAndVideoShareSceneTime checks the
// two facts a player needs to show a cue at scene time T at currentTime T
// in an offset session, with the real FFmpeg:
//   - the first real segment's decode time (tfdt), which hls.js maps onto
//     the segment's playlist position, equals that position (6 s), so hls.js
//     keeps an initPTS of 0 and a WebVTT cue without X-TIMESTAMP-MAP is
//     not shifted;
//   - the caption track is the whole file on scene time: one segment from 0,
//     no X-TIMESTAMP-MAP, its cue at 7 s still at 7 s.
func TestOffsetSessionCaptionsAndVideoShareSceneTime(t *testing.T) {
	fixture := newStallFixture(t, "exit 1")
	subtitled := filepath.Join(fixture.source, "subtitled.mp4")
	srt := filepath.Join(t.TempDir(), "cue.srt")
	if err := os.WriteFile(srt, []byte("1\n00:00:07,000 --> 00:00:07,800\nScene time seven\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command(fixture.ffmpeg, "-v", "error", "-i", filepath.Join(fixture.source, "fixture.mp4"),
		"-i", srt, "-map", "0:v", "-map", "1:s", "-c:v", "copy", "-c:s", "mov_text", subtitled).CombinedOutput(); err != nil {
		t.Fatalf("create subtitled fixture: %v %s", err, output)
	}
	bytes, err := os.ReadFile(subtitled)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video:              transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:              transcode.Stream{Action: transcode.ActionOmit},
		Subtitle:           transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "mov_text", OutputCodec: "webvtt"},
		ExpectedDurationMS: 8000})
	fixture.work.Session.StreamPlanJSON = string(plan)
	fixture.work.Session.Executor, fixture.work.Session.ExecutorDevice = "software", ""
	fixture.work.Session.StartPositionMS = 6_000
	fixture.work.SourceSHA256 = fmt.Sprintf("%x", sha256.Sum256(bytes))
	fixture.work.Locations = []storage.PlaybackLocation{{SourceRoot: fixture.source, RelativePath: "subtitled.mp4"}}
	repository := newStallRepository(fixture.work)
	service := fixture.service(t, repository, DeliveryConfig{})
	if err := service.Start(context.Background(), "offset-captions"); err != nil {
		t.Fatal(err)
	}
	final := awaitPackage(t, repository, 30*time.Second)
	read := func(resource storage.CreatePlaybackResourceParams) []byte {
		body, err := os.ReadFile(filepath.Join(service.config.PersistentRoot, resource.StorageKey))
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	var init, segment, caption, captionManifest []byte
	for _, resource := range final {
		switch {
		case resource.Kind == "init":
			init = read(resource)
		case resource.Kind == "segment" && resource.SequenceNumber == 1:
			segment = read(resource)
		case resource.Kind == "caption":
			caption = read(resource)
		case resource.Kind == "caption_manifest":
			captionManifest = read(resource)
		}
	}
	for track, position := range mp4TrackStarts(t, init, segment) {
		if position < 5.95 || position > 6.05 {
			t.Fatalf("first real segment's track %d decodes at %.3f s; want its playlist position 6 s", track, position)
		}
	}
	if strings.Contains(string(caption), "X-TIMESTAMP-MAP") || !strings.Contains(string(caption), "00:07.000 -->") {
		t.Fatalf("caption track is not on scene time:\n%s", caption)
	}
	if !strings.Contains(string(captionManifest), "#EXT-X-MEDIA-SEQUENCE:0\n#EXTINF:") ||
		strings.Contains(string(captionManifest), "#EXT-X-GAP") {
		t.Fatalf("caption playlist does not cover the scene from 0:\n%s", captionManifest)
	}
}

// mp4Walk visits every leaf box of an MP4 byte stream, descending into the
// containers that hold track and fragment metadata.
func mp4Walk(data []byte, visit func(kind string, body []byte)) {
	for at := 0; at+8 <= len(data); {
		size := int(binary.BigEndian.Uint32(data[at : at+4]))
		if size < 8 || at+size > len(data) {
			return
		}
		kind, body := string(data[at+4:at+8]), data[at+8:at+size]
		switch kind {
		case "moov", "trak", "mdia", "moof", "traf":
			mp4Walk(body, visit)
		default:
			visit(kind, body)
		}
		at += size
	}
}

// mp4TrackTimescales reads each track's media timescale from an init segment.
func mp4TrackTimescales(t *testing.T, init []byte) map[uint32]uint32 {
	t.Helper()
	scales := map[uint32]uint32{}
	var track uint32
	mp4Walk(init, func(kind string, body []byte) {
		switch kind {
		case "tkhd":
			if body[0] == 1 {
				track = binary.BigEndian.Uint32(body[20:24])
			} else {
				track = binary.BigEndian.Uint32(body[12:16])
			}
		case "mdhd":
			if body[0] == 1 {
				scales[track] = binary.BigEndian.Uint32(body[20:24])
			} else {
				scales[track] = binary.BigEndian.Uint32(body[12:16])
			}
		}
	})
	if len(scales) == 0 {
		t.Fatal("init segment has no tracks")
	}
	return scales
}

// mp4TrackStarts reads each track's first decode time (tfdt) in a media
// segment, in seconds.
func mp4TrackStarts(t *testing.T, init, segment []byte) map[uint32]float64 {
	t.Helper()
	scales := mp4TrackTimescales(t, init)
	starts := map[uint32]float64{}
	var track uint32
	mp4Walk(segment, func(kind string, body []byte) {
		switch kind {
		case "tfhd":
			track = binary.BigEndian.Uint32(body[4:8])
		case "tfdt":
			if _, seen := starts[track]; seen {
				return
			}
			var decode uint64
			if body[0] == 1 {
				decode = binary.BigEndian.Uint64(body[4:12])
			} else {
				decode = uint64(binary.BigEndian.Uint32(body[4:8]))
			}
			starts[track] = float64(decode) / float64(scales[track])
		}
	})
	if len(starts) == 0 {
		t.Fatal("segment has no tfdt box")
	}
	return starts
}

// TestOffsetPackageAudioAndVideoStartOnSceneTime: every track
// of an offset package starts on scene time, so hls.js, which takes initPTS
// from whichever track starts first, places captions correctly. Copied audio
// keeps the source's packets from before the seek (a whole 10 s GOP's worth
// here) and its own timestamps; an offset session converts it to AAC, which
// FFmpeg trims to the start, leaving only the encoder's priming (one AAC
// frame, the same in the video's timeline as the cue's).
//
// With VELVET_OFFSET_FIXTURE_DIR set it also writes the package's init and first
// real segment there: the Web test feeds them through hls.js.
func TestOffsetPackageAudioAndVideoStartOnSceneTime(t *testing.T) {
	fixture := newStallFixture(t, "exit 1")
	source := filepath.Join(fixture.source, "long-gop.mp4")
	if output, err := exec.Command(fixture.ffmpeg, "-v", "error", "-f", "lavfi", "-i",
		"testsrc2=size=160x90:rate=24", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "12",
		"-c:v", "libx264", "-g", "240", "-keyint_min", "240", "-sc_threshold", "0", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-shortest", source).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	bytes, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video: transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
		// The effective plan of an offset session: its copied audio becomes AAC.
		Audio:                 transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "aac", OutputCodec: "aac"},
		Subtitle:              transcode.Stream{Action: transcode.ActionOmit},
		ExpectedDurationMS:    12_000,
		ExpectedAudioBitrate:  96_000,
		ExpectedAudioChannels: 1,
		AudioChannelLayout:    "mono"})
	fixture.work.Session.StreamPlanJSON = string(plan)
	fixture.work.Session.Executor, fixture.work.Session.ExecutorDevice = "software", ""
	fixture.work.Session.StartPositionMS = 6_000
	fixture.work.SourceSHA256 = fmt.Sprintf("%x", sha256.Sum256(bytes))
	fixture.work.Locations = []storage.PlaybackLocation{{SourceRoot: fixture.source, RelativePath: "long-gop.mp4"}}
	repository := newStallRepository(fixture.work)
	service := fixture.service(t, repository, DeliveryConfig{})
	if err := service.Start(context.Background(), "offset-audio"); err != nil {
		t.Fatal(err)
	}
	final := awaitPackage(t, repository, 30*time.Second)
	var init, segment []byte
	for _, resource := range final {
		if resource.Kind == "init" || (resource.Kind == "segment" && resource.SequenceNumber == 1) {
			body, err := os.ReadFile(filepath.Join(service.config.PersistentRoot, resource.StorageKey))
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
	if len(starts) != 2 {
		t.Fatalf("tracks %v; want video and audio", starts)
	}
	const audioFrame = 1024.0 / 48_000
	for track, start := range starts {
		if start < 6-audioFrame-0.001 || start > 6+0.001 {
			t.Fatalf("track %d starts at %.4f s; every track must start at 6 s within one audio frame (%v)",
				track, start, starts)
		}
	}
	if dir := os.Getenv("VELVET_OFFSET_FIXTURE_DIR"); dir != "" {
		for name, body := range map[string][]byte{"init.mp4": init, "segment-6s.m4s": segment} {
			if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// TestOffsetPlanUsesACachedPackageFromZero: when a complete
// package from the beginning is cached, an offset request is served from
// it, and the plan and the session row say so: start 0, no gaps, no
// re-encode. The cache is consulted while resolving, before the plan is
// returned, so the client positions on the timeline that is served.
func TestOffsetPlanUsesACachedPackageFromZero(t *testing.T) {
	fixture := newStallFixture(t, "exit 1")
	graph := startOffsetGraph("hevc", 8_000)
	rendition := &graph.Editions[0].Presentations[0].Renditions[0]
	rendition.Rendition.AudioCodec, rendition.Rendition.Width, rendition.Rendition.Height = "", 320, 180
	rendition.Availability.SHA256 = fixture.work.SourceSHA256
	catalog := &countingCatalog{graph: graph}
	repository := &resolvedRepository{stallRepository: newStallRepository(fixture.work), catalog: catalog,
		work: fixture.work}
	delivery := fixture.service(t, repository, DeliveryConfig{})
	planner := New(catalog, playbackCapabilitySourceStub{})
	planner.SetDelivery(delivery)
	resolve := func(startMS int64) Plan {
		t.Helper()
		plan, err := planner.Resolve(context.Background(), "scene-1", Request{StartPositionMS: startMS,
			OwnerSubjectDigest: strings.Repeat("d", 64),
			Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
				Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
				MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true}})
		if err != nil {
			t.Fatal(err)
		}
		return plan
	}
	if plan := resolve(0); plan.Intent != IntentTranscode {
		t.Fatalf("intent %s; the fixture must transcode", plan.Intent)
	}
	awaitPackage(t, repository.stallRepository, 30*time.Second)
	_, before := fixture.runs(t)

	// The delivery knows where the viewer resumes, though the session starts at 0.
	var resumed atomic.Bool
	testHookCachedFile = func() {
		packageLocks.Lock()
		defer packageLocks.Unlock()
		for _, leases := range packageLocks.leases {
			for lease := range leases {
				if lease.resumeMS == 4_000 {
					resumed.Store(true)
				}
			}
		}
	}
	t.Cleanup(func() { _ = delivery.Close(); testHookCachedFile = nil })
	plan := resolve(4_000)
	if plan.StartPositionMS != 0 || catalog.created.StartPositionMS != 0 {
		t.Fatalf("start = plan %d, session row %d; want 0 (the cached package from the beginning is served)",
			plan.StartPositionMS, catalog.created.StartPositionMS)
	}
	// The client reuses such a session for any start: it says it is a complete package.
	if !slices.Contains(plan.ReasonCodes, ReasonCompletePackageCached) {
		t.Fatalf("reason codes %v; want %s", plan.ReasonCodes, ReasonCompletePackageCached)
	}
	final := awaitPackage(t, repository.stallRepository, 30*time.Second)
	if !resumed.Load() {
		t.Fatal("the plan did not pass its resume position to the delivery")
	}
	if _, after := fixture.runs(t); after != before {
		t.Fatalf("the resume re-encoded (%d runs, was %d) instead of using the complete package", after, before)
	}
	media := 0
	for _, resource := range final {
		if resource.Kind == "media" {
			media++
			body, _ := os.ReadFile(filepath.Join(delivery.config.PersistentRoot, resource.StorageKey))
			if strings.Contains(string(body), "#EXT-X-GAP") || !strings.Contains(string(body), "TIME-OFFSET=0,") {
				t.Fatalf("the complete package was served with gaps or a start offset:\n%s", body)
			}
		}
	}
	if media == 0 {
		t.Fatal("no media playlist was published")
	}
}

// cachedFromZeroPackage makes a complete package from the beginning and
// waits until the session that made it has released it.
func cachedFromZeroPackage(t *testing.T) (*DeliveryService, stallFixture, string, string) {
	t.Helper()
	fixture := newStallFixture(t, "exit 1")
	fixture.work.Session.Executor, fixture.work.Session.ExecutorDevice = "software", ""
	repository := newStallRepository(fixture.work)
	delivery := fixture.service(t, repository, DeliveryConfig{})
	if err := delivery.Start(context.Background(), "from-zero"); err != nil {
		t.Fatal(err)
	}
	awaitPackage(t, repository, 30*time.Second)
	root := filepath.Join(delivery.config.PersistentRoot, "playback-packages")
	key := playbackPackageKey(fixture.work)
	for deadline := time.Now().Add(10 * time.Second); ; {
		packageLocks.Lock()
		held := packageLocks.entries[filepath.Join(root, key)] != nil
		packageLocks.Unlock()
		if !held {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the producing session never released its package lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	return delivery, fixture, root, key
}

// promoteLargePackage puts a 20 GiB (sparse) package in the cache, newer than
// every other: the next prune must evict something.
func promoteLargePackage(t *testing.T, root string) {
	t.Helper()
	time.Sleep(10 * time.Millisecond)
	large := filepath.Join(root, strings.Repeat("f", 64))
	if err := os.MkdirAll(large, 0o750); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(large, "segment.m4s"))
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(packageCacheMaxBytes); err != nil {
		t.Fatal(err)
	}
	_ = file.Close()
}

func fromZeroParams(fixture stallFixture) storage.CreatePlaybackSessionParams {
	return storage.CreatePlaybackSessionParams{Intent: fixture.work.Session.Intent,
		Executor: fixture.work.Session.Executor, StreamPlanJSON: fixture.work.Session.StreamPlanJSON}
}

// TestCachedPackageChosenByThePlanIsKeptUntilDelivery:
// a plan that serves a cached package from the beginning holds a lease on
// it, so another package's promotion between the plan and its delivery,
// pushing the cache over its 20 GiB bound, does not evict it and leave the
// viewer waiting on a full encode from 0. The lease ends when that session's
// delivery takes the package.
func TestCachedPackageChosenByThePlanIsKeptUntilDelivery(t *testing.T) {
	delivery, fixture, root, key := cachedFromZeroPackage(t)
	lease, ok := delivery.ReserveCompletePackage(fromZeroParams(fixture), fixture.work.SourceSHA256)
	if !ok {
		t.Fatal("the planner was not offered the cached package")
	}
	lease.Bind("session-a")
	promoteLargePackage(t, root)
	delivery.prunePackageCache()
	if delivery.cachedPackageRoot(key) == "" {
		t.Fatal("the package the plan chose was evicted before its session was delivered")
	}
	releaseSessionLeases("session-a")
	promoteLargePackage(t, root)
	delivery.prunePackageCache()
	if delivery.cachedPackageRoot(key) != "" {
		t.Fatal("a released package stayed past the cache bound")
	}
}

// TestTwoPlansKeepTheirOwnLeases: two plans choose the same
// package; the first session's delivery ends only its own lease.
func TestTwoPlansKeepTheirOwnLeases(t *testing.T) {
	delivery, fixture, root, key := cachedFromZeroPackage(t)
	for _, session := range []string{"session-a", "session-b"} {
		lease, ok := delivery.ReserveCompletePackage(fromZeroParams(fixture), fixture.work.SourceSHA256)
		if !ok {
			t.Fatal("the planner was not offered the cached package")
		}
		lease.Bind(session)
		t.Cleanup(lease.Release)
	}
	releaseSessionLeases("session-a")
	promoteLargePackage(t, root)
	delivery.prunePackageCache()
	if delivery.cachedPackageRoot(key) == "" {
		t.Fatal("the second plan's package was evicted when the first session was delivered")
	}
}

// TestReservationIsAtomicWithPrune: a prune running while the
// planner checks the package cannot delete it between the check and the
// lease. The hook runs a prune right after the check.
func TestReservationIsAtomicWithPrune(t *testing.T) {
	delivery, fixture, root, key := cachedFromZeroPackage(t)
	promoteLargePackage(t, root)
	// The large package is in use, so a prune over the bound evicts the planner's package.
	unlock, err := lockPackage(context.Background(), filepath.Join(root, strings.Repeat("f", 64)), "test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(unlock)
	pruned := make(chan struct{})
	testHookAfterPackageCheck = func() {
		go func() {
			delivery.prunePackageCache()
			close(pruned)
		}()
		// Give the prune every chance to delete the package now.
		select {
		case <-pruned:
		case <-time.After(300 * time.Millisecond):
		}
	}
	t.Cleanup(func() { testHookAfterPackageCheck = nil })
	lease, ok := delivery.ReserveCompletePackage(fromZeroParams(fixture), fixture.work.SourceSHA256)
	testHookAfterPackageCheck = nil
	<-pruned
	if !ok {
		t.Fatal("the planner was not offered the cached package")
	}
	lease.Bind("session-a")
	t.Cleanup(lease.Release)
	if delivery.cachedPackageRoot(key) == "" {
		t.Fatal("the package was deleted after the planner was told it was cached")
	}
}

// TestOffsetPlanWithoutACachedPackageKeepsItsStart is the control: with no
// complete package cached the offset stands and the playlist has gaps.
func TestOffsetPlanWithoutACachedPackageKeepsItsStart(t *testing.T) {
	catalog := audioCatalog{countingCatalog: &countingCatalog{graph: startOffsetGraph("hevc", 3_600_000)},
		audio: []storage.AudioStream{{Codec: "aac", Channels: 2, ChannelLayout: "stereo"}}, known: true}
	catalog.graph.Editions[0].Presentations[0].Renditions[0].Availability.SHA256 = strings.Repeat("a", 64)
	planner := New(catalog, playbackCapabilitySourceStub{})
	delivery, err := NewDeliveryService(newStallRepository(storage.PlaybackSessionWork{}), DeliveryConfig{
		FFmpegPath: "ffmpeg", FFprobePath: "ffprobe", RuntimeRoot: t.TempDir(), PersistentRoot: t.TempDir(),
		Timeout: time.Minute, Concurrency: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = delivery.Close() })
	planner.SetDelivery(startRecorder{delivery})
	plan, err := planner.Resolve(context.Background(), "scene-1", Request{StartPositionMS: 61_000,
		OwnerSubjectDigest: strings.Repeat("d", 64),
		Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
			AudioCodecs: []string{"aac"}, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
			MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.StartPositionMS != 60_000 || catalog.created.StartPositionMS != 60_000 {
		t.Fatalf("start = plan %d, session row %d; want 60000", plan.StartPositionMS, catalog.created.StartPositionMS)
	}
}

// startRecorder exposes the delivery's cache check but does not package.
type startRecorder struct{ *DeliveryService }

func (startRecorder) Start(context.Context, string) error { return nil }

// countingCatalog records the last session it created and names each one.
type countingCatalog struct {
	graph   storage.CanonicalSceneGraph
	created storage.CreatePlaybackSessionParams
	count   int
}

func (c *countingCatalog) GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error) {
	return c.graph, nil
}

func (c *countingCatalog) CreatePlaybackSession(_ context.Context,
	params storage.CreatePlaybackSessionParams) (storage.PlaybackSession, error) {
	c.created, c.count = params, c.count+1
	return storage.PlaybackSession{ID: fmt.Sprintf("00000000-0000-4000-8000-%012d", c.count)}, nil
}

func (c *countingCatalog) FailPlaybackSession(context.Context, string) error { return nil }

// resolvedRepository claims the session the planner last created, with the
// fields the database stores for it.
type resolvedRepository struct {
	*stallRepository
	catalog *countingCatalog
	work    storage.PlaybackSessionWork
}

func (r *resolvedRepository) ClaimPlaybackSession(ctx context.Context, id string) (storage.PlaybackSessionWork, error) {
	if _, err := r.stallRepository.ClaimPlaybackSession(ctx, id); err != nil {
		return storage.PlaybackSessionWork{}, err
	}
	work := r.work
	work.Session = r.catalog.created.PendingSession()
	work.Session.ID = id
	return work, nil
}

// leaseCount is how many package leases are recorded, live or expired.
func leaseCount() int {
	packageLocks.Lock()
	defer packageLocks.Unlock()
	count := 0
	for _, leases := range packageLocks.leases {
		count += len(leases)
	}
	return count
}

// leasesFor counts the leases bound to a session.
func leasesFor(sessionID string) int {
	packageLocks.Lock()
	defer packageLocks.Unlock()
	count := 0
	for _, leases := range packageLocks.leases {
		for lease := range leases {
			if lease.sessionID == sessionID {
				count++
			}
		}
	}
	return count
}

// leasesAt counts the leases recorded on a package path.
func leasesAt(path string) int {
	packageLocks.Lock()
	defer packageLocks.Unlock()
	return len(packageLocks.leases[path])
}

// failingStart is a delivery whose admission rejects every session.
type failingStart struct{ *DeliveryService }

func (failingStart) Start(context.Context, string) error { return ErrDeliveryUnavailable }

// TestLeaseEndsWhenTheSessionIsNotAdmitted: a plan whose
// session delivery refuses does not keep its package lease.
func TestLeaseEndsWhenTheSessionIsNotAdmitted(t *testing.T) {
	fixture := newStallFixture(t, "exit 1")
	graph := startOffsetGraph("hevc", 8_000)
	rendition := &graph.Editions[0].Presentations[0].Renditions[0]
	rendition.Rendition.AudioCodec, rendition.Rendition.Width, rendition.Rendition.Height = "", 320, 180
	rendition.Availability.SHA256 = fixture.work.SourceSHA256
	catalog := &countingCatalog{graph: graph}
	repository := &resolvedRepository{stallRepository: newStallRepository(fixture.work), catalog: catalog,
		work: fixture.work}
	delivery := fixture.service(t, repository, DeliveryConfig{})
	planner := New(catalog, playbackCapabilitySourceStub{})
	planner.SetDelivery(delivery)
	request := func(startMS int64) Request {
		return Request{StartPositionMS: startMS, OwnerSubjectDigest: strings.Repeat("d", 64),
			Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
				Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
				MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true}}
	}
	if _, err := planner.Resolve(context.Background(), "scene-1", request(0)); err != nil {
		t.Fatal(err)
	}
	awaitPackage(t, repository.stallRepository, 30*time.Second)
	before := leaseCount()
	// The next session would be served from that package, but delivery refuses it.
	planner.SetDelivery(failingStart{delivery})
	if _, err := planner.Resolve(context.Background(), "scene-1", request(4_000)); err == nil {
		t.Fatal("a refused session was planned")
	}
	if catalog.created.StartPositionMS != 0 {
		t.Fatalf("the refused plan did not choose the cached package (start %d)", catalog.created.StartPositionMS)
	}
	if after := leaseCount(); after != before {
		t.Fatalf("leases %d after a refused session; want %d", after, before)
	}
}

// claimFailingRepository fails every claim.
type claimFailingRepository struct{ *stallRepository }

func (claimFailingRepository) ClaimPlaybackSession(context.Context, string) (storage.PlaybackSessionWork, error) {
	return storage.PlaybackSessionWork{}, errors.New("claim failed")
}

// TestLeaseEndsOnEveryDeliveryOutcome: a session's lease ends
// when its delivery ends, however it ends (here, before it is even claimed).
func TestLeaseEndsOnEveryDeliveryOutcome(t *testing.T) {
	delivery, fixture, _, _ := cachedFromZeroPackage(t)
	lease, ok := delivery.ReserveCompletePackage(fromZeroParams(fixture), fixture.work.SourceSHA256)
	if !ok {
		t.Fatal("the planner was not offered the cached package")
	}
	lease.Bind("session-unclaimable")
	failing := fixture.service(t, claimFailingRepository{newStallRepository(fixture.work)}, DeliveryConfig{})
	if err := failing.packageSession(context.Background(), "session-unclaimable"); err == nil {
		t.Fatal("the claim did not fail")
	}
	if count := leasesFor("session-unclaimable"); count != 0 {
		t.Fatalf("%d leases left after the session's delivery ended", count)
	}
}

// TestExpiredLeasesAreSwept: leases left by sessions that never
// reached delivery expire and are removed on the next reserve or prune, for
// every package, not only one that is reserved again.
func TestExpiredLeasesAreSwept(t *testing.T) {
	delivery, fixture, root, key := cachedFromZeroPackage(t)
	expired := make([]string, 0, 5)
	packageLocks.Lock()
	for index := range 5 {
		path := filepath.Join(t.TempDir(), fmt.Sprintf("%064x", index))
		expired = append(expired, path)
		packageLocks.leases[path] = map[*PackageLease]struct{}{
			{path: path, until: time.Now().Add(-time.Second)}: {}}
	}
	packageLocks.Unlock()
	delivery.prunePackageCache()
	for _, path := range expired {
		if count := leasesAt(path); count != 0 {
			t.Fatalf("%d expired leases left on %s after a prune", count, path)
		}
	}
	packageLocks.Lock()
	path := filepath.Join(t.TempDir(), "expired")
	packageLocks.leases[path] = map[*PackageLease]struct{}{{path: path, until: time.Now().Add(-time.Second)}: {}}
	packageLocks.Unlock()
	lease, ok := delivery.ReserveCompletePackage(fromZeroParams(fixture), fixture.work.SourceSHA256)
	if !ok {
		t.Fatal("the planner was not offered the cached package")
	}
	defer lease.Release()
	if leasesAt(path) != 0 || leasesAt(filepath.Join(root, key)) != 1 {
		t.Fatalf("leases: expired %d, reserved package %d; want 0 and 1", leasesAt(path),
			leasesAt(filepath.Join(root, key)))
	}
}

// TestCacheMissReservationSweepsExpiredLeases: a plan that
// finds no cached package still sweeps the expired leases of others.
func TestCacheMissReservationSweepsExpiredLeases(t *testing.T) {
	delivery, fixture, _, _ := cachedFromZeroPackage(t)
	path := filepath.Join(t.TempDir(), "expired")
	packageLocks.Lock()
	packageLocks.leases[path] = map[*PackageLease]struct{}{{path: path, until: time.Now().Add(-time.Second)}: {}}
	packageLocks.Unlock()
	miss := fromZeroParams(fixture)
	miss.StreamPlanJSON = `{"intent":"transcode","video":{"action":"transcode","outputCodec":"h264"}}`
	if _, ok := delivery.ReserveCompletePackage(miss, fixture.work.SourceSHA256); ok {
		t.Fatal("a package that was never made was offered")
	}
	if count := leasesAt(path); count != 0 {
		t.Fatalf("cache-miss reservation retained %d expired lease records", count)
	}
}

func TestVRResumeUsesDeliveryGrid(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		remote                   RemoteRunner
		duration, position, want int64
	}{
		{"local", nil, 380300, 165993, 165000},
		{"first second", nil, 380300, 1999, 1000},
		{"remote", &fakeRemoteRunner{}, 380300, 165993, 164000},
		{"long", nil, 10800000, 165993, 164000},
		{"tail", nil, 380300, 380200, 376000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			graph := startOffsetGraph("hevc", tc.duration)
			p := &graph.Editions[0].Presentations[0].Presentation
			p.Kind, p.Projection, p.StereoLayout = "vr", "equirectangular_180", "side_by_side"
			catalog := audioCatalog{countingCatalog: &countingCatalog{graph: graph}, audio: []storage.AudioStream{{Codec: "aac", Channels: 2, ChannelLayout: "stereo"}}, known: true}
			service := New(catalog, playbackCapabilitySourceStub{})
			service.sessions = nil
			service.SetVOD(true)
			service.SetDelivery(&DeliveryService{config: DeliveryConfig{VOD: true, Remote: tc.remote}})
			plan, err := service.Resolve(context.Background(), "scene-1", Request{ClientXRMode: "theater", StartPositionMS: tc.position, Capabilities: ClientCapabilities{
				Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
				Projections: []string{p.Projection}, StereoLayouts: []string{p.StereoLayout}, VRViewModes: []string{"viewport_2d"},
				MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20000000, AllowTranscode: true}})
			if err != nil || plan.StartPositionMS != tc.want {
				t.Fatalf("start %d, want %d, error %v", plan.StartPositionMS, tc.want, err)
			}
		})
	}
}
