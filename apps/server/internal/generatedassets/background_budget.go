package generatedassets

import (
	"context"
	"errors"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
)

const (
	// BackgroundGPUHold is the continuous outage before CPU processing of
	// heavy sources resumes, one job at a time.
	BackgroundGPUHold        = 24 * time.Hour
	backgroundGPUDeviceSlots = 1
)

type HeavyBackgroundMode string

const (
	HeavyBackgroundNormal HeavyBackgroundMode = ""
	HeavyBackgroundHeld   HeavyBackgroundMode = "held"
	HeavyBackgroundSlow   HeavyBackgroundMode = "slow"
)

type backgroundMediaKey struct{}
type heavyPermitKey struct{}
type cpuAllotmentKey struct{}
type gpuReleaseKey struct{}
type backgroundBudgetKey struct{}
type speedSampleKey struct{}

// WithBackgroundMedia marks durable generated work. Foreground paths do not
// take CPU permits, GPU slots or the heavy-source hold.
func WithBackgroundMedia(ctx context.Context) context.Context {
	return mediaexec.WithThreadLimit(context.WithValue(ctx, backgroundMediaKey{}, true), mediaexec.BackgroundThreadCap)
}

func isBackgroundMedia(ctx context.Context) bool {
	return ctx.Value(backgroundMediaKey{}) == true
}

func WithHeavyBackgroundPermit(ctx context.Context) context.Context {
	return context.WithValue(ctx, heavyPermitKey{}, true)
}

type BackgroundBudget struct {
	// StartupRemaining lets background Ceph seeks yield to interactive playback.
	StartupRemaining func() time.Duration
	// HighBitratePlayback limits new random reads even after the startup
	// pause, including work admitted before a viewer started playback.
	HighBitratePlayback func() bool
	frameSlot           chan struct{}

	percent       func(context.Context) (int, bool)
	cores         float64
	mu            sync.Mutex
	inUse         int
	preclaimed    int
	sampleUntil   time.Time
	comparisons   int
	sampleThreads int
	devices       map[string]int
	heavy         bool
	wake          chan struct{}
}

func NewBackgroundBudget(percent func(context.Context) (int, bool)) *BackgroundBudget {
	cores := float64(runtime.NumCPU())
	if quota, set := cgroupCPUCapacity(os.ReadFile); set {
		cores = min(cores, quota)
	}
	return &BackgroundBudget{frameSlot: make(chan struct{}, 1), percent: percent, cores: cores, devices: make(map[string]int), wake: make(chan struct{})}
}

// A nil delay identifies work outside the background Ceph path.
func competingPlayback(ctx context.Context, delay func() time.Duration) *BackgroundBudget {
	if delay == nil {
		return nil
	}
	b, _ := ctx.Value(backgroundBudgetKey{}).(*BackgroundBudget)
	if b != nil && b.HighBitratePlayback != nil && b.HighBitratePlayback() {
		return b
	}
	return nil
}

// Already admitted fingerprint jobs can have several decoders each waiting
// on the same startup timer. Allow one grab across those jobs at a time.
// Wait before starting the decode watchdog, and yield to cancellation.
func acquireFrameRead(ctx context.Context, delay func() time.Duration) (func(), error) {
	if err := waitForPlayback(ctx, delay); err != nil {
		return nil, err
	}
	budget := competingPlayback(ctx, delay)
	if budget == nil || budget.frameSlot == nil {
		return func() {}, nil
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case budget.frameSlot <- struct{}{}:
		release := func() { <-budget.frameSlot }
		if err := ctx.Err(); err != nil {
			release()
			return nil, err
		}
		return release, nil
	}
}

// A job already admitted can be about to open another set of decoders.
// Yield at a batch boundary, before starting any hardware stall watchdog.
// Charge at most one pause per pass and keep most of the deadline for work.
type backgroundReadGate struct {
	remaining func() time.Duration
}

func newBackgroundReadGate(ctx context.Context, input string) *backgroundReadGate {
	return &backgroundReadGate{remaining: cephStartupDelay(ctx, input)}
}

func (gate *backgroundReadGate) wait(ctx context.Context) error {
	if gate.remaining == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	pause := gate.remaining()
	if pause <= 0 {
		return nil
	}
	gate.remaining = nil
	if deadline, ok := ctx.Deadline(); ok {
		pause = min(pause, time.Until(deadline)/10)
	}
	return waitForPlayback(ctx, func() time.Duration { return pause })
}

func (budget *BackgroundBudget) notifyLocked() {
	close(budget.wake)
	budget.wake = make(chan struct{})
}

func (budget *BackgroundBudget) wait(ctx context.Context, device string, want int) (int, func(), error) {
	return budget.admit(ctx, device, want, false)
}

// Fingerprints claim CPU before their job lease and can hold it across all
// 25 seeks. Leave space for the two preview cuts while graph timings are
// cold, even before the first sample is queued.
func (budget *BackgroundBudget) allowSampling() {
	budget.mu.Lock()
	defer budget.mu.Unlock()
	budget.sampleUntil = time.Now().Add(graphSpeedBudget)
}

// Protect the same pair across alternating GPU and CPU rounds. Otherwise
// a thumbnail can take the last CPU slots during every GPU round. Concurrent
// comparisons share this headroom and still acquire real permits per run.
func (budget *BackgroundBudget) sampling(ctx context.Context) (context.Context, func()) {
	budget.mu.Lock()
	budget.comparisons++
	budget.mu.Unlock()
	return context.WithValue(ctx, speedSampleKey{}, budget), func() {
		budget.mu.Lock()
		defer budget.mu.Unlock()
		budget.comparisons--
		if budget.comparisons == 0 {
			budget.notifyLocked()
		}
	}
}

func (budget *BackgroundBudget) admit(ctx context.Context, device string, want int, preclaim bool) (int, func(), error) {
	sample := ctx.Value(speedSampleKey{}) == budget
	for ctx.Err() == nil {
		percent, valid := 0, true
		if device == "" {
			percent, valid = budget.percent(ctx)
		}
		budget.mu.Lock()
		available := backgroundGPUDeviceSlots - budget.devices[device]
		minimum := 1
		if device == "" {
			// Whole-thread permits round down, with one runnable thread on a
			// small worker where the percentage would round to zero.
			limit := max(1, int(budget.cores*float64(percent)/100))
			available = limit - budget.inUse
			// Keep a full pair of two-thread grabs on small hosts. A
			// running sample already occupies its share of the headroom.
			bulkLimit := max(mediaexec.BackgroundThreadCap, limit-2)
			if budget.comparisons > 0 && !sample {
				available = min(available, bulkLimit-(budget.inUse-budget.sampleThreads))
			} else if preclaim && time.Now().Before(budget.sampleUntil) {
				available = min(available, bulkLimit-budget.preclaimed)
			}
			if want > mediaexec.BackgroundThreadCap {
				// Retain an independent one-thread damage check when the
				// configured budget can support at least two threads.
				minimum = min(2, limit)
			}
		}
		take := min(want, available)
		if valid && take >= minimum {
			if device == "" {
				budget.inUse += take
				if sample {
					budget.sampleThreads += take
				}
				if preclaim {
					budget.preclaimed += take
				}
			} else {
				budget.devices[device] += take
			}
			budget.mu.Unlock()
			return take, sync.OnceFunc(func() {
				budget.mu.Lock()
				defer budget.mu.Unlock()
				if device == "" {
					budget.inUse -= take
					if sample {
						budget.sampleThreads -= take
					}
					if preclaim {
						budget.preclaimed -= take
					}
				} else {
					budget.devices[device] -= take
				}
				budget.notifyLocked()
			}), nil
		}
		wake := budget.wake
		budget.mu.Unlock()
		timer := time.NewTimer(time.Second)
		select {
		case <-wake:
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
	return 0, nil, ctx.Err()
}

func (budget *BackgroundBudget) tryHeavy() (func(), bool) {
	budget.mu.Lock()
	defer budget.mu.Unlock()
	if budget.heavy {
		return nil, false
	}
	budget.heavy = true
	return sync.OnceFunc(func() {
		budget.mu.Lock()
		defer budget.mu.Unlock()
		budget.heavy = false
		budget.notifyLocked()
	}), true
}

// HeavyBackgroundMode describes a stall only when all eligible background
// devices are unproven since a stall. A healthy alternate GPU keeps the
// queue moving. An installation without a GPU has no stall to hold for.
func (service *Service) HeavyBackgroundMode(ctx context.Context) HeavyBackgroundMode {
	if service.config.BackgroundBudget == nil || service.config.BackgroundDevice.Backend == hwgraph.Software {
		return HeavyBackgroundNormal
	}
	breaker := service.hardwareDecode.process()
	if !breaker.HasDeviceOutages() {
		return HeavyBackgroundNormal
	}
	shortest := time.Duration(1<<63 - 1)
	found := false
	pin := service.config.BackgroundDevice
	for _, device := range service.sensedDevices(ctx) {
		backend := hwgraph.Backend(device.Backend)
		if hwgraph.HWAccel(backend) == "" || (deviceNeedsSelector(backend) && device.RuntimeSelector == "") ||
			!hwgraph.Allowed(service.config.HardwareDevices, backend, device.RuntimeSelector) ||
			(pin.Backend != "" && !pin.Matches(backend, device.RuntimeSelector)) {
			continue
		}
		key := hardwarestall.DeviceKey(device.Backend, device.RuntimeSelector)
		outage, stalled := breaker.DeviceOutage(key)
		if !stalled {
			return HeavyBackgroundNormal
		}
		found = true
		shortest = min(shortest, outage)
	}
	if !found {
		return HeavyBackgroundNormal
	}
	if shortest >= BackgroundGPUHold {
		return HeavyBackgroundSlow
	}
	return HeavyBackgroundHeld
}

func (service *Service) TryHeavyBackground() (func(), bool) {
	return service.config.BackgroundBudget.tryHeavy()
}

func (service *Service) HeavyBackgroundBusy() bool {
	budget := service.config.BackgroundBudget
	budget.mu.Lock()
	defer budget.mu.Unlock()
	return budget.heavy
}

func backgroundExecutor(ctx context.Context, executor PlannedExecutor, fingerprint bool) (
	context.Context, func(), error) {
	budget, _ := ctx.Value(backgroundBudgetKey{}).(*BackgroundBudget)
	if budget == nil || ctx.Value(cpuAllotmentKey{}) != nil {
		return ctx, func() {}, nil
	}
	generator, ok := executor.Generator.(ffmpegGenerator)
	if ok && generator.hwaccel != "" {
		_, release, err := budget.wait(ctx, hardwarestall.DeviceKey(generator.hwaccel, generator.device), 1)
		if err != nil {
			return ctx, nil, err
		}
		return context.WithValue(ctx, gpuReleaseKey{}, release), release, nil
	}
	want := mediaexec.BackgroundThreadCap
	if fingerprint {
		want *= stashPHashFrameConcurrency
	}
	allotment, release, err := budget.wait(ctx, "", want)
	if err != nil {
		return ctx, nil, err
	}
	return withCPUAllotment(ctx, allotment, fingerprint), release, nil
}

// releaseBackgroundGPU yields the device before a CPU-only tail. The
// executor's release is idempotent, including on its normal cleanup path.
func releaseBackgroundGPU(ctx context.Context) {
	if release, ok := ctx.Value(gpuReleaseKey{}).(func()); ok {
		release()
	}
}

// ReserveBackgroundFingerprint is called before the job claims its lease.
// The pHash executor is always software, so it knows its resource class
// without opening the source or taking a GPU slot.
func (service *Service) ReserveBackgroundFingerprint(wait, work context.Context) (context.Context, func(), error) {
	budget := service.config.BackgroundBudget
	if budget == nil {
		return work, func() {}, nil
	}
	allotment, release, err := budget.admit(wait, "", mediaexec.BackgroundThreadCap*stashPHashFrameConcurrency, true)
	if err != nil {
		return work, nil, err
	}
	return withCPUAllotment(work, allotment, true), release, nil
}

func withCPUAllotment(ctx context.Context, allotment int, fingerprint bool) context.Context {
	threads := allotment
	if fingerprint && allotment >= 4 {
		// A pHash has at most two concurrent default-thread grabs. Keeping
		// two threads per grab where possible retains the one-thread check.
		threads = allotment / stashPHashFrameConcurrency
	}
	ctx = mediaexec.WithThreadLimit(ctx, threads)
	return context.WithValue(ctx, cpuAllotmentKey{}, allotment)
}

// ErrBackgroundAdmission marks a resource wait that should be requeued
// with a short backoff. The job keeps its existing claim deferral code.
var ErrBackgroundAdmission = errors.New("background media is waiting for admission")

func (service *Service) admitSoftwareFallback(ctx context.Context, jobID string) (func(), error) {
	noop := func() {}
	if !isBackgroundMedia(ctx) || ctx.Value(heavyPermitKey{}) == true {
		return noop, nil
	}
	mode := service.HeavyBackgroundMode(ctx)
	if mode == HeavyBackgroundNormal {
		return noop, nil
	}
	queue, ok := service.repository.(interface {
		HeavyGeneratedAssetJob(context.Context, string) (bool, error)
	})
	if !ok {
		return noop, nil
	}
	heavy, err := queue.HeavyGeneratedAssetJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	if !heavy {
		return noop, nil
	}
	if mode == HeavyBackgroundSlow {
		if release, ok := service.TryHeavyBackground(); ok {
			return release, nil
		}
	}
	return nil, ErrBackgroundAdmission
}

func backgroundDeferred(cause error) error {
	if cause != ErrBackgroundAdmission {
		cause = errors.Join(ErrBackgroundAdmission, cause)
	}
	return &RunError{Code: "claim_deferred", Cause: cause, Deferred: true, Retryable: true}
}
