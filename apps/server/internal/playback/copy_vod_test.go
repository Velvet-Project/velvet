package playback

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// irregularKeyframes are the copy fixture's keyframes: every 3 s plus
// scene-cut ones, some close together.
var irregularKeyframes = []int64{0, 3_000, 4_400, 7_120, 10_000, 13_000, 13_360, 13_880, 16_880, 19_600, 22_600,
	25_040, 28_040}

func TestVODKeyframePlanGroupsKeyframes(t *testing.T) {
	plan, ok := vodKeyframePlan(irregularKeyframes, 30_000)
	if !ok {
		t.Fatal("no plan for a regular source")
	}
	wantStarts := []int64{0, 3_000, 7_120, 10_000, 13_000, 16_880, 19_600, 22_600, 25_040, 28_040}
	if !slices.Equal(plan.starts, wantStarts) || !slices.Equal(plan.parts, []int{0, 1, 3, 4, 5, 8, 9, 10, 11, 12, 13}) {
		t.Fatalf("starts %v parts %v", plan.starts, plan.parts)
	}
	sum := int64(0)
	for index, length := range plan.durations {
		sum += length
		if index+1 < len(plan.durations) && length < segmentMS {
			t.Fatalf("segment %d lasts %d ms", index, length)
		}
	}
	if sum != 30_000 {
		t.Fatalf("segments cover %d ms", sum)
	}
	// A keyframe in the last half second joins the segment before.
	if tail, _ := vodKeyframePlan([]int64{0, 2_000, 4_000, 5_800}, 6_000); !slices.Equal(tail.starts, []int64{0, 2_000, 4_000}) {
		t.Fatalf("a short tail was its own segment: %v", tail.starts)
	}
	dense := make([]int64, 0, 750)
	for frame := range int64(750) {
		dense = append(dense, frame*40)
	}
	// Video a frame after audio: the first segment starts at 0 and holds the lead-in.
	if lead, ok := vodKeyframePlan([]int64{80, 3_000, 6_000}, 8_000); !ok || !slices.Equal(lead.starts, []int64{0, 3_000, 6_000}) ||
		lead.durations[0] != 3_000 {
		t.Fatalf("a first keyframe at 80 ms: %v %v", lead, ok)
	}
	for name, keyframes := range map[string][]int64{"empty": nil, "late first": {600, 3_000},
		"not rising": {0, 3_000, 3_000}, "past the end": {0, 30_000}, "all intra": dense} {
		if _, ok := vodKeyframePlan(keyframes, 30_000); ok {
			t.Fatalf("%s: planned", name)
		}
	}
}

func TestVODEligibilityTakesCopiedVideo(t *testing.T) {
	plan := func(audio transcode.Action) storage.PlaybackSession {
		body, _ := json.Marshal(transcode.Plan{Video: transcode.Stream{Action: transcode.ActionCopy},
			Audio: transcode.Stream{Action: audio}, ExpectedDurationMS: 60_000})
		return storage.PlaybackSession{StreamPlanJSON: string(body)}
	}
	service := &DeliveryService{config: DeliveryConfig{VOD: true}}
	if !service.vodEligible(plan(transcode.ActionTranscode), "/media/a.mkv") ||
		!service.vodEligible(plan(transcode.ActionOmit), "/media/a.mp4") {
		t.Fatal("copied video with converted or no audio was not on demand")
	}
	if service.vodEligible(plan(transcode.ActionCopy), "/media/a.mp4") {
		t.Fatal("copied audio was on demand")
	}
}

func TestParseKeyframeCRC(t *testing.T) {
	output := "#format: frame checksums\n#tb 0: 1/12800\n#media_type 0: video\n" +
		"0,      -1024,          0,      512,    87356, 0x5ca1196a\n" +
		"0,       -512,       1536,      512,     1000, 0x00000001, F=0x0\n" +
		"0,      38400,      38912,      512,   114405, 0x75a79492, F=0x1\n" +
		"0,      56320,      57001,      512,   114405, 0x75a79492\n"
	keyframes, ok := parseKeyframeCRC(strings.NewReader(output))
	if !ok || !slices.Equal(keyframes, []int64{0, 3_040, 4_453}) {
		t.Fatalf("keyframes %v %v", keyframes, ok)
	}
	// MPEG-TS packets carry side data: S= after the flags, or alone on a key.
	sideData := "#tb 0: 1/90000\n" +
		"0,      -7200,          0,     3600,     2941, 0x81fa4c79, S=1, MPEGTS Stream ID,        1, 0x00e000e0\n" +
		"0,      -3600,      10800,     3600,      815, 0x6f1a91c3, F=0x0, S=1, MPEGTS Stream ID,        1, 0x00e000e0\n" +
		"0,     176400,     180000,     3600,     2941, 0x81fa4c79, S=1, MPEGTS Stream ID,        1, 0x00e000e0\n"
	if keyframes, ok := parseKeyframeCRC(strings.NewReader(sideData)); !ok || !slices.Equal(keyframes, []int64{0, 2_000}) {
		t.Fatalf("keyframes with side data %v %v", keyframes, ok)
	}
	if _, ok := parseKeyframeCRC(strings.NewReader("0, 0, 0, 1, 1, 0x0\n")); ok {
		t.Fatal("packets without a time base were read")
	}
}

// TestVODRefusesFragmentsThatDifferFromTheIndex: a run whose keyframe
// fragments do not last what the index says needs a new session.
func TestVODRefusesFragmentsThatDifferFromTheIndex(t *testing.T) {
	plan, _ := vodKeyframePlan(irregularKeyframes, 30_000)
	vod := newVODRunner(t.TempDir(), storage.PlaybackSession{}, plan, nil)
	run := vodRun{start: 1, dir: t.TempDir()}
	if segments, err := vod.groupFragments(run, []vodFragment{{1, "segment-000001.m4s", 1.4}}); err != nil ||
		len(segments) != 0 {
		t.Fatalf("an incomplete segment: %v %v", segments, err)
	}
	if _, err := vod.groupFragments(run, []vodFragment{{1, "segment-000001.m4s", 3}}); !errors.Is(err, ErrRestartRequired) {
		t.Fatalf("a fragment of another length: %v", err)
	}
	if _, err := vod.groupFragments(run, []vodFragment{{2, "segment-000002.m4s", 2.72}}); !errors.Is(err, ErrRestartRequired) {
		t.Fatalf("a fragment of another keyframe: %v", err)
	}
}

// TestCopyVODListsTheWholeTitleAndServesFarSegments: a copied-video session
// publishes the whole title as VOD on keyframe segments from its first
// publication, and a far segment restarts the copy there with the listed
// boundaries.
func TestCopyVODListsTheWholeTitleAndServesFarSegments(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	source := t.TempDir()
	input := filepath.Join(source, "fixture.mp4")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "30", "-c:v", "libx264", "-g", "75",
		"-keyint_min", "75", "-sc_threshold", "0", "-force_key_frames", "4.4,7.12,10,13.36,13.88,19.6,25.04",
		"-bf", "2", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	bytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(t.TempDir(), "ffmpeg-slow")
	invocations := filepath.Join(t.TempDir(), "invocations")
	// Real time for packaging runs, so a far segment restarts; index reads as they are.
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+shellQuote(invocations)+
		"\ncase \"$*\" in *framecrc*) exec "+shellQuote(ffmpeg)+" \"$@\";; esac\nexec "+shellQuote(ffmpeg)+
		" -re \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentDirect,
		Video:              transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:              transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"},
		Subtitle:           transcode.Stream{Action: transcode.ActionOmit},
		ExpectedDurationMS: 30_000})
	repository := &vodRepository{
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{ID: "copy", Intent: "direct", Executor: "none", SceneID: "scene",
				EditionID: "edition", StreamPlanJSON: string(plan)},
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(bytes)),
			Locations:    []storage.PlaybackLocation{{SourceRoot: source, RelativePath: "fixture.mp4"}},
		}},
		resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
		published: make(chan string, 64), done: make(chan string, 2), failures: make(chan string, 2),
	}
	root := t.TempDir()
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: wrapper, FFprobePath: ffprobe,
		RuntimeRoot: t.TempDir(), PersistentRoot: root, Timeout: 2 * time.Minute, Concurrency: 1, VOD: true,
		Demand: NewDemandTracker()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Start(context.Background(), "copy-a"); err != nil {
		t.Fatal(err)
	}
	media := readVODResource(t, root, waitForVODMedia(t, repository, "copy-a"))
	ids := vodSegmentIDs(t, media)
	if len(ids) != 10 || !strings.Contains(media, "#EXT-X-PLAYLIST-TYPE:VOD") || !strings.Contains(media, "#EXT-X-ENDLIST") ||
		!strings.Contains(media, "#EXTINF:3.880,") || !strings.Contains(media, "#EXT-X-TARGETDURATION:4") {
		t.Fatalf("the first publication is not the whole title on keyframes:\n%s", media)
	}
	// Far ahead of the real-time copy: segment 8 starts on the keyframe at 25.04 s.
	for attempt := 0; ; attempt++ {
		err := service.AwaitSegment(context.Background(), "copy-a", ids[8])
		if err == nil {
			break
		}
		if !errors.Is(err, ErrSegmentPending) || attempt == 4 {
			t.Fatalf("far segment: %v", err)
		}
	}
	runs, _ := os.ReadFile(invocations)
	if !strings.Contains(string(runs), "-ss 25.041") || !strings.Contains(string(runs), "-start_number 11") {
		t.Fatalf("no copy restart at the far segment:\n%s", runs)
	}
	initResource := repository.byKind("copy-a", "init")[0]
	far := map[int]storage.CreatePlaybackResourceParams{}
	for _, segment := range repository.byKind("copy-a", "segment") {
		far[segment.SequenceNumber-1] = segment
	}
	if got := firstVideoTime(t, ffprobe, root, initResource, far[8]); got < 25.0 || got > 25.08 {
		t.Fatalf("segment 8 starts at %.3f s, want 25.04 s", got)
	}
	select {
	case <-repository.done:
	case id := <-repository.failures:
		t.Fatalf("playback %s failed", id)
	case <-time.After(90 * time.Second):
		t.Fatal("the on-demand package never completed")
	}
	segments := repository.byKind("copy-a", "segment")
	if len(segments) != 10 {
		t.Fatalf("%d segments published, want 10", len(segments))
	}
	// Joined keyframe fragments from several runs decode as one stream.
	assertContinuousVOD(t, ffprobe, root, initResource, segments, 750)
	if final := repository.byKind("copy-a", "media")[0]; readVODResource(t, root, final) != media {
		t.Fatal("the media playlist changed after its first publication")
	}
}

// TestMP4KeyframesMatchFFmpegPackets: the moov index lists the keyframes
// FFmpeg's packet read finds, with B-frames, with and without an edit list,
// with an empty edit, in MOV, with moov first or last; a fragmented file has
// none, and Matroska is not MP4.
func TestMP4KeyframesMatchFFmpegPackets(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpeg}}
	dir := t.TempDir()
	source := []string{"-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25", "-f", "lavfi", "-i",
		"sine=frequency=440:sample_rate=48000", "-t", "12", "-c:v", "libx264", "-g", "75", "-keyint_min", "75",
		"-sc_threshold", "0", "-force_key_frames", "4.4,7.12,7.6", "-pix_fmt", "yuv420p", "-c:a", "aac"}
	for name, options := range map[string][]string{
		"bframes.mp4":    {"-bf", "2"},
		"no-edits.mp4":   {"-bf", "2", "-use_editlist", "0"},
		"plain.mov":      {"-bf", "0"},
		"moov-first.mp4": {"-bf", "2", "-movflags", "+faststart"},
		"delayed.mp4":    {"-bf", "2", "-output_ts_offset", "0.5"},
		"fragmented.mp4": {"-bf", "2", "-movflags", "frag_keyframe+empty_moov"},
		"matroska.mkv":   {"-bf", "2"},
	} {
		input := filepath.Join(dir, name)
		arguments := append(append([]string{"-v", "error"}, source...), append(options, input)...)
		if output, err := exec.Command(ffmpeg, arguments...).CombinedOutput(); err != nil {
			t.Fatalf("create %s: %v %s", name, err, output)
		}
		moov, isMP4, ok := readMP4Keyframes(context.Background(), input)
		switch name {
		case "fragmented.mp4":
			if !isMP4 || ok {
				t.Fatalf("%s: MP4 %v, index %v", name, isMP4, ok)
			}
			continue
		case "matroska.mkv":
			if isMP4 {
				t.Fatalf("%s read as MP4", name)
			}
			continue
		}
		packets, read := service.readPacketKeyframes(context.Background(), input)
		if !ok || !read || !slices.Equal(moov, packets) || len(moov) != 6 {
			t.Fatalf("%s: moov %v (%v), packets %v (%v)", name, moov, ok, packets, read)
		}
	}
}

// TestFullReadsAreBoundedAndRetried: a non-MP4 source is read whole in the
// background without a wait, one at a time, only when asked, never over
// keyframeFullReadMax; a failure is kept for keyframeFailureTTL.
func TestFullReadsAreBoundedAndRetried(t *testing.T) {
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
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: fake}}
	ctx := context.Background()
	ran := func() bool {
		t.Helper()
		_, err := os.Stat(marker)
		_ = os.Remove(marker)
		return err == nil
	}
	settle := func() {
		t.Helper()
		service.keyframes.fullRead.Lock()
		service.keyframes.fullRead.Unlock()
	}
	if err := os.Truncate(input, keyframeFullReadMax+1); err != nil {
		t.Skipf("no sparse file: %v", err)
	}
	if service.sourceKeyframes(ctx, input, true) != nil || ran() {
		t.Fatal("a large source was read whole")
	}
	if err := os.Truncate(input, 1024); err != nil {
		t.Fatal(err)
	}
	if service.sourceKeyframes(ctx, input, false) != nil || ran() {
		t.Fatal("a plan-time lookup read a source whole")
	}
	// The slot is taken: no second read starts.
	service.keyframes.fullRead.Lock()
	if service.sourceKeyframes(ctx, input, true) != nil {
		t.Fatal("an index while the read slot is taken")
	}
	service.keyframes.fullRead.Unlock()
	settle()
	if ran() {
		t.Fatal("a read started while another held the slot")
	}
	started := time.Now()
	if service.sourceKeyframes(ctx, input, true) != nil || time.Since(started) > 500*time.Millisecond {
		t.Fatal("a full read was waited for")
	}
	time.Sleep(10 * time.Millisecond)
	settle()
	if !ran() {
		t.Fatal("a small source was not read")
	}
	if service.sourceKeyframes(ctx, input, true) != nil {
		t.Fatal("a failed read gave an index")
	}
	settle()
	if ran() {
		t.Fatal("a failed read was retried at once")
	}
	service.keyframes.mu.Lock()
	for _, entry := range service.keyframes.entries {
		entry.failedAt = entry.failedAt.Add(-keyframeFailureTTL)
	}
	service.keyframes.mu.Unlock()
	service.sourceKeyframes(ctx, input, true)
	time.Sleep(10 * time.Millisecond)
	settle()
	if !ran() {
		t.Fatal("a failed read was not retried after its TTL")
	}
}

// TestIndexMismatchFallsBackToEvent: a run whose fragments disagree with a
// file's index ends its session and leaves later sessions on EVENT.
func TestIndexMismatchFallsBackToEvent(t *testing.T) {
	t.Parallel()
	input := filepath.Join(t.TempDir(), "source.mkv")
	if err := os.WriteFile(input, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(transcode.Plan{Video: transcode.Stream{Action: transcode.ActionCopy},
		Audio: transcode.Stream{Action: transcode.ActionTranscode}, ExpectedDurationMS: 30_000})
	session := storage.PlaybackSession{StreamPlanJSON: string(body)}
	service := &DeliveryService{config: DeliveryConfig{VOD: true}}
	info, _ := os.Stat(input)
	service.keyframes.mu.Lock()
	service.keyframes.storeLocked(fmt.Sprintf("%s\x00%d\x00%d", input, info.Size(), info.ModTime().UnixNano()),
		finishedKeyframes(irregularKeyframes, true))
	service.keyframes.mu.Unlock()
	plan, ok := service.vodPlanFor(context.Background(), session, input)
	if !ok || plan.index == nil {
		t.Fatal("no on-demand plan from the cached index")
	}
	vod := newVODRunner(t.TempDir(), session, plan, nil)
	run := t.TempDir()
	if err := os.WriteFile(filepath.Join(run, "media.m3u8"),
		[]byte("#EXTM3U\n#EXTINF:3.000000,\nsegment-000001.m4s\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	vod.beginRun(1, run)
	if err := vod.collect(); !errors.Is(err, ErrRestartRequired) {
		t.Fatalf("a mismatched run: %v", err)
	}
	if _, ok := service.vodPlanFor(context.Background(), session, input); ok {
		t.Fatal("a later session used the index a run disagreed with")
	}
}

// TestCopyKeepsPlayableAudioOnEvent: a copied-video session keeps audio the
// client plays and stays EVENT without reading an index; audio the client
// cannot play converts anyway, and that session is on demand.
func TestCopyKeepsPlayableAudioOnEvent(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	input := filepath.Join(t.TempDir(), "fixture.mp4")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25",
		"-t", "12", "-c:v", "libx264", "-g", "50", "-keyint_min", "50", "-sc_threshold", "0", "-pix_fmt", "yuv420p",
		input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	resolve := func(audioCodec string) (Plan, storage.PlaybackSession) {
		t.Helper()
		graph := startOffsetGraph("h264", 12_000)
		rendition := &graph.Editions[0].Presentations[0].Renditions[0].Rendition
		rendition.Container, rendition.AudioCodec = "mov,mp4,m4a,3gp,3g2,mj2", audioCodec
		catalog := audioCatalog{countingCatalog: &countingCatalog{graph: graph},
			audio: []storage.AudioStream{{Codec: audioCodec, Channels: 6, ChannelLayout: "5.1(side)"}}, known: true}
		service := New(catalog, playbackCapabilitySourceStub{})
		service.SetDelivery(&deliveryStarterStub{})
		service.SetVOD(true)
		plan, err := service.Resolve(context.Background(), "scene-1", Request{
			Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
				AudioCodecs: []string{"aac", "ac3", "eac3", "opus"}, Projections: []string{"rectilinear"},
				StereoLayouts: []string{"mono"}, MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000,
				AllowRemux: true, AllowTranscode: true}})
		if err != nil {
			t.Fatal(err)
		}
		return plan, storage.PlaybackSession{ID: "session-" + audioCodec, StreamPlanJSON: catalog.created.StreamPlanJSON}
	}
	for _, codec := range []string{"ac3", "eac3", "opus"} {
		plan, session := resolve(codec)
		streams := playbackStreamPlan(session)
		if !copiesVideo(streams) || streams.Audio.Action != transcode.ActionCopy || streams.Audio.OutputCodec != codec ||
			slices.Contains(plan.ReasonCodes, ReasonOffsetAudioConversion) {
			t.Fatalf("%s: playable audio did not stay copied: %s %v", codec, session.StreamPlanJSON, plan.ReasonCodes)
		}
		delivery := &DeliveryService{config: DeliveryConfig{VOD: true, FFmpegPath: ffmpeg}}
		if _, ok := delivery.vodPlanFor(context.Background(), session, input); ok {
			t.Fatalf("%s: copied audio was on demand", codec)
		}
		if len(delivery.keyframes.entries) != 0 {
			t.Fatalf("%s: a copied-audio session read the index", codec)
		}
	}
	plan, session := resolve("dts")
	streams := playbackStreamPlan(session)
	if !copiesVideo(streams) || streams.Audio.Action != transcode.ActionTranscode || streams.Audio.OutputCodec != "aac" ||
		!slices.Contains(plan.ReasonCodes, transcode.ReasonAudioConversionRequired) {
		t.Fatalf("unplayable audio did not convert: %s %v", session.StreamPlanJSON, plan.ReasonCodes)
	}
	delivery := &DeliveryService{config: DeliveryConfig{VOD: true, FFmpegPath: ffmpeg}}
	if layout, ok := delivery.vodPlanFor(context.Background(), session, input); !ok || len(layout.durations) == 0 {
		t.Fatal("converted audio with copied video was not on demand")
	}
}

// TestCopyVODStartsAtZeroWithAVideoLeadIn: a source whose video starts a
// frame after its audio (no edit list) is on demand from 0; a session that
// starts later fills the first segment, lead-in and all, afterwards.
func TestCopyVODStartsAtZeroWithAVideoLeadIn(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	source := t.TempDir()
	input := filepath.Join(source, "lead-in.mp4")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "12", "-c:v", "libx264", "-g", "75",
		"-keyint_min", "75", "-sc_threshold", "0", "-force_key_frames", "4.4,7.12,7.6", "-bf", "2",
		"-pix_fmt", "yuv420p", "-c:a", "aac", "-use_editlist", "0", input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	bytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentDirect,
		Video:              transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:              transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"},
		Subtitle:           transcode.Stream{Action: transcode.ActionOmit},
		ExpectedDurationMS: 12_000})
	repository := &vodRepository{
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{ID: "lead", Intent: "direct", Executor: "none",
				StreamPlanJSON: string(plan), StartPositionMS: 7_200},
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(bytes)),
			Locations:    []storage.PlaybackLocation{{SourceRoot: source, RelativePath: "lead-in.mp4"}},
		}},
		resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
		published: make(chan string, 64), done: make(chan string, 2), failures: make(chan string, 2),
	}
	root := t.TempDir()
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: ffmpeg, FFprobePath: ffprobe,
		RuntimeRoot: t.TempDir(), PersistentRoot: root, Timeout: 2 * time.Minute, Concurrency: 1, VOD: true})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Start(context.Background(), "lead"); err != nil {
		t.Fatal(err)
	}
	// Without a real-time encoder the package completes at once.
	select {
	case <-repository.done:
	case id := <-repository.failures:
		t.Fatalf("playback %s failed", id)
	case <-time.After(60 * time.Second):
		t.Fatal("the on-demand package never completed")
	}
	media := readVODResource(t, root, repository.byKind("lead", "media")[0])
	if len(vodSegmentIDs(t, media)) != 4 || !strings.Contains(media, "#EXTINF:3.080,") ||
		!strings.Contains(media, "#EXT-X-START:TIME-OFFSET=7.200") || !strings.Contains(media, "#EXT-X-ENDLIST") {
		t.Fatalf("not the whole title from 0:\n%s", media)
	}
	segments := repository.byKind("lead", "segment")
	initResource := repository.byKind("lead", "init")[0]
	if len(segments) != 4 {
		t.Fatalf("%d segments, want 4", len(segments))
	}
	if got := firstVideoTime(t, ffprobe, root, initResource, segments[0]); got < 0.07 || got > 0.09 {
		t.Fatalf("the first segment's video starts at %.3f s, want 0.08 s", got)
	}
	joined := filepath.Join(t.TempDir(), "joined.mp4")
	writeJoined(t, joined, root, append([]storage.CreatePlaybackResourceParams{initResource}, segments...)...)
	output, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0", "-count_frames",
		"-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", joined).Output()
	if err != nil || strings.TrimSpace(string(output)) != "300" {
		t.Fatalf("decoded %q frames, want 300: %v", output, err)
	}
}
