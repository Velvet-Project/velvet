package generatedassets

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The rule, with fake timings. The GPU
// must take under 90% of software's time; a tie (within 10% either way) and
// a slower or failed GPU run on the CPU; no measurement keeps the GPU
// default and says why; a pinned device always keeps the GPU.
//
// The GPU only when measured under 90%
// of software's time. No qualifying measurement (none, failed, or stalled)
// is the CPU, and a pin restricts the device without bypassing the rule.
func TestBackgroundChoiceRule(t *testing.T) {
	speed := func(hardware, software time.Duration) *GraphSpeed {
		return &GraphSpeed{SourceClass: "h264-8bit-uhd", Hardware: hardware, Software: software}
	}
	for _, test := range []struct {
		name       string
		speed      *GraphSpeed
		failed     bool
		wantGPU    bool
		wantReason string
	}{
		{"GPU clearly faster", speed(400*time.Millisecond, time.Second), false, true, ReasonHardwareFaster},
		{"GPU 11% faster", speed(890*time.Millisecond, time.Second), false, true, ReasonHardwareFaster},
		{"tie: GPU only 5% faster", speed(950*time.Millisecond, time.Second), false, false, ReasonTie},
		{"tie: exactly equal", speed(time.Second, time.Second), false, false, ReasonTie},
		{"tie: GPU 10% slower", speed(1100*time.Millisecond, time.Second), false, false, ReasonTie},
		{"software faster", speed(2500*time.Millisecond, time.Second), false, false, ReasonSoftwareFaster},
		{"GPU failed on the source", &GraphSpeed{HardwareFailed: true, Software: time.Second}, false, false,
			ReasonHardwareFailed},
		{"GPU stalled on the source", &GraphSpeed{HardwareFailed: true, HardwareStalled: true, Software: time.Second},
			false, false, ReasonHardwareStalled},
		{"no measurement", nil, false, false, ReasonNoMeasurement},
		{"measurement failed", nil, true, false, ReasonMeasurementFailed},
	} {
		choice := chooseBackground(test.speed, test.failed)
		if choice.GPU != test.wantGPU || choice.Reason != test.wantReason {
			t.Errorf("%s: choice = %+v; want gpu=%t %s", test.name, choice, test.wantGPU, test.wantReason)
		}
	}
	if class := sourceClass(videoLayout{codec: "hevc", pixelFormat: "yuv420p10le", profile: "Main 10", width: 7680,
		height: 3840}); class != "hevc-10bit-beyond_uhd" {
		t.Fatalf("8K HEVC 10-bit class = %s", class)
	}
	if class := sourceClass(videoLayout{codec: "h264", pixelFormat: "yuv420p", width: 3840, height: 1920}); class != "h264-8bit-uhd" {
		t.Fatalf("4K H.264 class = %s", class)
	}
}

// fakeSpeeds times graph runs by backend and operation (fake timings), and
// counts the runs.
type fakeSpeeds struct {
	mu    sync.Mutex
	runs  map[string]int
	times map[string]time.Duration // "nvidia/sprite_tile" or "software/sprite_tile"
	fail  map[string]bool
}

func (fake *fakeSpeeds) install(prober *graphProber) {
	prober.timeRun = func(_ context.Context, generator ffmpegGenerator, operation hwgraph.Operation,
		_ graphWorkload) (time.Duration, error) {
		key := string(hwgraph.ForHWAccel(generator.hwaccel)) + "/" + string(operation)
		fake.mu.Lock()
		defer fake.mu.Unlock()
		if fake.runs == nil {
			fake.runs = make(map[string]int)
		}
		fake.runs[key]++
		if fake.fail[key] {
			return 0, errors.New("decode failed")
		}
		return fake.times[key], nil
	}
}

func (fake *fakeSpeeds) count(key string) int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.runs[key]
}

func stashSourceOf(codec, pixelFormat, profile string, width, height int) *stashPHashSource {
	return &stashPHashSource{duration: 600, layout: videoLayout{codec: codec, pixelFormat: pixelFormat,
		profile: profile, width: width, height: height}}
}

// backgroundPlanOf is the plan Run would use for assetType on source.
func backgroundPlanOf(t *testing.T, service *Service, assetType string, source *stashPHashSource) (string, BackgroundChoice) {
	t.Helper()
	var plan ExecutionPlan
	var candidate *backgroundCandidate
	if assetType == string(storage.SeekAssetFingerprint) {
		plan, candidate = service.fingerprintPlanOn(context.Background())
	} else {
		plan, candidate = service.hardwareDecodePlanOn(context.Background(), assetType)
	}
	plan, choice := service.applyBackgroundChoice(context.Background(), assetType, plan, candidate, "in.mp4",
		GenerateThumbnailParams{stashSource: source})
	if plan.Executors[len(plan.Executors)-1].Name != "software" {
		t.Fatalf("software is not the last executor: %+v", plan.Executors)
	}
	return planDevice(plan), choice
}

// The choice is measured per device, operation and source
// class, with the same rule for every vendor. On a fake NVIDIA card whose
// sprite tiles lose to the CPU and whose pHash wins, sprites run on the CPU
// and pHashes on the GPU; the measurement is cached, a new source class and
// a new FFmpeg build measure again, and a failed measurement keeps the GPU
// default without measuring again inside its retry window.
func TestBackgroundPathIsMeasuredPerDeviceOperationAndSourceClass(t *testing.T) {
	captureWarnings(t)
	service, planner := newTwoDeviceService(t, Config{})
	planner.devices = []Capability{fakeNVIDIA}
	(&fakeProber{}).install(t, service)
	speeds := &fakeSpeeds{times: map[string]time.Duration{
		"nvidia/sprite_tile": 300 * time.Millisecond, "software/sprite_tile": 100 * time.Millisecond,
		"nvidia/phash_frame": 400 * time.Millisecond, "software/phash_frame": 2 * time.Second,
		"nvidia/seek_video": 990 * time.Millisecond, "software/seek_video": time.Second,
	}, fail: map[string]bool{"software/preview_segments": true}}
	speeds.install(service.graphs)
	uhd := stashSourceOf("h264", "yuv420p", "High", 3840, 1920)

	if device, choice := backgroundPlanOf(t, service, string(storage.SeekAssetSprite), uhd); device != "software" ||
		choice.Reason != ReasonSoftwareFaster || choice.Speed == nil || choice.Speed.Hardware != 300*time.Millisecond {
		t.Fatalf("sprite: %s %+v; want the CPU, measured slower on the GPU", device, choice)
	}
	// A pHash always decodes on the CPU, however fast the GPU.
	if device, _ := backgroundPlanOf(t, service, string(storage.SeekAssetFingerprint), uhd); device != "software" ||
		speeds.count("nvidia/phash_frame") != 0 {
		t.Fatalf("pHash: %s, runs %v; want the CPU and no measurement", device, speeds.runs)
	}
	if device, choice := backgroundPlanOf(t, service, string(storage.SeekAssetVideo), uhd); device != "software" ||
		choice.Reason != ReasonTie {
		t.Fatalf("seek video tie: %s %+v; want the CPU", device, choice)
	}
	if device, choice := backgroundPlanOf(t, service, string(storage.SeekAssetPreview), uhd); device != "software" ||
		choice.Reason != ReasonMeasurementFailed {
		t.Fatalf("preview without a measurement: %s %+v; want the CPU", device, choice)
	}

	runs := speeds.count("nvidia/sprite_tile")
	if runs != graphSpeedRounds {
		t.Fatalf("sprite GPU runs = %d; want %d alternated rounds", runs, graphSpeedRounds)
	}
	backgroundPlanOf(t, service, string(storage.SeekAssetSprite), uhd)
	backgroundPlanOf(t, service, string(storage.SeekAssetPreview), uhd)
	// A measurement stops at its first failed software run: one round.
	if speeds.count("nvidia/sprite_tile") != runs || speeds.count("nvidia/preview_segments") != 1 {
		t.Fatalf("a cached or recently failed measurement ran again: %v", speeds.runs)
	}

	// Another source class is measured on its own.
	beyond := stashSourceOf("hevc", "yuv420p10le", "Main 10", 7680, 3840)
	backgroundPlanOf(t, service, string(storage.SeekAssetSprite), beyond)
	if speeds.count("nvidia/sprite_tile") != 2*graphSpeedRounds {
		t.Fatalf("a new source class did not measure: %v", speeds.runs)
	}

	// A new FFmpeg build (a stale measurement) measures again.
	planner.digest = "build-b"
	if device, choice := backgroundPlanOf(t, service, string(storage.SeekAssetSprite), uhd); device != "software" ||
		speeds.count("nvidia/sprite_tile") != 3*graphSpeedRounds || choice.Speed == nil {
		t.Fatalf("after a new build: %s %+v, runs %v; want a fresh measurement", device, choice, speeds.runs)
	}

	// A measurement past graphSpeedMaxAge is taken again.
	now := time.Now().Add(graphSpeedMaxAge + time.Minute)
	service.graphs.now = func() time.Time { return now }
	backgroundPlanOf(t, service, string(storage.SeekAssetSprite), uhd)
	if speeds.count("nvidia/sprite_tile") != 4*graphSpeedRounds {
		t.Fatalf("an old measurement was not taken again: %v", speeds.runs)
	}

	decision := service.backgroundDecisionFor(fakeNVIDIA, hwgraph.SpriteTile, "passed")
	if decision.Decision != "cpu" || decision.Reason != "measured" || len(decision.Measurements) != 1 {
		t.Fatalf("sprite decision on build-b = %+v", decision)
	}
}

// VELVET_BACKGROUND_HARDWARE_DEVICE
// restricts which device background work may use; it does not bypass the
// speed rule. A pinned GPU that measures slower runs the work on the CPU,
// one that measures faster keeps it; a software pin plans no GPU at all.
func TestPinnedBackgroundDeviceStillPassesTheSpeedRule(t *testing.T) {
	captureWarnings(t)
	uhd := stashSourceOf("h264", "yuv420p", "High", 3840, 1920)
	pinnedService := func(times map[string]time.Duration) (*Service, *fakeSpeeds) {
		service, planner := newTwoDeviceService(t, Config{BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.NVIDIA}})
		planner.devices = []Capability{fakeNVIDIA}
		(&fakeProber{}).install(t, service)
		speeds := &fakeSpeeds{times: times}
		speeds.install(service.graphs)
		return service, speeds
	}

	slower, speeds := pinnedService(map[string]time.Duration{"nvidia/sprite_tile": 5 * time.Second,
		"software/sprite_tile": 100 * time.Millisecond})
	if decision := slower.backgroundDecisionFor(fakeNVIDIA, hwgraph.SpriteTile, "passed"); decision.Decision != "cpu" ||
		decision.Reason != ReasonNoMeasurement {
		t.Fatalf("pinned decision before a measurement = %+v; want the CPU", decision)
	}
	if device, choice := backgroundPlanOf(t, slower, string(storage.SeekAssetSprite), uhd); device != "software" ||
		choice.Reason != ReasonSoftwareFaster || speeds.count("nvidia/sprite_tile") != graphSpeedRounds {
		t.Fatalf("pinned, slower GPU: %s %+v, runs %v; want a measurement and the CPU", device, choice, speeds.runs)
	}
	if decision := slower.backgroundDecisionFor(fakeNVIDIA, hwgraph.SpriteTile, "passed"); decision.Decision != "cpu" ||
		decision.Reason != "measured" {
		t.Fatalf("pinned decision after the measurement = %+v", decision)
	}
	other := Capability{Backend: "vaapi", DeviceID: "vaapi-x", RuntimeSelector: "/dev/dri/renderD128"}
	if decision := slower.backgroundDecisionFor(other, hwgraph.SpriteTile, "passed"); decision.Decision != "cpu" ||
		decision.Reason != ReasonPinnedElsewhere {
		t.Fatalf("decision on a device not pinned = %+v", decision)
	}

	faster, _ := pinnedService(map[string]time.Duration{"nvidia/sprite_tile": 100 * time.Millisecond,
		"software/sprite_tile": time.Second})
	if device, choice := backgroundPlanOf(t, faster, string(storage.SeekAssetSprite), uhd); device != "nvidia 0" ||
		choice.Reason != ReasonHardwareFaster {
		t.Fatalf("pinned, faster GPU: %s %+v; want the GPU", device, choice)
	}

	software, planner := newTwoDeviceService(t, Config{BackgroundDevice: hwgraph.DeviceSelector{Backend: hwgraph.Software}})
	planner.devices = []Capability{fakeNVIDIA}
	(&fakeProber{}).install(t, software)
	(&fakeSpeeds{}).install(software.graphs)
	if device, _ := backgroundPlanOf(t, software, string(storage.SeekAssetSprite), uhd); device != "software" {
		t.Fatalf("software pin: %s", device)
	}
	if decision := software.backgroundDecisionFor(fakeNVIDIA, hwgraph.SpriteTile, "passed"); decision.Decision != "cpu" ||
		decision.Reason != ReasonSoftwarePinned {
		t.Fatalf("software pin decision = %+v", decision)
	}
	if decision := software.backgroundDecisionFor(fakeNVIDIA, hwgraph.PlaybackTranscode, "passed"); decision.Decision != "not_background" {
		t.Fatalf("playback decision = %+v", decision)
	}
	// A cover frame (thumbnail) obeys the pin too.
	if decision := software.backgroundDecisionFor(fakeNVIDIA, hwgraph.CoverFrame, "passed"); decision.Decision != "cpu" ||
		decision.Reason != ReasonSoftwarePinned {
		t.Fatalf("software-pinned cover frame decision = %+v", decision)
	}
	if decision := slower.backgroundDecisionFor(fakeNVIDIA, hwgraph.CoverFrame, "passed"); decision.Decision != "by_source" ||
		decision.Reason != "thumbnail_planner_times_each_source" {
		t.Fatalf("pinned cover frame decision = %+v", decision)
	}
}

// A speed measurement belongs to the job that
// started it. Canceling the job ends the measurement at once (well inside
// graphSpeedBudget), and the cut-short measurement records nothing, neither
// a speed nor a failure: it says nothing about the device.
func TestSpeedMeasurementEndsWithItsJob(t *testing.T) {
	captureWarnings(t)
	prober := newGraphProber("ffmpeg", "ffprobe", t.TempDir())
	t.Cleanup(func() { _ = prober.close() })
	started := make(chan struct{}, 8)
	prober.timeRun = func(ctx context.Context, generator ffmpegGenerator, _ hwgraph.Operation, _ graphWorkload) (time.Duration, error) {
		started <- struct{}{}
		<-ctx.Done() // a GPU run that would take the whole budget
		return 0, ctx.Err()
	}
	job, cancel := context.WithCancel(context.Background())
	hardware := ffmpegGenerator{path: "ffmpeg", hwaccel: "cuda", device: "0"}
	result := make(chan bool, 1)
	began := time.Now()
	go func() {
		_, recorded := prober.measure(job, "key", "h264-8bit-uhd", hardware, hwgraph.SpriteTile, graphWorkload{})
		result <- recorded
	}()
	<-started
	cancel()
	select {
	case recorded := <-result:
		if recorded {
			t.Fatal("a measurement cut short by its job was recorded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the measurement outlived its canceled job")
	}
	if elapsed := time.Since(began); elapsed > 5*time.Second {
		t.Fatalf("measurement ran %s after its job was canceled", elapsed)
	}
	if _, known, failed := prober.cachedSpeed("key"); known || failed {
		t.Fatalf("canceled measurement left known=%t failed=%t", known, failed)
	}
}

// A GPU run that stalls during a
// measurement is a hardware failure for that source class: the class runs
// on the CPU, with no further GPU round, until graphProbeRetryAfter (longer
// than the breaker's cooldown, so a wedged GPU does not cost a stall every
// cooldown). A device found paused when the run starts records nothing.
func TestStalledSpeedMeasurementRunsTheClassOnTheCPU(t *testing.T) {
	captureWarnings(t)
	prober := newGraphProber("ffmpeg", "ffprobe", t.TempDir())
	t.Cleanup(func() { _ = prober.close() })
	now := time.Now()
	prober.now = func() time.Time { return now }
	hardwareRuns, hardwareErr := 0, error(stalledDecodeError("sprite tile at 1.000s", time.Second))
	prober.timeRun = func(_ context.Context, generator ffmpegGenerator, _ hwgraph.Operation, _ graphWorkload) (time.Duration, error) {
		if generator.hwaccel == "" {
			return 100 * time.Millisecond, nil
		}
		hardwareRuns++
		return 0, hardwareErr
	}
	hardware := ffmpegGenerator{path: "ffmpeg", hwaccel: "cuda", device: "0"}
	speed, recorded := prober.measure(context.Background(), "key", "h264-8bit-uhd", hardware, hwgraph.SpriteTile, graphWorkload{})
	if !recorded || !speed.HardwareFailed || !speed.HardwareStalled || hardwareRuns != 1 {
		t.Fatalf("stalled measurement = %+v, recorded %t, GPU runs %d; want one stalled GPU run", speed, recorded, hardwareRuns)
	}
	if choice := chooseBackground(&speed, false); choice.GPU || choice.Reason != ReasonHardwareStalled {
		t.Fatalf("choice after a stall = %+v; want the CPU", choice)
	}
	if cached, known, _ := prober.cachedSpeed("key"); !known || !cached.HardwareStalled {
		t.Fatalf("a stall inside its retry window is not kept: %+v %t", cached, known)
	}
	now = now.Add(graphProbeRetryAfter + time.Minute)
	if _, known, _ := prober.cachedSpeed("key"); known {
		t.Fatal("a stalled measurement outlived its retry window")
	}

	hardwareErr = errHardwarePaused("sprite tile at 1.000s")
	if _, recorded := prober.measure(context.Background(), "paused", "h264-8bit-uhd", hardware, hwgraph.SpriteTile,
		graphWorkload{}); recorded {
		t.Fatal("a device paused before the run recorded a measurement")
	}
	if _, known, failed := prober.cachedSpeed("paused"); known || failed {
		t.Fatalf("paused device left known=%t failed=%t", known, failed)
	}
}

func TestPreviewSpeedWorkloadBoundsLargeSourceReads(t *testing.T) {
	params := GenerateThumbnailParams{SegmentStarts: []int64{30_000, 570_000}, SegmentMS: 3_000}
	source := stashSourceOf("hevc", "yuv420p", "Main", 5760, 2880)
	work := speedWorkload("input", *source, params)
	if !slices.Equal(work.segments, []int64{0, 2_000}) || work.segmentMS != 750 {
		t.Fatalf("large preview comparison: cuts %v duration %d", work.segments, work.segmentMS)
	}
	if params.SegmentMS != 3_000 || !slices.Equal(params.SegmentStarts, []int64{30_000, 570_000}) {
		t.Fatal("measurement changed the real preview")
	}
	source.duration = 1
	work = speedWorkload("input", *source, GenerateThumbnailParams{})
	if !slices.Equal(work.segments, []int64{0, 500}) || work.segmentMS != 500 {
		t.Fatal("short samples extend past the clip")
	}
	regular := speedWorkload("input", *stashSourceOf("hevc", "yuv420p", "Main", 4096, 2304), params)
	if !slices.Equal(regular.segments, []int64{150_000, 450_000}) || regular.segmentMS != params.SegmentMS {
		t.Fatal("ordinary preview changed")
	}
}

func TestSpeedMeasurementBudgetRetry(t *testing.T) {
	for _, tc := range []struct {
		name   string
		failAt int
		retry  time.Duration
	}{
		{"hardware budget", 1, graphSpeedBudgetRetry},
		{"software budget", 2, graphSpeedBudgetRetry},
		{"later hardware budget", 3, graphSpeedBudgetRetry},
		{"software error", 2, graphProbeRetryAfter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				p := newGraphProber("ffmpeg", "ffprobe", t.TempDir())
				defer p.close()
				runs := 0
				p.timeRun = func(ctx context.Context, _ ffmpegGenerator, _ hwgraph.Operation, _ graphWorkload) (time.Duration, error) {
					runs++
					if runs == tc.failAt {
						if tc.retry == graphProbeRetryAfter {
							return 0, errors.New("invalid input")
						}
						<-ctx.Done()
						return 0, ctx.Err()
					}
					return time.Second, nil
				}
				_, ok := p.measure(t.Context(), "key", "hevc-8bit-beyond_uhd", ffmpegGenerator{hwaccel: "vaapi"}, hwgraph.PreviewSegments, graphWorkload{})
				if ok || runs != tc.failAt {
					t.Fatalf("recorded=%v runs=%d", ok, runs)
				}
				time.Sleep(tc.retry - time.Millisecond)
				if _, known, failed := p.cachedSpeed("key"); known || !failed {
					t.Fatal("missing cooldown")
				}
				time.Sleep(time.Millisecond)
				if _, known, failed := p.cachedSpeed("key"); known || failed {
					t.Fatal("did not allow retry")
				}
			})
		})
	}
}
