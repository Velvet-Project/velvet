package generatedassets

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// twoDevicePlanner senses two fake GPUs of different vendors on one host:
// an NVIDIA card and an Intel iGPU (VAAPI), with an FFmpeg build of digest.
type twoDevicePlanner struct {
	staticPlanner
	devices     []Capability
	build       hwgraph.Build
	digest      string
	quarantined map[string]bool
}

func (planner *twoDevicePlanner) SensedDevices(context.Context) ([]Capability, error) {
	return planner.devices, nil
}

func (planner *twoDevicePlanner) SensedPlaybackEncoders(context.Context) ([]Capability, error) {
	return planner.devices, nil
}

func (planner *twoDevicePlanner) GraphBuild() (hwgraph.Build, string) {
	return planner.build, planner.digest
}

func (planner *twoDevicePlanner) ExecutionQuarantined(key string) bool {
	return planner.quarantined[key]
}

var (
	fakeNVIDIA = Capability{Backend: "nvidia", DeviceID: "nvidia-card", RuntimeSelector: "0"}
	fakeIntel  = Capability{Backend: "vaapi", DeviceID: "vaapi-igpu", RuntimeSelector: "/dev/dri/renderD128"}
)

func newTwoDeviceService(t *testing.T, config Config) (*Service, *twoDevicePlanner) {
	t.Helper()
	planner := &twoDevicePlanner{devices: []Capability{fakeIntel, fakeNVIDIA}, digest: "build-a"}
	config.PersistentRoot = t.TempDir()
	config.FFmpegPath = "ffmpeg"
	service := NewWithPlanner(&generatedAssetRepositoryStub{}, config, planner)
	service.clip = ffmpegGenerator{path: "ffmpeg"}
	return service, planner
}

// planDevice is the backend and device a plan's first executor decodes on.
func planDevice(plan ExecutionPlan) string {
	generator, ok := plan.Executors[0].Generator.(ffmpegGenerator)
	if !ok || generator.hwaccel == "" {
		return "software"
	}
	return plan.Executors[0].Name + " " + generator.device
}

// fakeProber records graph runs separately for HEVC, so H.264 tests can keep their existing counts.
type fakeProber struct {
	mu   sync.Mutex
	runs map[string]int
	fail map[string]bool
}

func (fake *fakeProber) install(t *testing.T, service *Service) *graphProber {
	t.Helper()
	prober := newGraphProber("ffmpeg", "ffprobe", t.TempDir())
	prober.sourceDir = t.TempDir() // the one-frame clip is "made"
	prober.hevcSource = func(_ context.Context, class hwgraph.HEVCClass, _ bool) (graphWorkload, error) {
		width, height := class.Frame()
		return graphWorkload{transcodeBoxW: width, transcodeBoxH: height, probe: true}, nil
	}
	prober.validate = func(context.Context, ffmpegGenerator, hwgraph.Operation, graphWorkload, string) error {
		return nil // and the fake run's output is taken as written
	}
	prober.reference = func(context.Context, ffmpegGenerator, graphWorkload) ([]byte, error) {
		return []byte("software frame"), nil // and so is a pHash probe's reference
	}
	prober.run = func(_ context.Context, generator ffmpegGenerator, operation hwgraph.Operation, _ graphWorkload,
		_ string) error {
		key := string(hwgraph.ForHWAccel(generator.hwaccel)) + "/" + string(operation)
		if generator.outputCodec == transcode.CodecHEVC {
			key += "/" + transcode.CodecHEVC
		}
		if generator.hdr {
			key += "/hdr"
		}
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if fake.runs == nil {
			fake.runs = make(map[string]int)
		}
		fake.runs[key]++
		if fake.fail[key] {
			return errors.New("scale_cuda: no device")
		}
		return nil
	}
	service.graphs = prober
	// Cleanups run last-in first-out: background probes stop before the
	// temporary directories they write into are removed.
	t.Cleanup(func() { _ = prober.close() })
	return prober
}

func (fake *fakeProber) count(key string) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.runs[key]
}

// A graph whose probe fails is disabled only for that operation
// on that device. The NVIDIA card's sprite graph fails: sprites go to the
// Intel iGPU, while previews stay on the NVIDIA card and the Intel sprite
// graph is untouched. Results are cached per device and FFmpeg build: a
// second plan probes nothing, a new build probes again, and a failure is
// retried after graphProbeRetryAfter.
func TestFailedGraphProbeDisablesOnlyThatGraphOnThatDevice(t *testing.T) {
	captureWarnings(t)
	service, planner := newTwoDeviceService(t, Config{})
	fake := &fakeProber{fail: map[string]bool{"nvidia/sprite_tile": true}}
	prober := fake.install(t, service)
	now := time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)
	prober.now = func() time.Time { return now }

	ctx := context.Background()
	if got := planDevice(service.hardwareDecodePlan(ctx, string(storage.SeekAssetSprite))); got != "vaapi /dev/dri/renderD128" {
		t.Fatalf("sprite plan = %s; want the Intel iGPU after the NVIDIA sprite probe failed", got)
	}
	if got := planDevice(service.hardwareDecodePlan(ctx, string(storage.SeekAssetPreview))); got != "nvidia 0" {
		t.Fatalf("preview plan = %s; want NVIDIA, whose preview graph passed", got)
	}
	for range 3 {
		service.hardwareDecodePlan(ctx, string(storage.SeekAssetSprite))
	}
	if fake.count("nvidia/sprite_tile") != 1 || fake.count("vaapi/sprite_tile") != 1 || fake.count("nvidia/preview_segments") != 1 {
		t.Fatalf("probes were not cached per device and build: %v", fake.runs)
	}
	if result, known := service.graphProbeResult(fakeNVIDIA, hwgraph.SpriteTile); !known || result.Passed ||
		result.Reason != "probe_failed" {
		t.Fatalf("NVIDIA sprite probe = %+v (known %t)", result, known)
	}

	now = now.Add(graphProbeRetryAfter + time.Minute)
	fake.mu.Lock()
	delete(fake.fail, "nvidia/sprite_tile")
	fake.mu.Unlock()
	if got := planDevice(service.hardwareDecodePlan(ctx, string(storage.SeekAssetSprite))); got != "nvidia 0" ||
		fake.count("nvidia/sprite_tile") != 2 {
		t.Fatalf("after the retry window: sprite plan = %s, runs %v", got, fake.runs)
	}

	planner.digest = "build-b"
	service.hardwareDecodePlan(ctx, string(storage.SeekAssetPreview))
	if fake.count("nvidia/preview_segments") != 2 {
		t.Fatalf("a new FFmpeg build did not probe again: %v", fake.runs)
	}
}

// writeStalledFFmpeg is an FFmpeg that never writes a frame.
func writeStalledFFmpeg(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexec sleep 30\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// Reliability is per device. With two fake GPUs on one host,
// a seek video that stalls on one (its watchdog sees no output progress)
// trips only that device's breaker: the other keeps every background decode,
// and the reverse.
func TestStallOnOneFakeDeviceDoesNotTripTheOther(t *testing.T) {
	captureWarnings(t)
	previousGrace := hardwarestall.KillGrace
	hardwarestall.KillGrace = 100 * time.Millisecond
	t.Cleanup(func() { hardwarestall.KillGrace = previousGrace })
	stalled := writeStalledFFmpeg(t)
	for _, test := range []struct {
		name            string
		stall, survivor Capability
	}{
		{"NVIDIA stalls", fakeNVIDIA, fakeIntel},
		{"Intel stalls", fakeIntel, fakeNVIDIA},
	} {
		t.Run(test.name, func(t *testing.T) {
			shared := hardwarestall.New(0)
			service, _ := newTwoDeviceService(t, Config{HardwareStall: shared,
				HardwareDecodeStallTimeout: 200 * time.Millisecond})
			stallKey := hardwarestall.DeviceKey(test.stall.Backend, test.stall.RuntimeSelector)
			survivorKey := hardwarestall.DeviceKey(test.survivor.Backend, test.survivor.RuntimeSelector)
			generator := service.hardwareGenerator(backgroundCandidate{capability: test.stall,
				backend: hwgraph.Backend(test.stall.Backend)})
			generator.path = stalled
			err := generator.runSeekVideo(context.Background(), []string{"-i", "in.mp4"})
			if !errors.Is(err, errHardwareDecodeStalled) {
				t.Fatalf("stalled seek video: %v", err)
			}
			if !shared.Open(stallKey) || shared.Open(survivorKey) {
				t.Fatalf("breaker: stalled device %s open %t, other device %s open %t", stallKey, shared.Open(stallKey),
					survivorKey, shared.Open(survivorKey))
			}
			want := test.survivor.Backend + " " + test.survivor.RuntimeSelector
			for _, assetType := range []string{string(storage.SeekAssetVideo), string(storage.SeekAssetSprite),
				string(storage.SeekAssetPreview), string(storage.SeekAssetStereoPreview)} {
				if got := planDevice(service.hardwareDecodePlan(context.Background(), assetType)); got != want {
					t.Fatalf("%s plan after the stall = %s; want %s", assetType, got, want)
				}
			}
			// A fingerprint always plans software.
			if got := planDevice(service.fingerprintPlan(context.Background())); got != "software" {
				t.Fatalf("fingerprint plan after the stall = %s; want software", got)
			}
		})
	}
}

// Device selection is explicit. Background work can be pinned
// to one device (or to software) and the allowlist removes a device from
// every plan, while the order without either is hwgraph.BackgroundOrder.
func TestBackgroundDevicePinAndAllowlist(t *testing.T) {
	second := Capability{Backend: "vaapi", DeviceID: "vaapi-amd", RuntimeSelector: "/dev/dri/renderD129"}
	for _, test := range []struct {
		name   string
		config Config
		want   string
	}{
		{"automatic: NVIDIA first", Config{}, "nvidia 0"},
		{"pinned to the AMD card", Config{BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.VAAPI,
			Selector: "/dev/dri/renderD129"}}, "vaapi /dev/dri/renderD129"},
		{"pinned to software", Config{BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.Software}}, "software"},
		{"allowlist without NVIDIA", Config{HardwareDevices: []hwgraph.DeviceSelector{{Backend: hwgraph.VAAPI}}},
			"vaapi /dev/dri/renderD128"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, planner := newTwoDeviceService(t, test.config)
			planner.devices = append(planner.devices, second)
			if got := planDevice(service.hardwareDecodePlan(context.Background(), string(storage.SeekAssetSprite))); got != test.want {
				t.Fatalf("sprite plan = %s; want %s", got, test.want)
			}
			// A fingerprint always plans software.
			if got := planDevice(service.fingerprintPlan(context.Background())); got != "software" {
				t.Fatalf("fingerprint plan = %s; want software", got)
			}
		})
	}
}

// Playback prefers the strongest healthy encoder, of any vendor:
// NVIDIA, AMD AMF, QSV, VAAPI, VideoToolbox, ARM. A backend whose encoder
// this build lacks is no encoder, a device outside the allowlist is never
// offered, and one whose playback graph failed its probe is passed over.
func TestPlaybackEncodersAreStrongestFirstAndHealthy(t *testing.T) {
	captureWarnings(t)
	planner := newFFmpegPlanner("ffmpeg", "ffprobe")
	previousAccessible, previousIdentity, previousSelectors := deviceAccessible, deviceIdentity, deviceSelectors
	t.Cleanup(func() {
		deviceAccessible, deviceIdentity, deviceSelectors = previousAccessible, previousIdentity, previousSelectors
	})
	deviceAccessible = func(string, string) bool { return true }
	deviceIdentity = func(backend, selector string) (string, bool) { return backend + ":" + selector, true }
	deviceSelectors = func(backend string) []string {
		switch backend {
		case "nvidia":
			return []string{"/dev/nvidia0"}
		case "vaapi":
			return []string{"/dev/dri/renderD128"}
		case "videotoolbox":
			return []string{"system-videotoolbox"}
		case "amf":
			return []string{"0"}
		case "v4l2m2m":
			return []string{"system-v4l2m2m"}
		}
		return nil
	}
	planner.detected, planner.detectedAt, planner.buildDigest = true, time.Now(), "build-a"
	planner.build = hwgraph.NewBuild([]string{"scale"}, []string{"h264_nvenc", "h264_vaapi", "h264_videotoolbox",
		"h264_amf"}, nil) // no h264_v4l2m2m in this build
	for _, backend := range []string{"software", "nvidia", "vaapi", "videotoolbox", "amf", "v4l2m2m"} {
		planner.base = append(planner.base, Capability{Backend: backend, Packaged: true})
	}
	encoders, err := planner.SensedPlaybackEncoders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var order []string
	for _, encoder := range encoders {
		order = append(order, encoder.Backend)
	}
	if strings.Join(order, ",") != "nvidia,amf,vaapi,videotoolbox" {
		t.Fatalf("playback encoders = %v; want strongest first, without the ARM encoder this build lacks", order)
	}

	service := NewWithPlanner(&generatedAssetRepositoryStub{}, Config{PersistentRoot: t.TempDir(),
		HardwareDevices: []hwgraph.DeviceSelector{{Backend: hwgraph.VAAPI}, {Backend: hwgraph.VideoToolbox},
			{Backend: hwgraph.AMF}}}, planner)
	fake := &fakeProber{fail: map[string]bool{"amf/playback_transcode": true}}
	fake.install(t, service)
	// AMF fails its probe; VAAPI, an encoder with several modes, is offered
	// only once its probe has chosen one, so it is probed too.
	for _, encoder := range encoders {
		if encoder.Backend == "amf" || encoder.Backend == "vaapi" {
			service.graphProbePassed(context.Background(), encoder, hwgraph.PlaybackTranscode, true)
		}
	}
	offered, err := service.SensedPlaybackEncoders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	order = nil
	for _, encoder := range offered {
		order = append(order, encoder.Backend)
	}
	if strings.Join(order, ",") != "vaapi,videotoolbox" {
		t.Fatalf("offered playback encoders = %v; want NVIDIA outside the allowlist and AMF failing its probe dropped", order)
	}
	if first, found, _ := service.SensedPlaybackEncoder(context.Background()); !found || first.Backend != "vaapi" {
		t.Fatalf("strongest healthy encoder = %+v", first)
	}
}

// The host's FFmpeg build reaches every hardware generator, so a
// missing GPU scaler moves that step to the CPU: without scale_cuda and
// scale_npp an NVIDIA sprite decodes on the GPU and scales on the CPU.
func TestMissingGPUFilterFallsBackToCPUScaling(t *testing.T) {
	service, planner := newTwoDeviceService(t, Config{})
	planner.devices = []Capability{fakeNVIDIA}
	planner.build = hwgraph.NewBuild([]string{"scale", "pad", "hwdownload"}, []string{"h264_nvenc"}, nil)
	plan := service.hardwareDecodePlan(context.Background(), string(storage.SeekAssetSprite))
	generator, ok := plan.Executors[0].Generator.(ffmpegGenerator)
	if !ok || generator.hwaccel != "cuda" || generator.build == nil {
		t.Fatalf("sprite plan = %+v", plan.Executors)
	}
	arguments := strings.Join(spriteFrameArgs(generator, "in.mp4", "tile.jpg", 3, GenerateThumbnailParams{Width: 160,
		Height: 90}), " ")
	if !strings.Contains(arguments, "-threads 1 -hwaccel cuda -hwaccel_device 0 -skip_frame nokey") ||
		strings.Contains(arguments, "-hwaccel_output_format") || strings.Contains(arguments, "scale_cuda") ||
		!strings.Contains(arguments, "-vf scale=160:90:force_original_aspect_ratio=decrease,pad=160:90") {
		t.Fatalf("NVIDIA sprite without a CUDA scaler = %s", arguments)
	}
	if plan.Executors[len(plan.Executors)-1].Name != "software" {
		t.Fatalf("software is not the last executor: %+v", plan.Executors)
	}
}

// The administrator's page lists every device, its health and
// every operation's graph with its probe, then the CPU.
func TestMediaDevicesReportsEveryDeviceAndGraph(t *testing.T) {
	captureWarnings(t)
	shared := hardwarestall.New(0)
	service, _ := newTwoDeviceService(t, Config{HardwareStall: shared,
		BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.VAAPI}})
	fake := &fakeProber{fail: map[string]bool{"nvidia/seek_video": true}}
	fake.install(t, service)
	service.graphProbePassed(context.Background(), fakeNVIDIA, hwgraph.SeekVideo, true)
	shared.Trip(hardwarestall.Stall{Source: hardwarestall.SourcePlayback, Device: "/dev/dri/renderD128"})
	devices, err := service.MediaDevices(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(devices) != 3 || devices[0].Backend != "nvidia" || devices[1].Backend != "vaapi" ||
		devices[2].Backend != "software" {
		t.Fatalf("devices = %+v", devices)
	}
	nvidia, intel := devices[0], devices[1]
	if nvidia.PlaybackRank != 1 || nvidia.Paused || !nvidia.BackgroundExcluded || len(nvidia.Graphs) != len(reportedOperations()) {
		t.Fatalf("NVIDIA report = %+v", nvidia)
	}
	if !intel.Paused || intel.PlaybackRank != 0 || !intel.BackgroundPinned {
		t.Fatalf("Intel report = %+v", intel)
	}
	for _, graph := range nvidia.Graphs {
		switch graph.Operation {
		case string(hwgraph.SeekVideo):
			if graph.Probe != "failed" || graph.ProbeReason != "probe_failed" || graph.Scaler != "scale_cuda" {
				t.Fatalf("NVIDIA seek video = %+v", graph)
			}
		case string(hwgraph.PHashFrame):
			// A fingerprint always decodes on the CPU.
			if graph.Scale != "cpu" || graph.Decode != "cpu" || graph.Background != "cpu" ||
				graph.BackgroundReason != ReasonFingerprintCPUOnly || len(graph.Notes) == 0 {
				t.Fatalf("NVIDIA pHash = %+v", graph)
			}
		}
	}
	for _, graph := range devices[2].Graphs {
		if graph.Decode != "cpu" || graph.Probe != "not_required" {
			t.Fatalf("software graph = %+v", graph)
		}
	}
}

// A probe never outlives the service. Its one-frame clip is
// made under the probe's own bound, not a job's context, and close cancels a
// probe that hangs (an FFmpeg blocked in the driver) without recording a
// result, so shutdown never waits on it and the graph is not disabled.
func TestClosingTheProberStopsAHangingProbe(t *testing.T) {
	captureWarnings(t)
	previousGrace := hardwarestall.KillGrace
	hardwarestall.KillGrace = 100 * time.Millisecond
	t.Cleanup(func() { hardwarestall.KillGrace = previousGrace })
	prober := newGraphProber(writeStalledFFmpeg(t), "ffprobe", t.TempDir())
	t.Cleanup(func() { _ = prober.close() })
	generator := ffmpegGenerator{path: "ffmpeg", hwaccel: "cuda", device: "0"}
	key := graphProbeKey("build-a", fakeNVIDIA, hwgraph.SeekVideo)
	if prober.passed(context.Background(), key, generator, hwgraph.SeekVideo, false, true) != true {
		t.Fatal("an unknown probe did not count as a pass")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		prober.mu.Lock()
		_, running := prober.inflight[key]
		prober.mu.Unlock()
		if running {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the background probe never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	started := time.Now()
	if err := prober.close(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("close waited %s for a hanging probe", elapsed)
	}
	if _, known := prober.cached(key); known {
		t.Fatal("a probe cut short by shutdown recorded a result")
	}
	if prober.passed(context.Background(), key, generator, hwgraph.SeekVideo, true, true) {
		t.Fatal("a closed prober ran a probe")
	}
}

// A preview or sprite the preview generation policy's trickle
// starts without the GPU plans software only, on every backend, while the
// same work a viewer asked for plans the devices as before.
func TestSoftwareDecodeKeepsTrickleWorkOffEveryDevice(t *testing.T) {
	captureWarnings(t)
	service, _ := newTwoDeviceService(t, Config{})
	(&fakeProber{}).install(t, service)
	ctx := context.Background()
	for _, assetType := range []storage.SeekAssetKind{storage.SeekAssetSprite, storage.SeekAssetPreview,
		storage.SeekAssetStereoPreview} {
		if got := planDevice(service.hardwareDecodePlan(ctx, string(assetType))); got == "software" {
			t.Fatalf("%s planned software without the marker; the fixture has two devices", assetType)
		}
		plan, candidate := service.hardwareDecodePlanOn(WithSoftwareDecode(ctx), string(assetType))
		if len(plan.Executors) != 1 || planDevice(plan) != "software" || candidate != nil {
			t.Fatalf("%s with the marker planned %d executors on %s (candidate %v)", assetType,
				len(plan.Executors), planDevice(plan), candidate)
		}
	}
}
