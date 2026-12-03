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

// requireHardwareEnv makes a host without a sensed GPU fail the real-GPU
// tests instead of skipping them (hardware runners set it, as for the Stash
// parity goldens), so the pHash parity proof can never be skipped silently.
const requireHardwareEnv = "VELVET_STASH_PARITY_REQUIRE_HARDWARE"

// skipUnlessHardwareRequired skips, or fails on a host that must prove the
// GPU path.
func skipUnlessHardwareRequired(t *testing.T, format string, arguments ...any) {
	t.Helper()
	if os.Getenv(requireHardwareEnv) != "" {
		t.Fatalf(requireHardwareEnv+" is set: "+format, arguments...)
	}
	t.Skipf(format+" (set "+requireHardwareEnv+" on hardware runners to require it)", arguments...)
}

// realHardwareGenerator is a generator on this host's first sensed GPU, or
// a skip when it has none (the CI hosts): only real hardware proves a graph.
func realHardwareGenerator(t *testing.T) (ffmpegGenerator, string) {
	t.Helper()
	ffmpeg, ffmpegErr := exec.LookPath("ffmpeg")
	ffprobe, ffprobeErr := exec.LookPath("ffprobe")
	if ffmpegErr != nil || ffprobeErr != nil {
		skipUnlessHardwareRequired(t, "ffmpeg and ffprobe are not installed")
	}
	planner := newFFmpegPlanner(ffmpeg, ffprobe)
	devices, err := planner.SensedDevices(context.Background())
	if err != nil || len(devices) == 0 {
		skipUnlessHardwareRequired(t, "no hardware video device on this host (%v)", err)
	}
	build, _ := planner.GraphBuild()
	device := devices[0]
	return ffmpegGenerator{path: ffmpeg, probePath: ffprobe, hwaccel: hwgraph.HWAccel(hwgraph.Backend(device.Backend)),
		device: device.RuntimeSelector, build: &build}, ffmpeg
}

// Every operation's graph runs on this host's real GPU, through
// the same builders and probe the jobs use (VideoToolbox on the owner's Mac).
func TestEveryGraphRunsOnTheRealGPU(t *testing.T) {
	generator, ffmpeg := realHardwareGenerator(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	directory := t.TempDir()
	work, err := syntheticWorkload(ctx, ffmpeg, filepath.Join(directory, "probe.mp4"), "640x320", probeFrames, true)
	if err != nil {
		t.Fatal(err)
	}
	work.probe = true
	for _, operation := range hwgraph.Operations {
		graph := generator.graph(operation)
		if err := runGraphOperation(ctx, generator, operation, work, t.TempDir()); err != nil {
			t.Errorf("%s %s (decode=%s scale=%s): %v", graph.Backend, operation, graph.Decode, graph.Scale, err)
		}
	}
}

// On a host with a
// real GPU, a fingerprint generated with a generator configured for that GPU
// never decodes a frame on it (every grab, through a logging wrapper around
// the real FFmpeg, runs without -hwaccel) and equals the software reference
// (Stash's values) bit for bit, on 8-bit H.264, 10-bit HEVC and HEVC Main 10
// holding 8-bit samples. Each layout has its own deadline.
func TestHardwarePHashEqualsTheSoftwareReference(t *testing.T) {
	generator, ffmpeg := realHardwareGenerator(t)
	for _, test := range []struct {
		name, codec, pixelFormat, profile string
		encoder                           []string
		// main10Eight rewrites an 8-bit Main stream's profile to Main 10.
		main10Eight bool
	}{
		{"8-bit H.264", "h264", "yuv420p", "High", []string{"-c:v", "libx264", "-profile:v", "high"}, false},
		{"10-bit HEVC", "hevc", "yuv420p10le", "Main 10", []string{"-c:v", "libx265", "-x265-params", "log-level=error"}, false},
		{"HEVC Main 10 with 8-bit samples", "hevc", "yuv420p", "Main 10",
			[]string{"-c:v", "libx265", "-x265-params", "log-level=error"}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
			defer cancel()
			input := filepath.Join(t.TempDir(), "source.mp4")
			arguments := append([]string{"-nostdin", "-v", "error", "-f", "lavfi", "-i",
				"testsrc2=size=1920x960:rate=30:duration=12", "-f", "lavfi", "-i", "mandelbrot=size=1920x960:rate=30",
				"-filter_complex", "[0:v][1:v]blend=all_mode=addition,format=" + test.pixelFormat, "-t", "12", "-g", "60"},
				test.encoder...)
			encoded := input
			if test.main10Eight {
				encoded = filepath.Join(t.TempDir(), "main.hevc")
				arguments = append(arguments, "-f", "hevc")
			}
			if output, err := exec.CommandContext(ctx, ffmpeg, append(arguments, "-y", encoded)...).CombinedOutput(); err != nil {
				if strings.Contains(string(output), "Unknown encoder") {
					skipUnlessHardwareRequired(t, "this FFmpeg cannot encode the %s source: %s", test.name, output)
				}
				t.Fatalf("make source: %v %s", err, output)
			}
			if test.main10Eight {
				relabelHEVCMain10(t, ctx, ffmpeg, encoded, input)
			}
			layout := probeVideoLayout(ctx, filepath.Join(filepath.Dir(ffmpeg), "ffprobe"), input)
			if layout.codec != test.codec || layout.profile != test.profile || layout.pixelFormat != test.pixelFormat {
				t.Fatalf("source layout = %+v; want %s %s %s", layout, test.codec, test.profile, test.pixelFormat)
			}
			source := stashPHashSource{duration: 12, layout: videoLayout{codec: test.codec,
				pixelFormat: test.pixelFormat, profile: test.profile, width: 1920, height: 960}}
			reference, err := ffmpegGenerator{path: ffmpeg}.sampleStashVideoPHash(ctx, input, source)
			if err != nil {
				t.Fatalf("software reference: %v", err)
			}
			// The GPU-configured generator runs the real FFmpeg through a
			// wrapper that logs every call's arguments.
			shim, calls := loggingFFmpeg(t, ffmpeg)
			gpu := generator
			gpu.path = shim
			output := filepath.Join(t.TempDir(), "phash.json")
			if err := gpu.generateFingerprint(ctx, input, output, GenerateThumbnailParams{
				AssetType: "perceptual_fingerprint", DurationMS: 12_000, stashSource: &source}); err != nil {
				t.Fatalf("%s pHash with a %s generator: %v", test.name, generator.hwaccel, err)
			}
			document, err := readFingerprintDocument(output)
			if err != nil {
				t.Fatal(err)
			}
			if want := fmt.Sprintf("%016x", reference); document.StashVideo.Value != want {
				t.Fatalf("%s pHash = %s; want the software reference %s", test.name, document.StashVideo.Value, want)
			}
			logged := calls()
			if len(logged) != 25 {
				t.Fatalf("%s pHash ran %d grabs; want Stash's 25", test.name, len(logged))
			}
			for _, call := range logged {
				if strings.Contains(call, "-hwaccel") {
					t.Fatalf("%s pHash decoded on the %s GPU: %s", test.name, generator.hwaccel, call)
				}
			}
		})
	}
}

// relabelHEVCMain10 rewrites general_profile_idc from Main (1) to Main 10
// (2) in every VPS and SPS of an 8-bit Annex B HEVC stream and remuxes it to
// output: a Main 10 stream holding 8-bit samples, which no encoder here
// writes but real files carry.
func relabelHEVCMain10(t *testing.T, ctx context.Context, ffmpeg, annexB, output string) {
	t.Helper()
	data, err := os.ReadFile(annexB)
	if err != nil {
		t.Fatal(err)
	}
	patched := 0
	for index := 0; index+7 < len(data); index++ {
		if data[index] != 0 || data[index+1] != 0 || data[index+2] != 1 {
			continue
		}
		header := index + 3
		switch {
		case data[header] == 0x40 && data[header+1] == 0x01 && data[header+6] == 0x01: // VPS
			data[header+6], patched = 0x02, patched+1
		case data[header] == 0x42 && data[header+1] == 0x01 && data[header+3] == 0x01: // SPS
			data[header+3], patched = 0x02, patched+1
		}
	}
	if patched < 2 {
		t.Fatalf("relabeled %d parameter sets; want a VPS and an SPS", patched)
	}
	relabelled := annexB + ".main10"
	if err := os.WriteFile(relabelled, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-v", "error", "-r", "30", "-f", "hevc", "-i", relabelled,
		"-c", "copy", "-tag:v", "hvc1", "-y", output).CombinedOutput(); err != nil {
		t.Fatalf("remux the relabeled stream: %v %s", err, out)
	}
}

// A thumbnail from the production planner's
// hardware generator learns its source's layout, so a 10-bit HEVC cover
// frame is copied off its p010 surface rather than requesting nv12
// ("Invalid output format nv12 for hwframe download" on VideoToolbox).
func TestPlannerHardwareThumbnailOfTenBitHEVC(t *testing.T) {
	ffmpeg, ffmpegErr := exec.LookPath("ffmpeg")
	ffprobe, ffprobeErr := exec.LookPath("ffprobe")
	if ffmpegErr != nil || ffprobeErr != nil {
		t.Skip("ffmpeg and ffprobe are not installed")
	}
	planner := newFFmpegPlanner(ffmpeg, ffprobe)
	devices, err := planner.SensedDevices(context.Background())
	if err != nil || len(devices) == 0 {
		t.Skip("no hardware video device on this host")
	}
	if _, err := planner.baseCapabilities(context.Background()); err != nil {
		t.Fatal(err)
	}
	var candidate hardwareCandidate
	for _, known := range hardwareCandidates {
		if known.backend == devices[0].Backend {
			candidate = known
		}
	}
	device, visible, _ := planner.plannedDevice(candidate, "thumbnail", nil)
	if !visible {
		t.Fatalf("sensed %s has no visible device", candidate.backend)
	}
	generator, paused := planner.hardwareGenerator(candidate, device, "thumbnail")
	if paused {
		t.Fatal("a fresh planner reports the device paused")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	input := filepath.Join(t.TempDir(), "hevc10.mp4")
	if output, err := exec.CommandContext(ctx, ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i",
		"testsrc2=size=1280x640:rate=25:duration=2", "-vf", "format=yuv420p10le", "-c:v", "libx265",
		"-x265-params", "log-level=error", "-y", input).CombinedOutput(); err != nil {
		t.Fatalf("make source: %v %s", err, output)
	}
	output := filepath.Join(t.TempDir(), "cover.jpg")
	params := GenerateThumbnailParams{AssetType: "thumbnail", Width: 320, Height: 180, TimestampMS: 1_000}
	if err := generator.Generate(ctx, input, output, params); err != nil {
		t.Fatalf("%s cover frame of 10-bit HEVC: %v", candidate.backend, err)
	}
	if err := validateThumbnail(output, params); err != nil {
		t.Fatal(err)
	}
}

// loggingFFmpeg is a wrapper around ffmpeg that logs each call's arguments
// and runs it unchanged; calls returns the logged calls.
func loggingFFmpeg(t *testing.T, ffmpeg string) (string, func() []string) {
	t.Helper()
	directory := t.TempDir()
	log := filepath.Join(directory, "calls.log")
	path := filepath.Join(directory, "ffmpeg")
	script := "#!/bin/sh\necho \"$*\" >> " + log + "\nexec " + ffmpeg + " \"$@\"\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, func() []string {
		payload, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSpace(string(payload)), "\n")
	}
}

// TestHEVCProbeRunsOnTheRealGPU proves the probe opens the hardware encoder and can measure its speed.
func TestHEVCProbeRunsOnTheRealGPU(t *testing.T) {
	generator, ffmpeg := realHardwareGenerator(t)
	prober := newGraphProber(ffmpeg, generator.probePath, t.TempDir())
	t.Cleanup(func() { _ = prober.close() })
	class, err := prober.runHEVCClasses(context.Background(), generator.withOutputCodec(transcode.CodecHEVC),
		hwgraph.PlaybackTranscode)
	if err != nil && !errors.Is(err, errBelowRealTime) {
		t.Fatalf("HEVC probe failed for a reason other than speed: %v", err)
	}
	t.Logf("HEVC size class on %s: %s", generator.hwaccel, class)
}
