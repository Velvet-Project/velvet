package generatedassets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// Only a device's own hardware run can trip
// its breaker. Preparing a probe (waiting for and making the one-frame clip
// in software, and a pHash probe's software reference frame) has its own
// deadline: running out of it says nothing about the GPU. A hardware graph
// that produces nothing within its own deadline still trips the breaker.
func TestGraphProbePreparationNeverTripsTheDevice(t *testing.T) {
	captureWarnings(t)
	device := hardwarestall.DeviceKey("cuda", "0")
	probeOn := func(t *testing.T, rules string, operation hwgraph.Operation,
		run graphRunner) (GraphProbe, *hardwareDecodeBreaker) {
		t.Helper()
		ffmpeg, _ := fakeFrameFFmpeg(t, rules)
		prober := newGraphProber(ffmpeg, fakeProbe(t, flatH264Probe), t.TempDir())
		t.Cleanup(func() { _ = prober.close() })
		if run != nil {
			// This case is about the hardware run: the clip, which has the same bound, is made before.
			if _, err := prober.probeSource(context.Background()); err != nil {
				t.Fatal(err)
			}
			prober.run = run
		}
		prober.timeout = 300 * time.Millisecond
		breaker := &hardwareDecodeBreaker{stallTimeout: time.Minute}
		generator := ffmpegGenerator{path: ffmpeg, probePath: prober.ffprobePath, hwaccel: "cuda", device: "0",
			decode: breaker}
		result, recorded := prober.probe(context.Background(), "key", generator, operation)
		if !recorded {
			t.Fatal("the probe recorded nothing")
		}
		return result, breaker
	}
	// The clip is made by "ffmpeg ... -f lavfi ... -y <output>".
	const makeClip = `case "$*" in *lavfi*) for argument do output=$argument; done; : > "$output"; exit 0;; esac
`
	t.Run("slow clip", func(t *testing.T) {
		result, breaker := probeOn(t, `case "$*" in *lavfi*) sleep 2;; esac
`, hwgraph.SpriteTile, nil)
		if breaker.open(device) || result.Passed || result.Reason != "probe_source_unavailable" {
			t.Fatalf("slow clip: %+v, breaker open %t; want an unavailable source and the device untouched",
				result, breaker.open(device))
		}
	})
	t.Run("slow software pHash reference", func(t *testing.T) {
		result, breaker := probeOn(t, makeClip+`case "$*" in *-hwaccel*) ;; *) sleep 2;; esac
`, hwgraph.PHashFrame, nil)
		if breaker.open(device) || result.Passed || result.Reason != "probe_source_unavailable" {
			t.Fatalf("slow software reference: %+v, breaker open %t; want the device untouched", result,
				breaker.open(device))
		}
	})
	t.Run("hardware run past its deadline", func(t *testing.T) {
		result, breaker := probeOn(t, makeClip, hwgraph.SpriteTile, func(ctx context.Context, _ ffmpegGenerator,
			_ hwgraph.Operation, _ graphWorkload, _ string) error {
			<-ctx.Done() // a wedged GPU: no output from one frame
			return ctx.Err()
		})
		if !breaker.open(device) || result.Passed || result.Reason != "probe_timeout" {
			t.Fatalf("wedged hardware run: %+v, breaker open %t; want a timeout that trips the device", result,
				breaker.open(device))
		}
	})
}

// twoRenderNodes fakes a host with two VAAPI devices, renderD128 and
// renderD129, and returns the planner of a Service New built over a fake
// FFmpeg that logs every call to args.log beside it.
func twoRenderNodes(t *testing.T, config Config) (*Service, *ffmpegPlanner, string) {
	t.Helper()
	previousAccessible, previousIdentity, previousSelectors := deviceAccessible, deviceIdentity, deviceSelectors
	t.Cleanup(func() {
		deviceAccessible, deviceIdentity, deviceSelectors = previousAccessible, previousIdentity, previousSelectors
	})
	deviceAccessible = func(string, string) bool { return true }
	deviceIdentity = func(backend, selector string) (string, bool) { return backend + ":" + selector, true }
	deviceSelectors = func(backend string) []string {
		if backend == "vaapi" {
			return []string{"/dev/dri/renderD128", "/dev/dri/renderD129"}
		}
		return nil
	}
	ffmpeg, _ := fakeFrameFFmpeg(t, logArgsRule)
	config.FFmpegPath, config.FFprobePath = ffmpeg, fakeProbe(t, flatH264Probe)
	config.PersistentRoot, config.RuntimeRoot = t.TempDir(), t.TempDir()
	service := New(&generatedAssetRepositoryStub{}, config)
	t.Cleanup(func() { _ = service.CloseGraphProbes() })
	planner := service.planner.(*ffmpegPlanner)
	planner.detected, planner.detectedAt, planner.buildDigest = true, time.Now(), "build-a"
	planner.build = hwgraph.NewBuild([]string{"scale", "scale_vaapi", "hwdownload"}, []string{"h264_vaapi", "libx264"}, nil)
	// Detection's order: software, then each hardware candidate.
	planner.base = []Capability{{Backend: "software", Packaged: true, Usable: true, Healthy: true, Eligible: true}}
	for _, candidate := range hardwareCandidates {
		planner.base = append(planner.base, Capability{Backend: candidate.backend, Packaged: candidate.backend == "vaapi"})
	}
	return service, planner, filepath.Join(filepath.Dir(ffmpeg), "args.log")
}

// probedRenderNodes is which render nodes the fake FFmpeg was run on.
func probedRenderNodes(t *testing.T, log string) (renderD128, renderD129, anyHardware bool) {
	t.Helper()
	payload, _ := os.ReadFile(log)
	for _, call := range strings.Split(string(payload), "\n") {
		// The device path, never a test's temporary directory named after it.
		renderD128 = renderD128 || strings.Contains(call, "/dev/dri/renderD128")
		renderD129 = renderD129 || strings.Contains(call, "/dev/dri/renderD129")
		anyHardware = anyHardware || strings.Contains(call, "-hwaccel")
	}
	return renderD128, renderD129, anyHardware
}

// A thumbnail obeys the device rules every
// background decode obeys. With background work pinned to software it never
// probes a GPU; with renderD128 outside VELVET_HARDWARE_DEVICES it is never
// probed or used, and the allowed renderD129 is.
func TestThumbnailRunObeysDeviceAllowlistAndBackgroundPin(t *testing.T) {
	captureWarnings(t)
	thumbnail := func(t *testing.T, config Config) string {
		t.Helper()
		service, _, log := twoRenderNodes(t, config)
		mediaRoot := t.TempDir()
		if err := os.WriteFile(filepath.Join(mediaRoot, "scene.mp4"), []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
		repository := service.repository.(*generatedAssetRepositoryStub)
		repository.work = storage.GeneratedAssetWork{
			Asset:      storage.GeneratedAsset{ID: "thumb", Parameters: []byte(`{"width":320,"height":180,"timestampMs":1000}`)},
			Locations:  []storage.InspectionLocation{{SourceRoot: mediaRoot, RelativePath: "scene.mp4"}},
			StorageKey: "thumb.jpg"}
		_, _ = service.Run(context.Background(), "thumb", "job") // only the devices it ran on matter here
		return log
	}
	t.Run("background pinned to software", func(t *testing.T) {
		log := thumbnail(t, Config{BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.Software}})
		if _, _, hardware := probedRenderNodes(t, log); hardware {
			t.Fatal("a thumbnail probed a GPU while background work is pinned to software")
		}
	})
	t.Run("renderD128 not allowed", func(t *testing.T) {
		log := thumbnail(t, Config{HardwareDevices: []hwgraph.DeviceSelector{
			{Backend: hwgraph.VAAPI, Selector: "/dev/dri/renderD129"}}})
		if excluded, allowed, _ := probedRenderNodes(t, log); excluded || !allowed {
			t.Fatalf("thumbnail probed renderD128=%t renderD129=%t; want only the allowed renderD129", excluded, allowed)
		}
	})
}

// A packaged rendition is planned under the
// same rules: a device outside the allowlist, or not the pinned background
// device, is never probed; a software pin plans software alone.
func TestRenditionPlanObeysDeviceAllowlistAndBackgroundPin(t *testing.T) {
	captureWarnings(t)
	rendition := GenerateThumbnailParams{AssetType: "transcoded_rendition", Width: 640, Height: 360, DurationMS: 2_000,
		Bitrate: 500_000, StreamPlan: transcode.Plan{Intent: transcode.IntentTranscode,
			Video: transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
			Audio: transcode.Stream{Action: transcode.ActionOmit}, Subtitle: transcode.Stream{Action: transcode.ActionOmit}}}
	plan := func(t *testing.T, config Config) (ExecutionPlan, string) {
		t.Helper()
		service, planner, log := twoRenderNodes(t, config)
		params := rendition
		params.devices = service.plannerDeviceRule(context.Background(), params.AssetType)
		result, err := planner.Plan(context.Background(), filepath.Join(t.TempDir(), "in.mp4"), params)
		if err != nil {
			t.Fatal(err)
		}
		return result, log
	}
	t.Run("pinned to renderD129", func(t *testing.T) {
		_, log := plan(t, Config{BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.VAAPI,
			Selector: "/dev/dri/renderD129"}})
		if excluded, pinned, _ := probedRenderNodes(t, log); excluded || !pinned {
			t.Fatalf("rendition probed renderD128=%t renderD129=%t; want only the pinned renderD129", excluded, pinned)
		}
	})
	t.Run("renderD128 not allowed", func(t *testing.T) {
		_, log := plan(t, Config{HardwareDevices: []hwgraph.DeviceSelector{
			{Backend: hwgraph.VAAPI, Selector: "/dev/dri/renderD129"}}})
		if excluded, _, _ := probedRenderNodes(t, log); excluded {
			t.Fatal("rendition probed renderD128, which is not allowed")
		}
	})
	t.Run("software pin", func(t *testing.T) {
		result, log := plan(t, Config{BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.Software}})
		if _, _, hardware := probedRenderNodes(t, log); hardware || planDevice(result) != "software" {
			t.Fatalf("software-pinned rendition: %s, hardware probed %t", planDevice(result), hardware)
		}
	})
}

// The planner's device rule also passes over a
// device whose cached graph probe for the operation failed (a cover frame
// for a thumbnail, the playback graph for a rendition), and only that one.
func TestPlannerDeviceRulePassesOverAFailedGraphProbe(t *testing.T) {
	captureWarnings(t)
	service, _, _ := twoRenderNodes(t, Config{})
	broken := Capability{Backend: "vaapi", DeviceID: "vaapi-128", RuntimeSelector: "/dev/dri/renderD128"}
	healthy := Capability{Backend: "vaapi", DeviceID: "vaapi-129", RuntimeSelector: "/dev/dri/renderD129"}
	_, digest := service.graphBuildDigest()
	for _, operation := range []hwgraph.Operation{hwgraph.CoverFrame, hwgraph.PlaybackTranscode} {
		service.graphs.results[graphProbeKey(digest, broken, operation)] = GraphProbe{Reason: "probe_failed", At: time.Now()}
		service.graphs.results[graphProbeKey(digest, healthy, operation)] = GraphProbe{Passed: true, At: time.Now()}
	}
	for _, assetType := range []string{"thumbnail", "transcoded_rendition"} {
		rule := service.plannerDeviceRule(context.Background(), assetType)
		if ok, reason := rule(broken); ok || reason != "graph_probe_failed" {
			t.Fatalf("%s on a device whose graph probe failed: %t %s", assetType, ok, reason)
		}
		if ok, reason := rule(healthy); !ok {
			t.Fatalf("%s on a healthy device refused: %s", assetType, reason)
		}
	}
}

// h264_amf must not open the default adapter. FFmpeg's CLI hands an encoder a
// device of a type it declares (fftools/ffmpeg_enc.c
// hw_device_setup_for_encode, hw_device_get_by_type); h264_amf declares a
// D3D11VA device (libavcodec/amfenc.c) and derives its AMF context from it;
// and -hwaccel d3d11va -hwaccel_device N registers the decode's D3D11VA
// device on adapter N globally (ffmpeg_dec.c, hw_device_init_from_type). So
// an AMF transcode encodes on its decode adapter, provided that every AMF
// encode also decodes with -hwaccel_device N and no second D3D11VA device is
// created (hw_device_get_by_type then returns NULL). This pins both, on a
// non-default adapter, for the packaged rendition and the playback probe.
func TestAMFEncodesOnItsDecodeAdapter(t *testing.T) {
	requirePairing := func(t *testing.T, what, command string) {
		t.Helper()
		if !strings.Contains(command, "-hwaccel d3d11va -hwaccel_device 1 ") || !strings.Contains(command, "-c:v h264_amf") {
			t.Fatalf("%s does not decode on adapter 1 before encoding with h264_amf: %s", what, command)
		}
		if strings.Count(command, "d3d11va") != 1 || strings.Contains(command, "-init_hw_device") {
			t.Fatalf("%s creates a second D3D11 device, so h264_amf would get none: %s", what, command)
		}
	}
	// The playback probe never builds an encode on amf:1 at all (TestUnverifiedAMFAdaptersAreNeverProbedForPlayback).

	ffmpeg, _ := fakeFrameFFmpeg(t, logArgsRule+"exit 0\n")
	rendition := GenerateThumbnailParams{AssetType: "transcoded_rendition", Width: 640, Height: 360, DurationMS: 2_000,
		Bitrate: 500_000, StreamPlan: transcode.Plan{Intent: transcode.IntentTranscode,
			Video: transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
			Audio: transcode.Stream{Action: transcode.ActionOmit}, Subtitle: transcode.Stream{Action: transcode.ActionOmit}}}
	_ = ffmpegGenerator{path: ffmpeg, hwaccel: "d3d11va", device: "1"}.Generate(context.Background(), "in.mp4",
		filepath.Join(t.TempDir(), "out.mp4"), rendition)
	payload, err := os.ReadFile(filepath.Join(filepath.Dir(ffmpeg), "args.log"))
	if err != nil {
		t.Fatal(err)
	}
	requirePairing(t, "the packaged rendition", strings.TrimSpace(string(payload)))

	decode, err := transcode.HardwareDecodeArgsFor("amf", "1", "h264")
	encoder, extra, encodeErr := transcode.VideoEncoder("amf", "1", true, "")
	if err != nil || encodeErr != nil {
		t.Fatal(err, encodeErr)
	}
	requirePairing(t, "live playback", strings.Join(append(append(decode, "-i", "in.mp4", "-c:v", encoder), extra...), " "))
}

// ARM's v4l2m2m names its decoder by
// codec, so the device page, which has no source, planned every graph with
// a CPU decode. It now plans with a codec this build decodes (H.264 first)
// and says the decoder is chosen per source; with no v4l2m2m decoder in the
// build it says that, and the decode stays on the CPU.
func TestMediaDevicesPlansV4L2M2MWithADecodableCodec(t *testing.T) {
	captureWarnings(t)
	arm := Capability{Backend: "v4l2m2m", DeviceID: "v4l2m2m-soc", RuntimeSelector: "system-v4l2m2m"}
	report := func(t *testing.T, decoders []string) DeviceReport {
		t.Helper()
		service, planner := newTwoDeviceService(t, Config{})
		planner.devices = []Capability{arm}
		planner.build = hwgraph.NewBuild([]string{"scale"}, []string{"h264_v4l2m2m"}, decoders)
		devices, err := service.MediaDevices(context.Background())
		if err != nil || len(devices) != 2 || devices[0].Backend != "v4l2m2m" {
			t.Fatalf("devices = %+v, %v", devices, err)
		}
		return devices[0]
	}
	for _, graph := range report(t, []string{"hevc_v4l2m2m", "h264_v4l2m2m"}).Graphs {
		if graph.Operation == string(hwgraph.PHashFrame) || graph.Operation == string(hwgraph.PlaybackEncode) {
			continue // a fingerprint and the CPU-decode fallback always decode on the CPU
		}
		notes := strings.Join(graph.Notes, " ")
		if graph.Decode != "gpu" || !strings.Contains(notes, "h264_v4l2m2m") || !strings.Contains(notes, "per source") {
			t.Fatalf("%s on ARM with h264_v4l2m2m: decode=%s notes=%q; want a GPU decode chosen per source",
				graph.Operation, graph.Decode, notes)
		}
	}
	for _, graph := range report(t, nil).Graphs {
		if graph.Operation == string(hwgraph.PHashFrame) {
			continue
		}
		if notes := strings.Join(graph.Notes, " "); graph.Decode != "cpu" || !strings.Contains(notes, "no *_v4l2m2m decoder") {
			t.Fatalf("%s on ARM without decoders: decode=%s notes=%q", graph.Operation, graph.Decode, notes)
		}
	}
}

// A preview, stereo preview or seek
// video graph passes only if its output is an H.264 video with a decoded
// frame per sampled segment and the size its recipe makes, never merely
// any non-empty file. The fake FFmpeg writes a non-empty output; the fake
// FFprobe says what it holds.
func TestGraphRunChecksFramesAndSize(t *testing.T) {
	captureWarnings(t)
	ffmpeg, _ := fakeFrameFFmpeg(t, `for argument do output=$argument; done; echo not-a-video > "$output"; exit 0
`)
	work, err := syntheticWorkload(context.Background(), "true", filepath.Join(t.TempDir(), "probe.mp4"), "640x320", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	image := func(codec string, width, height int64, frames string) string {
		return fmt.Sprintf(`{"streams":[{"codec_type":"video","codec_name":"%s","width":%d,"height":%d,"nb_read_frames":"%s"}]}`,
			codec, width, height, frames)
	}
	stream := func(width, height int64, frames string) string { return image("h264", width, height, frames) }
	for _, test := range []struct {
		name      string
		operation hwgraph.Operation
		probe     string
		pass      bool
	}{
		{"preview in its box", hwgraph.PreviewSegments, stream(320, 160, "1"), true},
		{"preview of the whole frame", hwgraph.PreviewSegments, stream(640, 320, "1"), false},
		{"preview with no frame", hwgraph.PreviewSegments, stream(320, 160, "0"), false},
		{"preview that is not a video", hwgraph.PreviewSegments, `{"streams":[]}`, false},
		{"stereo of the packed eyes", hwgraph.StereoEyeCrop, stream(work.stereo.FrameWidth(), work.stereo.FrameHeight(), "1"), true},
		{"stereo of another size", hwgraph.StereoEyeCrop, stream(work.stereo.FrameWidth()+2, work.stereo.FrameHeight(), "1"), false},
		{"seek video in its box", hwgraph.SeekVideo, stream(160, 160, "2"), true},
		{"seek video too large", hwgraph.SeekVideo, stream(320, 320, "2"), false},
		// Sprite tiles and the playback transcode are checked too.
		{"sprite tile of its box", hwgraph.SpriteTile, image("mjpeg", 160, 90, "1"), true},
		{"sprite tile of another size", hwgraph.SpriteTile, image("mjpeg", 320, 180, "1"), false},
		{"sprite tile that is not a JPEG", hwgraph.SpriteTile, image("h264", 160, 90, "1"), false},
		{"sprite tile with no frame", hwgraph.SpriteTile, image("mjpeg", 160, 90, "0"), false},
		{"transcode in its box", hwgraph.PlaybackTranscode, stream(1280, 640, "1"), true},
		{"transcode larger than its box", hwgraph.PlaybackTranscode, stream(1920, 1080, "1"), false},
		{"transcode with no frame", hwgraph.PlaybackTranscode, stream(1280, 640, "0"), false},
		{"transcode of another codec", hwgraph.PlaybackTranscode, image("mjpeg", 1280, 640, "1"), false},
	} {
		generator := ffmpegGenerator{path: ffmpeg, probePath: fakeProbe(t, test.probe)}
		err := runGraphOperation(context.Background(), generator, test.operation, work, t.TempDir())
		if (err == nil) != test.pass {
			t.Errorf("%s: %v; want pass=%t", test.name, err, test.pass)
		}
	}
}

// An AMF encode on a
// non-default D3D11 adapter (amf:1, offered only when VELVET_HARDWARE_DEVICES
// lists it) cannot be proven on this project's hardware, so it is routed to
// software: no playback encoder and no rendition executor uses it, while the
// default adapter is unchanged. Its background decodes encode on the CPU and
// are not affected.
func TestAMFEncodeOnANonDefaultAdapterRoutesToSoftware(t *testing.T) {
	captureWarnings(t)
	amf0 := Capability{Backend: "amf", DeviceID: "amf-0", RuntimeSelector: "0"}
	amf1 := Capability{Backend: "amf", DeviceID: "amf-1", RuntimeSelector: "1"}
	service, planner := newTwoDeviceService(t, Config{})
	planner.devices = []Capability{amf0, amf1}
	encoders, err := service.SensedPlaybackEncoders(context.Background())
	if err != nil || len(encoders) != 1 || encoders[0].RuntimeSelector != "0" {
		t.Fatalf("playback encoders = %+v, %v; want the default AMF adapter only", encoders, err)
	}

	previousAccessible, previousIdentity, previousSelectors := deviceAccessible, deviceIdentity, deviceSelectors
	t.Cleanup(func() {
		deviceAccessible, deviceIdentity, deviceSelectors = previousAccessible, previousIdentity, previousSelectors
	})
	deviceAccessible = func(string, string) bool { return true }
	deviceIdentity = func(backend, selector string) (string, bool) { return backend + ":" + selector, true }
	deviceSelectors = func(backend string) []string {
		if backend == "amf" {
			return []string{"0", "1"}
		}
		return nil
	}
	ffmpeg, _ := fakeFrameFFmpeg(t, logArgsRule)
	rendition := New(&generatedAssetRepositoryStub{}, Config{FFmpegPath: ffmpeg, FFprobePath: fakeProbe(t, flatH264Probe),
		PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir(),
		HardwareDevices: []hwgraph.DeviceSelector{{Backend: hwgraph.AMF, Selector: "1"}}})
	t.Cleanup(func() { _ = rendition.CloseGraphProbes() })
	real := rendition.planner.(*ffmpegPlanner)
	real.detected, real.detectedAt, real.buildDigest = true, time.Now(), "build-a"
	real.build = hwgraph.NewBuild([]string{"scale"}, []string{"h264_amf", "libx264"}, nil)
	real.base = []Capability{{Backend: "software", Packaged: true, Usable: true, Healthy: true, Eligible: true}}
	for _, candidate := range hardwareCandidates {
		real.base = append(real.base, Capability{Backend: candidate.backend, Packaged: candidate.backend == "amf"})
	}
	params := GenerateThumbnailParams{AssetType: "transcoded_rendition", Width: 640, Height: 360, DurationMS: 2_000,
		Bitrate: 500_000, StreamPlan: transcode.Plan{Intent: transcode.IntentTranscode,
			Video: transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
			Audio: transcode.Stream{Action: transcode.ActionOmit}, Subtitle: transcode.Stream{Action: transcode.ActionOmit}}}
	params.devices = rendition.plannerDeviceRule(context.Background(), params.AssetType)
	plan, err := real.Plan(context.Background(), filepath.Join(t.TempDir(), "in.mp4"), params)
	if err != nil || planDevice(plan) != "software" {
		t.Fatalf("rendition plan on amf:1 = %s, %v; want software", planDevice(plan), err)
	}
	if payload, _ := os.ReadFile(filepath.Join(filepath.Dir(ffmpeg), "args.log")); strings.Contains(string(payload), "d3d11va") {
		t.Fatalf("a rendition probed AMF on the non-default adapter: %s", payload)
	}
	for _, capability := range plan.Capabilities {
		if capability.Backend == "amf" && !slices.Equal(capability.ReasonCodes, []string{"amf_adapter_unverified"}) {
			t.Fatalf("AMF capability = %+v; want amf_adapter_unverified", capability)
		}
	}
}

// Warming probes only what a device may run. With background work
// pinned to software (or to another device) a device runs no background
// graph, the cover frame included (plannerDeviceRule), so warming probes
// only its playback graphs; unpinned, it probes every graph.
func TestWarmGraphProbesSkipsWhatThePinExcludes(t *testing.T) {
	captureWarnings(t)
	warm := func(t *testing.T, pin hwgraph.DeviceSelector) *fakeProber {
		t.Helper()
		service, planner := newTwoDeviceService(t, Config{BackgroundDevice: pin})
		planner.devices = []Capability{fakeNVIDIA}
		fake := &fakeProber{}
		fake.install(t, service)
		service.WarmGraphProbes(context.Background())
		deadline := time.Now().Add(5 * time.Second)
		for fake.count("nvidia/playback_encode") == 0 { // probed last
			if time.Now().After(deadline) {
				t.Fatalf("warming never probed playback: %v", fake.runs)
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = service.CloseGraphProbes() // waits for the warm-up's probes
		return fake
	}
	for _, pin := range []hwgraph.DeviceSelector{{Backend: hwgraph.Software}, {Backend: hwgraph.VAAPI}} {
		fake := warm(t, pin)
		for _, operation := range hwgraph.Operations {
			want := 0
			if operation == hwgraph.PlaybackTranscode || operation == hwgraph.PlaybackEncode {
				want = 1 // playback probes run whatever the pin
			}
			if got := fake.count("nvidia/" + string(operation)); got != want {
				t.Fatalf("pin %v: %s probed %d times; want %d", pin, operation, got, want)
			}
		}
	}
	// Unpinned, every graph is probed but the pHash one, which never runs on
	// a GPU.
	unpinned := warm(t, hwgraph.DeviceSelector{})
	if unpinned.count("nvidia/phash_frame") != 0 || unpinned.count("nvidia/sprite_tile") != 1 ||
		unpinned.count("nvidia/cover_frame") != 1 {
		t.Fatalf("unpinned warming = %v; want every graph but the pHash one probed", unpinned.runs)
	}
}

// A packaged rendition takes the GPU only when
// its probe takes under 90% of software's time, as a thumbnail does; a tie,
// a slower GPU and a failed software comparison are software, and a pinned
// device must pass the same rule.
func TestRenditionPlanAppliesTheSpeedRule(t *testing.T) {
	captureWarnings(t)
	rendition := GenerateThumbnailParams{AssetType: "transcoded_rendition", Width: 640, Height: 360, DurationMS: 2_000,
		Bitrate: 500_000, StreamPlan: transcode.Plan{Intent: transcode.IntentTranscode,
			Video: transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "h264", OutputCodec: "h264"},
			Audio: transcode.Stream{Action: transcode.ActionOmit}, Subtitle: transcode.Stream{Action: transcode.ActionOmit}}}
	for _, test := range []struct {
		name               string
		config             Config
		hardware, software time.Duration
		softwareFails      bool
		want               string
	}{
		{"faster GPU", Config{}, 300 * time.Millisecond, time.Second, false, "vaapi"},
		{"tied GPU", Config{}, 950 * time.Millisecond, time.Second, false, "software"},
		{"slower GPU", Config{}, 1500 * time.Millisecond, time.Second, false, "software"},
		{"failed software comparison", Config{}, 300 * time.Millisecond, 0, true, "software"},
		{"pinned, slower GPU", Config{BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.VAAPI,
			Selector: "/dev/dri/renderD128"}}, 1500 * time.Millisecond, time.Second, false, "software"},
		{"pinned, faster GPU", Config{BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.VAAPI,
			Selector: "/dev/dri/renderD128"}}, 300 * time.Millisecond, time.Second, false, "vaapi"},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, planner, _ := twoRenderNodes(t, test.config)
			planner.timeProbe = func(_ context.Context, generator Generator, _ string, _ GenerateThumbnailParams) (time.Duration, error) {
				if ffmpeg, ok := generator.(ffmpegGenerator); ok && ffmpeg.hwaccel != "" {
					return test.hardware, nil
				}
				if test.softwareFails {
					return 0, errors.New("software probe failed")
				}
				return test.software, nil
			}
			params := rendition
			params.devices = service.plannerDeviceRule(context.Background(), params.AssetType)
			plan, err := planner.Plan(context.Background(), filepath.Join(t.TempDir(), "in.mp4"), params)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Executors[0].Name != test.want {
				t.Fatalf("rendition executors = %v; want %s first", plan.Executors, test.want)
			}
			if test.want == "software" && len(plan.Executors) != 1 {
				t.Fatalf("a rendition the GPU lost still plans it: %v", plan.Executors)
			}
		})
	}
}

// A stall in real generation demotes that device's
// measurements for that operation. Here a sprite measured "GPU faster", the
// plan's own hardware generator then stalls on a tile (the watchdog trips
// the breaker), and once the 30-minute cooldown has passed the next sprite
// runs on the CPU (hardware_stalled), not on the wedged GPU for the rest of
// the measurement's 24 hours.
func TestAGenerationStallDemotesTheDevicesMeasurement(t *testing.T) {
	captureWarnings(t)
	shortKillGrace(t, 200*time.Millisecond)
	shared := hardwarestall.New(0)
	now := time.Now()
	shared.SetClock(func() time.Time { return now })
	service, planner := newTwoDeviceService(t, Config{HardwareStall: shared, HardwareDecodeStallTimeout: 300 * time.Millisecond})
	planner.devices = []Capability{fakeNVIDIA}
	(&fakeProber{}).install(t, service)
	speeds := &fakeSpeeds{times: map[string]time.Duration{"nvidia/sprite_tile": 100 * time.Millisecond,
		"software/sprite_tile": time.Second}}
	speeds.install(service.graphs)
	hd := stashSourceOf("h264", "yuv420p", "High", 1920, 1080)
	if device, choice := backgroundPlanOf(t, service, string(storage.SeekAssetSprite), hd); device != "nvidia 0" ||
		choice.Reason != ReasonHardwareFaster {
		t.Fatalf("before the stall: %s %+v; want the GPU", device, choice)
	}

	plan := service.hardwareDecodePlan(context.Background(), string(storage.SeekAssetSprite))
	hardware, _ := plan.Executors[0].Generator.(ffmpegGenerator)
	ffmpeg, _ := fakeFrameFFmpeg(t, hardwareStallRule)
	hardware.path = ffmpeg
	err := hardware.generateSprite(context.Background(), "scene.mp4", filepath.Join(t.TempDir(), "sprite.jpg"),
		GenerateThumbnailParams{Width: 160, Height: 90, IntervalMS: 10_000, Columns: 2, Rows: 1})
	if !errors.Is(err, errHardwareDecodeStalled) {
		t.Fatalf("stalled sprite = %v", err)
	}
	now = now.Add(hardwarestall.DefaultCooldown + time.Minute)
	if shared.Open(hardwarestall.DeviceKey(fakeNVIDIA.Backend, fakeNVIDIA.RuntimeSelector)) {
		t.Fatal("the breaker is still open after its cooldown")
	}
	if device, choice := backgroundPlanOf(t, service, string(storage.SeekAssetSprite), hd); device != "software" ||
		choice.Reason != ReasonHardwareStalled {
		t.Fatalf("after the cooldown: %s %+v; want the CPU until the stall's retry", device, choice)
	}
	// Other operations on the device keep their own measurements.
	if speeds.count("nvidia/preview_segments") != 0 {
		t.Fatalf("a sprite stall measured previews: %v", speeds.runs)
	}
}

// A probe's hardware deadline bounds the hardware
// command alone. Checking its output (a software ffprobe) has a bound of its
// own: here the GPU writes the preview at once and the check takes longer
// than the hardware deadline, which must neither trip the device's breaker
// nor fail the graph. A check that never answers fails the probe, still
// without touching the device.
func TestGraphProbeValidationIsBoundedApartFromTheHardware(t *testing.T) {
	captureWarnings(t)
	device := hardwarestall.DeviceKey("cuda", "0")
	writeOutput := `case "$*" in *lavfi*) for argument do output=$argument; done; : > "$output"; exit 0;;
  *) for argument do output=$argument; done; echo video > "$output"; exit 0;; esac
`
	probe := func(t *testing.T, delay string) (GraphProbe, *hardwareDecodeBreaker) {
		t.Helper()
		ffmpeg, _ := fakeFrameFFmpeg(t, writeOutput)
		ffprobe := filepath.Join(t.TempDir(), "ffprobe")
		if err := os.WriteFile(ffprobe, []byte("#!/bin/sh\nsleep "+delay+"\n"+
			`printf '%s' '{"streams":[{"codec_type":"video","codec_name":"h264","width":320,"height":160,"nb_read_frames":"1"}]}'`+
			"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		prober := newGraphProber(ffmpeg, ffprobe, t.TempDir())
		t.Cleanup(func() { _ = prober.close() })
		// Making the clip has the same bound, and the first start of a new script can take longer than this one, so the
		// clip is made before.
		if _, err := prober.probeSource(context.Background()); err != nil {
			t.Fatal(err)
		}
		prober.timeout, prober.validationTimeout = 300*time.Millisecond, 3*time.Second
		breaker := &hardwareDecodeBreaker{stallTimeout: time.Minute}
		generator := ffmpegGenerator{path: ffmpeg, probePath: ffprobe, hwaccel: "cuda", device: "0", decode: breaker}
		result, recorded := prober.probe(context.Background(), "key", generator, hwgraph.PreviewSegments)
		if !recorded {
			t.Fatal("the probe recorded nothing")
		}
		return result, breaker
	}
	if result, breaker := probe(t, "1"); !result.Passed || breaker.open(device) {
		t.Fatalf("slow validation: %+v, breaker open %t; want a pass and the device untouched", result,
			breaker.open(device))
	}
	if result, breaker := probe(t, "10"); result.Passed || result.Reason != "probe_validation_failed" || breaker.open(device) {
		t.Fatalf("validation that never answers: %+v, breaker open %t; want a validation failure only", result,
			breaker.open(device))
	}
}

// An AMF adapter other than the default never encodes
// (hwgraph.EncodeVerified), so warming never probes its playback transcode,
// which would build h264_amf there and could trip that adapter's breaker at
// boot, and the transcode graph refuses to build for it.
func TestUnverifiedAMFAdaptersAreNeverProbedForPlayback(t *testing.T) {
	captureWarnings(t)
	amf0 := Capability{Backend: "amf", DeviceID: "amf-0", RuntimeSelector: "0"}
	amf1 := Capability{Backend: "amf", DeviceID: "amf-1", RuntimeSelector: "1"}
	service, planner := newTwoDeviceService(t, Config{})
	planner.devices = []Capability{amf0, amf1}
	fake := &fakeProber{}
	fake.install(t, service)
	service.WarmGraphProbes(context.Background())
	deadline := time.Now().Add(5 * time.Second)
	for fake.count("amf/sprite_tile") < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	_ = service.CloseGraphProbes()
	if got := fake.count("amf/playback_transcode"); got != 1 {
		t.Fatalf("playback transcode probed %d times on two AMF adapters; want once, on amf:0", got)
	}
	if fake.count("amf/sprite_tile") != 2 {
		t.Fatalf("background graphs were not probed on both adapters: %v", fake.runs)
	}
	work := graphWorkload{transcodeSeconds: 2}
	for _, operation := range []hwgraph.Operation{hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode} {
		if _, err := transcodeGraphArgs(ffmpegGenerator{path: "ffmpeg", hwaccel: "d3d11va", device: "1"}, "in.mp4",
			"out.mp4", work, operation); err == nil {
			t.Fatalf("a %s graph was built for an unverified AMF adapter", operation)
		}
		if _, err := transcodeGraphArgs(ffmpegGenerator{path: "ffmpeg", hwaccel: "d3d11va", device: "0"}, "in.mp4",
			"out.mp4", work, operation); err != nil {
			t.Fatalf("the default AMF adapter's %s graph: %v", operation, err)
		}
	}
}
