package generatedassets

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

func TestPlaybackEncodeProbeDecodesOnTheCPUAndUploadsToTheEncoder(t *testing.T) {
	generator := ffmpegGenerator{path: "ffmpeg", hwaccel: "vaapi", device: "/dev/dri/renderD128"}
	arguments, err := transcodeGraphArgs(generator, "in.mp4", "out.mp4", graphWorkload{transcodeFrames: 2},
		hwgraph.PlaybackEncode)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Join(arguments, " ")
	for _, want := range []string{"-init_hw_device vaapi=velvet:", "-filter_hw_device velvet", "hwupload", "-c:v h264_vaapi"} {
		if !strings.Contains(line, want) {
			t.Fatalf("missing %q in %q", want, line)
		}
	}
	if strings.Contains(line, "-hwaccel ") {
		t.Fatalf("CPU-decode probe asked for a hardware decode: %q", line)
	}
}

func TestUnprobedCPUDecodeIsNotReady(t *testing.T) {
	service := &Service{} // no probes have run
	if service.CPUDecodePlaybackReady("vaapi", "/dev/dri/renderD128") {
		t.Fatal("an unprobed CPU-decode graph counted as ready")
	}
	if service.CPUDecodePlaybackReady("software", "") {
		t.Fatal("software counted as a CPU-decode GPU encoder")
	}
}

// Readiness is the device's own PlaybackEncode result: unprobed (with a
// prober in place) is not ready, a pass is, a failure is not, and another
// device's pass says nothing.
func TestCPUDecodeReadyFollowsItsOwnProbe(t *testing.T) {
	captureWarnings(t)
	service, _ := newTwoDeviceService(t, Config{})
	fake := &fakeProber{fail: map[string]bool{"nvidia/playback_encode": true}}
	fake.install(t, service)
	ctx := context.Background()
	if service.CPUDecodePlaybackReady("vaapi", fakeIntel.RuntimeSelector) {
		t.Fatal("an unprobed device counted as ready")
	}
	if !service.graphProbePassed(ctx, fakeIntel, hwgraph.PlaybackEncode, true) {
		t.Fatal("the Intel CPU-decode probe failed")
	}
	if !service.CPUDecodePlaybackReady("vaapi", fakeIntel.RuntimeSelector) {
		t.Fatal("a passed CPU-decode probe is not ready")
	}
	if service.CPUDecodePlaybackReady("vaapi", "/dev/dri/renderD129") {
		t.Fatal("another node counted as ready")
	}
	if service.CPUDecodePlaybackReady("cuda", fakeNVIDIA.RuntimeSelector) {
		t.Fatal("the unprobed NVIDIA card counted as ready")
	}
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackEncode, true)
	if service.CPUDecodePlaybackReady("cuda", fakeNVIDIA.RuntimeSelector) {
		t.Fatal("a failed CPU-decode probe counted as ready")
	}
	// A probe started in the background is never assumed to pass.
	service2, _ := newTwoDeviceService(t, Config{})
	(&fakeProber{}).install(t, service2)
	if service2.graphProbePassed(ctx, fakeIntel, hwgraph.PlaybackEncode, false) {
		t.Fatal("an unprobed CPU-decode graph was offered before its probe")
	}
}

// Startup probing runs the CPU-decode probe after playback's transcode, on
// every device playback may use (whatever the background pin). Its failure
// pauses nothing, leaves every other graph alone, and does not keep the
// device from counting as healthy: it only makes the fallback not ready.
func TestAFailedPlaybackEncodeProbeOnlyWithholdsTheFallback(t *testing.T) {
	logs := captureWarnings(t)
	for _, pin := range []hwgraph.DeviceSelector{{}, {Backend: hwgraph.Software}} {
		t.Run(fmt.Sprintf("pin %q", pin.Backend), func(t *testing.T) {
			shared := hardwarestall.New(0)
			service, planner := newTwoDeviceService(t, Config{HardwareStall: shared, BackgroundDevice: pin})
			planner.devices = []Capability{fakeIntel}
			var mu sync.Mutex
			var order []hwgraph.Operation
			fake := &fakeProber{fail: map[string]bool{"vaapi/playback_encode": true}}
			prober := fake.install(t, service)
			run := prober.run
			prober.run = func(ctx context.Context, generator ffmpegGenerator, operation hwgraph.Operation,
				work graphWorkload, directory string) error {
				if generator.outputCodec != transcode.CodecHEVC {
					mu.Lock()
					order = append(order, operation)
					mu.Unlock()
				}
				return run(ctx, generator, operation, work, directory)
			}
			key := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
			service.WarmGraphProbes(context.Background())
			waitFor(t, func() bool { return shared.DeviceRecovered(key) })
			_ = service.CloseGraphProbes() // waits for the warm-up's probes

			if fake.count("vaapi/playback_encode") != 1 {
				t.Fatalf("the CPU-decode probe ran %d times; want once", fake.count("vaapi/playback_encode"))
			}
			transcodeAt, encodeAt := -1, -1
			for index, operation := range order {
				switch operation {
				case hwgraph.PlaybackTranscode:
					transcodeAt = index
				case hwgraph.PlaybackEncode:
					encodeAt = index
				}
			}
			if transcodeAt < 0 || encodeAt < transcodeAt {
				t.Fatalf("probe order %v; want playback_transcode before playback_encode", order)
			}
			if shared.Open(key) || len(shared.State().Open) != 0 {
				t.Fatalf("a failed CPU-decode probe paused the device: %+v", shared.State())
			}
			if !shared.DeviceRecovered(key) {
				t.Fatal("a failed CPU-decode probe kept the device from counting as healthy")
			}
			if !service.graphProbePassed(context.Background(), fakeIntel, hwgraph.PlaybackTranscode, false) {
				t.Fatal("a failed CPU-decode probe disabled playback's transcode")
			}
			if service.CPUDecodePlaybackReady("vaapi", fakeIntel.RuntimeSelector) {
				t.Fatal("a failed CPU-decode probe counted as ready")
			}
			// One line for the operator, keyed by the device's stable key.
			line := ""
			for _, candidate := range strings.Split(logs.String(), "\n") {
				if strings.Contains(candidate, "CPU-decode playback probe failed") {
					line = candidate
				}
			}
			for _, want := range []string{"backend=vaapi", "device=" + key, "passed=false", "reason=probe_failed",
				"encode_mode=default"} {
				if !strings.Contains(line, want) {
					t.Fatalf("CPU-decode probe log line %q lacks %q", line, want)
				}
			}
		})
	}
}

// A CPU-decode probe that produces nothing in time never pauses the device
// (playback's own transcode probe answers for the encoder); the same hang
// in playback's transcode probe still does.
func TestATimedOutPlaybackEncodeProbeNeverPausesTheDevice(t *testing.T) {
	captureWarnings(t)
	for _, test := range []struct {
		operation hwgraph.Operation
		paused    bool
	}{{hwgraph.PlaybackEncode, false}, {hwgraph.PlaybackTranscode, true}} {
		t.Run(string(test.operation), func(t *testing.T) {
			shared := hardwarestall.New(0)
			service, _ := newTwoDeviceService(t, Config{HardwareStall: shared})
			prober := (&fakeProber{}).install(t, service)
			prober.timeout = 100 * time.Millisecond
			prober.run = func(ctx context.Context, _ ffmpegGenerator, operation hwgraph.Operation, _ graphWorkload,
				_ string) error {
				if operation == test.operation {
					<-ctx.Done() // a wedged run: no output from one frame
					return ctx.Err()
				}
				return nil
			}
			ctx := context.Background()
			if test.operation == hwgraph.PlaybackEncode &&
				!service.graphProbePassed(ctx, fakeIntel, hwgraph.PlaybackTranscode, true) {
				t.Fatal("the playback transcode probe failed")
			}
			if service.graphProbePassed(ctx, fakeIntel, test.operation, true) {
				t.Fatal("a wedged probe passed")
			}
			result, _ := service.graphProbeResult(fakeIntel, test.operation)
			key := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
			if result.Reason != "probe_timeout" || shared.Open(key) != test.paused {
				t.Fatalf("result %+v, paused %t; want a probe_timeout, paused %t", result, shared.Open(key), test.paused)
			}
			if test.operation == hwgraph.PlaybackEncode {
				if !service.graphProbePassed(ctx, fakeIntel, hwgraph.PlaybackTranscode, false) {
					t.Fatal("a wedged CPU-decode probe disabled playback's transcode")
				}
				if service.CPUDecodePlaybackReady("vaapi", fakeIntel.RuntimeSelector) {
					t.Fatal("a wedged CPU-decode probe counted as ready")
				}
			}
		})
	}
}

// The checks that pause a device again never run the CPU-decode probe: a
// playback stall rechecks playback's transcode, and a device back from its
// cooldown recovers even when its CPU-decode graph now fails.
func TestRechecksNeverPauseADeviceOverItsCPUDecodeGraph(t *testing.T) {
	captureWarnings(t)
	if graph, ok := stallGraphOperation(graphStallOperation(hwgraph.PlaybackEncode)); !ok ||
		graph != hwgraph.PlaybackTranscode {
		t.Fatalf("a playback stall rechecks %q; want playback_transcode", graph)
	}

	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	shared := hardwarestall.New(30 * time.Minute)
	shared.SetClock(func() time.Time { return now })
	service, planner := newTwoDeviceService(t, Config{HardwareStall: shared})
	planner.devices = []Capability{fakeIntel}
	fake := &fakeProber{fail: map[string]bool{}}
	fake.install(t, service)
	shared.SetRecoveryCheck(service.checkDeviceRecovered)
	ctx := context.Background()
	for _, operation := range []hwgraph.Operation{hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode} {
		if !service.graphProbePassed(ctx, fakeIntel, operation, true) {
			t.Fatalf("the %s probe failed", operation)
		}
	}
	fake.mu.Lock()
	fake.fail["vaapi/playback_encode"] = true
	fake.mu.Unlock()
	key := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)

	service.checkDeviceAfterFileStall(hardwarestall.Stall{Device: key, Backend: "vaapi",
		Operation: hardwarestall.OperationPlaybackTranscode, Trigger: hardwarestall.TriggerStallTimeout,
		File: hardwarestall.File{BlobID: "blob-8k"}})
	if shared.Open(key) {
		t.Fatalf("a playback stall's recheck paused the device: %+v", shared.State())
	}
	if fake.count("vaapi/playback_encode") != 1 || fake.count("vaapi/playback_transcode") != 2 {
		t.Fatalf("a playback stall's recheck ran %v; want playback_transcode again and not playback_encode", fake.runs)
	}

	for _, blob := range []string{"blob-a", "blob-b", "blob-c"} {
		shared.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: key, Backend: "vaapi",
			Trigger: hardwarestall.TriggerStallTimeout, Operation: hardwarestall.OperationPlaybackTranscode,
			File: hardwarestall.File{BlobID: blob}})
	}
	shared.Wait()
	if !shared.Open(key) {
		t.Fatal("three files did not pause the device")
	}
	now = now.Add(31 * time.Minute)
	shared.Open(key)
	shared.Wait()
	if shared.Open(key) || !shared.DeviceRecovered(key) {
		t.Fatalf("after the cooldown: open %t, recovered %t; a failing CPU-decode graph held the device back",
			shared.Open(key), shared.DeviceRecovered(key))
	}
}

// The CPU-decode probe encodes in the mode playback's transcode probe
// chose, as playback would; it never tries modes of its own.
func TestPlaybackEncodeProbeUsesTheTranscodeProbesMode(t *testing.T) {
	captureWarnings(t)
	service, planner := newTwoDeviceService(t, Config{})
	planner.devices = []Capability{fakeQSV}
	prober := (&fakeProber{}).install(t, service)
	var mu sync.Mutex
	modes := map[hwgraph.Operation][]string{}
	prober.run = func(_ context.Context, generator ffmpegGenerator, operation hwgraph.Operation, _ graphWorkload,
		_ string) error {
		if generator.outputCodec != transcode.CodecHEVC {
			mu.Lock()
			modes[operation] = append(modes[operation], generator.encodeMode)
			mu.Unlock()
		}
		if operation == hwgraph.PlaybackTranscode && generator.encodeMode != "low_power_on" {
			return fmt.Errorf("%w: refused", errEncoderOpen)
		}
		if operation == hwgraph.PlaybackEncode && generator.encodeMode != "low_power_on" {
			return errors.New("the encoder's defaults do not open on this device")
		}
		return nil
	}
	service.WarmGraphProbes(context.Background())
	// Starting the probe does not mean its readiness result is recorded.
	// Finish the first pass before CloseGraphProbes cancels outstanding work.
	service.WaitGraphProbes()
	_ = service.CloseGraphProbes()
	if got := strings.Join(modes[hwgraph.PlaybackEncode], ","); got != "low_power_on" {
		t.Fatalf("the CPU-decode probe ran in %q; want low_power_on, the transcode probe's choice", got)
	}
	if !service.CPUDecodePlaybackReady("qsv", fakeQSV.RuntimeSelector) {
		t.Fatal("the CPU-decode graph is not ready in the transcode probe's mode")
	}
}

// waitFor polls done until it holds, failing after five seconds.
func waitFor(t *testing.T, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for the probes")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The device report, an API response whose graph operations are a closed
// set (at most seven), never lists the internal CPU-decode graph, on a GPU
// or on the software row, probed or not.
func TestTheDeviceReportNeverListsTheCPUDecodeGraph(t *testing.T) {
	captureWarnings(t)
	service, _ := newTwoDeviceService(t, Config{})
	(&fakeProber{}).install(t, service)
	for _, capability := range []Capability{fakeIntel, fakeNVIDIA} {
		for _, operation := range []hwgraph.Operation{hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode} {
			if !service.graphProbePassed(context.Background(), capability, operation, true) {
				t.Fatalf("%s %s probe failed", capability.Backend, operation)
			}
		}
	}
	devices, err := service.MediaDevices(context.Background())
	if err != nil || len(devices) != 3 {
		t.Fatalf("devices = %+v, %v", devices, err)
	}
	for _, device := range devices {
		if len(device.Graphs) > 7 {
			t.Fatalf("%s lists %d graphs; the API allows at most 7", device.Backend, len(device.Graphs))
		}
		for _, graph := range device.Graphs {
			if graph.Operation == string(hwgraph.PlaybackEncode) {
				t.Fatalf("%s lists the internal CPU-decode graph", device.Backend)
			}
		}
	}
}

// A CPU-decode pass counts only in the encoder mode playback uses now. When
// a recheck of playback's transcode settles on another mode, the old pass is
// not ready until the CPU-decode graph passes in the new mode.
func TestCPUDecodeReadinessFollowsPlaybacksEncoderMode(t *testing.T) {
	captureWarnings(t)
	service, planner := newTwoDeviceService(t, Config{})
	planner.devices = []Capability{fakeQSV}
	prober := (&fakeProber{}).install(t, service)
	var mu sync.Mutex
	opens := "low_power_on" // the one mode this device's encoder opens in
	prober.run = func(_ context.Context, generator ffmpegGenerator, operation hwgraph.Operation, _ graphWorkload,
		_ string) error {
		mu.Lock()
		defer mu.Unlock()
		if generator.encodeMode != opens {
			return fmt.Errorf("%w: refused", errEncoderOpen)
		}
		return nil
	}
	ctx := context.Background()
	for _, operation := range []hwgraph.Operation{hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode} {
		if !service.graphProbePassed(ctx, fakeQSV, operation, true) {
			t.Fatalf("the %s probe failed", operation)
		}
	}
	if !service.CPUDecodePlaybackReady("qsv", fakeQSV.RuntimeSelector) {
		t.Fatal("the CPU-decode graph is not ready in playback's mode")
	}

	mu.Lock()
	opens = "low_power_off"
	mu.Unlock()
	key := hardwarestall.DeviceKey(fakeQSV.Backend, fakeQSV.RuntimeSelector)
	service.checkDeviceAfterFileStall(hardwarestall.Stall{Device: key, Backend: "qsv",
		Operation: hardwarestall.OperationPlaybackTranscode, Trigger: hardwarestall.TriggerStallTimeout,
		File: hardwarestall.File{BlobID: "blob-8k"}})
	if mode := service.PlaybackEncodeMode("qsv", fakeQSV.RuntimeSelector); mode != "low_power_off" {
		t.Fatalf("after the recheck playback encodes in %q; want low_power_off", mode)
	}
	if service.CPUDecodePlaybackReady("qsv", fakeQSV.RuntimeSelector) {
		t.Fatal("a CPU-decode pass in low_power_on counted as ready for playback in low_power_off")
	}

	_, digest := service.graphBuildDigest()
	prober.replaceDevice([]string{graphProbeKey(digest, fakeQSV, hwgraph.PlaybackEncode)}, nil)
	if !service.graphProbePassed(ctx, fakeQSV, hwgraph.PlaybackEncode, true) ||
		!service.CPUDecodePlaybackReady("qsv", fakeQSV.RuntimeSelector) {
		t.Fatal("the CPU-decode graph is not ready after it passed in playback's new mode")
	}
}

func TestRecheckingPlaybackKeepsTheProvenGraphUntilItHasAResult(t *testing.T) {
	captureWarnings(t)
	service, planner := newTwoDeviceService(t, Config{})
	planner.devices = []Capability{fakeIntel}
	prober := (&fakeProber{}).install(t, service)
	ctx := context.Background()
	if !service.graphProbePassed(ctx, fakeIntel, hwgraph.PlaybackTranscode, true) {
		t.Fatal("initial playback probe failed")
	}
	started, complete, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	prober.run = func(context.Context, ffmpegGenerator, hwgraph.Operation, graphWorkload, string) error {
		close(started)
		<-complete
		return errors.New("the playback graph failed")
	}
	go func() {
		defer close(done)
		service.checkDeviceAfterFileStall(hardwarestall.Stall{
			Device: hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector), Backend: fakeIntel.Backend,
			Operation: hardwarestall.OperationPlaybackTranscode,
		})
	}()
	<-started
	provenDuringRecheck := service.PlaybackTranscodeProven(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	close(complete)
	<-done
	if !provenDuringRecheck {
		t.Error("playback lost its proven graph while the recheck was running")
	}
	if service.PlaybackTranscodeProven(fakeIntel.Backend, fakeIntel.RuntimeSelector) {
		t.Error("playback kept its proven graph after the recheck failed")
	}
}

func TestRecoveryRequiresAFreshResultForEveryProvenGraph(t *testing.T) {
	captureWarnings(t)
	service, planner := newTwoDeviceService(t, Config{})
	planner.devices = []Capability{fakeIntel}
	prober := (&fakeProber{}).install(t, service)
	for _, operation := range []hwgraph.Operation{hwgraph.CoverFrame, hwgraph.PlaybackTranscode} {
		if !service.graphProbePassed(context.Background(), fakeIntel, operation, true) {
			t.Fatalf("initial %s probe failed", operation)
		}
	}
	prober.run = func(_ context.Context, _ ffmpegGenerator, operation hwgraph.Operation, _ graphWorkload, _ string) error {
		if operation == hwgraph.PlaybackTranscode {
			return errProbeAdmission
		}
		return nil
	}
	device := hardwarestall.DeviceKey(fakeIntel.Backend, fakeIntel.RuntimeSelector)
	if service.checkDeviceRecovered(device) {
		t.Fatal("a refused playback probe counted toward recovery")
	}
	if !service.PlaybackTranscodeProven(fakeIntel.Backend, fakeIntel.RuntimeSelector) {
		t.Fatal("a refused recheck discarded the last recorded result")
	}
}

// Proof is the device's own H.264 playback transcode probe: unprobed, failed or another device's pass is not.
func TestPlaybackTranscodeProvenFollowsTheDevicesOwnProbe(t *testing.T) {
	captureWarnings(t)
	service, _ := newTwoDeviceService(t, Config{})
	fake := &fakeProber{fail: map[string]bool{"nvidia/playback_transcode": true}}
	fake.install(t, service)
	ctx := context.Background()
	if service.PlaybackTranscodeProven("vaapi", fakeIntel.RuntimeSelector) {
		t.Fatal("an unprobed device counted as proven")
	}
	if !service.graphProbePassed(ctx, fakeIntel, hwgraph.PlaybackTranscode, true) {
		t.Fatal("the Intel transcode probe failed")
	}
	if !service.PlaybackTranscodeProven("vaapi", fakeIntel.RuntimeSelector) {
		t.Fatal("a passed transcode probe is not proof")
	}
	if service.PlaybackTranscodeProven("vaapi", "/dev/dri/renderD129") {
		t.Fatal("another node counted as proven")
	}
	service.graphProbePassed(ctx, fakeNVIDIA, hwgraph.PlaybackTranscode, true)
	if service.PlaybackTranscodeProven("cuda", fakeNVIDIA.RuntimeSelector) {
		t.Fatal("a failed transcode probe counted as proven")
	}
	if service.PlaybackTranscodeProven("software", "") || (&Service{}).PlaybackTranscodeProven("vaapi",
		fakeIntel.RuntimeSelector) {
		t.Fatal("software or a service without probes counted as proven")
	}
}
