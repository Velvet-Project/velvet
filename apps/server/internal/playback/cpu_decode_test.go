package playback

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/gpuid"
	"github.com/Velvet-Project/velvet-server/internal/gpuid/gpuidtest"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func captureFFmpeg(t *testing.T) (ffmpegPath, capturePath string) {
	t.Helper()
	capturePath = filepath.Join(t.TempDir(), "arguments.txt")
	ffmpegPath = filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> " + shellQuote(capturePath) + "\n"
	if err := os.WriteFile(ffmpegPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return ffmpegPath, capturePath
}

func capturedRuns(t *testing.T, capturePath string) []string {
	t.Helper()
	body, err := os.ReadFile(capturePath)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(body)), "\n")
}

func TestCPUDecodeRunKeepsTheGPUEncoderAndNoHardwareDecode(t *testing.T) {
	ffmpegPath, capturePath := captureFFmpeg(t)
	service := &DeliveryService{config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false"}}
	session := storage.PlaybackSession{ID: "s", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode}
	_ = service.invokeFFmpegExecutor(context.Background(), "input.mp4", t.TempDir(), session, "vaapi", decodeOnCPU)
	run := capturedRuns(t, capturePath)[0]
	for _, want := range []string{"-init_hw_device vaapi=velvet:" + intelNode, "hwupload", "h264_vaapi"} {
		if !strings.Contains(run, want) {
			t.Fatalf("missing %q: %q", want, run)
		}
	}
	if strings.Contains(run, "-hwaccel ") {
		t.Fatalf("CPU-decode run asked for a GPU decode: %q", run)
	}
}

func TestCPUDecodeIsTriedOnlyForDecodeCausesOnAProvenDevice(t *testing.T) {
	for cause, want := range map[fallbackCause]bool{
		causeDevicePaused:    false,
		causeFileQuarantined: true,
		causeDecodeSlotBusy:  true,
		causeDecodeError:     true,
		causeStalled:         true,
		causeOutputFailed:    false,
	} {
		if got := cpuDecodeFirst(cause, true); got != want {
			t.Fatalf("cause %s ready: %t; want %t", cause, got, want)
		}
		if cpuDecodeFirst(cause, false) {
			t.Fatalf("cause %s tried an unproven CPU-decode graph", cause)
		}
	}
}

func TestBusyDecodeSlotPlaysWithTheCPUDecodingAndTheGPUEncoding(t *testing.T) {
	ffmpegPath, capturePath := captureFFmpeg(t)
	// The test device has no readable vendor; read it as one whose default
	// limit bounds beyond-UHD HEVC, so the held slot really is the only one.
	breaker := intelBreaker()
	service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
		config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false", HardwareStall: breaker,
			CPUDecodeReady: func(executor, selector string) bool { return executor == "vaapi" && selector == intelNode }}}
	media := hardwarestall.Media{Codec: "hevc", Width: 7680, Height: 3840}
	device := hardwarestall.DeviceKey("vaapi", intelNode)
	held, err := breaker.DecodeSlots().AcquireInteractive(context.Background(), device,
		hardwarestall.DecodeClass(media), 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	if limits := breaker.DecodeSlots().Limits([]string{device}); len(limits) != 1 || limits[0].Limit != 1 ||
		limits[0].InUse != 1 {
		t.Fatalf("the slot is not held: %+v", limits)
	}
	plan := `{"video":{"action":"transcode","outputCodec":"h264","sourceCodec":"hevc"}}`
	_, _ = service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
		ID: "s", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode,
		RenditionWidth: 7680, RenditionHeight: 3840, StreamPlanJSON: plan})
	first := capturedRuns(t, capturePath)[0]
	if !strings.Contains(first, "h264_vaapi") || strings.Contains(first, "-hwaccel ") {
		t.Fatalf("first run should be CPU decode + GPU encode: %q", first)
	}
}

// TestBusySlotOnAStableIntelKeyPlaysWithTheCPUDecoding: the slot is keyed by
// the GPU's stable PCI key and the vendor comes from that key alone, with
// the default limits, so a second 8K HEVC playback still decodes on the CPU.
func TestBusySlotOnAStableIntelKeyPlaysWithTheCPUDecoding(t *testing.T) {
	root := t.TempDir()
	gpuidtest.DRM(t, root, "renderD128", "0000:00:02.0", "0x8086", "0xa780")
	t.Cleanup(gpuid.Use(gpuid.NewResolver(root)))
	ffmpegPath, capturePath := captureFFmpeg(t)
	breaker := hardwarestall.New(0)
	service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
		config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false", HardwareStall: breaker,
			CPUDecodeReady: func(executor, selector string) bool { return executor == "vaapi" && selector == intelNode }}}
	device := hardwarestall.DeviceKey("vaapi", intelNode)
	if !strings.HasPrefix(device, "pci:") {
		t.Fatalf("DeviceKey = %q; want the stable key", device)
	}
	held, err := breaker.DecodeSlots().AcquireInteractive(context.Background(), device,
		hardwarestall.DecodeClassHEVCBeyondUHD, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	plan := `{"video":{"action":"transcode","outputCodec":"h264","sourceCodec":"hevc"}}`
	_, _ = service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
		ID: "s", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode,
		RenditionWidth: 7680, RenditionHeight: 3840, StreamPlanJSON: plan})
	first := capturedRuns(t, capturePath)[0]
	if !strings.Contains(first, "h264_vaapi") || strings.Contains(first, "-hwaccel ") {
		t.Fatalf("first run should be CPU decode + GPU encode: %q", first)
	}
}

// TestFirstOutputStallRetriesWithTheCPUDecodingWithoutQuarantiningTheFile: a
// GPU run that writes nothing is retried on that GPU's encoder with the CPU
// decoding. The device keeps running, the file is not quarantined, and its
// next session is planned on the GPU again.
func TestFirstOutputStallRetriesWithTheCPUDecodingWithoutQuarantiningTheFile(t *testing.T) {
	gpuRuns := filepath.Join(t.TempDir(), "gpu-runs")
	// The GPU-decode run stalls; the CPU-decode run fails at once (no VAAPI
	// here), so software finishes the package.
	fixture := newStallFixture(t, "printf '%s\\n' \"$*\" >> "+shellQuote(gpuRuns)+
		"; case \"$*\" in *'-hwaccel '*) exec sleep 60;; esac; exit 1")
	fixture.work.Session.BlobID = "blob-8k"
	repository := newStallRepository(fixture.work)
	breaker := hardwarestall.New(0)
	service := fixture.service(t, repository, DeliveryConfig{HardwareStall: breaker, FirstOutputDeadline: time.Second,
		CPUDecodeReady: func(executor, selector string) bool { return executor == "vaapi" && selector == intelNode }})
	if err := service.Start(context.Background(), "stalled-session"); err != nil {
		t.Fatal(err)
	}
	awaitPackage(t, repository, 30*time.Second)
	if breaker.Open(intelNode) || breaker.FileExcluded("blob-8k") {
		t.Fatalf("device open %t, file quarantined %t; want neither", breaker.Open(intelNode),
			breaker.FileExcluded("blob-8k"))
	}
	runs := capturedRuns(t, gpuRuns)
	if len(runs) != 2 || !strings.Contains(runs[0], "-hwaccel ") {
		t.Fatalf("GPU runs = %q; want the GPU-decode run, then one more", runs)
	}
	for _, want := range []string{"-init_hw_device vaapi=velvet:" + intelNode, "h264_vaapi"} {
		if !strings.Contains(runs[1], want) {
			t.Fatalf("retry is missing %q: %q", want, runs[1])
		}
	}
	if strings.Contains(runs[1], "-hwaccel ") {
		t.Fatalf("retry decoded on the GPU again: %q", runs[1])
	}
	if hardware, software := fixture.runs(t); hardware != 2 || software != 1 {
		t.Fatalf("runs = %d hardware, %d software; want two GPU runs, then software", hardware, software)
	}
	assertPlannedOnTheGPU(t, breaker, "blob-8k")
}

// TestFallbacksGoStraightToSoftwareWithoutAProvenCPUDecodeGraph: a device
// whose CPU-decode probe has not passed (nil or false), a paused device,
// and a package that failed with no stall all go to software as before.
func TestFallbacksGoStraightToSoftwareWithoutAProvenCPUDecodeGraph(t *testing.T) {
	readyHere := func(executor, selector string) bool { return executor == "vaapi" && selector == intelNode }
	readyElsewhere := func(executor, selector string) bool { return selector == "/dev/dri/renderD129" }
	for _, test := range []struct {
		name                  string
		ready                 func(executor, selector string) bool
		slotBusy, quarantined bool
		paused                bool
		want                  []string
	}{
		{"busy slot, no probe", nil, true, false, false, []string{"software"}},
		{"busy slot, probe passed on another device", readyElsewhere, true, false, false, []string{"software"}},
		{"quarantined file, no probe", nil, false, true, false, []string{"software"}},
		{"quarantined file, probe passed", readyHere, false, true, false, []string{"cpu", "software"}},
		{"paused device, probe passed", readyHere, false, false, true, []string{"software"}},
		{"failed package, probe passed", readyHere, false, false, false, []string{"gpu", "software"}},
		{"failed package, no probe", nil, false, false, false, []string{"gpu", "software"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			ffmpegPath, capturePath := captureFFmpeg(t)
			breaker := intelBreaker()
			device := hardwarestall.DeviceKey("vaapi", intelNode)
			if test.slotBusy {
				held, err := breaker.DecodeSlots().AcquireInteractive(context.Background(), device,
					hardwarestall.DecodeClassHEVCBeyondUHD, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer held()
			}
			if test.quarantined && breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets,
				Device: device, Trigger: hardwarestall.TriggerHardwareDecodeError,
				File: hardwarestall.File{BlobID: "blob-8k"}}) {
				t.Fatal("one file's decode error paused the device")
			}
			if test.paused {
				breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourceGeneratedAssets, Device: device})
			}
			service := &DeliveryService{repository: newStallRepository(storage.PlaybackSessionWork{}),
				config: DeliveryConfig{FFmpegPath: ffmpegPath, FFprobePath: "false", HardwareStall: breaker,
					CPUDecodeReady: test.ready}}
			plan := `{"video":{"action":"transcode","outputCodec":"h264","sourceCodec":"hevc"}}`
			// The fake writes no package, so every run fails validation.
			fellBack, _ := service.invokeFFmpeg(context.Background(), "input.mp4", t.TempDir(), storage.PlaybackSession{
				ID: "s", Intent: "transcode", Executor: "vaapi", ExecutorDevice: intelNode, BlobID: "blob-8k",
				RenditionWidth: 7680, RenditionHeight: 3840, StreamPlanJSON: plan})
			var got []string
			for _, run := range capturedRuns(t, capturePath) {
				switch {
				case strings.Contains(run, "-hwaccel "):
					got = append(got, "gpu")
				case strings.Contains(run, "h264_vaapi"):
					got = append(got, "cpu")
				default:
					got = append(got, "software")
				}
			}
			if !slices.Equal(got, test.want) || !fellBack {
				t.Fatalf("runs = %v, fell back %t; want %v, true", got, fellBack, test.want)
			}
		})
	}
}

// TestASlowCPUDecodeBlamesNeitherTheFileNorTheGPU: a CPU-decode run that
// writes nothing before the first-output deadline goes to software and
// trips nothing; the CPU decoder, not the GPU, is the likely cause.
func TestASlowCPUDecodeBlamesNeitherTheFileNorTheGPU(t *testing.T) {
	fixture := newStallFixture(t, "exec sleep 60")
	eightKSession(t, &fixture)
	fixture.work.Session.BlobID = "blob-8k"
	repository := newStallRepository(fixture.work)
	breaker := intelBreaker()
	device := hardwarestall.DeviceKey("vaapi", intelNode)
	held, err := breaker.DecodeSlots().AcquireInteractive(context.Background(), device,
		hardwarestall.DecodeClassHEVCBeyondUHD, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer held()
	service := fixture.service(t, repository, DeliveryConfig{HardwareStall: breaker, FirstOutputDeadline: time.Second,
		CPUDecodeReady: func(executor, selector string) bool { return executor == "vaapi" && selector == intelNode }})
	if err := service.Start(context.Background(), "slow-cpu-decode"); err != nil {
		t.Fatal(err)
	}
	awaitPackage(t, repository, 30*time.Second)
	if hardware, software := fixture.runs(t); hardware != 1 || software != 1 {
		t.Fatalf("runs = %d hardware, %d software; want the CPU-decode run, then software", hardware, software)
	}
	invocations, _ := os.ReadFile(fixture.invocations)
	if strings.Contains(string(invocations), "-hwaccel ") {
		t.Fatalf("a run decoded on the GPU: %s", invocations)
	}
	breaker.Wait()
	if breaker.Open(device) || breaker.FileExcluded("blob-8k") {
		t.Fatalf("device open %t, file quarantined %t; want neither", breaker.Open(device), breaker.FileExcluded("blob-8k"))
	}
	if state := breaker.State(); len(state.Open) != 0 || state.LastPlaybackStall != nil {
		t.Fatalf("a slow CPU decode was blamed: %+v", state)
	}
	if _, _, executors := repository.snapshot(); !slices.Equal(executors, []string{"software"}) {
		t.Fatalf("session executors = %v; want software", executors)
	}
}

func TestFallbackCausesLogByName(t *testing.T) {
	for cause, want := range map[fallbackCause]string{
		causeDevicePaused: "device_paused", causeFileQuarantined: "file_quarantined",
		causeDecodeSlotBusy: "decode_slot_busy", causeDecodeError: "decode_error",
		causeStalled: "stalled", causeOutputFailed: "output_failed",
	} {
		if got := cause.String(); got != want {
			t.Fatalf("cause %d = %q; want %q", int(cause), got, want)
		}
	}
}

func TestQuickSyncEarlyRetryRequiresNoProgress(t *testing.T) {
	start := time.Now()
	watch, publisher := heldWatch(t, start)
	at := start.Add(5 * time.Second)
	if watch.retryQuickSync(at) {
		t.Fatal("unmonitored run retried")
	}
	watch.frame = &firstFrame{}
	_, _ = watch.frame.Write([]byte("frame=0\nfps=0\nfra"))
	if watch.retryQuickSync(at.Add(-time.Millisecond)) || !watch.retryQuickSync(at) {
		t.Fatal("wrong early retry boundary")
	}
	_, _ = watch.frame.Write([]byte("me=  12\r\n"))
	if watch.retryQuickSync(at) {
		t.Fatal("retried despite output frames")
	}
	watch.frame = &firstFrame{}
	produced(publisher, 1, at, at)
	if watch.retryQuickSync(at) {
		t.Fatal("retried a held segment")
	}
	publisher.started = true
	produced(publisher, 0, start, start)
	if watch.retryQuickSync(at) {
		t.Fatal("retried after publication")
	}
}

func TestQuickSyncNoFrameRetriesOnlyGPUDecode(t *testing.T) {
	log := filepath.Join(t.TempDir(), "gpu-runs")
	fixture := newStallFixture(t, "printf '%s\\n' \"$*\" >> "+shellQuote(log)+
		"; case \"$*\" in *'-hwaccel '*) echo frame=0; exec sleep 60;; esac; exit 1")
	fixture.work.Session.Executor = "qsv"
	fixture.work.Session.CapabilityKey = "qsv-tuple"
	repository := newStallRepository(fixture.work)
	breaker := hardwarestall.New(0)
	service := fixture.service(t, repository, DeliveryConfig{HardwareStall: breaker, QuickSyncEarlyRetry: true,
		CPUDecodeReady: func(executor, selector string) bool { return executor == "qsv" && selector == intelNode }})
	if err := service.Start(context.Background(), "stalled-session"); err != nil {
		t.Fatal(err)
	}
	awaitPackage(t, repository, 30*time.Second)
	runs := capturedRuns(t, log)
	if len(runs) != 2 || !strings.Contains(runs[0], "-progress pipe:1") || !strings.Contains(runs[0], "-hwaccel qsv") ||
		strings.Contains(runs[1], "-progress") || strings.Contains(runs[1], "-hwaccel") || !strings.Contains(runs[1], "h264_qsv") {
		t.Fatalf("expected monitored QSV, then CPU decode with QSV encode: %q", runs)
	}
	for _, run := range runs {
		if !strings.Contains(run, "-forced_idr 1 -force_key_frames") {
			t.Fatalf("missing QSV random access points: %s", run)
		}
	}
	if breaker.Open(intelNode) {
		t.Fatal("early retry paused the device")
	}
}
