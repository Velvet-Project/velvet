package generatedassets

import (
	"context"
	"slices"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// DeviceReport is one media device as the administrator sees it: every
// sensed GPU of every vendor, and the CPU last, with its health and, per
// operation, the graph it runs and that graph's probe.
type DeviceReport struct {
	DeviceID, Backend, RuntimeSelector string
	// Allowed is false for a device the configuration does not list.
	Allowed bool
	// BackgroundPinned marks the device background decodes are pinned to;
	// BackgroundExcluded one they may not use because another is pinned.
	BackgroundPinned, BackgroundExcluded bool
	// PlaybackRank is the device's place among playback encoders, 1 for the
	// one playback prefers now; 0 when it is not a playback encoder.
	PlaybackRank int
	// Paused reports the stall breaker open for the device, until PausedUntil.
	Paused      bool
	PausedUntil time.Time
	// DecodeLimits are the decode classes the device runs only so many of at
	// once, and how many run now (hardwarestall.DecodeSlots).
	DecodeLimits []hardwarestall.DecodeLimit
	Graphs       []GraphReport
}

// GraphReport is one operation's graph on a device (hwgraph) and its probe.
type GraphReport struct {
	Operation                   string
	Decode, Scale, Crop, Encode string
	Scaler, Encoder             string
	Notes                       []string
	// Probe is "passed", "failed" or "unprobed" ("not_required" in software).
	Probe       string
	ProbeReason string
	ProbeTime   time.Duration
	ProbedAt    time.Time
	// EncodeMode is the encoder mode a GPU encode passed its probe in
	// (hwgraph.EncodeModes); EncodeModeFailures the modes that did not, each
	// with its reason code (every mode tried, when none passed).
	EncodeMode         string
	EncodeModeFailures []EncodeModeFailure
	// Quarantined reports the device's key for this operation quarantined
	// after repeated failures.
	Quarantined bool
	// Background is where background work of this operation runs on the
	// device and why (graph_speed.go): "gpu", "cpu", "by_source" (each
	// measured source class decides), or "not_background" (playback, and the
	// thumbnail planner's cover frames); Measurements are the timings.
	Background             string
	BackgroundReason       string
	BackgroundMeasurements []GraphSpeed
}

// graphAssetTypes is the asset type whose capability key names each graph.
var graphAssetTypes = map[hwgraph.Operation]string{
	hwgraph.PreviewSegments: string(storage.SeekAssetPreview), hwgraph.SpriteTile: string(storage.SeekAssetSprite),
	hwgraph.StereoEyeCrop: string(storage.SeekAssetStereoPreview), hwgraph.SeekVideo: string(storage.SeekAssetVideo),
	hwgraph.PHashFrame: string(storage.SeekAssetFingerprint),
}

// MediaDevices is every sensed device with its health and graphs, in the
// order playback would try them, then the other devices, then software.
func (service *Service) MediaDevices(ctx context.Context) ([]DeviceReport, error) {
	devices := slices.Clone(service.sensedDevices(ctx))
	slices.SortStableFunc(devices, func(left, right Capability) int {
		return hwgraph.Rank(hwgraph.PlaybackOrder, hwgraph.Backend(left.Backend)) -
			hwgraph.Rank(hwgraph.PlaybackOrder, hwgraph.Backend(right.Backend))
	})
	encoders, _ := service.SensedPlaybackEncoders(ctx)
	build, _ := service.graphBuildDigest()
	state := service.hardwareDecode.process().State()
	gate, gated := service.planner.(interface{ ExecutionQuarantined(string) bool })
	pin := service.config.BackgroundDevice
	rank := 0
	reports := make([]DeviceReport, 0, len(devices)+1)
	for _, capability := range devices {
		backend := hwgraph.Backend(capability.Backend)
		report := DeviceReport{DeviceID: capability.DeviceID, Backend: capability.Backend,
			RuntimeSelector: capability.RuntimeSelector,
			Allowed:         hwgraph.Allowed(service.config.HardwareDevices, backend, capability.RuntimeSelector)}
		if pin.Backend != "" {
			report.BackgroundPinned = pin.Matches(backend, capability.RuntimeSelector)
			report.BackgroundExcluded = !report.BackgroundPinned
		}
		key := hardwarestall.DeviceKey(capability.Backend, capability.RuntimeSelector)
		for _, open := range state.Open {
			if open.Device == key {
				report.Paused, report.PausedUntil = true, open.OpenUntil
			}
		}
		report.DecodeLimits = service.hardwareDecode.slots().Limits([]string{key})
		for _, encoder := range encoders {
			if encoder.DeviceID == capability.DeviceID && encoder.Backend == capability.Backend && !report.Paused {
				rank++
				report.PlaybackRank = rank
				break
			}
		}
		generator := service.hardwareGenerator(backgroundCandidate{capability: capability, backend: backend})
		// A backend naming its decoder by codec is planned with one this
		// build decodes, and says the decoder is chosen per source.
		source, sourceNote := generator.source, ""
		if source.Codec == "" {
			source, sourceNote = hwgraph.ReportSource(backend, build)
		}
		for _, operation := range reportedOperations() {
			graph := hwgraph.Plan(backend, capability.RuntimeSelector, operation, build, source)
			if sourceNote != "" {
				graph.Notes = append([]string{sourceNote}, graph.Notes...)
			}
			entry := graphReport(graph)
			entry.Probe = "unprobed"
			if probe, known := service.graphProbeResult(capability, operation); known {
				entry.Probe, entry.ProbeReason, entry.ProbeTime, entry.ProbedAt = "failed", probe.Reason, probe.Duration, probe.At
				entry.EncodeMode, entry.EncodeModeFailures = probe.EncodeMode, append([]EncodeModeFailure(nil),
					probe.ModeFailures...)
				if probe.Passed {
					entry.Probe = "passed"
				}
			}
			decision := service.backgroundDecisionFor(capability, operation, entry.Probe)
			entry.Background, entry.BackgroundReason, entry.BackgroundMeasurements = decision.Decision, decision.Reason,
				decision.Measurements
			if assetType, ok := graphAssetTypes[operation]; ok && gated {
				entry.Quarantined = gate.ExecutionQuarantined(capability.Backend + ":" + capability.DeviceID + ":" +
					assetType + ":ffmpeg")
			}
			report.Graphs = append(report.Graphs, entry)
		}
		reports = append(reports, report)
	}
	software := DeviceReport{DeviceID: "software", Backend: string(hwgraph.Software), Allowed: true,
		BackgroundPinned: pin.Backend == hwgraph.Software}
	for _, operation := range reportedOperations() {
		entry := graphReport(hwgraph.Plan(hwgraph.Software, "", operation, build, hwgraph.Source{}))
		entry.Probe = "not_required"
		entry.Background, entry.BackgroundReason = "cpu", "software"
		switch operation {
		case hwgraph.PlaybackTranscode, hwgraph.CoverFrame:
			entry.Background = "not_background"
		}
		software.Graphs = append(software.Graphs, entry)
	}
	return append(reports, software), nil
}

// reportedOperations are the graphs the device report lists: every one but
// the CPU-decode playback fallback, which is internal (the API's graph
// operations are a closed set) and logged instead (logCPUDecodeProbe).
func reportedOperations() []hwgraph.Operation {
	operations := make([]hwgraph.Operation, 0, len(hwgraph.Operations))
	for _, operation := range hwgraph.Operations {
		if operation != hwgraph.PlaybackEncode {
			operations = append(operations, operation)
		}
	}
	return operations
}

func graphReport(graph hwgraph.Graph) GraphReport {
	return GraphReport{Operation: string(graph.Operation), Decode: string(graph.Decode), Scale: string(graph.Scale),
		Crop: string(graph.Crop), Encode: string(graph.Encode), Scaler: graph.Scaler, Encoder: graph.Encoder,
		Notes: append([]string(nil), graph.Notes...)}
}
