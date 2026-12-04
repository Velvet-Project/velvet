package playback

import (
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// decodeSite is where a hardware session's decode runs.
type decodeSite int

const (
	decodeOnDevice   decodeSite = iota // the encoding GPU decodes too
	decodeOnCPU                        // the CPU decodes; the GPU only encodes
	decodeInSoftware                   // no GPU: the software executor (working paths only)
)

// fallbackCause is why a hardware session cannot run as planned.
type fallbackCause int

const (
	causeDevicePaused      fallbackCause = iota // the breaker paused the GPU
	causeFileQuarantined                        // the file went on the GPU quarantine list
	causeDecodeSlotBusy                         // other playback holds the device's decode slot
	causeDecodeError                            // the GPU run printed a decode error
	causeStalled                                // the GPU run stopped producing output
	causeOutputFailed                           // the GPU run finished but its package failed
	causeRemoteUnavailable                      // the worker or its transport could not serve the run
	causeSourceUnsupported                      // the GPU's decoder is not trusted with the source
	causeRemembered                             // a recent session of the file found this path
)

// String is the cause's name in logs.
func (cause fallbackCause) String() string {
	switch cause {
	case causeDevicePaused:
		return "device_paused"
	case causeFileQuarantined:
		return "file_quarantined"
	case causeDecodeSlotBusy:
		return "decode_slot_busy"
	case causeDecodeError:
		return "decode_error"
	case causeStalled:
		return "stalled"
	case causeOutputFailed:
		return "output_failed"
	case causeRemoteUnavailable:
		return "remote_unavailable"
	case causeSourceUnsupported:
		return "source_unsupported"
	case causeRemembered:
		return "remembered"
	}
	return "unknown"
}

// remembered reports whether the path that worked after cause is kept for
// the file's next sessions. A paused device, a busy slot and a quarantined
// file have their own state.
func (cause fallbackCause) remembered() bool {
	switch cause {
	case causeDecodeError, causeStalled, causeOutputFailed:
		return true
	}
	return false
}

// cpuDecodeFirst reports whether cause tries the same GPU's encoder with the
// CPU decoding before software. ready is that device's PlaybackEncode probe.
func cpuDecodeFirst(cause fallbackCause, ready bool) bool {
	if !ready {
		return false
	}
	switch cause {
	case causeFileQuarantined, causeDecodeSlotBusy, causeDecodeError, causeStalled, causeSourceUnsupported,
		causeRemembered:
		return true
	}
	return false
}

// startsOnCPU keeps planner and delivery on the same graph for sources that need CPU decoding.
func startsOnCPU(unsupported, quarantined, ready bool) bool {
	return (unsupported || quarantined) && ready
}

func deviceCPUDecodeReady(ready func(string, string) bool, executor, selector string) bool {
	return ready != nil && ready(executor, selector)
}

func (service *DeliveryService) cpuDecodeReady(session storage.PlaybackSession) bool {
	return deviceCPUDecodeReady(service.config.CPUDecodeReady, session.Executor, session.ExecutorDevice) &&
		service.cpuDecodeFits(session, playbackStreamPlan(session))
}

// cpuDecodeFits checks that switching graphs preserves the session's HEVC output.
func (service *DeliveryService) cpuDecodeFits(session storage.PlaybackSession, plan transcode.Plan) bool {
	return service.hevcFits(plan, session.Executor, session.ExecutorDevice, hwgraph.PlaybackEncode)
}

func (service *DeliveryService) hevcFits(plan transcode.Plan, executor, selector string, operation hwgraph.Operation) bool {
	if !transcode.HEVCOutput(plan) {
		return true
	}
	class := service.config.HEVCClass
	if plan.OutputHDR != "" {
		// A Main10 session needs that graph's Main10 proof; without it software tone-maps.
		class = service.config.HEVCHDRClass
	}
	return class != nil &&
		class(executor, selector, operation).Holds(plan.ExpectedWidth, plan.ExpectedHeight, plan.HEVCFrameRate())
}

type hardwareStart struct {
	site  decodeSite
	cause fallbackCause
}

func (start hardwareStart) refused() bool {
	return start.site == decodeInSoftware && (start.cause == causeDevicePaused || start.cause == causeFileQuarantined)
}

// hardwareStart selects the initial graph before admission or FFmpeg startup.
func (service *DeliveryService) hardwareStart(session storage.PlaybackSession) hardwareStart {
	if service.config.HardwareStall.Open(hardwarestall.DeviceKey(session.Executor, session.ExecutorDevice)) {
		return hardwareStart{decodeInSoftware, causeDevicePaused}
	}
	plan := playbackStreamPlan(session)
	quarantined := service.config.HardwareStall.FileExcluded(session.BlobID)
	cause := causeSourceUnsupported
	if quarantined {
		cause = causeFileQuarantined
	} else if site, ok := service.workingPaths().lookup(session); ok {
		if site == decodeInSoftware {
			return hardwareStart{decodeInSoftware, causeRemembered}
		}
		if site == decodeOnCPU {
			if service.cpuDecodeReady(session) {
				return hardwareStart{decodeOnCPU, causeRemembered}
			}
			if transcode.HEVCOutput(plan) {
				return hardwareStart{decodeInSoftware, causeRemembered}
			}
		}
	}
	if plan.GPUDecodeUnsupported || quarantined {
		ready := deviceCPUDecodeReady(service.config.CPUDecodeReady, session.Executor, session.ExecutorDevice)
		if startsOnCPU(plan.GPUDecodeUnsupported, quarantined, ready) {
			if service.cpuDecodeFits(session, plan) {
				return hardwareStart{decodeOnCPU, cause}
			}
			return hardwareStart{decodeInSoftware, cause}
		}
		if quarantined {
			return hardwareStart{decodeInSoftware, cause}
		}
	}
	return hardwareStart{site: decodeOnDevice}
}

// workingPathLifetime is how long a file's working fallback is reused before
// its GPU decode gets another chance.
const workingPathLifetime = time.Hour

// maxWorkingPaths bounds the memory; past it a new path is not kept.
const maxWorkingPaths = 1024

// workingPaths remembers, per file and device, where a session ended up after
// its GPU decode failed, so the next session starts there. In memory only.
type workingPaths struct {
	now   func() time.Time
	mu    sync.Mutex
	paths map[string]workingPath
}

type workingPath struct {
	site  decodeSite
	until time.Time
}

func newWorkingPaths(now func() time.Time) *workingPaths {
	return &workingPaths{now: now, paths: map[string]workingPath{}}
}

func workingPathKey(session storage.PlaybackSession) string {
	return session.BlobID + "\x00" + hardwarestall.DeviceKey(session.Executor, session.ExecutorDevice)
}

func (paths *workingPaths) remember(session storage.PlaybackSession, site decodeSite) {
	if session.BlobID == "" {
		return
	}
	paths.mu.Lock()
	defer paths.mu.Unlock()
	now := paths.now()
	if len(paths.paths) >= maxWorkingPaths {
		for key, path := range paths.paths {
			if !now.Before(path.until) {
				delete(paths.paths, key)
			}
		}
		if len(paths.paths) >= maxWorkingPaths {
			return
		}
	}
	paths.paths[workingPathKey(session)] = workingPath{site: site, until: now.Add(workingPathLifetime)}
}

func (paths *workingPaths) lookup(session storage.PlaybackSession) (decodeSite, bool) {
	paths.mu.Lock()
	defer paths.mu.Unlock()
	key := workingPathKey(session)
	path, ok := paths.paths[key]
	if !ok {
		return decodeOnDevice, false
	}
	if !paths.now().Before(path.until) {
		delete(paths.paths, key)
		return decodeOnDevice, false
	}
	return path.site, true
}

func (service *DeliveryService) workingPaths() *workingPaths {
	service.pathsOnce.Do(func() { service.paths = newWorkingPaths(time.Now) })
	return service.paths
}
