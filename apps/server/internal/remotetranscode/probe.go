package remotetranscode

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
)

// WorkerProber senses and probes local hardware playback encoders on a worker
// using generatedassets.New without a database repository.
type WorkerProber struct {
	service *generatedassets.Service
	breaker *hardwarestall.Breaker
	ready   atomic.Bool
}

// NewWorkerProber builds a worker-only generatedassets service rooted in
// scratchDir/probe and configured to probe only playback graphs.
func NewWorkerProber(ffmpegPath, ffprobePath, scratchDir string, hardwareDevices []hwgraph.DeviceSelector) (*WorkerProber, error) {
	probeDir := filepath.Join(scratchDir, "probe")
	if err := os.MkdirAll(probeDir, 0o700); err != nil {
		return nil, fmt.Errorf("create worker probe directory: %w", err)
	}
	breaker := hardwarestall.New(0)
	// Pinning BackgroundDevice to software tells WarmGraphProbes to skip
	// generated-asset background graphs (thumbnails, sprites, previews, seek
	// video) and probe only PlaybackTranscode and PlaybackEncode.
	// The sensing and graph-probing paths never touch the repository.
	service := generatedassets.New(nil, generatedassets.Config{
		FFmpegPath:                 ffmpegPath,
		FFprobePath:                ffprobePath,
		PersistentRoot:             probeDir,
		RuntimeRoot:                probeDir,
		HardwareStall:              breaker,
		HardwareDevices:            hardwareDevices,
		PlaybackProbeWatchInterval: pollInterval,
		BackgroundDevice:           hwgraph.DeviceSelector{Backend: hwgraph.Software},
		// The worker protocol carries no Main10 proof yet, so its probes would only delay readiness.
		SkipMain10Probe: true,
	})
	return &WorkerProber{service: service, breaker: breaker}, nil
}

// Warm runs WarmGraphProbes and waits for completion before marking the prober
// ready.
func (prober *WorkerProber) Warm(ctx context.Context) {
	prober.service.WarmGraphProbes(ctx)
	prober.service.WaitGraphProbes()
	if ctx.Err() == nil {
		prober.ready.Store(true)
	}
}

// Ready reports whether startup graph probes have completed.
func (prober *WorkerProber) Ready() bool {
	return prober.ready.Load()
}

// Devices returns the hardware watch's current playback encoders and their probe states.
func (prober *WorkerProber) Devices() []DeviceCapability {
	encoders := prober.service.PlaybackProbeDevices()
	devices := make([]DeviceCapability, 0, len(encoders))
	for _, encoder := range encoders {
		devices = append(devices, DeviceCapability{
			Backend:       encoder.Capability.Backend,
			Selector:      encoder.Capability.RuntimeSelector,
			DeviceID:      encoder.Capability.DeviceID,
			EncodeMode:    encoder.EncodeMode,
			H264:          encoder.H264,
			H264CPUDecode: encoder.H264CPUDecode,
			HEVC:          encoder.HEVC,
			HEVCCPUDecode: encoder.HEVCCPUDecode,
		})
	}
	return devices
}

// Close stops running probes, cleans up the probe clip, and shuts down the
// worker-local stall breaker.
func (prober *WorkerProber) Close() error {
	err := prober.service.CloseGraphProbes()
	prober.breaker.Shutdown()
	return err
}
