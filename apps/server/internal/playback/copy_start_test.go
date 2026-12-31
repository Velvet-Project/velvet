package playback

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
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

// locatingCatalog lists one location for every blob.
type locatingCatalog struct {
	audioCatalog
	located []string
}

func (c *locatingCatalog) PlaybackSourceLocations(_ context.Context, libraryID, blobID, preferred string) (
	[]storage.PlaybackLocation, error) {
	c.located = append(c.located, libraryID+"/"+blobID+"/"+preferred)
	return []storage.PlaybackLocation{{SourceRoot: "/media", RelativePath: "scene.mp4"}}, nil
}

// keyframeDelivery answers keyframe lookups with a fixed keyframe.
type keyframeDelivery struct {
	deliveryStarterStub
	keyframeMS int64
	err        error
	asked      []int64
	cached     bool
}

func (d *keyframeDelivery) ReserveCompletePackage(params storage.CreatePlaybackSessionParams, _ string) (*PackageLease, bool) {
	if d.cached && params.StartPositionMS == 0 {
		return &PackageLease{}, true
	}
	return nil, false
}

func TestCachedCopyResumeSkipsSource(t *testing.T) {
	d := &keyframeDelivery{cached: true}
	plan, session, catalog := resolveCopyStart(t, "mp4", "aac", 60000, 14000, d, false)
	if len(d.asked) != 0 || len(catalog.located) != 0 || plan.StartPositionMS != 0 || session.StartPositionMS != 0 ||
		!slices.Contains(plan.ReasonCodes, ReasonCompletePackageCached) {
		t.Fatalf("cached resume opened source or lost complete package: %v %v %v", d.asked, catalog.located, plan.ReasonCodes)
	}
}

func (d *keyframeDelivery) KeyframeAtOrBefore(_ context.Context, _ []storage.PlaybackLocation,
	positionMS int64) (int64, error) {
	d.asked = append(d.asked, positionMS)
	return d.keyframeMS, d.err
}

func resolveCopyStart(t *testing.T, container, audio string, durationMS, startMS int64, delivery *keyframeDelivery,
	download bool) (Plan, storage.CreatePlaybackSessionParams, *locatingCatalog) {
	t.Helper()
	graph := startOffsetGraph("h264", durationMS)
	rendition := &graph.Editions[0].Presentations[0].Renditions[0].Rendition
	rendition.Container, rendition.AudioCodec = container, audio
	catalog := &locatingCatalog{audioCatalog: audioCatalog{countingCatalog: &countingCatalog{graph: graph},
		audio: []storage.AudioStream{{Codec: audio, Channels: 2, ChannelLayout: "stereo"}}, known: true}}
	service := New(catalog, playbackCapabilitySourceStub{})
	service.SetDelivery(delivery)
	request := Request{StartPositionMS: startMS,
		Capabilities: ClientCapabilities{Containers: []string{"mp4", "mpegts"}, VideoCodecs: []string{"h264"},
			AudioCodecs: []string{"aac", "ac3"}, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
			MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true}}
	if download {
		request.DownloadLifetime = time.Hour
	}
	plan, err := service.Resolve(context.Background(), "scene-1", request)
	if err != nil {
		t.Fatal(err)
	}
	return plan, catalog.created, catalog
}

// TestCopiedPlanStartsAtTheKeyframeBeforeTheRequestedPosition: a direct
// session starts at the source keyframe at or before the requested position
// and says so in the plan and the session; containers without a seek index,
// unreadable keyframes and downloads start at 0. MPEG-TS with AAC copies its
// picture only, and starts by the same rule.
func TestCopiedPlanStartsAtTheKeyframeBeforeTheRequestedPosition(t *testing.T) {
	for _, test := range []struct {
		name, container     string
		durationMS, startMS int64
		keyframeMS          int64
		keyframeErr         error
		download            bool
		wantStart, wantAsk  int64
		wantReason          string
		wantSupported       bool
		audio               string // aac unless set
		convertsAudio       bool   // a transcode that copies the picture
	}{
		{name: "resume at 30:01.5", container: "mov,mp4,m4a,3gp,3g2,mj2", durationMS: 3_600_000,
			startMS: 1_801_500, keyframeMS: 1_795_250, wantStart: 1_795_250, wantAsk: 1_801_500, wantSupported: true},
		{name: "no start", container: "mp4", durationMS: 3_600_000, wantSupported: true},
		{name: "short resume uses the opening media", container: "mp4", durationMS: 3_600_000,
			startMS: 1_999, wantSupported: true},
		{name: "first boundary still seeks", container: "mp4", durationMS: 3_600_000,
			startMS: 2_000, keyframeMS: 2_000, wantAsk: 2_000, wantStart: 2_000, wantSupported: true},
		{name: "short resume retains container restriction", container: "mpegts", durationMS: 3_600_000,
			startMS: 1_000, wantReason: ReasonOffsetCopyUnseekable, convertsAudio: true},
		{name: "in the first GOP", container: "mp4", durationMS: 3_600_000, startMS: 3_000, wantAsk: 3_000,
			wantSupported: true},
		{name: "at the very end keeps the last two segments", container: "mp4", durationMS: 3_600_000,
			startMS: 3_599_900, keyframeMS: 3_590_000, wantStart: 3_590_000, wantAsk: 3_596_000, wantSupported: true},
		{name: "MPEG-TS", container: "mpegts", durationMS: 3_600_000, startMS: 1_801_500,
			wantReason: ReasonOffsetCopyUnseekable, convertsAudio: true},
		{name: "MPEG-TS copied whole", container: "mpegts", audio: "ac3", durationMS: 3_600_000, startMS: 1_801_500,
			wantReason: ReasonOffsetCopyUnseekable},
		{name: "short resume of MPEG-TS copied whole", container: "mpegts", audio: "ac3", durationMS: 3_600_000,
			startMS: 1_000, wantReason: ReasonOffsetCopyUnseekable},
		{name: "MPEG-TS by extension", container: "mp4", durationMS: 3_600_000, startMS: 1_801_500,
			keyframeErr: errUnseekableSource, wantAsk: 1_801_500, wantReason: ReasonOffsetCopyUnseekable},
		{name: "unreadable keyframe", container: "mp4", durationMS: 3_600_000, startMS: 1_801_500,
			keyframeErr: errors.New("probe failed"), wantAsk: 1_801_500, wantReason: ReasonOffsetCopyKeyframeUnknown,
			wantSupported: true},
		{name: "download", container: "mp4", durationMS: 3_600_000, startMS: 1_801_500, download: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			delivery := &keyframeDelivery{keyframeMS: test.keyframeMS, err: test.keyframeErr}
			sourceAudio := cmp.Or(test.audio, "aac")
			plan, created, catalog := resolveCopyStart(t, test.container, sourceAudio, test.durationMS, test.startMS,
				delivery, test.download)
			wantIntent, wantAudio := IntentDirect, transcode.ActionCopy
			if test.convertsAudio {
				wantIntent, wantAudio = IntentTranscode, transcode.ActionTranscode
			}
			if plan.Intent != wantIntent {
				t.Fatalf("intent %s; want %s", plan.Intent, wantIntent)
			}
			if plan.StartPositionMS != test.wantStart || created.StartPositionMS != test.wantStart {
				t.Fatalf("start = plan %d, session %d; want %d", plan.StartPositionMS, created.StartPositionMS,
					test.wantStart)
			}
			if plan.StartPositionSupported != test.wantSupported {
				t.Fatalf("startPositionSupported = %v; want %v", plan.StartPositionSupported, test.wantSupported)
			}
			var asked int64
			if len(delivery.asked) > 0 {
				asked = delivery.asked[0]
				if len(catalog.located) != 1 || catalog.located[0] != "library-1/blob-1/location-1" {
					t.Fatalf("located %v", catalog.located)
				}
			}
			if len(delivery.asked) > 1 || asked != test.wantAsk || (test.wantAsk == 0 && len(catalog.located) != 0) {
				t.Fatalf("keyframe lookups %v; want one at %d", delivery.asked, test.wantAsk)
			}
			if test.wantReason != "" && !slices.Contains(plan.ReasonCodes, test.wantReason) {
				t.Fatalf("reason codes %v; want %s", plan.ReasonCodes, test.wantReason)
			}
			if test.wantReason == "" && slices.ContainsFunc(plan.ReasonCodes,
				func(code string) bool { return strings.HasPrefix(code, "offset_") }) {
				t.Fatalf("reason codes %v; want no offset reason", plan.ReasonCodes)
			}
			var streams transcode.Plan
			if err := json.Unmarshal([]byte(created.StreamPlanJSON), &streams); err != nil ||
				streams.Video.Action != transcode.ActionCopy || streams.Audio.Action != wantAudio ||
				streams.Audio.SourceCodec != sourceAudio {
				t.Fatalf("an offset copy changed its stream plan: %s", created.StreamPlanJSON)
			}
		})
	}
}

// TestTranscodedPlanSaysWhetherItsStartIsSupported: a transcode can start
// later when its audio can be planned for it (here: not inspected), without
// a start requested too.
func TestTranscodedPlanSaysWhetherItsStartIsSupported(t *testing.T) {
	plan, _ := resolveWithStart(t, "hevc", 3_600_000, 0)
	if plan.Intent != IntentTranscode || !plan.StartPositionSupported {
		t.Fatalf("intent %s, supported %v; want a transcode that supports a start", plan.Intent,
			plan.StartPositionSupported)
	}
	catalog := &countingCatalog{graph: startOffsetGraph("hevc", 3_600_000)}
	service := New(catalog, playbackCapabilitySourceStub{})
	service.SetDelivery(&deliveryStarterStub{})
	plan, err := service.Resolve(context.Background(), "scene-1", Request{
		Capabilities: ClientCapabilities{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
			AudioCodecs: []string{"aac"}, Projections: []string{"rectilinear"}, StereoLayouts: []string{"mono"},
			MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 20_000_000, AllowRemux: true, AllowTranscode: true}})
	if err != nil {
		t.Fatal(err)
	}
	if plan.StartPositionSupported {
		t.Fatal("a transcode of uninspected audio says it supports a later start")
	}
}

func TestCopyStartSeekable(t *testing.T) {
	for container, want := range map[string]bool{"mov,mp4,m4a,3gp,3g2,mj2": true, "matroska,webm": true,
		"mpegts": false, "mpeg": false, "MPEGTS": false, "": true} {
		if copyStartSeekable(container) != want {
			t.Fatalf("%q seekable = %v; want %v", container, !want, want)
		}
	}
}

// TestOffsetCopySeeksToTheKeyframeAndKeepsSceneTime checks the FFmpeg
// arguments of a copied start, and that a copy from 0 keeps its arguments.
func TestOffsetCopySeeksToTheKeyframeAndKeepsSceneTime(t *testing.T) {
	capturePath := filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(ffmpegPath, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" > "+shellQuote(capturePath)+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(copyPlan(0))
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath}}
	run := func(startMS int64) string {
		t.Helper()
		if err := service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
			Intent: "direct", StreamPlanJSON: string(plan), StartPositionMS: startMS}, "none", decodeOnDevice); err != nil {
			t.Fatal(err)
		}
		body, _ := os.ReadFile(capturePath)
		return string(body)
	}
	arguments := run(1_795_250)
	if !strings.Contains(arguments, "-ss 1795.251 -protocol_whitelist file,crypto,data -i input.mp4") ||
		!strings.Contains(arguments, "-c:v copy -copyts -start_at_zero -c:a copy -copypriorss:a 0") ||
		!strings.Contains(arguments, "-hls_segment_options movflags=+frag_discont") ||
		strings.Contains(arguments, "force_key_frames") {
		t.Fatalf("offset copy arguments: %s", arguments)
	}
	arguments = run(0)
	if strings.Contains(arguments, "-ss ") || strings.Contains(arguments, "-copyts") ||
		strings.Contains(arguments, "frag_discont") || strings.Contains(arguments, "copypriorss") {
		t.Fatalf("a copy from 0 changed its arguments: %s", arguments)
	}
}

func copyPlan(durationMS int64) transcode.Plan {
	return transcode.Plan{Intent: transcode.IntentDirect,
		Video:              transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:              transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "aac", OutputCodec: "aac"},
		Subtitle:           transcode.Stream{Action: transcode.ActionOmit},
		ExpectedDurationMS: durationMS}
}

// longGOPFixture is a 20 s source with a keyframe every 3 s, B-frames and
// AAC audio, as long-gop.mp4 in the stall fixture's source root.
func longGOPFixture(t *testing.T) stallFixture {
	t.Helper()
	fixture := newStallFixture(t, "exit 1")
	input := filepath.Join(fixture.source, "long-gop.mp4")
	if output, err := exec.Command(fixture.ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=12",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "20", "-c:v", "libx264", "-g", "36",
		"-keyint_min", "36", "-sc_threshold", "0", "-bf", "2", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
		input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	bytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(copyPlan(20_000))
	fixture.work.Session.Intent, fixture.work.Session.StreamPlanJSON = "direct", string(plan)
	fixture.work.Session.Executor, fixture.work.Session.ExecutorDevice, fixture.work.Session.CapabilityKey = "none", "", ""
	fixture.work.SourceSHA256 = fmt.Sprintf("%x", sha256.Sum256(bytes))
	fixture.work.Locations = []storage.PlaybackLocation{{SourceRoot: fixture.source, RelativePath: "long-gop.mp4"}}
	return fixture
}

// TestKeyframeAtOrBeforeMatchesTheInputSeek reads keyframes as FFmpeg's input
// seek lands on them, and refuses an MPEG-TS source.
func TestKeyframeAtOrBeforeMatchesTheInputSeek(t *testing.T) {
	fixture := longGOPFixture(t)
	service := fixture.service(t, newStallRepository(fixture.work), DeliveryConfig{})
	for position, want := range map[int64]int64{0: 0, 2_999: 0, 3_000: 3_000, 12_300: 12_000, 19_000: 18_000} {
		got, err := service.KeyframeAtOrBefore(context.Background(), fixture.work.Locations, position)
		if err != nil || got != want {
			t.Fatalf("keyframe at or before %d = %d, %v; want %d", position, got, err, want)
		}
	}
	if output, err := exec.Command(fixture.ffmpeg, "-v", "error", "-i", filepath.Join(fixture.source, "long-gop.mp4"),
		"-c", "copy", filepath.Join(fixture.source, "long-gop.ts")).CombinedOutput(); err != nil {
		t.Fatalf("create MPEG-TS fixture: %v %s", err, output)
	}
	_, err := service.KeyframeAtOrBefore(context.Background(),
		[]storage.PlaybackLocation{{SourceRoot: fixture.source, RelativePath: "long-gop.ts"}}, 12_300)
	if !errors.Is(err, errUnseekableSource) {
		t.Fatalf("MPEG-TS keyframe lookup: %v; want it refused", err)
	}
}

// TestOffsetCopyPackageIsOnSceneTime runs the real FFmpeg and FFprobe: a
// direct session from the keyframe at 6 s lists gap segments for 0-6 s,
// EXT-X-START at 6 s and real segments from 6 s whose decode times are
// those of a package from 0. It is not cached as a package from 0, and a
// session from 0 still packages from the beginning.
//
// With VELVET_OFFSET_COPY_FIXTURE_DIR set it also writes the init and first
// real segment there: the Web test feeds them through hls.js.
func TestOffsetCopyPackageIsOnSceneTime(t *testing.T) {
	fixture := longGOPFixture(t)
	fixture.work.Session.StartPositionMS = 6_000
	repository := newStallRepository(fixture.work)
	service := fixture.service(t, repository, DeliveryConfig{})
	if err := service.Start(context.Background(), "offset-copy"); err != nil {
		t.Fatal(err)
	}
	offset := awaitPackage(t, repository, 30*time.Second)
	read := func(resource storage.CreatePlaybackResourceParams) []byte {
		t.Helper()
		body, err := os.ReadFile(filepath.Join(service.config.PersistentRoot, resource.StorageKey))
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	find := func(resources []storage.CreatePlaybackResourceParams, kind string, sequence int) []byte {
		t.Helper()
		for _, resource := range resources {
			if resource.Kind == kind && (sequence < 0 || resource.SequenceNumber == sequence) {
				return read(resource)
			}
		}
		t.Fatalf("no %s %d in the package", kind, sequence)
		return nil
	}
	playlist := string(find(offset, "media", -1))
	if strings.Count(playlist, "#EXT-X-GAP") != 3 || !strings.Contains(playlist, "#EXT-X-START:TIME-OFFSET=6.000,PRECISE=YES") ||
		strings.Count(playlist, "#EXTINF:") != 8 || !strings.Contains(playlist, "#EXT-X-ENDLIST") {
		t.Fatalf("offset copy playlist:\n%s", playlist)
	}
	// Its gaps would end an I-frame playlist at once, so it lists none.
	for _, resource := range offset {
		if resource.Kind == "iframe_manifest" {
			t.Fatal("offset copy package lists an I-frame playlist")
		}
	}
	if master := string(find(offset, "master", -1)); strings.Contains(master, "#EXT-X-I-FRAME-STREAM-INF") ||
		!strings.Contains(master, `CODECS="avc1.`) {
		t.Fatalf("offset copy master:\n%s", master)
	}
	offsetInit, offsetFirst := find(offset, "init", -1), find(offset, "segment", 1)
	probe := filepath.Join(t.TempDir(), "first.mp4")
	if err := os.WriteFile(probe, append(slices.Clone(offsetInit), offsetFirst...), 0o600); err != nil {
		t.Fatal(err)
	}
	output, err := exec.Command(fixture.ffprobe, "-v", "error", "-select_streams", "v", "-show_entries",
		"packet=pts_time,flags", "-of", "csv=p=0", probe).CombinedOutput()
	if err != nil || !strings.HasPrefix(strings.TrimSpace(string(output)), "6.000000,K") {
		t.Fatalf("first real segment starts at %q, %v; want the keyframe at 6 s", output, err)
	}
	if dir := os.Getenv("VELVET_OFFSET_COPY_FIXTURE_DIR"); dir != "" {
		for name, body := range map[string][]byte{"init.mp4": offsetInit, "segment-6s.m4s": offsetFirst} {
			if err := os.WriteFile(filepath.Join(dir, name), body, 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	// The offset package is cached under its start, never as a package from 0.
	fromZero := fromZeroParams(fixture)
	if lease, ok := service.ReserveCompletePackage(fromZero, fixture.work.SourceSHA256); ok {
		lease.Release()
		t.Fatal("the offset copy package is served as a package from 0")
	}
	_, before := fixture.runs(t)
	repository.mu.Lock()
	repository.work.Session.StartPositionMS = 0
	repository.mu.Unlock()
	if err := service.Start(context.Background(), "from-zero-copy"); err != nil {
		t.Fatal(err)
	}
	zero := awaitPackage(t, repository, 30*time.Second)
	if _, after := fixture.runs(t); after != before+1 {
		t.Fatalf("FFmpeg runs %d -> %d; the session from 0 must package from the beginning", before, after)
	}
	if body := string(find(zero, "media", -1)); strings.Contains(body, "#EXT-X-GAP") ||
		!strings.Contains(body, "TIME-OFFSET=0,") {
		t.Fatalf("the session from 0 has gaps or a start offset:\n%s", body)
	}
	// The video decodes from the time of the segment at 6 s of the package
	// from 0. Copied audio from before the keyframe is dropped: it starts
	// within one AAC frame after 6 s, so the earliest track (hls.js's time
	// base) starts at the playlist position.
	zeroStarts := mp4TrackStarts(t, find(zero, "init", -1), find(zero, "segment", 3))
	offsetStarts := mp4TrackStarts(t, offsetInit, offsetFirst)
	if len(offsetStarts) != 2 || math.Abs(zeroStarts[1]-6) > 0.001 || math.Abs(offsetStarts[1]-zeroStarts[1]) > 0.001 ||
		offsetStarts[2] < 6 || offsetStarts[2] > 6+1024.0/48_000+0.001 {
		t.Fatalf("decode starts: offset %v, from 0 %v; want video at 6 s in both, audio within a frame after", offsetStarts,
			zeroStarts)
	}
}
