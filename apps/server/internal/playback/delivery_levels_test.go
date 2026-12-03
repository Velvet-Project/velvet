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
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// realHLSPackage encodes a 4 s fMP4 HLS package (320x180, video about
// 2 Mbit/s plus AAC) with the given libx264 level, the way delivery packages.
func realHLSPackage(t *testing.T, level string) (string, string) {
	t.Helper()
	return realHLSPackageFor(t, level, 4)
}

// realHLSPackageFor is realHLSPackage lasting seconds.
func realHLSPackageFor(t *testing.T, level string, seconds int) (string, string) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	root := t.TempDir()
	command := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", fmt.Sprint(seconds), "-c:v", "libx264",
		"-preset", "ultrafast", "-level:v", level, "-b:v", "2000k", "-maxrate", "2000k", "-bufsize", "4000k",
		"-x264-params", "nal-hrd=cbr", "-g", "24", "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "128k",
		"-f", "hls", "-hls_time", "2", "-hls_playlist_type", "vod", "-hls_segment_type", "fmp4",
		"-hls_fmp4_init_filename", "init.mp4", "-hls_segment_filename", filepath.Join(root, "segment-%03d.m4s"),
		filepath.Join(root, "media.m3u8"))
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("encode fixture package: %v %s", err, output)
	}
	return root, ffprobe
}

func conversionSession(t *testing.T, plan transcode.Plan) storage.PlaybackSession {
	t.Helper()
	plan.Intent = transcode.IntentTranscode
	plan.Video = transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"}
	plan.Audio = transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	return storage.PlaybackSession{ID: "session", Intent: "transcode", StreamPlanJSON: string(encoded)}
}

func TestDeliveredBitrateIsMeasuredFromTheMediaNotThePlaylist(t *testing.T) {
	root, ffprobe := realHLSPackage(t, "3.0")
	service := &DeliveryService{config: DeliveryConfig{FFprobePath: ffprobe}}
	ctx := context.Background()
	bytes, seconds, err := measureHLSMedia(root)
	if err != nil || seconds < 3.5 || float64(bytes*8)/seconds < 1_000_000 {
		t.Fatalf("measured %d bytes over %.2f s: %v", bytes, seconds, err)
	}
	over := conversionSession(t, transcode.Plan{BitrateBudget: 1_000_000})
	if err := service.validateDeliveredMedia(ctx, root, over, 0); err == nil {
		t.Fatal("a package of about 2 Mbit/s passed a 1 Mbit/s budget")
	}
	within := conversionSession(t, transcode.Plan{BitrateBudget: 5_000_000})
	if err := service.validateDeliveredMedia(ctx, root, within, 0); err != nil {
		t.Fatalf("a package within its budget failed: %v", err)
	}
	// The first fragments are held only to twice the budget: about 2 Mbit/s
	// passes a 1.5 Mbit/s budget early (and fails it complete), and fails an
	// 800 kbit/s budget before anything is published.
	near := conversionSession(t, transcode.Plan{BitrateBudget: 1_500_000})
	if err := service.validateDeliveredMedia(ctx, root, near, 2*time.Second); err != nil {
		t.Fatalf("a first-fragment probe was held to the stream average: %v", err)
	}
	if err := service.validateDeliveredMedia(ctx, root, near, 0); err == nil {
		t.Fatal("a complete package 1.4 times its budget passed")
	}
	far := conversionSession(t, transcode.Plan{BitrateBudget: 800_000})
	if err := service.validateDeliveredMedia(ctx, root, far, 2*time.Second); err == nil {
		t.Fatal("first fragments at more than twice the budget passed")
	}
}

func TestDeliveredBitrateThatCannotBeMeasuredFails(t *testing.T) {
	root, ffprobe := realHLSPackage(t, "3.0")
	service := &DeliveryService{config: DeliveryConfig{FFprobePath: ffprobe}}
	if err := os.WriteFile(filepath.Join(root, "media.m3u8"), []byte("#EXTM3U\n#EXT-X-ENDLIST\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	session := conversionSession(t, transcode.Plan{BitrateBudget: 5_000_000})
	if err := service.validateDeliveredMedia(context.Background(), root, session, 0); err == nil {
		t.Fatal("a budget with no measurable media passed")
	}
	if err := deliveredBitrateWithin(transcode.Plan{BitrateBudget: 5_000_000}, 0, 0); err == nil {
		t.Fatal("a zero measurement passed a budget")
	}
	if err := deliveredBitrateWithin(transcode.Plan{}, 0, 0); err != nil {
		t.Fatalf("a plan without a budget was measured: %v", err)
	}
}

func TestDeliveredLevelIsReadFromThePackage(t *testing.T) {
	root, ffprobe := realHLSPackage(t, "3.0")
	service := &DeliveryService{config: DeliveryConfig{FFprobePath: ffprobe}}
	ctx := context.Background()
	within := conversionSession(t, transcode.Plan{OutputLevel: "3.0", LevelCeiling: "3.0"})
	if err := service.validateDeliveredMedia(ctx, root, within, 2*time.Second); err != nil {
		t.Fatalf("a level 3.0 stream failed a 3.0 ceiling: %v", err)
	}
	above := conversionSession(t, transcode.Plan{OutputLevel: "2.1", LevelCeiling: "2.1"})
	if err := service.validateDeliveredMedia(ctx, root, above, 2*time.Second); err == nil {
		t.Fatal("a level 3.0 stream passed a 2.1 ceiling")
	}
	if err := os.Remove(filepath.Join(root, "init.mp4")); err != nil {
		t.Fatal(err)
	}
	if err := service.validateDeliveredMedia(ctx, root, within, 2*time.Second); err == nil {
		t.Fatal("a stream whose level could not be measured passed the ceiling")
	}
}

// The hardware attempt (an encoder wrapper that writes level 4.0) fails the
// first-fragment level check inside the shared package flight; the viewer
// must get one software encode, validated and published, not an error.
func TestHardwareLevelFailureInTheFlightRetriesInSoftwareOnce(t *testing.T) {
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
	command := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12", "-t", "8",
		"-c:v", "libx264", "-g", "24", "-pix_fmt", "yuv420p", input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	sourceBytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	invocations := filepath.Join(t.TempDir(), "invocations")
	wrapper := filepath.Join(t.TempDir(), "ffmpeg-hardware")
	// The "hardware" encoder is libx264 told a level above the client's.
	script := "#!/bin/sh\ncase \"$*\" in *h264_nvenc*) ;; *) printf 'software\\n' >> " + shellQuote(invocations) +
		"; exec " + shellQuote(ffmpeg) + " -re \"$@\";; esac\nprintf 'hardware\\n' >> " + shellQuote(invocations) +
		"\ndrop=0; first=1\nfor arg do\n  if [ $first = 1 ]; then set --; first=0; fi\n" +
		"  if [ $drop -gt 0 ]; then drop=$((drop-1)); continue; fi\n" +
		"  case \"$arg\" in -gpu|-hwaccel|-hwaccel_device) drop=1; continue;; h264_nvenc) arg=libx264;; 3.0) arg=4.0;; esac\n" +
		"  set -- \"$@\" \"$arg\"\ndone\nexec " + shellQuote(ffmpeg) + " -re \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video:    transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionOmit},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedDurationMS: 8000,
		ExpectedWidth: 320, ExpectedHeight: 180, OutputLevel: "3.0", LevelCeiling: "3.0"})
	repository := &progressiveRepository{
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{ID: "level-fallback", Intent: "transcode", StreamPlanJSON: string(plan),
				Executor: "nvidia", ExecutorDevice: "0"},
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(sourceBytes)),
			Locations:    []storage.PlaybackLocation{{SourceRoot: source, RelativePath: "fixture.mp4"}},
		}}, published: make(chan []storage.CreatePlaybackResourceParams, 20),
		done: make(chan []storage.CreatePlaybackResourceParams, 1),
	}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: wrapper, FFprobePath: ffprobe,
		RuntimeRoot: t.TempDir(), PersistentRoot: t.TempDir(), Timeout: time.Minute, Concurrency: 1,
		Startup: NewStartupTracker(), GraphBuild: cpuScaleBuild})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Start(context.Background(), "level-fallback"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repository.done:
	case <-time.After(45 * time.Second):
		log, _ := os.ReadFile(invocations)
		t.Fatalf("the session never completed after the hardware level failure; encodes: %q", log)
	}
	log, err := os.ReadFile(invocations)
	if err != nil || string(log) != "hardware\nsoftware\n" {
		t.Fatalf("encodes = %q, want one hardware attempt then one software encode (%v)", log, err)
	}
	if !strings.Contains(string(log), "software") {
		t.Fatal("no software encode ran")
	}
}

// A copied H.264 video with AC3 5.1 the client cannot play: the AAC
// conversion is sized to what the video leaves of the 400 kbit/s cap, and the
// delivered total (measured from a real package) stays within it.
func TestAudioOnlyConversionStaysWithinTheBudget(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	input := filepath.Join(t.TempDir(), "source.mp4")
	command := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12",
		"-f", "lavfi", "-i", "anoisesrc=sample_rate=48000:color=white", "-t", "8", "-c:v", "libx264",
		"-preset", "ultrafast", "-b:v", "150k", "-maxrate", "150k", "-bufsize", "300k", "-g", "24",
		"-pix_fmt", "yuv420p", "-c:a", "ac3", "-ac", "6", "-b:a", "192k", input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("encode source: %v %s", err, output)
	}
	probe, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "format=bit_rate", "-of",
		"default=nw=1:nk=1", input).Output()
	if err != nil {
		t.Fatal(err)
	}
	var containerBitrate int64
	if _, err := fmt.Sscan(strings.TrimSpace(string(probe)), &containerBitrate); err != nil || containerBitrate <= 0 {
		t.Fatalf("source bitrate %q: %v", probe, err)
	}
	const budget = 400_000
	plan, ok := transcode.Resolve(transcode.Source{Container: "mp4", VideoCodec: "h264", AudioCodec: "ac3",
		Width: 320, Height: 180, Bitrate: containerBitrate, AudioBitrate: 192_000}, transcode.Client{
		Containers: []string{"mp4", "hls", "fmp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
		MaxBitrate: budget, AllowRemux: true, AllowTranscode: true})
	if !ok || plan.Video.Action != transcode.ActionCopy || plan.Audio.Action != transcode.ActionTranscode ||
		plan.BitrateBudget != budget || plan.ExpectedAudioBitrate <= 0 {
		t.Fatalf("plan video %s audio %s budget %d aac %d (ok=%t)", plan.Video.Action, plan.Audio.Action,
			plan.BitrateBudget, plan.ExpectedAudioBitrate, ok)
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	session := storage.PlaybackSession{ID: "audio-only", Intent: "transcode", StreamPlanJSON: string(encoded)}
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpeg, FFprobePath: ffprobe}}
	root := t.TempDir()
	if err := service.invokeFFmpegExecutor(context.Background(), input, root, session, "software", decodeOnDevice); err != nil {
		t.Fatalf("package: %v", err)
	}
	bytes, seconds, err := measureHLSMedia(root)
	if err != nil || seconds <= 0 {
		t.Fatalf("measure: %v", err)
	}
	if measured := float64(bytes*8) / seconds; measured > budget*1.25 {
		t.Fatalf("the audio-only package delivers %.0f bit/s over a %d bit/s cap (aac %d)", measured, budget,
			plan.ExpectedAudioBitrate)
	}
	if err := service.validateDeliveredMedia(context.Background(), root, session, 0); err != nil {
		t.Fatalf("the audio-only package failed its budget: %v", err)
	}
	// The package check measures audio-only packages too.
	tight := plan
	tight.BitrateBudget = 100_000
	encoded, _ = json.Marshal(tight)
	if err := service.validateDeliveredMedia(context.Background(), root, storage.PlaybackSession{
		ID: "audio-only", StreamPlanJSON: string(encoded)}, 0); err == nil {
		t.Fatal("an audio-only package four times its budget passed")
	}
}

// overshootRepository is a delivery repository with the direct-play memory.
type overshootRepository struct {
	*deliveryRepositoryStub
	memory *directPlayCatalog
}

func (repository overshootRepository) ActiveDirectPlayFailures(ctx context.Context, device string,
	now time.Time) ([]storage.DirectPlayFailureKey, error) {
	return repository.memory.ActiveDirectPlayFailures(ctx, device, now)
}

func (repository overshootRepository) RecordDirectPlayFailure(ctx context.Context, owner, device string,
	key storage.DirectPlayFailureKey, reason string, now time.Time) error {
	return repository.memory.RecordDirectPlayFailure(ctx, owner, device, key, reason, now)
}

// A hardware package found over its budget only once published keeps playing
// (no error), is never cached, and, confirmed over two 20 s windows, the
// encoder is remembered for the envelope so the next plan of it encodes in
// software.
func TestPublishedOvershootServesUncachedAndNextPlanUsesSoftware(t *testing.T) {
	vp9 := hevc8K("r")
	vp9.VideoCodec, vp9.Width, vp9.Height = "vp9", 3840, 2160
	vp9.AudioBitrate = 192_000
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{vp9}}
	planner := New(catalog, nvidiaAccelerator{})
	planner.SetDelivery(startedDelivery{})
	request := Request{ClientXRMode: "theater", Capabilities: webCapabilities(3840, 2160, "h264")}
	first, err := planner.Resolve(context.Background(), "scene", request)
	if err != nil || first.Executor.Preferred != "nvidia" || first.Streams.EncodeEnvelope == "" {
		t.Fatalf("first plan %s shape %q err=%v", first.Executor.Preferred, first.Streams.EncodeEnvelope, err)
	}

	root, ffprobe := realHLSPackageFor(t, "3.0", 44)
	persistent := t.TempDir()
	delivery := &DeliveryService{repository: overshootRepository{&deliveryRepositoryStub{}, catalog},
		config: DeliveryConfig{FFprobePath: ffprobe, PersistentRoot: persistent}}
	session := conversionSession(t, transcode.Plan{BitrateBudget: 1_500_000, EncodeEnvelope: first.Streams.EncodeEnvelope})
	session.Executor, session.ExecutorDevice = "nvidia", "0"
	defer forgetStage(root)

	noteStageExecutor(root, "nvidia")
	if err := delivery.validateDeliveredMedia(context.Background(), root, session, 0); err == nil {
		t.Fatal("an unpublished package over its budget passed (it must fall back)")
	}
	markStagePublished(root)
	if err := delivery.validateDeliveredMedia(context.Background(), root, session, 0); err != nil {
		t.Fatalf("a published package over its budget failed the viewer: %v", err)
	}
	if err := delivery.validateDeliveredMedia(context.Background(), root, session, 0); err != nil ||
		len(catalog.recordedAt) != 1 {
		t.Fatalf("the overshoot was remembered %d times (err=%v), want once", len(catalog.recordedAt), err)
	}
	if err := delivery.cacheCompletedPackage(context.Background(), "0123456789abcdef", root, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(persistent, "playback-packages")); !os.IsNotExist(err) {
		t.Fatalf("an overshooting package was cached: %v", err)
	}

	next, err := planner.Resolve(context.Background(), "scene", request)
	if err != nil || next.Executor.Preferred != "software" ||
		!slices.Contains(next.ReasonCodes, ReasonExecutorOvershoot) {
		t.Fatalf("the next plan for the shape kept the encoder: %s %v err=%v", next.Executor.Preferred,
			next.ReasonCodes, err)
	}
	other := hevc8K("other")
	other.VideoCodec, other.Width, other.Height, other.VideoProfile = "vp9", 1920, 1080, "Profile 2"
	catalog.renditions = []storage.Rendition{other}
	if plan, err := planner.Resolve(context.Background(), "scene", request); err != nil ||
		plan.Executor.Preferred != "nvidia" {
		t.Fatalf("another source shape lost the encoder: %s err=%v", plan.Executor.Preferred, err)
	}
}

// A software fallback's overshoot never blames the planned hardware encoder.
func TestSoftwareFallbackOvershootIsNotRememberedForTheHardware(t *testing.T) {
	root, ffprobe := realHLSPackage(t, "3.0")
	catalog := &directPlayCatalog{}
	delivery := &DeliveryService{repository: overshootRepository{&deliveryRepositoryStub{}, catalog},
		config: DeliveryConfig{FFprobePath: ffprobe}}
	session := conversionSession(t, transcode.Plan{BitrateBudget: 1_500_000, EncodeEnvelope: "h264;fps60|tm0|b4;4k"})
	session.Executor, session.ExecutorDevice = "nvidia", "0"
	defer forgetStage(root)
	noteStageExecutor(root, "software")
	markStagePublished(root)
	if err := delivery.validateDeliveredMedia(context.Background(), root, session, 0); err != nil ||
		!takeStageUncacheable(root) || len(catalog.recordedAt) != 0 {
		t.Fatalf("software overshoot: err=%v remembered=%d", err, len(catalog.recordedAt))
	}
}

// Two viewers share one hardware encode. Viewer A's own publication fails
// before anything started (its destination is unusable); that drops A only:
// B gets the hardware package, and nothing is re-encoded in software.
func TestOneViewersPublishErrorDoesNotAbortTheSharedEncode(t *testing.T) {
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
	command := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12", "-t", "8",
		"-c:v", "libx264", "-g", "24", "-pix_fmt", "yuv420p", input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	sourceBytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	invocations := filepath.Join(t.TempDir(), "invocations")
	wrapper := filepath.Join(t.TempDir(), "ffmpeg-hardware")
	script := "#!/bin/sh\ncase \"$*\" in *h264_nvenc*) ;; *) printf 'software\\n' >> " + shellQuote(invocations) +
		"; exec " + shellQuote(ffmpeg) + " -re \"$@\";; esac\nprintf 'hardware\\n' >> " + shellQuote(invocations) +
		"\ndrop=0; first=1\nfor arg do\n  if [ $first = 1 ]; then set --; first=0; fi\n" +
		"  if [ $drop -gt 0 ]; then drop=$((drop-1)); continue; fi\n" +
		"  case \"$arg\" in -gpu|-hwaccel|-hwaccel_device) drop=1; continue;; h264_nvenc) arg=libx264;; esac\n" +
		"  set -- \"$@\" \"$arg\"\ndone\nexec " + shellQuote(ffmpeg) + " -re \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video:    transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionOmit},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedDurationMS: 8000,
		ExpectedWidth: 320, ExpectedHeight: 180})
	repository := &progressiveRepository{
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{Intent: "transcode", StreamPlanJSON: string(plan),
				Executor: "nvidia", ExecutorDevice: "0"},
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(sourceBytes)),
			Locations:    []storage.PlaybackLocation{{SourceRoot: source, RelativePath: "fixture.mp4"}},
		}}, published: make(chan []storage.CreatePlaybackResourceParams, 40),
		done: make(chan []storage.CreatePlaybackResourceParams, 2),
	}
	persistent := t.TempDir()
	// Viewer A's destination is a file, so its first publication fails.
	if err := os.MkdirAll(filepath.Join(persistent, "playback"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(persistent, "playback", "viewer-a"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: wrapper, FFprobePath: ffprobe,
		RuntimeRoot: t.TempDir(), PersistentRoot: persistent, Timeout: time.Minute, Concurrency: 1,
		Startup: NewStartupTracker(), GraphBuild: cpuScaleBuild})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	for _, viewer := range []string{"viewer-a", "viewer-b"} {
		if err := service.Start(context.Background(), viewer); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-repository.done:
	case <-time.After(45 * time.Second):
		log, _ := os.ReadFile(invocations)
		t.Fatalf("viewer B never completed; encodes: %q", log)
	}
	log, err := os.ReadFile(invocations)
	if err != nil || string(log) != "hardware\n" {
		t.Fatalf("encodes = %q, want the one shared hardware encode (%v)", log, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(persistent, "playback", "viewer-b")); len(entries) == 0 {
		t.Fatal("viewer B has no published package")
	}
}

// Segments given as byte ranges of one file count only their ranges; a
// malformed range fails closed.
func TestMeasureHLSMediaCountsByteRanges(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "media.m4s"), make([]byte, 1_000_000), 0o600); err != nil {
		t.Fatal(err)
	}
	playlist := "#EXTM3U\n#EXT-X-MAP:URI=\"media.m4s\",BYTERANGE=\"1000@0\"\n" +
		"#EXTINF:2.0,\n#EXT-X-BYTERANGE:250000@1000\nmedia.m4s\n" +
		"#EXTINF:2.0,\n#EXT-X-BYTERANGE:250000\nmedia.m4s\n#EXT-X-ENDLIST\n"
	if err := os.WriteFile(filepath.Join(root, "media.m3u8"), []byte(playlist), 0o600); err != nil {
		t.Fatal(err)
	}
	bytes, seconds, err := measureHLSMedia(root)
	if err != nil || bytes != 500_000 || seconds != 4 {
		t.Fatalf("measured %d bytes over %.1f s (%v), want the two 250000-byte ranges over 4 s", bytes, seconds, err)
	}
	for _, test := range []struct{ name, first, second string }{
		{"not a number", "250000@1000", "lots"},
		{"garbage offset", "10@garbage", "250000"},
		{"negative offset", "10@-1", "250000"},
		{"offset past the file", "10@9999999", "250000"},
		{"two offsets", "10@1@2", "250000"},
		{"implicit offset with no range before it", "250000", "250000"},
		{"implicit offset running past the file", "250000@900000", "250000"},
	} {
		broken := strings.Replace(strings.Replace(playlist, "#EXT-X-BYTERANGE:250000@1000\n",
			"#EXT-X-BYTERANGE:"+test.first+"\n", 1), "#EXT-X-BYTERANGE:250000\nmedia.m4s\n#EXT-X-ENDLIST",
			"#EXT-X-BYTERANGE:"+test.second+"\nmedia.m4s\n#EXT-X-ENDLIST", 1)
		if err := os.WriteFile(filepath.Join(root, "media.m3u8"), []byte(broken), 0o600); err != nil {
			t.Fatal(err)
		}
		if bytes, _, err := measureHLSMedia(root); err == nil {
			t.Errorf("%s: measured %d bytes from %q", test.name, bytes, broken)
		}
	}
}

// An implicit byte-range offset continues only the immediately previous
// media segment, and only within the same file (RFC 8216 4.3.2.2).
func TestHLSByteRangeContinuesOnlyThePreviousSegmentOfTheSameFile(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"a.m4s", "b.m4s"} {
		if err := os.WriteFile(filepath.Join(root, name), make([]byte, 1000), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	measure := func(playlist string) error {
		if err := os.WriteFile(filepath.Join(root, "media.m3u8"), []byte("#EXTM3U\n"+playlist), 0o600); err != nil {
			t.Fatal(err)
		}
		_, _, err := measureHLSMedia(root)
		return err
	}
	if err := measure("#EXTINF:1,\n#EXT-X-BYTERANGE:100@0\na.m4s\n#EXTINF:1,\n#EXT-X-BYTERANGE:100\na.m4s\n"); err != nil {
		t.Fatalf("a range continuing its file's previous segment failed: %v", err)
	}
	if err := measure("#EXTINF:1,\n#EXT-X-BYTERANGE:100@0\na.m4s\n#EXTINF:1,\n#EXT-X-BYTERANGE:100@0\nb.m4s\n" +
		"#EXTINF:1,\n#EXT-X-BYTERANGE:100\na.m4s\n"); err == nil {
		t.Fatal("an implicit offset after another file's segment was accepted")
	}
	if err := measure("#EXTINF:1,\n#EXT-X-BYTERANGE:100@0\na.m4s\n#EXTINF:1,\na.m4s\n#EXTINF:1,\n" +
		"#EXT-X-BYTERANGE:100\na.m4s\n"); err == nil {
		t.Fatal("an implicit offset after a whole-file segment was accepted")
	}
}

func TestDeliveredHEVCLevelIsReadOnItsOwnScale(t *testing.T) {
	plan := transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "hevc"},
		OutputLevel: "5.1", LevelCeiling: "5.1"}
	if err := deliveredLevelWithin(plan, 153); err != nil {
		t.Fatalf("level 5.1 (153) failed a 5.1 ceiling: %v", err)
	}
	if err := deliveredLevelWithin(plan, 156); err == nil || !strings.Contains(err.Error(), "HEVC") {
		t.Fatalf("level 5.2 passed, or the error does not name HEVC: %v", err)
	}
	if !playbackCodecMatches("hevc", "hevc") || !playbackCodecMatches("hvc1", "HEVC") || playbackCodecMatches("h264", "hevc") {
		t.Fatal("HEVC codec matching")
	}
}
