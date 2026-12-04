package generatedassets

import (
	"cmp"
	"slices"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

type playbackDeviceIdentity struct {
	backend, id, selector string
}

type watchedPlaybackDevice struct {
	capability Capability
	since      time.Time
	hevc       bool
}

// PlaybackDeviceProbes describes one watched encoder's proof for each codec and decode path.
type PlaybackDeviceProbes struct {
	Capability    Capability
	EncodeMode    string
	H264          hwgraph.PlaybackProbe
	H264CPUDecode hwgraph.PlaybackProbe
	HEVC          hwgraph.PlaybackProbe
	HEVCCPUDecode hwgraph.PlaybackProbe
}

// updatePlaybackProbeDevices publishes the inventory and returns devices due for fresh proof.
func (service *Service) updatePlaybackProbeDevices(devices map[string][]Capability, digest string) map[string]bool {
	prober := service.graphs
	if prober == nil || service.config.PlaybackProbeWatchInterval <= 0 {
		return nil
	}
	build, _ := service.graphBuildDigest()
	current := make(map[playbackDeviceIdentity]watchedPlaybackDevice)
	refresh := make(map[string]bool)
	now := prober.clock()
	prober.mu.Lock()
	defer prober.mu.Unlock()
	for key, capabilities := range devices {
		for _, capability := range capabilities {
			backend := hwgraph.Backend(capability.Backend)
			if !slices.Contains(hwgraph.PlaybackOrder, backend) || !build.HasEncoder(hwgraph.HardwareEncoder(backend)) ||
				!hwgraph.EncodeVerified(backend, capability.RuntimeSelector) {
				continue
			}
			id := playbackDeviceIdentity{capability.Backend, capability.DeviceID, capability.RuntimeSelector}
			since := now
			if previous, known := prober.playbackDevices[id]; known && prober.playbackDigest == digest {
				since = previous.since
				result, known := prober.currentPlaybackProbe(digest, previous, hwgraph.PlaybackTranscode, transcode.CodecH264)
				if !known || (!result.Passed && now.Sub(result.At) >= graphProbeRetryAfter) {
					refresh[key] = true
				}
			} else {
				refresh[key] = true
			}
			current[id] = watchedPlaybackDevice{capability: capability, since: since,
				hevc: build.HasEncoder(hwgraph.PlaybackEncoder(backend, transcode.CodecHEVC))}
		}
	}
	prober.playbackDevices, prober.playbackDigest = current, digest
	return refresh
}

// currentPlaybackProbe requires the probe to have started since this sighting.
func (prober *graphProber) currentPlaybackProbe(digest string, device watchedPlaybackDevice, operation hwgraph.Operation,
	codec string) (GraphProbe, bool) {
	result, known := prober.results[graphProbeKeyFor(digest, device.capability, operation, codec)]
	return result, known && !result.At.Add(-result.Duration).Before(device.since)
}

// PlaybackProbeDevices returns the watch's current encoders and a coherent snapshot of their proof.
func (service *Service) PlaybackProbeDevices() []PlaybackDeviceProbes {
	prober := service.graphs
	if prober == nil {
		return nil
	}
	prober.mu.Lock()
	devices := make([]PlaybackDeviceProbes, 0, len(prober.playbackDevices))
	for _, device := range prober.playbackDevices {
		devices = append(devices, prober.playbackDeviceProbes(device))
	}
	prober.mu.Unlock()
	slices.SortFunc(devices, func(a, b PlaybackDeviceProbes) int {
		if order := cmp.Compare(slices.Index(hwgraph.PlaybackOrder, hwgraph.Backend(a.Capability.Backend)),
			slices.Index(hwgraph.PlaybackOrder, hwgraph.Backend(b.Capability.Backend))); order != 0 {
			return order
		}
		return cmp.Compare(a.Capability.RuntimeSelector, b.Capability.RuntimeSelector)
	})
	return devices
}

// playbackDeviceProbes reads the four results under the prober lock.
func (prober *graphProber) playbackDeviceProbes(device watchedPlaybackDevice) PlaybackDeviceProbes {
	read := func(codec string, operation hwgraph.Operation, mode string) (hwgraph.PlaybackProbe, string) {
		result, known := prober.currentPlaybackProbe(prober.playbackDigest, device, operation, codec)
		if !known || (mode != "" && mode != result.EncodeMode) {
			return hwgraph.PlaybackProbe{State: hwgraph.ProbeProbing}, ""
		}
		if !result.Passed {
			return hwgraph.PlaybackProbe{State: hwgraph.ProbeFailed}, ""
		}
		return hwgraph.PlaybackProbe{State: hwgraph.ProbeProven, HEVCClass: result.HEVCClass}, result.EncodeMode
	}
	deviceProbes := PlaybackDeviceProbes{Capability: device.capability}
	deviceProbes.H264, deviceProbes.EncodeMode = read(transcode.CodecH264, hwgraph.PlaybackTranscode, "")
	mode := encodeModeID(deviceProbes.EncodeMode)
	deviceProbes.H264CPUDecode, _ = read(transcode.CodecH264, hwgraph.PlaybackEncode, mode)
	switch {
	case !device.hevc || deviceProbes.H264.State == hwgraph.ProbeFailed:
		deviceProbes.HEVC = hwgraph.PlaybackProbe{State: hwgraph.ProbeFailed}
		deviceProbes.HEVCCPUDecode = deviceProbes.HEVC
	case deviceProbes.H264.State == hwgraph.ProbeProven:
		deviceProbes.HEVC, _ = read(transcode.CodecHEVC, hwgraph.PlaybackTranscode, mode)
		deviceProbes.HEVCCPUDecode, _ = read(transcode.CodecHEVC, hwgraph.PlaybackEncode, mode)
	default:
		deviceProbes.HEVC = hwgraph.PlaybackProbe{State: hwgraph.ProbeProbing}
		deviceProbes.HEVCCPUDecode = deviceProbes.HEVC
	}
	return deviceProbes
}
