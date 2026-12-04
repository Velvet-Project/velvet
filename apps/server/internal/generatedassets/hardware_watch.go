package generatedassets

import (
	"context"
	"log/slog"
	"sort"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// hardwareSnapshot is one pass's allowed devices (key to backend) and FFmpeg
// build digest (which covers the kernel and GPU driver versions).
type hardwareSnapshot struct {
	devices map[string]string
	digest  string
}

// hardwareChange is what changed between two passes.
type hardwareChange struct {
	added, removed []string
	rebuilt        bool
}

func compareHardware(previous, current hardwareSnapshot) hardwareChange {
	var change hardwareChange
	for key := range current.devices {
		if _, known := previous.devices[key]; !known {
			change.added = append(change.added, key)
		}
	}
	for key := range previous.devices {
		if _, present := current.devices[key]; !present {
			change.removed = append(change.removed, key)
		}
	}
	sort.Strings(change.added)
	sort.Strings(change.removed)
	change.rebuilt = previous.digest != "" && current.digest != "" && previous.digest != current.digest
	return change
}

func (service *Service) hardwareSnapshotOf(devices map[string][]Capability) hardwareSnapshot {
	snapshot := hardwareSnapshot{devices: make(map[string]string, len(devices))}
	for key, capabilities := range devices {
		snapshot.devices[key] = capabilities[0].Backend
	}
	_, snapshot.digest = service.graphBuildDigest()
	return snapshot
}

// watchHardware senses devices again until ctx ends.
func (service *Service) watchHardware(ctx context.Context, previous hardwareSnapshot) {
	interval := service.config.PlaybackProbeWatchInterval
	if interval <= 0 {
		interval = capabilityCacheTTL
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		previous = service.hardwarePass(ctx, previous)
	}
}

// hardwarePass updates the inventory and probes new devices, or every device after a rebuild.
func (service *Service) hardwarePass(ctx context.Context, previous hardwareSnapshot) hardwareSnapshot {
	if expirer, ok := service.planner.(interface{ expireDetection() }); ok {
		expirer.expireDetection()
	}
	devices, order, err := service.devicesByKeyChecked(ctx)
	if err != nil {
		slog.Warn("GPUs could not be sensed; the watch keeps the last devices", "error", err)
		return previous
	}
	current := service.hardwareSnapshotOf(devices)
	playbackRefresh := service.updatePlaybackProbeDevices(devices, current.digest)
	change := compareHardware(previous, current)
	for _, key := range change.removed {
		slog.Warn("a GPU is no longer sensed", "device", key, "backend", previous.devices[key])
	}
	for _, key := range change.added {
		slog.Info("a new GPU is sensed", "device", key, "backend", current.devices[key])
	}
	if service.inventory != nil {
		service.inventory.observe(ctx, current.devices, time.Now())
	}
	if change.rebuilt {
		slog.Info("FFmpeg or a GPU driver changed; probing every GPU again")
		if playbackRefresh == nil {
			service.probeDevices(ctx, devices, order)
			return current
		}
	}
	for _, key := range order {
		if !change.rebuilt && !playbackRefresh[key] {
			if _, known := previous.devices[key]; known {
				continue
			}
		}
		if service.hardwareDecode.open(key) {
			continue
		}
		starts := service.stallBreaker().HardwareRunStarts(key)
		service.refreshDeviceAndReportRecovery(ctx, key, devices[key], starts)
	}
	return current
}

// A re-probe gives busy hardware playback at most reprobeIdleLimit to finish.
var (
	reprobeIdlePoll  = 10 * time.Second
	reprobeIdleLimit = 30 * time.Minute
)

// awaitIdleDevice returns a playback start count taken before it found the GPU idle.
func (service *Service) awaitIdleDevice(ctx context.Context, key string) (starts uint64, idle bool) {
	deadline := time.Now().Add(reprobeIdleLimit)
	stall := service.stallBreaker()
	for {
		starts := stall.HardwareRunStarts(key)
		if stall.HardwareRuns(key) == 0 {
			return starts, true
		}
		if !time.Now().Before(deadline) {
			return 0, false
		}
		select {
		case <-ctx.Done():
			return 0, false
		case <-time.After(reprobeIdlePoll):
		}
	}
}

// ReprobeDevices resets the GPU baseline and re-runs probes in the background.
func (service *Service) ReprobeDevices(ctx context.Context) error {
	prober := service.graphs
	if prober != nil {
		prober.mu.Lock()
		if prober.closed || prober.reprobing {
			prober.mu.Unlock()
			return nil
		}
		prober.reprobing = true
		prober.warming.Add(1)
		prober.mu.Unlock()
	}
	go func() {
		ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		defer cancel()
		if prober != nil {
			defer prober.warming.Done()
			defer func() {
				prober.mu.Lock()
				prober.reprobing = false
				prober.mu.Unlock()
			}()
			stop := context.AfterFunc(prober.base, cancel)
			defer stop()
		}
		if expirer, ok := service.planner.(interface{ expireDetection() }); ok {
			expirer.expireDetection()
		}
		devices, order, err := service.devicesByKeyChecked(ctx)
		if err != nil {
			slog.Warn("GPUs could not be sensed; the re-probe is skipped", "error", err)
			return
		}
		snapshot := service.hardwareSnapshotOf(devices)
		if service.inventory != nil {
			service.inventory.reset(ctx, snapshot.devices, time.Now())
		}
		slog.Info("an administrator asked to re-probe every GPU", "devices", len(order))
		for _, key := range order {
			if service.hardwareDecode.open(key) {
				slog.Info("a paused GPU is re-probed by its recovery check after the cooldown", "device", key)
				continue
			}
			starts, idle := service.awaitIdleDevice(ctx, key)
			if !idle {
				if ctx.Err() == nil {
					slog.Warn("a GPU stayed busy with playback; its re-probe is skipped", "device", key)
				}
				continue
			}
			service.refreshDeviceAndReportRecovery(ctx, key, devices[key], starts)
		}
	}()
	return nil
}

// LostDevices reports missing GPUs for the device page.
func (service *Service) LostDevices(ctx context.Context) ([]LostDevice, error) {
	if service.inventory == nil {
		return nil, nil
	}
	devices, _, err := service.devicesByKeyChecked(ctx)
	if err != nil {
		return nil, err
	}
	return service.inventory.lost(ctx, service.hardwareSnapshotOf(devices).devices), nil
}

func (service *Service) refreshDeviceAndReportRecovery(ctx context.Context, key string, capabilities []Capability, starts uint64) {
	breaker := service.hardwareDecode.process()
	generation := breaker.Generation(key)
	probed, failed, kept := service.refreshDevice(ctx, key, capabilities, starts, true)
	if ctx.Err() == nil && kept && probed > 0 && failed == 0 {
		breaker.DeviceProbesPassed(key, generation)
	}
}

// refreshDevice re-runs one GPU's graphs in place and restores the previous set if playback overlaps or any probe is inconclusive.
func (service *Service) refreshDevice(ctx context.Context, key string, capabilities []Capability, starts uint64, includeHEVC bool) (probed, failed int, kept bool) {
	prober := service.graphs
	if prober == nil {
		return 0, 0, false
	}
	_, digest := service.graphBuildDigest()
	type graph struct {
		capability Capability
		operation  hwgraph.Operation
		key        string
		// codec is "" for the H.264 graphs, else the HEVC or Main10 probe key.
		codec string
	}
	var graphs []graph
	var keys []string
	previous := map[string]GraphProbe{}
	for _, capability := range capabilities {
		for _, operation := range hwgraph.Operations {
			if !service.backgroundMayUse(capability, operation) {
				continue
			}
			probeKey := graphProbeKey(digest, capability, operation)
			graphs = append(graphs, graph{capability: capability, operation: operation, key: probeKey})
		}
		if !includeHEVC {
			continue
		}
		for _, operation := range hevcPlaybackOperations {
			if !service.backgroundMayUse(capability, operation) {
				continue
			}
			probeKey := graphProbeKeyFor(digest, capability, operation, transcode.CodecHEVC)
			graphs = append(graphs, graph{capability: capability, operation: operation, key: probeKey,
				codec: transcode.CodecHEVC})
			if service.config.SkipMain10Probe {
				continue
			}
			// Main10 right after its HEVC probe, which it requires.
			hdrKey := graphProbeKeyFor(digest, capability, operation, transcode.ProbeHEVCHDR)
			graphs = append(graphs, graph{capability: capability, operation: operation, key: hdrKey,
				codec: transcode.ProbeHEVCHDR})
		}
	}
	for _, graph := range graphs {
		keys = append(keys, graph.key)
		if result, had := prober.cached(graph.key); had {
			previous[graph.key] = result
		}
	}
	keepPrevious := false
	var skippedHEVC []string
	for _, graph := range graphs {
		if ctx.Err() != nil {
			keepPrevious = true
			break
		}
		generator := service.probeGenerator(graph.capability, graph.operation)
		if graph.codec != "" {
			hevcGenerator, ready := service.hevcProbeGenerator(graph.capability, graph.operation)
			if graph.codec == transcode.ProbeHEVCHDR {
				hevcGenerator, ready = service.hevcHDRProbeGenerator(graph.capability, graph.operation)
			}
			if !ready {
				skippedHEVC = append(skippedHEVC, graph.key)
				continue
			}
			generator = hevcGenerator
		}
		// An HEVC or Main10 probe that records nothing keeps its old result; neither decides health.
		if _, recorded := prober.probe(ctx, graph.key, generator, graph.operation); !recorded && graph.codec == "" {
			keepPrevious = true
		}
	}
	stall := service.stallBreaker()
	kept = !keepPrevious && stall.HardwareRuns(key) == 0 && stall.HardwareRunStarts(key) == starts
	if !kept {
		prober.replaceDevice(keys, previous)
	} else if len(skippedHEVC) > 0 {
		// Drop HEVC results without a passed H.264 prerequisite only once the refresh is kept.
		prober.replaceDevice(skippedHEVC, nil)
	}
	for _, graph := range graphs {
		if !probeChecksDevice(graph.operation) || graph.codec != "" {
			continue
		}
		probed++
		if result, known := prober.cached(graph.key); !known || !result.Passed {
			failed++
		}
	}
	return probed, failed, kept
}

// stallBreaker is the breaker playback counts hardware runs on: the shared one
// when configured, else the service's own.
func (service *Service) stallBreaker() *hardwarestall.Breaker {
	if service.config.HardwareStall != nil {
		return service.config.HardwareStall
	}
	return service.hardwareDecode.process()
}
