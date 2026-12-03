package generatedassets

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	planner := &twoDevicePlanner{devices: []Capability{fakeNVIDIA}, digest: "build-a"}
	service := NewWithPlanner(&generatedAssetRepositoryStub{}, Config{PersistentRoot: t.TempDir(), FFmpegPath: "ffmpeg"},
		planner)
	prober := newGraphProber("ffmpeg", "ffprobe", t.TempDir())
	prober.sourceDir = t.TempDir() // the H.264 probe clip is "made"
	prober.run = run
	prober.validate = func(context.Context, ffmpegGenerator, hwgraph.Operation, graphWorkload, string) error { return nil }
	prober.hevcSource = func(_ context.Context, class hwgraph.HEVCClass) (graphWorkload, error) {
		width, height := class.Frame()
		return graphWorkload{input: "hevc.mp4", layout: videoLayout{codec: "hevc", pixelFormat: "yuv420p",
			profile: "Main", width: int(width), height: int(height)}, transcodeFrames: hevcProbeFrames,
			transcodeBoxW: width, transcodeBoxH: height, realTime: true, hevcLevel: hevcProbeLevels[class], probe: true}, nil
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
		_, _ = prober.hevcWorkload(hevcCtx, hwgraph.HEVC8K)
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
