package generatedassets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// hevcService is one NVIDIA device whose graph runs are run; every output check passes.
func hevcService(t *testing.T, run graphRunner) *Service {
	t.Helper()
	return hevcServiceOn(t, fakeNVIDIA, run)
}

// hevcServiceOn is hevcService on device.
func hevcServiceOn(t *testing.T, device Capability, run graphRunner) *Service {
	t.Helper()
	planner := &twoDevicePlanner{devices: []Capability{device}, digest: "build-a"}
	service := NewWithPlanner(&generatedAssetRepositoryStub{}, Config{PersistentRoot: t.TempDir(), FFmpegPath: "ffmpeg"},
		planner)
	prober := newGraphProber("ffmpeg", "ffprobe", t.TempDir())
	prober.sourceDir = t.TempDir() // the H.264 probe clip is "made"
	prober.run = run
	prober.validate = func(context.Context, ffmpegGenerator, hwgraph.Operation, graphWorkload, string) error { return nil }
	prober.hevcSource = func(_ context.Context, class hwgraph.HEVCClass, hdr bool) (graphWorkload, error) {
		return hevcProbeWork("hevc.mp4", class, hdr), nil
	}
	service.graphs = prober
	t.Cleanup(func() { _ = prober.close() })
	return service
}

// hevcRuns records each HEVC run and answers it with answer(box width).
func hevcRuns(runs *[]string, answer func(width int64) error) graphRunner {
	return func(_ context.Context, generator ffmpegGenerator, operation hwgraph.Operation, work graphWorkload, _ string) error {
		if generator.outputCodec != transcode.CodecHEVC {
			return nil
		}
		*runs = append(*runs, fmt.Sprintf("%s %dx%d", operation, work.transcodeBoxW, work.transcodeBoxH))
		return answer(work.transcodeBoxW)
	}
}

func TestHEVCClipCreationDoesNotBlockTheH264ProbeSource(t *testing.T) {
	scratch := t.TempDir()
	started := filepath.Join(scratch, "hevc-started")
	t.Setenv("VELVET_TEST_HEVC_STARTED", started)
	ffmpeg := fakeFFmpeg(t, `
case " $* " in
  *" -c:v libx265 "*) touch "$VELVET_TEST_HEVC_STARTED"; exec sleep 30 ;;
esac
for output do :; done
touch "$output"
`)
	prober := newGraphProber(ffmpeg, "ffprobe", scratch)
	hevcCtx, cancelHEVC := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = prober.hevcWorkload(hevcCtx, hwgraph.HEVC8K, false)
	}()
	t.Cleanup(func() {
		cancelHEVC()
		<-done
		_ = prober.close()
	})
	waitFor(t, func() bool {
		_, err := os.Stat(started)
		return err == nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if work, err := prober.probeSource(ctx); err != nil || work.layout.codec != transcode.CodecH264 {
		t.Fatalf("H.264 probe source while the HEVC clip was being made: codec %q, err %v", work.layout.codec, err)
	}
	select {
	case <-done:
		t.Fatal("the HEVC clip finished before the H.264 source was prepared")
	default:
	}
}

func TestHEVCProbeKeepsTheLargestSizeClassThatRunsInRealTime(t *testing.T) {
	var runs []string
	service := hevcService(t, hevcRuns(&runs, func(width int64) error {
		if width == 8192 {
			return fmt.Errorf("%w: 0.61x", errBelowRealTime)
		}
		return nil
	}))
	ctx := context.Background()
	if !service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true) {
		t.Fatal("the H.264 transcode probe failed")
	}
	result, known := service.playbackHEVCProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	if !known || !result.Passed || result.HEVCClass != hwgraph.HEVC4K || result.EncodeMode != hwgraph.DefaultEncodeMode {
		t.Fatalf("HEVC probe = %+v known %t", result, known)
	}
	if strings.Join(runs, ",") != "playback_transcode 8192x4096,playback_transcode 4096x2160" {
		t.Fatalf("runs = %q; want 8K, then 4K", runs)
	}
	if class := service.PlaybackHEVCClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackTranscode); class != hwgraph.HEVC4K {
		t.Fatalf("transcode class = %s", class)
	}
	if class := service.PlaybackHEVCClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackEncode); class != hwgraph.HEVCNone {
		t.Fatalf("an unprobed CPU-decode graph has class %s", class)
	}
	if h264, _ := service.graphProbeResult(fakeNVIDIA, hwgraph.PlaybackTranscode); h264.HEVCClass != hwgraph.HEVCNone {
		t.Fatal("the HEVC result was written over the H.264 one")
	}
	// Cached: a second probe runs nothing.
	service.playbackHEVCProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	if len(runs) != 2 {
		t.Fatalf("a cached HEVC probe ran again: %q", runs)
	}
}

func TestHEVCProbeTooSlowEverywhereProvesNothing(t *testing.T) {
	var runs []string
	service := hevcService(t, hevcRuns(&runs, func(int64) error { return fmt.Errorf("%w: 0.4x", errBelowRealTime) }))
	ctx := context.Background()
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	result, known := service.playbackHEVCProbe(ctx, fakeNVIDIA, hwgraph.PlaybackEncode, true)
	if !known || result.Passed || result.HEVCClass != hwgraph.HEVCNone || result.Reason != "below_real_time" {
		t.Fatalf("HEVC probe = %+v", result)
	}
	if service.PlaybackHEVCClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackEncode) != hwgraph.HEVCNone {
		t.Fatal("a failed probe gave a class")
	}
}

func TestHEVCProbeStopsAfterAHungRun(t *testing.T) {
	var runs []string
	service := hevcService(t, hevcRuns(&runs, func(int64) error {
		return fmt.Errorf("%w: no output", context.DeadlineExceeded)
	}))
	ctx := context.Background()
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	if result, _ := service.playbackHEVCProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true); result.Passed ||
		len(runs) != 1 {
		t.Fatalf("result %+v after runs %q; want one run and no class", result, runs)
	}
}

func TestHEVCIsNeverProbedWithoutAPassedH264Transcode(t *testing.T) {
	var runs []string
	service := hevcService(t, func(_ context.Context, generator ffmpegGenerator, _ hwgraph.Operation, _ graphWorkload, _ string) error {
		if generator.outputCodec == transcode.CodecHEVC {
			runs = append(runs, "hevc")
			return nil
		}
		return errors.New("h264_nvenc failed")
	})
	ctx := context.Background()
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	if _, known := service.playbackHEVCProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true); known || len(runs) != 0 {
		t.Fatalf("HEVC was probed after a failed H.264 transcode: %q", runs)
	}
}

func TestHEVCProbeKeysAreApartFromH264(t *testing.T) {
	for _, operation := range []hwgraph.Operation{hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode} {
		if graphProbeKeyFor("d", fakeNVIDIA, operation, "hevc") == graphProbeKey("d", fakeNVIDIA, operation) {
			t.Fatalf("%s: HEVC and H.264 share a key", operation)
		}
	}
	if graphProbeKeyFor("d", fakeNVIDIA, hwgraph.SpriteTile, "hevc") != graphProbeKey("d", fakeNVIDIA, hwgraph.SpriteTile) {
		t.Fatal("a graph that never encodes playback got a codec in its key")
	}
}

func TestHEVCProbeEncodesAtTheClassFrameWithPlaybacksArguments(t *testing.T) {
	work := graphWorkload{transcodeFrames: hevcProbeFrames, transcodeBoxW: 8192, transcodeBoxH: 4096, realTime: true,
		hevcLevel: 60}
	nvidia := ffmpegGenerator{path: "ffmpeg", hwaccel: "cuda", device: "0"}.withOutputCodec(transcode.CodecHEVC)
	arguments, err := transcodeGraphArgs(nvidia, "in.mp4", "out.mp4", work, hwgraph.PlaybackTranscode)
	if err != nil {
		t.Fatal(err)
	}
	command := strings.Join(arguments, " ")
	for _, want := range []string{"scale_cuda=w='min(iw,8192)':h='min(ih,4096)'", "-c:v hevc_nvenc -gpu 0",
		"-profile:v main -level:v 6.0 -tag:v hvc1", "-progress pipe:1 -nostats", "-frames:v 60"} {
		if !strings.Contains(command, want) {
			t.Errorf("HEVC probe command lacks %q: %s", want, command)
		}
	}
	software := ffmpegGenerator{path: "ffmpeg"}.withOutputCodec(transcode.CodecHEVC)
	if _, err := transcodeGraphArgs(software, "in.mp4", "out.mp4", work, hwgraph.PlaybackTranscode); err == nil {
		t.Fatal("software was probed for HEVC")
	}
}

func TestProgressSpeedReadsTheLastReport(t *testing.T) {
	if speed, ok := progressSpeed([]byte("frame=30\nspeed=0.5x\nprogress=continue\nframe=60\nspeed=1.25x\nprogress=end\n")); !ok ||
		speed != 1.25 {
		t.Fatalf("speed = %v %t", speed, ok)
	}
	if _, ok := progressSpeed([]byte("speed=N/A\n")); ok {
		t.Fatal("N/A read as a speed")
	}
}

// hdrRuns records each HEVC run as "main|main10 operation WxH" and answers it with answer.
func hdrRuns(runs *[]string, layouts *[]videoLayout, answer func(hdr bool, width int64) error) graphRunner {
	return func(_ context.Context, generator ffmpegGenerator, operation hwgraph.Operation, work graphWorkload, _ string) error {
		if generator.outputCodec != transcode.CodecHEVC {
			return nil
		}
		profile := "main"
		if generator.hdr {
			profile = "main10"
			*layouts = append(*layouts, work.layout)
		}
		*runs = append(*runs, fmt.Sprintf("%s %s %dx%d", profile, operation, work.transcodeBoxW, work.transcodeBoxH))
		return answer(generator.hdr, work.transcodeBoxW)
	}
}

func TestHEVCHDRProbeProvesMain10InTheDevicesCurrentMode(t *testing.T) {
	var runs []string
	var layouts []videoLayout
	service := hevcService(t, hdrRuns(&runs, &layouts, func(hdr bool, width int64) error {
		if hdr && width == 8192 {
			return fmt.Errorf("%w: 0.7x", errBelowRealTime)
		}
		return nil
	}))
	ctx := context.Background()
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	service.playbackHEVCProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	result, known := service.playbackHEVCHDRProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	if !known || !result.Passed || result.HEVCClass != hwgraph.HEVC4K || result.EncodeMode != hwgraph.DefaultEncodeMode {
		t.Fatalf("Main10 probe = %+v known %t", result, known)
	}
	if strings.Join(runs, ",") != "main playback_transcode 8192x4096,main10 playback_transcode 8192x4096,"+
		"main10 playback_transcode 4096x2160" {
		t.Fatalf("runs = %q; want Main at 8K, then Main10 at 8K and 4K", runs)
	}
	for _, layout := range layouts {
		if layout.pixelFormat != "yuv420p10le" || layout.profile != "Main 10" || layout.codec != transcode.CodecHEVC {
			t.Fatalf("Main10 probe decoded %+v; want a 10-bit HEVC Main 10 clip", layout)
		}
	}
	if class := service.PlaybackHEVCClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackTranscode); class != hwgraph.HEVC8K {
		t.Fatalf("HEVC class = %s; the Main10 probe changed it", class)
	}
	if class := service.PlaybackHEVCHDRClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackTranscode); class != hwgraph.HEVC4K {
		t.Fatalf("Main10 class = %s; want 4K", class)
	}
	if class := service.PlaybackHEVCHDRClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackEncode); class != hwgraph.HEVCNone {
		t.Fatalf("an unprobed CPU-decode graph has Main10 class %s", class)
	}
	// Cached: a second probe runs nothing.
	service.playbackHEVCHDRProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	if len(runs) != 3 {
		t.Fatalf("a cached Main10 probe ran again: %q", runs)
	}

	// A Main10 result from another encoder mode proves nothing in the current one.
	key := graphProbeKeyFor("build-a", fakeNVIDIA, hwgraph.PlaybackTranscode, transcode.ProbeHEVCHDR)
	stale := result
	stale.EncodeMode = "another-mode"
	service.graphs.replaceDevice([]string{key}, map[string]GraphProbe{key: stale})
	if class := service.PlaybackHEVCHDRClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackTranscode); class != hwgraph.HEVCNone {
		t.Fatalf("Main10 class from another mode = %s", class)
	}
	service.graphs.replaceDevice([]string{key}, map[string]GraphProbe{key: result})

	// Main10 needs the device's HEVC proof as well.
	hevcKey := graphProbeKeyFor("build-a", fakeNVIDIA, hwgraph.PlaybackTranscode, transcode.CodecHEVC)
	service.graphs.replaceDevice([]string{hevcKey}, map[string]GraphProbe{hevcKey: {Reason: "below_real_time",
		At: result.At, EncodeMode: hwgraph.DefaultEncodeMode}})
	if class := service.PlaybackHEVCHDRClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackTranscode); class != hwgraph.HEVCNone {
		t.Fatalf("Main10 class without an HEVC proof = %s", class)
	}
}

func TestHEVCHDRIsNeverProbedWithoutAPassedHEVCProbe(t *testing.T) {
	var runs []string
	var layouts []videoLayout
	service := hevcService(t, hdrRuns(&runs, &layouts, func(hdr bool, _ int64) error {
		if !hdr {
			return fmt.Errorf("%w: 0.4x", errBelowRealTime)
		}
		return nil
	}))
	ctx := context.Background()
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackEncode, true)
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	service.playbackHEVCProbe(ctx, fakeNVIDIA, hwgraph.PlaybackEncode, true)
	if _, known := service.playbackHEVCHDRProbe(ctx, fakeNVIDIA, hwgraph.PlaybackEncode, true); known || len(layouts) != 0 {
		t.Fatalf("Main10 was probed after HEVC failed: %q", runs)
	}
	if class := service.PlaybackHEVCHDRClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackEncode); class != hwgraph.HEVCNone {
		t.Fatalf("Main10 class = %s", class)
	}
}

func TestHEVCHDRIsNeverProbedOnV4L2M2M(t *testing.T) {
	arm := Capability{Backend: "v4l2m2m", DeviceID: "v4l2m2m-soc", RuntimeSelector: "system-v4l2m2m"}
	var runs []string
	var layouts []videoLayout
	service := hevcServiceOn(t, arm, hdrRuns(&runs, &layouts, func(bool, int64) error { return nil }))
	ctx := context.Background()
	service.graphProbePassed(ctx, arm, hwgraph.PlaybackTranscode, true)
	service.playbackHEVCProbe(ctx, arm, hwgraph.PlaybackTranscode, true)
	if class := service.PlaybackHEVCClass("v4l2m2m", arm.RuntimeSelector, hwgraph.PlaybackTranscode); class == hwgraph.HEVCNone {
		t.Fatal("setup: the v4l2m2m HEVC probe should have passed")
	}
	if _, known := service.playbackHEVCHDRProbe(ctx, arm, hwgraph.PlaybackTranscode, true); known || len(layouts) != 0 {
		t.Fatalf("v4l2m2m was probed for Main10: %q", runs)
	}
	if class := service.PlaybackHEVCHDRClass("v4l2m2m", arm.RuntimeSelector, hwgraph.PlaybackTranscode); class != hwgraph.HEVCNone {
		t.Fatalf("v4l2m2m Main10 class = %s", class)
	}
}

func TestHEVCHDRProbeEncodesMain10WithPlaybacksHDRArguments(t *testing.T) {
	work := hevcProbeWork("in.mp4", hwgraph.HEVC4K, true)
	for _, test := range []struct {
		hwaccel, device, scale string
	}{
		{"cuda", "0", "scale_cuda=w='min(iw,4096)':h='min(ih,2160)'"},
		{"vaapi", "/dev/dri/renderD128", "scale_vaapi=w='min(iw,4096)':h='min(ih,2160)'"},
		{"qsv", "/dev/dri/renderD128", "vpp_qsv=w='trunc(min(min(iw,4096),min(ih,2160)*iw/ih)/2)*2'"},
	} {
		generator := ffmpegGenerator{path: "ffmpeg", hwaccel: test.hwaccel, device: test.device}.
			withOutputCodec(transcode.CodecHEVC).withHDR().withSourceLayout(work.layout)
		if !generator.playbackGraph(hwgraph.PlaybackTranscode).Resident() {
			t.Fatalf("%s: setup: the 10-bit transcode graph should keep frames on the device", test.hwaccel)
		}
		arguments, err := transcodeGraphArgs(generator, "in.mp4", "out.mp4", work, hwgraph.PlaybackTranscode)
		if err != nil {
			t.Fatalf("%s: %v", test.hwaccel, err)
		}
		command := strings.Join(arguments, " ")
		frames := strings.Join(transcode.HDRFrameFilters("hdr10"), ",")
		for _, want := range []string{"-vf " + frames + "," + test.scale, "format=p010", "-profile:v main10",
			"-color_primaries bt2020 -color_trc smpte2084 -colorspace bt2020nc", "-bsf:v dovi_rpu=strip=1",
			"-progress pipe:1 -nostats", "-frames:v 60"} {
			if !strings.Contains(command, want) {
				t.Errorf("%s Main10 probe command lacks %q: %s", test.hwaccel, want, command)
			}
		}
		if strings.Contains(command, "-profile:v main ") || strings.Contains(command, "format=nv12") {
			t.Errorf("%s Main10 probe command keeps 8-bit output: %s", test.hwaccel, command)
		}
	}
}

func TestHEVCHDRProbeClipIsTenBitPQ(t *testing.T) {
	scratch := t.TempDir()
	log := filepath.Join(scratch, "commands")
	t.Setenv("VELVET_TEST_HEVC_LOG", log)
	ffmpeg := fakeFFmpeg(t, `
echo "$*" >> "$VELVET_TEST_HEVC_LOG"
for output do :; done
touch "$output"
`)
	prober := newGraphProber(ffmpeg, "ffprobe", scratch)
	t.Cleanup(func() { _ = prober.close() })
	ctx := context.Background()
	main, err := prober.hevcWorkload(ctx, hwgraph.HEVC4K, false)
	if err != nil {
		t.Fatal(err)
	}
	main10, err := prober.hevcWorkload(ctx, hwgraph.HEVC4K, true)
	if err != nil {
		t.Fatal(err)
	}
	if main.input == main10.input || main.layout.profile != "Main" || main10.layout.profile != "Main 10" ||
		main10.layout.pixelFormat != "yuv420p10le" || main10.hevcLevel != hevcProbeLevels[hwgraph.HEVC4K] ||
		main10.transcodeFrames != main.transcodeFrames {
		t.Fatalf("clips: Main %+v, Main10 %+v", main, main10)
	}
	if _, err := prober.hevcWorkload(ctx, hwgraph.HEVC4K, true); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	commands := strings.Split(strings.TrimSpace(string(written)), "\n")
	if len(commands) != 2 {
		t.Fatalf("made %d clips; want one per class and bit depth: %q", len(commands), commands)
	}
	for _, want := range []string{"-pix_fmt yuv420p10le",
		"-x265-params log-level=error:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc",
		"-vf setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc", "-frames:v 60"} {
		if !strings.Contains(commands[1], want) {
			t.Errorf("Main10 clip command lacks %q: %s", want, commands[1])
		}
	}
	if !strings.Contains(commands[0], "-pix_fmt yuv420p ") || strings.Contains(commands[0], "setparams") {
		t.Errorf("Main clip command changed: %s", commands[0])
	}
}

func TestMain10OutputCheckRequiresTheMain10Profile(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	directory := t.TempDir()
	shape := videoShape{codec: transcode.CodecHEVC, profile: "Main 10", maxWidth: 320, maxHeight: 180, minFrames: 2}
	for _, test := range []struct {
		pixelFormat string
		pass        bool
	}{{"yuv420p10le", true}, {"yuv420p", false}} {
		output := filepath.Join(directory, test.pixelFormat+".mp4")
		if result, err := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25",
			"-frames:v", "2", "-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "log-level=error",
			"-pix_fmt", test.pixelFormat, "-y", output).CombinedOutput(); err != nil {
			t.Skipf("libx265 unavailable: %v %s", err, result)
		}
		if err := requireVideo(context.Background(), ffprobe, output, shape); (err == nil) != test.pass {
			t.Errorf("%s output check = %v; want pass %t", test.pixelFormat, err, test.pass)
		}
	}
}

// A worker-configured service proves HEVC but runs no Main10 probe, at startup or on a refresh.
func TestSkipMain10ProbeRunsNoMain10Probes(t *testing.T) {
	ctx := context.Background()
	service, planner := newTwoDeviceService(t, Config{SkipMain10Probe: true})
	planner.devices = []Capability{fakeNVIDIA}
	fake := &fakeProber{}
	prober := fake.install(t, service)
	service.probeDevice(ctx, planner.devices)
	if err := service.ReprobeDevices(ctx); err != nil {
		t.Fatal(err)
	}
	prober.warming.Wait()
	for _, operation := range hevcPlaybackOperations {
		base := "nvidia/" + string(operation) + "/hevc"
		if runs := fake.count(base); runs == 0 {
			t.Errorf("%s: no HEVC probe ran", operation)
		}
		if runs := fake.count(base + "/hdr"); runs != 0 {
			t.Errorf("%s: %d Main10 probes ran", operation, runs)
		}
		if _, known := prober.cached(graphProbeKeyFor(planner.digest, fakeNVIDIA, operation, transcode.ProbeHEVCHDR)); known {
			t.Errorf("%s: a Main10 result was recorded", operation)
		}
	}
}

// The Main10 probe starts at the HEVC class: a 4K HEVC device never tries Main10 at 8K.
func TestHEVCHDRProbeStartsAtTheProvenHEVCClass(t *testing.T) {
	var runs []string
	var layouts []videoLayout
	service := hevcService(t, hdrRuns(&runs, &layouts, func(hdr bool, width int64) error {
		if !hdr && width == 8192 {
			return fmt.Errorf("%w: 0.8x", errBelowRealTime)
		}
		return nil
	}))
	ctx := context.Background()
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	service.playbackHEVCProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	result, _ := service.playbackHEVCHDRProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	if !result.Passed || result.HEVCClass != hwgraph.HEVC4K {
		t.Fatalf("Main10 probe = %+v; want 4K", result)
	}
	if strings.Join(runs, ",") != "main playback_transcode 8192x4096,main playback_transcode 4096x2160,"+
		"main10 playback_transcode 4096x2160" {
		t.Fatalf("runs = %q; want Main10 tried at 4K only", runs)
	}
	if class := service.PlaybackHEVCHDRClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackTranscode); class != hwgraph.HEVC4K {
		t.Fatalf("Main10 class = %s; want 4K", class)
	}
}

// A Main10 class is never larger than the device's HEVC class.
func TestHEVCHDRClassNeverExceedsTheHEVCClass(t *testing.T) {
	var runs []string
	var layouts []videoLayout
	service := hevcService(t, hdrRuns(&runs, &layouts, func(bool, int64) error { return nil }))
	ctx := context.Background()
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	hevc, _ := service.playbackHEVCProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	main10, _ := service.playbackHEVCHDRProbe(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	if hevc.HEVCClass != hwgraph.HEVC8K || main10.HEVCClass != hwgraph.HEVC8K {
		t.Fatalf("setup: HEVC %s, Main10 %s; want both 8K", hevc.HEVCClass, main10.HEVCClass)
	}
	// HEVC is later re-proved at 4K while the 8K Main10 result remains.
	hevcKey := graphProbeKeyFor("build-a", fakeNVIDIA, hwgraph.PlaybackTranscode, transcode.CodecHEVC)
	hevc.HEVCClass = hwgraph.HEVC4K
	service.graphs.replaceDevice([]string{hevcKey}, map[string]GraphProbe{hevcKey: hevc})
	if class := service.PlaybackHEVCHDRClass("nvidia", fakeNVIDIA.RuntimeSelector, hwgraph.PlaybackTranscode); class != hwgraph.HEVC4K {
		t.Fatalf("Main10 class = %s with a 4K HEVC class; want 4K", class)
	}
}
