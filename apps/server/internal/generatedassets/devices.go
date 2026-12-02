package generatedassets

import (
	"context"
	"slices"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Background decodes on every vendor's GPU. A sprite, preview,
// stereo preview, seek video or pHash plan takes the first sensed device, of
// any backend, that is:
//
//   - allowed (Config.HardwareDevices) and, when background work is pinned
//     (Config.BackgroundDevice), the pinned device;
//   - not paused by the stall breaker, which is keyed per device, so a
//     wedged Intel iGPU never stops an NVIDIA card on the same host;
//   - not quarantined for this operation after repeated failures;
//   - for a source file on the GPU quarantine list (a GPU reset's error on it),
//     none at all: every one of its decodes is software;
//   - one whose graph for this operation passed its capability probe on this
//     FFmpeg build (graphProber), so a graph that fails disables only itself,
//     on that device;
//   - for a pHash, not disabled for changing fingerprints.
//
// The order is hwgraph.BackgroundOrder, devices of one backend in selector
// order. Software is always the last executor.

// assetGraphOperation is the hwgraph operation an asset type decodes with.
func assetGraphOperation(assetType string) (hwgraph.Operation, bool) {
	switch assetType {
	case string(storage.SeekAssetSprite):
		return hwgraph.SpriteTile, true
	case string(storage.SeekAssetPreview):
		return hwgraph.PreviewSegments, true
	case string(storage.SeekAssetStereoPreview):
		return hwgraph.StereoEyeCrop, true
	case string(storage.SeekAssetVideo):
		return hwgraph.SeekVideo, true
	case string(storage.SeekAssetFingerprint):
		return hwgraph.PHashFrame, true
	case "", "thumbnail":
		return hwgraph.CoverFrame, true
	case "transcoded_rendition":
		return hwgraph.PlaybackTranscode, true
	}
	return "", false
}

// sensedDevices is every sensed hardware device, of every backend, one
// capability per device. A planner that senses only playback encoders (as
// tests' do) gives those.
func (service *Service) sensedDevices(ctx context.Context) []Capability {
	devices, err := service.sensedDevicesChecked(ctx)
	if err != nil {
		return nil
	}
	return devices
}

// sensedDevicesChecked lets callers distinguish a sensing failure from an empty device list.
func (service *Service) sensedDevicesChecked(ctx context.Context) ([]Capability, error) {
	if sensor, ok := service.planner.(interface {
		SensedDevices(context.Context) ([]Capability, error)
	}); ok {
		return sensor.SensedDevices(ctx)
	}
	if sensor, ok := service.planner.(interface {
		SensedPlaybackEncoders(context.Context) ([]Capability, error)
	}); ok {
		return sensor.SensedPlaybackEncoders(ctx)
	}
	if sensor, ok := service.planner.(interface {
		SensedPlaybackEncoder(context.Context) (Capability, bool, error)
	}); ok {
		capability, found, err := sensor.SensedPlaybackEncoder(ctx)
		if err != nil || !found {
			return nil, err
		}
		return []Capability{capability}, nil
	}
	return nil, nil
}

// deviceNeedsSelector reports whether backend's devices are named on the
// command line, so a capability without a runtime selector cannot be used.
func deviceNeedsSelector(backend hwgraph.Backend) bool {
	return backend != hwgraph.VideoToolbox && backend != hwgraph.V4L2M2M
}

// backgroundCandidate is one device a background decode may use.
type backgroundCandidate struct {
	capability Capability
	backend    hwgraph.Backend
	key        string
}

// backgroundCandidates are the devices a background assetType decode may use
// now, best first (see the top of this file). sync runs a device's graph
// probe when its result is unknown; otherwise an unknown probe counts as a
// pass, for callers that must stay cheap.
func (service *Service) backgroundCandidates(ctx context.Context, assetType string, sync bool) []backgroundCandidate {
	operation, ok := assetGraphOperation(assetType)
	if !ok {
		return nil
	}
	pin := service.config.BackgroundDevice
	if pin.Backend == hwgraph.Software || ctx.Value(heavyPermitKey{}) == true || service.hardwareDecode.fileExcluded(ctx) {
		return nil
	}
	devices := slices.Clone(service.sensedDevices(ctx))
	slices.SortStableFunc(devices, func(left, right Capability) int {
		return hwgraph.Rank(hwgraph.BackgroundOrder, hwgraph.Backend(left.Backend)) -
			hwgraph.Rank(hwgraph.BackgroundOrder, hwgraph.Backend(right.Backend))
	})
	gate, gated := service.planner.(interface{ ExecutionQuarantined(string) bool })
	var candidates []backgroundCandidate
	for _, capability := range devices {
		backend := hwgraph.Backend(capability.Backend)
		if hwgraph.HWAccel(backend) == "" || (deviceNeedsSelector(backend) && capability.RuntimeSelector == "") {
			continue
		}
		if !hwgraph.Allowed(service.config.HardwareDevices, backend, capability.RuntimeSelector) ||
			(pin.Backend != "" && !pin.Matches(backend, capability.RuntimeSelector)) {
			continue
		}
		if service.hardwareDecode.open(hardwarestall.DeviceKey(capability.Backend, capability.RuntimeSelector)) {
			continue
		}
		key := capability.Backend + ":" + capability.DeviceID + ":" + assetType + ":ffmpeg"
		if gated && gate.ExecutionQuarantined(key) {
			continue
		}
		if !service.graphProbePassed(ctx, capability, operation, sync) {
			continue
		}
		candidates = append(candidates, backgroundCandidate{capability: capability, backend: backend, key: key})
	}
	return candidates
}

// deviceRule reports whether a planner may probe and use a device for its
// operation and, when not, the reason code it records.
type deviceRule func(Capability) (allowed bool, reason string)

// plannerDeviceRule is the device rule of a thumbnail or packaged rendition,
// which the planner chooses by timing each tuple:
// the same allowlist and background pin as every background decode,
// and a device whose cached probe of the operation's graph failed (still
// inside its retry window) is passed over. It only reads the cache: an
// unknown probe is no refusal and starts nothing, as the planner times the
// tuple itself.
func (service *Service) plannerDeviceRule(ctx context.Context, assetType string) deviceRule {
	operation, known := assetGraphOperation(assetType)
	pin := service.config.BackgroundDevice
	quarantined := service.hardwareDecode.fileExcluded(ctx)
	return func(capability Capability) (bool, string) {
		backend := hwgraph.Backend(capability.Backend)
		switch {
		case quarantined:
			// The source is on the GPU quarantine list: no GPU may take it.
			return false, "file_gpu_quarantined"
		case !hwgraph.Allowed(service.config.HardwareDevices, backend, capability.RuntimeSelector):
			return false, "device_not_allowed"
		case pin.Backend == hwgraph.Software || ctx.Value(heavyPermitKey{}) == true:
			return false, "background_pinned_to_software"
		case pin.Backend != "" && !pin.Matches(backend, capability.RuntimeSelector):
			return false, "background_pinned_elsewhere"
		case known && service.graphProbeFailed(capability, operation):
			return false, "graph_probe_failed"
		}
		return true, ""
	}
}

// hardwareGenerator is the generator that decodes on candidate's device.
func (service *Service) hardwareGenerator(candidate backgroundCandidate) ffmpegGenerator {
	return ffmpegGenerator{path: service.config.FFmpegPath, hwaccel: hwgraph.HWAccel(candidate.backend),
		device: candidate.capability.RuntimeSelector, probePath: service.config.FFprobePath,
		decode: &service.hardwareDecode, build: service.graphBuild()}
}

// hardwareDecodePlan decodes a sprite, preview, stereo preview or seek video
// on the best candidate device before software. They only shrink the decoded
// frames, so the encoders are the same as software. With no candidate (every
// device paused, quarantined, failing its probe, or none sensed) they decode
// in software only.
func (service *Service) hardwareDecodePlan(ctx context.Context, assetType string) ExecutionPlan {
	plan, _ := service.hardwareDecodePlanOn(ctx, assetType)
	return plan
}

// hardwareDecodePlanOn is hardwareDecodePlan and the device it plans first,
// nil when it plans software only.
func (service *Service) hardwareDecodePlanOn(ctx context.Context, assetType string) (ExecutionPlan, *backgroundCandidate) {
	software := PlannedExecutor{Name: "software",
		CapabilityKey: "software:default:" + assetType + ":ffmpeg", Generator: service.clip}
	if softwareDecodeOnly(ctx) {
		// Backlog work the preview generation policy keeps off the GPU
		// (WithSoftwareDecode): no device is probed or planned.
		return ExecutionPlan{Executors: []PlannedExecutor{software}}, nil
	}
	candidates := service.backgroundCandidates(ctx, assetType, true)
	if len(candidates) == 0 {
		return ExecutionPlan{Executors: []PlannedExecutor{software}}, nil
	}
	best := candidates[0]
	hardware := service.hardwareGenerator(best)
	if operation, ok := assetGraphOperation(assetType); ok && service.graphs != nil {
		// A stall in real generation demotes this device's measurements for
		// the operation, so the next job is not sent back to a wedged GPU
		// once the breaker's cooldown ends.
		capability := best.capability
		hardware.onStall = func() { service.demoteStalledMeasurements(capability, operation) }
	}
	return ExecutionPlan{Executors: []PlannedExecutor{
		{Name: best.capability.Backend, CapabilityKey: best.key, Generator: hardware},
		software,
	}}, &best
}

// fingerprintPlan is the one plan a pHash has: software.
// A matching hash would not prove that the pixels a GPU
// sampled were identical, so fingerprints never decode on a GPU.
func (service *Service) fingerprintPlan(ctx context.Context) ExecutionPlan {
	plan, _ := service.fingerprintPlanOn(ctx)
	return plan
}

// fingerprintPlanOn is fingerprintPlan; it never plans a device.
func (service *Service) fingerprintPlanOn(context.Context) (ExecutionPlan, *backgroundCandidate) {
	operation := string(storage.SeekAssetFingerprint)
	return ExecutionPlan{Executors: []PlannedExecutor{{Name: "software",
		CapabilityKey: "software:default:" + operation + ":ffmpeg", Generator: service.clip}}}, nil
}

// FingerprintHardwareReady reports whether fingerprint generation would try
// a GPU first: never, so the jobs service always admits a
// pHash into a software fingerprint slot.
func (service *Service) FingerprintHardwareReady(context.Context) bool {
	return false
}

// graphBuild is what this host's FFmpeg offers, from the planner's detection;
// nil when unknown.
func (service *Service) graphBuild() *hwgraph.Build {
	if source, ok := service.planner.(interface {
		GraphBuild() (hwgraph.Build, string)
	}); ok {
		if build, _ := source.GraphBuild(); build.Known() {
			return &build
		}
	}
	return nil
}

// GraphBuild is what this host's FFmpeg offers, for playback's graphs;
// hwgraph.AnyBuild when unknown.
func (service *Service) GraphBuild() hwgraph.Build {
	if build := service.graphBuild(); build != nil {
		return *build
	}
	return hwgraph.AnyBuild
}
