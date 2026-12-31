package generatedassets

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Background work runs on a GPU only where the GPU is faster. A GPU that decodes 8K HEVC far faster than the CPU
// can still lose a short keyframe-only job (a sprite tile, a preview
// segment) to a fast CPU, because each FFmpeg run pays the GPU's session
// setup. So, per device, operation and source class, the server measures
// the operation's own graph on the job's own source, on the GPU and in
// software, and uses the GPU only when it takes under 90% of software's time
// (the thumbnail planner's rule): a tie runs on the CPU, which leaves the GPU
// to playback. The rule is the same for every vendor; nothing names a
// vendor or a host.
//
//   - The measurement is cached in memory next to the graph probes, keyed by
//     FFmpeg build digest, device, operation and source class (codec, bit
//     depth, size), so a new build or a new device measures again, and so
//     does a source class not yet seen. A measurement older than
//     graphSpeedMaxAge is taken again. Failures and GPU stalls wait for
//     graphProbeRetryAfter, longer than the stall breaker's cooldown.
//     An expired timing budget alone uses the shorter graphSpeedBudgetRetry.
//   - No qualifying measurement (none yet, a failed measurement, a stalled
//     or failed GPU run) is the CPU.
//   - A measurement ends at graphSpeedBudget, job cancellation or shutdown.
//     Cancellation and shutdown leave no measurement or retry delay.
//   - A pinned background device (VELVET_BACKGROUND_HARDWARE_DEVICE)
//     restricts which device may be used; that device must still pass the
//     rule. A software pin plans no GPU at all.
//   - Fingerprint values never depend on the choice: every hardware pHash is
//     confirmed in software on its own source (see generateFingerprint), so
//     only its time differs. That confirmation is part of the GPU path's
//     measured time.
//
// A service built without a prober (NewWithPlanner, the tests of the
// hardware executors) keeps its plans; every service New builds has one.
//
// Playback is not background work: it always prefers the strongest healthy
// encoder. A cover frame (thumbnail) is chosen by the thumbnail planner,
// which already times each tuple on both paths.
const (
	// graphSpeedBudget bounds one measurement, all its runs together.
	graphSpeedBudget = 90 * time.Second
	// A busy host can exhaust the comparison budget on a healthy device.
	// Allow another job to retry, without remeasuring on every queued job.
	graphSpeedBudgetRetry = 5 * time.Minute
	// graphSpeedRounds alternates GPU and software runs this many times and
	// keeps each side's fastest, so neither side alone gets a warm cache and
	// a passing spike of CPU contention does not decide.
	graphSpeedRounds = 3
	// graphSpeedMaxAge re-takes a measurement older than this: software's
	// time moves with the host's CPU load far more than the GPU's, so one
	// sample taken during unusual load does not decide for ever.
	graphSpeedMaxAge = 24 * time.Hour
)

// Background choice reasons (BackgroundChoice.Reason).
const (
	ReasonSoftwarePinned = "software_pinned"
	// ReasonFingerprintCPUOnly: a pHash always decodes on the CPU.
	ReasonFingerprintCPUOnly = "fingerprint_cpu_only"
	ReasonPinnedElsewhere    = "pinned_elsewhere"
	ReasonProbeFailed        = "probe_failed"
	ReasonHardwareFaster     = "hardware_faster"
	ReasonSoftwareFaster     = "software_faster"
	ReasonTie                = "tie"
	ReasonHardwareFailed     = "hardware_failed"
	ReasonHardwareStalled    = "hardware_stalled"
	ReasonNoMeasurement      = "no_measurement"
	ReasonMeasurementFailed  = "measurement_failed"
)

// errBackgroundOnCPU ends a GPU-admitted pHash attempt whose measured choice
// for its source is the CPU, so its retry takes a software slot.
var errBackgroundOnCPU = errors.New("software is faster than this GPU for this source")

// GraphSpeed is one measurement: an operation's graph on one device and in
// software, on a source of one class.
type GraphSpeed struct {
	SourceClass        string
	Hardware, Software time.Duration
	// HardwareFailed reports that the GPU run failed on this source class
	// (an unsupported layout, for one); Hardware is then zero.
	// HardwareStalled reports that it failed by stalling.
	HardwareFailed  bool
	HardwareStalled bool
	At              time.Time
}

// BackgroundChoice is where one background operation runs and why.
type BackgroundChoice struct {
	GPU    bool
	Reason string
	Speed  *GraphSpeed
}

// chooseBackground is the rule: the GPU only when a measurement found it
// under 90% of software's time. A tie, a slower, failed or stalled GPU run,
// and no measurement at all are the CPU; the reason says which.
func chooseBackground(speed *GraphSpeed, measurementFailed bool) BackgroundChoice {
	switch {
	case speed == nil && measurementFailed:
		return BackgroundChoice{Reason: ReasonMeasurementFailed}
	case speed == nil:
		return BackgroundChoice{Reason: ReasonNoMeasurement}
	case speed.HardwareStalled:
		return BackgroundChoice{Reason: ReasonHardwareStalled, Speed: speed}
	case speed.HardwareFailed:
		return BackgroundChoice{Reason: ReasonHardwareFailed, Speed: speed}
	case speed.Hardware*10 < speed.Software*9:
		return BackgroundChoice{GPU: true, Reason: ReasonHardwareFaster, Speed: speed}
	case speed.Hardware*10 <= speed.Software*11:
		return BackgroundChoice{Reason: ReasonTie, Speed: speed}
	}
	return BackgroundChoice{Reason: ReasonSoftwareFaster, Speed: speed}
}

// BackgroundChoiceOf is the choice one measurement makes.
func BackgroundChoiceOf(speed GraphSpeed) BackgroundChoice {
	return chooseBackground(&speed, false)
}

// describe is the choice for a log line or a failure message.
func (choice BackgroundChoice) describe() string {
	if choice.Speed == nil || choice.Speed.HardwareFailed {
		return choice.Reason
	}
	return fmt.Sprintf("%s (%s: GPU %s, software %s)", choice.Reason, choice.Speed.SourceClass,
		choice.Speed.Hardware.Round(time.Millisecond), choice.Speed.Software.Round(time.Millisecond))
}

const maxUHDPixels = 4096 * 2304

// sourceClass is the class a measurement holds for: codec, bit depth and
// size (hd up to 1920x1088, uhd up to 4096x2304, beyond above), the three
// things that decide how much a GPU decode saves.
func sourceClass(layout videoLayout) string {
	codec := layout.codec
	switch codec {
	case "h264", "hevc", "av1", "vp9":
	case "":
		codec = "unknown"
	default:
		codec = "other"
	}
	depth := "8bit"
	if strings.Contains(layout.pixelFormat, "10") || strings.Contains(layout.pixelFormat, "12") ||
		layout.profile == "Main 10" {
		depth = "10bit"
	}
	size := "unknown"
	if pixels := layout.width * layout.height; pixels > 0 {
		switch {
		case pixels <= 1920*1088:
			size = "hd"
		case pixels <= maxUHDPixels:
			size = "uhd"
		default:
			size = "beyond_uhd"
		}
	}
	return codec + "-" + depth + "-" + size
}

// graphSpeedKey is a measurement's cache key.
func graphSpeedKey(buildDigest string, capability Capability, operation hwgraph.Operation, class string) string {
	return graphProbeKey(buildDigest, capability, operation) + "\x00" + class
}

// cachedSpeed is key's measurement; failed reports a failed measurement
// still inside its retry window.
func (prober *graphProber) cachedSpeed(key string) (speed GraphSpeed, known, failed bool) {
	prober.mu.Lock()
	defer prober.mu.Unlock()
	if speed, known = prober.speeds[key]; known {
		maxAge := graphSpeedMaxAge
		if speed.HardwareStalled {
			maxAge = graphProbeRetryAfter
		}
		if prober.clock().Sub(speed.At) < maxAge {
			return speed, true, false
		}
	}
	retryAt, failed := prober.speedRetryAt[key]
	return GraphSpeed{}, false, failed && prober.clock().Before(retryAt)
}

// demote marks every measurement whose key starts with prefix as a stalled
// GPU run, now: the classes run on the CPU until graphProbeRetryAfter, as
// when a measurement itself stalls. It reports how many it demoted.
func (prober *graphProber) demote(prefix string) int {
	prober.mu.Lock()
	defer prober.mu.Unlock()
	demoted := 0
	for key, speed := range prober.speeds {
		if strings.HasPrefix(key, prefix) {
			speed.HardwareFailed, speed.HardwareStalled, speed.Hardware, speed.At = true, true, 0, prober.clock()
			prober.speeds[key] = speed
			demoted++
		}
	}
	return demoted
}

// demoteStalledMeasurements is told that a real decode of operation stalled
// on capability's device: every source class of that
// device and operation runs on the CPU until the stall's retry, which
// outlasts the breaker's cooldown, so the wedged GPU is not picked again on
// an earlier "GPU faster" measurement.
func (service *Service) demoteStalledMeasurements(capability Capability, operation hwgraph.Operation) {
	if service.graphs == nil {
		return
	}
	_, digest := service.graphBuildDigest()
	if demoted := service.graphs.demote(graphProbeKey(digest, capability, operation) + "\x00"); demoted > 0 {
		slog.Warn("a hardware decode stalled; this device's speed measurements for the operation run on the CPU until retried",
			"backend", capability.Backend, "device", capability.RuntimeSelector, "operation", operation,
			"measurements", demoted)
	}
}

// speeds is every measurement whose key starts with prefix (one build,
// device and operation), by source class.
func (prober *graphProber) speedsWithPrefix(prefix string) []GraphSpeed {
	prober.mu.Lock()
	defer prober.mu.Unlock()
	var speeds []GraphSpeed
	for key, speed := range prober.speeds {
		if strings.HasPrefix(key, prefix) {
			speeds = append(speeds, speed)
		}
	}
	slices.SortFunc(speeds, func(left, right GraphSpeed) int { return strings.Compare(left.SourceClass, right.SourceClass) })
	return speeds
}

// measure times operation's graph on hardware and in software over work,
// once per key at a time, and records the result. It runs under ctx (the
// job that needs it), bounded by graphSpeedBudget and ended by shutdown;
// recorded is false when none could be had (ctx ended, shut down, the device
// found paused, or another measurement of the key ran while ctx ended).
func (prober *graphProber) measure(ctx context.Context, key, class string, hardware ffmpegGenerator,
	operation hwgraph.Operation, work graphWorkload) (GraphSpeed, bool) {
	prober.mu.Lock()
	if prober.closed {
		prober.mu.Unlock()
		return GraphSpeed{}, false
	}
	if running, ok := prober.measuring[key]; ok {
		prober.mu.Unlock()
		select {
		case <-running:
		case <-ctx.Done():
			return GraphSpeed{}, false
		}
		speed, known, _ := prober.cachedSpeed(key)
		return speed, known
	}
	done := make(chan struct{})
	prober.measuring[key] = done
	prober.mu.Unlock()
	defer func() {
		prober.mu.Lock()
		delete(prober.measuring, key)
		prober.mu.Unlock()
		close(done)
	}()

	measureCtx, cancel := context.WithTimeout(ctx, graphSpeedBudget)
	defer cancel()
	if budget, _ := ctx.Value(backgroundBudgetKey{}).(*BackgroundBudget); budget != nil && ctx.Value(cpuAllotmentKey{}) == nil {
		var doneSampling func()
		measureCtx, doneSampling = budget.sampling(measureCtx)
		defer doneSampling()
	}
	stopOnShutdown := context.AfterFunc(prober.base, cancel)
	defer stopOnShutdown()
	software := ffmpegGenerator{path: hardware.path, probePath: hardware.probePath}
	speed := GraphSpeed{SourceClass: class}
	var softwareErr error
	var round int
	var phase string
	var waitingForSlot bool
	for round < graphSpeedRounds && softwareErr == nil && measureCtx.Err() == nil {
		round++
		if !speed.HardwareFailed {
			phase = "hardware"
			elapsed, err := prober.timed(measureCtx, hardware, operation, work)
			if measureCtx.Err() != nil {
				waitingForSlot = errors.Is(err, errProbeAdmission)
				break
			}
			switch {
			case errors.Is(err, errDecodePaused):
				return GraphSpeed{}, false // paused before it started: not a speed
			case errors.Is(err, errHardwareDecodeStalled):
				// Stalled (and tripped the breaker): the class is the CPU's
				// until the retry, with no further GPU round.
				speed.HardwareFailed, speed.HardwareStalled, speed.Hardware = true, true, 0
			case err != nil:
				speed.HardwareFailed, speed.Hardware = true, 0
			case speed.Hardware == 0 || elapsed < speed.Hardware:
				speed.Hardware = elapsed
			}
		}
		if speed.HardwareStalled && max(work.layout.width, work.layout.height) >= storage.HeavyBackgroundDimension {
			// The job's admission will handle this fallback. Do not decode
			// the first heavy CPU sample in the speed comparison.
			return GraphSpeed{}, false
		}
		phase = "software"
		elapsed, err := prober.timed(measureCtx, software, operation, work)
		if err != nil {
			softwareErr = err
			waitingForSlot = errors.Is(err, errProbeAdmission)
		} else if speed.Software == 0 || elapsed < speed.Software {
			speed.Software = elapsed
		}
	}
	if prober.base.Err() != nil || ctx.Err() != nil {
		// Shut down, or the job ended: that says nothing about the device.
		return GraphSpeed{}, false
	}
	speed.At = prober.clock()
	backend := hwgraph.ForHWAccel(hardware.hwaccel)
	if softwareErr != nil || measureCtx.Err() != nil || (!speed.HardwareFailed && speed.Hardware == 0) {
		retry := graphProbeRetryAfter
		detail := "no hardware timing"
		switch {
		case errors.Is(measureCtx.Err(), context.DeadlineExceeded):
			detail = "budget exhausted"
			if !speed.HardwareFailed {
				retry = graphSpeedBudgetRetry
			}
		case softwareErr != nil:
			detail = truncateDetail(softwareErr.Error(), 300)
		}
		slog.Warn("background speed measurement failed; this source class runs on the CPU until it is retried",
			"backend", backend, "device", hardware.device, "operation", operation, "source_class", class,
			"phase", phase, "round", round, "waiting_for_slot", waitingForSlot, "retry_after", retry.String(), "detail", detail)
		prober.mu.Lock()
		prober.speedRetryAt[key] = speed.At.Add(retry)
		prober.mu.Unlock()
		return GraphSpeed{}, false
	}
	choice := chooseBackground(&speed, false)
	slog.Info("background speed measured", "backend", backend, "device", hardware.device, "operation", operation,
		"source_class", class, "gpu", speed.Hardware.Round(time.Millisecond).String(),
		"software", speed.Software.Round(time.Millisecond).String(), "hardware_failed", speed.HardwareFailed,
		"chosen", map[bool]string{true: "gpu", false: "cpu"}[choice.GPU], "reason", choice.Reason)
	prober.mu.Lock()
	prober.speeds[key] = speed
	delete(prober.speedRetryAt, key)
	prober.mu.Unlock()
	return speed, true
}

// timed is one timed run of operation's graph, through the injectable
// runner, in a scratch directory of its own.
func (prober *graphProber) timed(ctx context.Context, generator ffmpegGenerator, operation hwgraph.Operation,
	work graphWorkload) (time.Duration, error) {
	if prober.timeRun != nil {
		return prober.timeRun(ctx, generator, operation, work)
	}
	ctx, release, err := backgroundExecutor(ctx, PlannedExecutor{Generator: generator}, operation == hwgraph.PHashFrame)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", errProbeAdmission, err)
	}
	defer release()
	directory, err := os.MkdirTemp(prober.scratch(), "velvet-graph-speed-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(directory)
	started := time.Now()
	err = prober.run(ctx, generator, operation, work, directory)
	return time.Since(started), err
}

// speedWorkload is a short run of operation shaped like the real job, on
// the job's own source: a few sprite tiles (one FFmpeg each, as the job
// runs them), two preview or stereo segments, the first 20 s of a seek
// video, three pHash frame grabs.
func speedWorkload(input string, source stashPHashSource, params GenerateThumbnailParams) graphWorkload {
	durationMS := max(int64(source.duration*1000), 1_000)
	segmentMS := params.SegmentMS
	if segmentMS <= 0 {
		segmentMS = 750
	}
	// Keep the two decoder opens and the concat graph. For very large
	// frames, sample the opening GOPs instead of seeking across a cold
	// source six times per decoder path. Only the benchmark uses these cuts.
	segments := []int64{durationMS / 4, durationMS * 3 / 4}
	if source.layout.width*source.layout.height > maxUHDPixels {
		segments = []int64{0, min(durationMS/2, 2_000)}
		segmentMS = min(segmentMS, 750, durationMS/2)
	}
	at := func(fraction float64) float64 { return float64(durationMS) * fraction / 1000 }
	return graphWorkload{input: input, layout: source.layout, durationMS: min(durationMS, 20_000),
		segments:  segments,
		segmentMS: segmentMS, tiles: []float64{at(0.2), at(0.5), at(0.8)}, stereo: params.Stereo,
		phashSamples: []float64{at(0.2), at(0.5), at(0.8)}}
}

// applyBackgroundChoice decides, for a background decode whose plan starts
// on candidate's GPU, whether it runs there or in software (see the top of
// this file), measuring first when this device, operation and source class
// have no measurement on this build. A CPU choice leaves software alone in
// the plan. A pinned device was already the only candidate; it must still
// pass the rule. A service without a prober changes nothing, nor does one
// in hardware verification (Config.HardwareVerification).
func (service *Service) applyBackgroundChoice(ctx context.Context, assetType string, plan ExecutionPlan,
	candidate *backgroundCandidate, input string, params GenerateThumbnailParams) (ExecutionPlan, BackgroundChoice) {
	operation, ok := assetGraphOperation(assetType)
	if !ok || candidate == nil || len(plan.Executors) < 2 || !decodesOnHardware(plan.Executors[0]) {
		return plan, BackgroundChoice{GPU: candidate != nil, Reason: "not_measured_here"}
	}
	switch {
	case service.graphs == nil:
		return plan, BackgroundChoice{GPU: true, Reason: "no_prober"}
	case service.config.HardwareVerification:
		return plan, BackgroundChoice{GPU: true, Reason: "hardware_verification"}
	}
	software := func(choice BackgroundChoice) (ExecutionPlan, BackgroundChoice) {
		plan.Executors = plan.Executors[len(plan.Executors)-1:]
		return plan, choice
	}
	source := params.stashSource
	if source == nil {
		probed, err := probeStashPHashSource(ctx, service.fingerprintProbePath(), input)
		if err != nil {
			return software(chooseBackground(nil, true))
		}
		source = &probed
	}
	class := sourceClass(source.layout)
	_, digest := service.graphBuildDigest()
	key := graphSpeedKey(digest, candidate.capability, operation, class)
	speed, known, failed := service.graphs.cachedSpeed(key)
	if !known && !failed {
		hardware := service.hardwareGenerator(*candidate)
		speed, known = service.graphs.measure(ctx, key, class, hardware, operation, speedWorkload(input, *source, params))
		failed = !known
	}
	var measured *GraphSpeed
	if known {
		measured = &speed
	}
	choice := chooseBackground(measured, failed)
	if !choice.GPU {
		return software(choice)
	}
	return plan, choice
}

// backgroundDecision is, for the administrator's page, where operation runs
// in the background on capability's device and why: pinned, probe failed,
// each measured source class's choice, or no measurement.
type backgroundDecision struct {
	Decision     string // gpu, cpu, by_source, not_background
	Reason       string
	Measurements []GraphSpeed
}

func (service *Service) backgroundDecisionFor(capability Capability, operation hwgraph.Operation,
	probe string) backgroundDecision {
	switch operation {
	case hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode:
		return backgroundDecision{Decision: "not_background", Reason: "playback_prefers_strongest_encoder"}
	case hwgraph.PHashFrame:
		return backgroundDecision{Decision: "cpu", Reason: ReasonFingerprintCPUOnly}
	}
	pin := service.config.BackgroundDevice
	switch {
	case pin.Backend == hwgraph.Software:
		return backgroundDecision{Decision: "cpu", Reason: ReasonSoftwarePinned}
	case pin.Backend != "" && !pin.Matches(hwgraph.Backend(capability.Backend), capability.RuntimeSelector):
		return backgroundDecision{Decision: "cpu", Reason: ReasonPinnedElsewhere}
	case probe == "failed":
		return backgroundDecision{Decision: "cpu", Reason: ReasonProbeFailed}
	case operation == hwgraph.CoverFrame:
		// A thumbnail obeys the pin and allowlist (plannerDeviceRule); the
		// thumbnail planner then times each source on both paths.
		return backgroundDecision{Decision: "by_source", Reason: "thumbnail_planner_times_each_source"}
	}
	// A pinned device is decided like any other: by its measurements.
	if service.graphs == nil {
		return backgroundDecision{Decision: "cpu", Reason: ReasonNoMeasurement}
	}
	_, digest := service.graphBuildDigest()
	speeds := service.graphs.speedsWithPrefix(graphProbeKey(digest, capability, operation) + "\x00")
	if len(speeds) == 0 {
		return backgroundDecision{Decision: "cpu", Reason: ReasonNoMeasurement}
	}
	gpu, cpu := 0, 0
	for index := range speeds {
		if chooseBackground(&speeds[index], false).GPU {
			gpu++
		} else {
			cpu++
		}
	}
	decision := "by_source"
	if cpu == 0 {
		decision = "gpu"
	} else if gpu == 0 {
		decision = "cpu"
	}
	return backgroundDecision{Decision: decision, Reason: "measured", Measurements: speeds}
}

// isBackgroundDecode reports whether an asset type's plan is a background
// decode the measured choice applies to.
func isBackgroundDecode(assetType string) bool {
	switch assetType {
	case string(storage.SeekAssetSprite), string(storage.SeekAssetPreview), string(storage.SeekAssetStereoPreview),
		string(storage.SeekAssetVideo), string(storage.SeekAssetFingerprint):
		return true
	}
	return false
}
