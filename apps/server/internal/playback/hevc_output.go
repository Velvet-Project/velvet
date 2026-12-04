package playback

import (
	"context"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// ReasonHEVCOutput marks a conversion encoded as HEVC on a GPU that proved it.
const ReasonHEVCOutput = "hevc_output"

// hevcOutput records the chosen GPU's proof for both playback graphs.
type hevcOutput struct {
	executor       ExecutorPlan
	onGPU, onCPU   hwgraph.HEVCClass
	cpuDecodeReady bool
	quarantined    func(blobID string) bool
}

// classFor uses the HEVC proof for the graph that would start the conversion.
func (output hevcOutput) classFor(rendition storage.Rendition, quarantined bool) hwgraph.HEVCClass {
	if quarantined && !output.cpuDecodeReady {
		return hwgraph.HEVCNone
	}
	if startsOnCPU(gpuDecodeUnsupported(output.executor.Preferred, rendition), quarantined, output.cpuDecodeReady) {
		return output.onCPU
	}
	return output.onGPU
}

// SetHEVCClass lets conversions be HEVC on a GPU whose HEVC probe passed.
func (service *Service) SetHEVCClass(class func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass) {
	service.hevcClass = class
}

// hevcOutputOn is what executor proved for HEVC.
func (service *Service) hevcOutputOn(executor ExecutorPlan, cpuReady bool) hevcOutput {
	if service.hevcClass == nil || executor.Preferred == "none" || executor.Preferred == "software" {
		return hevcOutput{}
	}
	return hevcOutput{executor: executor,
		onGPU:          service.hevcClass(executor.Preferred, executor.runtimeSelector, hwgraph.PlaybackTranscode),
		onCPU:          service.hevcClass(executor.Preferred, executor.runtimeSelector, hwgraph.PlaybackEncode),
		cpuDecodeReady: cpuReady,
		quarantined:    func(blobID string) bool { return service.stall.FileExcluded(blobID) }}
}

// hevcOutputFor reads the proof candidates can use before the planner selects one.
func (service *Service) hevcOutputFor(capabilities ClientCapabilities, conversion func() executorSelection) hevcOutput {
	if service.hevcClass == nil || !capabilities.AllowTranscode || !contains(capabilities.VideoCodecs, transcode.CodecHEVC) {
		return hevcOutput{}
	}
	executor := conversion().executor
	if executor.Preferred == "software" {
		return hevcOutput{}
	}
	return service.hevcOutputOn(executor, deviceCPUDecodeReady(service.cpuDecodeReady, executor.Preferred,
		executor.runtimeSelector))
}

type executorSelection struct {
	executor ExecutorPlan
	paused   bool
	err      error
}

// conversionExecutor finds the preferred executor for the request.
func (service *Service) conversionExecutor(ctx context.Context) executorSelection {
	available, err := service.capabilities.GeneratedAssetCapabilities(ctx)
	if err != nil {
		return executorSelection{executor: ExecutorPlan{Preferred: "software", Fallback: "software"}, err: err}
	}
	executor, paused := service.playbackExecutor(ctx, available)
	return executorSelection{executor: executor, paused: paused}
}

// playbackExecutor prefers a healthy listed device, then a sensed encoder, then software.
func (service *Service) playbackExecutor(ctx context.Context,
	capabilities []generatedassets.Capability) (ExecutorPlan, bool) {
	// Sensed devices include other GPUs of the same vendor when the first is paused.
	executor, paused := executorPlan(true, capabilities, service.devicePaused)
	if executor.Preferred == "software" {
		sensed, sensedPaused := executorPlan(true, sensedPlaybackEncoders(ctx, service.capabilities), service.devicePaused)
		paused = paused || sensedPaused
		if sensed.Preferred != "software" {
			executor = sensed
		}
	}
	return executor, paused
}

// asH264 replans the same rendition and replica within the client's H.264 limits.
func asH264(graph storage.CanonicalSceneGraph, request Request, blocks map[storage.DirectPlayFailureKey]blockedCopy,
	selected *candidate) bool {
	narrowed := request
	narrowed.EditionID, narrowed.PresentationID = selected.edition.ID, selected.presentation.ID
	narrowed.RenditionID, narrowed.hevc = selected.rendition.ID, hevcOutput{}
	candidates, _ := collectCandidates(graph, narrowed, blocks)
	for _, replacement := range candidates {
		if replacement.location.ID == selected.location.ID && !transcode.HEVCOutput(replacement.streams) {
			selected.streams = replacement.streams
			return true
		}
	}
	return false
}

// playbackFallbacks replans alternatives against the same HEVC proof and output codec as the selection.
func playbackFallbacks(graph storage.CanonicalSceneGraph, request Request, blocks map[storage.DirectPlayFailureKey]blockedCopy,
	candidates []candidate, selected candidate, proof hevcOutput) []Fallback {
	hevc := transcode.HEVCOutput(selected.streams)
	if request.hevc.onGPU != hwgraph.HEVCNone || request.hevc.onCPU != hwgraph.HEVCNone {
		request.EditionID, request.PresentationID = selected.edition.ID, selected.presentation.ID
		request.hevc = hevcOutput{}
		if hevc {
			request.hevc = proof
		}
		candidates, _ = collectCandidates(graph, request, blocks)
		sortCandidates(candidates)
	}
	fallbacks := make([]Fallback, 0, min(len(candidates), 20))
	for _, alternative := range candidates {
		if len(fallbacks) == 20 {
			break
		}
		if alternative.edition.ID != selected.edition.ID || alternative.presentation.ID != selected.presentation.ID ||
			(alternative.rendition.ID == selected.rendition.ID && alternative.location.ID == selected.location.ID) {
			continue
		}
		executor := ExecutorPlan{Preferred: "none", Fallback: "software"}
		if alternative.intent == IntentTranscode {
			executor.Preferred = "software"
			if hevc && alternative.streams.Video.Action == transcode.ActionTranscode {
				if !transcode.HEVCOutput(alternative.streams) {
					continue
				}
				executor.Preferred = proof.executor.Preferred
			}
		}
		fallbacks = append(fallbacks, Fallback{Rendition: toRendition(alternative.rendition),
			Replica: toReplica(alternative.location), Intent: alternative.intent, Executor: executor,
			Streams: alternative.streams})
	}
	return fallbacks
}
