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
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// encodeFixture is a real source file, an invocation log and the tools.
type encodeFixture struct {
	ffmpeg, ffprobe, source, invocations string
	sourceSHA                            string
}

func newEncodeFixture(t *testing.T, seconds int) encodeFixture {
	t.Helper()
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
	command := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12", "-t",
		fmt.Sprint(seconds), "-c:v", "libx264", "-preset", "ultrafast", "-g", "24", "-pix_fmt", "yuv420p", input)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	sourceBytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	return encodeFixture{ffmpeg: ffmpeg, ffprobe: ffprobe, source: source,
		invocations: filepath.Join(t.TempDir(), "invocations"), sourceSHA: fmt.Sprintf("%x", sha256.Sum256(sourceBytes))}
}

// hardwareWrapper is an ffmpeg whose "hardware" (h264_nvenc) encode runs
// hardware, a shell snippet; anything else is the real ffmpeg (software).
// Both log their invocation.
func (fixture encodeFixture) hardwareWrapper(t *testing.T, hardware string) string {
	t.Helper()
	wrapper := filepath.Join(t.TempDir(), "ffmpeg-hardware")
	script := "#!/bin/sh\ncase \"$*\" in *h264_nvenc*) ;; *) printf 'software\\n' >> " + shellQuote(fixture.invocations) +
		"; exec " + shellQuote(fixture.ffmpeg) + " -re \"$@\";; esac\nprintf 'hardware\\n' >> " +
		shellQuote(fixture.invocations) + "\n" + hardware
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

// cpuScaleBuild is an FFmpeg build with every encoder but no GPU scaler, so
// a hardware transcode keeps the CPU scale graph (hwgraph) that these tests'
// stand-in encoder (the real libx264 under h264_nvenc's name) can run.
func cpuScaleBuild() hwgraph.Build {
	return hwgraph.NewBuild([]string{"scale", "fps", "hwupload", "hwdownload"}, []string{"libx264", "h264_nvenc",
		"h264_vaapi", "h264_qsv", "h264_videotoolbox", "h264_amf", "h264_v4l2m2m"}, nil)
}

// libx264Hardware runs the real encoder for h264_nvenc, with extra arguments
// (rate control) in place of the plan's.
func (fixture encodeFixture) libx264Hardware(extra string) string {
	return "drop=0; first=1\nfor arg do\n  if [ $first = 1 ]; then set --; first=0; fi\n" +
		"  if [ $drop -gt 0 ]; then drop=$((drop-1)); continue; fi\n" +
		"  case \"$arg\" in -gpu|-hwaccel|-hwaccel_device|-b:v|-maxrate|-bufsize) drop=1; continue;; " +
		"h264_nvenc) arg=libx264;; media.m3u8) set -- \"$@\" " + extra + ";; esac\n" +
		"  set -- \"$@\" \"$arg\"\ndone\nexec " + shellQuote(fixture.ffmpeg) + " -re \"$@\"\n"
}

func (fixture encodeFixture) log(t *testing.T) string {
	t.Helper()
	log, _ := os.ReadFile(fixture.invocations)
	return string(log)
}

// memoryRepository is a progressive delivery repository with the encoder
// memory.
type memoryRepository struct {
	*progressiveRepository
	memory *directPlayCatalog
}

func (repository memoryRepository) ActiveDirectPlayFailures(ctx context.Context, device string,
	now time.Time) ([]storage.DirectPlayFailureKey, error) {
	return repository.memory.ActiveDirectPlayFailures(ctx, device, now)
}

func (repository memoryRepository) RecordDirectPlayFailure(ctx context.Context, owner, device string,
	key storage.DirectPlayFailureKey, reason string, now time.Time) error {
	return repository.memory.RecordDirectPlayFailure(ctx, owner, device, key, reason, now)
}

const testEnvelope = "h264;fps24|tm0|b1;1080p"

func (fixture encodeFixture) delivery(t *testing.T, plan transcode.Plan, ffmpeg, ffprobe string,
	viewers int) (*DeliveryService, *progressiveRepository, *directPlayCatalog, string) {
	t.Helper()
	plan.Intent = transcode.IntentTranscode
	plan.Video = transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"}
	plan.Audio = transcode.Stream{Action: transcode.ActionOmit}
	plan.Subtitle = transcode.Stream{Action: transcode.ActionOmit}
	plan.ExpectedWidth, plan.ExpectedHeight = 320, 180
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	repository := &progressiveRepository{
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{Intent: "transcode", StreamPlanJSON: string(encoded),
				Executor: "nvidia", ExecutorDevice: "0"},
			SourceSHA256: fixture.sourceSHA,
			Locations:    []storage.PlaybackLocation{{SourceRoot: fixture.source, RelativePath: "fixture.mp4"}},
		}}, published: make(chan []storage.CreatePlaybackResourceParams, 100),
		done: make(chan []storage.CreatePlaybackResourceParams, viewers),
	}
	memory := &directPlayCatalog{}
	persistent := t.TempDir()
	service, err := NewDeliveryService(memoryRepository{repository, memory}, DeliveryConfig{FFmpegPath: ffmpeg,
		FFprobePath: ffprobe, RuntimeRoot: t.TempDir(), PersistentRoot: persistent, Timeout: 2 * time.Minute,
		Concurrency: 2, Startup: NewStartupTracker(), GraphBuild: cpuScaleBuild})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	return service, repository, memory, persistent
}

func remembered(memory *directPlayCatalog) []storage.DirectPlayFailureKey {
	keys, _ := memory.ActiveDirectPlayFailures(context.Background(), executorDeviceKey("nvidia", "0"), time.Now())
	return keys
}

// A viewer leaves while the first fragment of the shared hardware encode is
// being checked for it: that is its departure, not an encode failure, so the
// other viewer gets the same hardware encode and nothing runs in software.
func TestAViewerLeavingDuringTheOutputCheckKeepsTheSharedEncode(t *testing.T) {
	fixture := newEncodeFixture(t, 8)
	// The output check runs for whichever viewer receives the encode first
	// (later ones join a validated playlist); the probe names it and sleeps.
	marker := filepath.Join(t.TempDir(), "probing")
	slowProbe := filepath.Join(t.TempDir(), "ffprobe")
	script := "#!/bin/sh\ncase \"$*\" in */playback/viewer-*/.snapshot-*) arguments=\"$*\"; " +
		"viewer=${arguments#*/playback/}; viewer=${viewer%%/.snapshot-*}; [ -e " + shellQuote(marker) +
		" ] || printf '%s' \"$viewer\" > " + shellQuote(marker) + "; sleep 3;; esac\nexec " +
		shellQuote(fixture.ffprobe) + " \"$@\"\n"
	if err := os.WriteFile(slowProbe, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	service, repository, _, _ := fixture.delivery(t, transcode.Plan{ExpectedDurationMS: 8000},
		fixture.hardwareWrapper(t, fixture.libx264Hardware("")), slowProbe, 2)
	for _, viewer := range []string{"viewer-a", "viewer-b"} {
		if err := service.Start(context.Background(), viewer); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(30 * time.Second)
	var probed []byte
	for {
		if body, err := os.ReadFile(marker); err == nil && len(body) > 0 {
			probed = body
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no viewer's output check ran; encodes %q", fixture.log(t))
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The viewer being checked leaves mid-check.
	service.Cancel(string(probed))
	select {
	case <-repository.done:
	case <-time.After(60 * time.Second):
		t.Fatalf("the other viewer never completed; encodes %q", fixture.log(t))
	}
	if log := fixture.log(t); log != "hardware\n" {
		t.Fatalf("encodes = %q, want only the shared hardware encode", log)
	}
}

// A hardware encode whose playlist is malformed (a bad EXTINF) is the
// encode's failure: exactly one software retry, which the viewer gets.
func TestMalformedHardwarePlaylistRetriesInSoftwareOnce(t *testing.T) {
	fixture := newEncodeFixture(t, 6)
	malformed := "printf 'x' > init.mp4\nprintf 'x' > segment-000000.m4s\n" +
		"printf '#EXTM3U\\n#EXT-X-VERSION:7\\n#EXT-X-MAP:URI=\"init.mp4\"\\n#EXTINF:bogus,\\nsegment-000000.m4s\\n' > media.m3u8\n" +
		"exec sleep 60\n"
	service, repository, _, _ := fixture.delivery(t, transcode.Plan{ExpectedDurationMS: 6000},
		fixture.hardwareWrapper(t, malformed), fixture.ffprobe, 1)
	if err := service.Start(context.Background(), "viewer"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repository.done:
	case <-time.After(60 * time.Second):
		t.Fatalf("the viewer never completed; encodes %q", fixture.log(t))
	}
	if log := fixture.log(t); log != "hardware\nsoftware\n" {
		t.Fatalf("encodes = %q, want one hardware attempt and one software retry", log)
	}
}

// First fragments at twice the budget fail over to software before anything
// is published, and the encoder is remembered for the envelope.
func TestEarlyOvershootFallsBackAndIsRemembered(t *testing.T) {
	fixture := newEncodeFixture(t, 6)
	service, repository, memory, _ := fixture.delivery(t, transcode.Plan{ExpectedDurationMS: 6000,
		ExpectedBitrate: 300_000, BitrateBudget: 300_000, EncodeEnvelope: testEnvelope},
		fixture.hardwareWrapper(t, fixture.libx264Hardware("-qp 0")), fixture.ffprobe, 1)
	if err := service.Start(context.Background(), "viewer"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repository.done:
	case <-time.After(60 * time.Second):
		t.Fatalf("the viewer never completed; encodes %q", fixture.log(t))
	}
	if log := fixture.log(t); log != "hardware\nsoftware\n" {
		t.Fatalf("encodes = %q, want the lossless hardware attempt then software", log)
	}
	want, _ := parseEncodeEnvelope(testEnvelope)
	if keys := remembered(memory); !slices.Equal(keys, []storage.DirectPlayFailureKey{want}) ||
		memory.failures[executorDeviceKey("nvidia", "0")][want] != ReasonExecutorOvershoot {
		t.Fatalf("the early overshoot was not remembered: %#v", memory.failures)
	}
}

// A hardware encode that runs at about 1.4 times its budget passes the early
// check and is published; its bitrate is checked per 20 s window while it
// plays, so once two windows confirm it, it is remembered even though the
// viewer leaves before the end.
func TestSustainedOvershootIsRememberedBeforeTheEncodeEnds(t *testing.T) {
	if testing.Short() {
		t.Skip("encodes 45 s in real time")
	}
	fixture := newEncodeFixture(t, 80)
	service, _, memory, persistent := fixture.delivery(t, transcode.Plan{ExpectedDurationMS: 80_000,
		BitrateBudget: 1_500_000, EncodeEnvelope: testEnvelope},
		fixture.hardwareWrapper(t, fixture.libx264Hardware(
			"-b:v 2000k -maxrate 2000k -bufsize 4000k -x264-params nal-hrd=cbr")), fixture.ffprobe, 1)
	if err := service.Start(context.Background(), "viewer"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(60 * time.Second)
	for len(remembered(memory)) == 0 && time.Now().Before(deadline) {
		time.Sleep(250 * time.Millisecond)
	}
	service.Cancel("viewer")
	if len(remembered(memory)) != 1 {
		t.Fatalf("a sustained overshoot was not remembered while delivered; encodes %q", fixture.log(t))
	}
	if entries, _ := os.ReadDir(filepath.Join(persistent, "playback-packages")); len(entries) != 0 {
		t.Fatal("an overshooting package was cached")
	}
}

func envelopeCatalog(rendition storage.Rendition) (*Service, *directPlayCatalog) {
	catalog := &directPlayCatalog{presentation: storage.Presentation{ID: "presentation", Kind: "flat",
		Projection: "rectilinear", StereoLayout: "mono"}, renditions: []storage.Rendition{rendition}}
	service := New(catalog, nvidiaAccelerator{})
	service.SetDelivery(startedDelivery{})
	return service, catalog
}

func vp94K() storage.Rendition {
	rendition := hevc8K("r")
	rendition.VideoCodec, rendition.Width, rendition.Height, rendition.FrameRate = "vp9", 3840, 2160, "30/1"
	rendition.VideoProfile, rendition.VideoLevel, rendition.BitDepth, rendition.Bitrate = "Profile 0", "51", 8, 40_000_000
	rendition.AudioBitrate = 192_000
	return rendition
}

// The overshoot is remembered for the conversion envelope (budget band
// included): a tight budget's overshoot never benches a normal-budget
// conversion of the same source.
func TestTightBudgetOvershootDoesNotBenchANormalConversion(t *testing.T) {
	service, catalog := envelopeCatalog(vp94K())
	service.SetTranscodeProven(func(executor, selector string) bool { return executor == "nvidia" && selector == "0" })
	request := func(maxBitrate int64) Request {
		capabilities := autoPolicy(webCapabilities(3840, 2160, "h264"))
		capabilities.MaxBitrate = maxBitrate
		return Request{ClientXRMode: "theater", Capabilities: capabilities}
	}
	tight, err := service.Resolve(context.Background(), "scene", request(3_000_000))
	if err != nil || tight.Executor.Preferred != "nvidia" || tight.Streams.EncodeEnvelope == "" {
		t.Fatalf("tight plan %s envelope %q err=%v", tight.Executor.Preferred, tight.Streams.EncodeEnvelope, err)
	}
	normal, err := service.Resolve(context.Background(), "scene", request(200_000_000))
	if err != nil || normal.Streams.EncodeEnvelope == tight.Streams.EncodeEnvelope {
		t.Fatalf("the budgets share an envelope %q err=%v", normal.Streams.EncodeEnvelope, err)
	}
	delivery := &DeliveryService{repository: overshootRepository{&deliveryRepositoryStub{}, catalog}}
	delivery.rememberOvershoot(context.Background(), storage.PlaybackSession{Executor: "nvidia",
		ExecutorDevice: "0"}, tight.Streams, "nvidia")
	if again, err := service.Resolve(context.Background(), "scene", request(3_000_000)); err != nil ||
		again.Executor.Preferred != "software" || again.Streams.ExpectedHeight != 1080 {
		t.Fatalf("the tight envelope: %s %dp err=%v, want software 1080p", again.Executor.Preferred, again.Streams.ExpectedHeight, err)
	}
	if again, err := service.Resolve(context.Background(), "scene", request(200_000_000)); err != nil ||
		again.Executor.Preferred != "nvidia" {
		t.Fatalf("a normal-budget conversion was benched: %s err=%v", again.Executor.Preferred, err)
	}
}

// An uninspected source has no envelope, so its overshoot is never
// remembered (it would otherwise match every uninspected file).
func TestUninspectedSourceOvershootIsNeverRemembered(t *testing.T) {
	uninspected := vp94K()
	uninspected.VideoProfile, uninspected.VideoLevel = "", ""
	service, catalog := envelopeCatalog(uninspected)
	capabilities := webCapabilities(3840, 2160, "h264")
	capabilities.MaxBitrate = 3_000_000
	plan, err := service.Resolve(context.Background(), "scene", Request{ClientXRMode: "theater",
		Capabilities: capabilities})
	if err != nil || plan.Executor.Preferred != "nvidia" || plan.Streams.EncodeEnvelope != "" {
		t.Fatalf("uninspected plan %s envelope %q err=%v", plan.Executor.Preferred, plan.Streams.EncodeEnvelope, err)
	}
	delivery := &DeliveryService{repository: overshootRepository{&deliveryRepositoryStub{}, catalog}}
	delivery.rememberOvershoot(context.Background(), storage.PlaybackSession{Executor: "nvidia",
		ExecutorDevice: "0"}, plan.Streams, "nvidia")
	if len(catalog.recordedAt) != 0 {
		t.Fatalf("an uninspected source's overshoot was remembered: %#v", catalog.failures)
	}
}
