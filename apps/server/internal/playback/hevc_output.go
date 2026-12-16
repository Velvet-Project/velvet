package playback

import (
	"context"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/remotedevice"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// ReasonHEVCOutput marks a conversion encoded as HEVC on a GPU that proved it.
const ReasonHEVCOutput = "hevc_output"

// hevcOutput records the chosen GPU's proof for both playback graphs.
type hevcOutput struct {
	executor     ExecutorPlan
	onGPU, onCPU hwgraph.HEVCClass
	// hdrOnGPU and hdrOnCPU are the same graphs' Main10 HDR proof.
	hdrOnGPU, hdrOnCPU hwgraph.HEVCClass
	cpuDecodeReady     bool
	quarantined        func(blobID string) bool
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

// hdrClassFor is classFor for a Main10 HDR encode.
func (output hevcOutput) hdrClassFor(rendition storage.Rendition, quarantined bool) hwgraph.HEVCClass {
	if quarantined && !output.cpuDecodeReady {
		return hwgraph.HEVCNone
	}
	if startsOnCPU(gpuDecodeUnsupported(output.executor.Preferred, rendition), quarantined, output.cpuDecodeReady) {
		return output.hdrOnCPU
	}
	return output.hdrOnGPU
}

// withClasses fills capabilities' HEVC and Main10 classes for rendition from this proof.
func (output hevcOutput) withClasses(capabilities ClientCapabilities, rendition storage.Rendition) ClientCapabilities {
	// A frame must have known dimensions to fit a proven HEVC class.
	if output.quarantined != nil && rendition.Width > 0 && rendition.Height > 0 {
		quarantined := output.quarantined(rendition.BlobID)
		capabilities.hevcClass = output.classFor(rendition, quarantined)
		capabilities.hevcHDRClass = output.hdrClassFor(rendition, quarantined)
	}
	return capabilities
}

// SetHEVCClass lets conversions be HEVC on a GPU whose HEVC probe passed.
func (service *Service) SetHEVCClass(class func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass) {
	service.hevcClass = class
}

// SetHEVCHDRClass lets HDR conversions stay HDR as Main10 on a GPU whose Main10 probe passed.
func (service *Service) SetHEVCHDRClass(class func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass) {
	service.hevcHDRClass = class
}

// main10Failures are the devices whose Main10 HDR encode stalled or failed its check, by hardwarestall.DeviceKey.
type main10Failures struct {
	mu sync.Mutex
	// now is the clock; nil is time.Now.
	now   func() time.Time
	marks map[string]main10Failure
}

// main10Failure is when a device failed, and whether the breaker counted it recovered then.
type main10Failure struct {
	at        time.Time
	recovered bool
}

func (failures *main10Failures) clock() time.Time {
	if failures.now != nil {
		return failures.now()
	}
	return time.Now()
}

// mark records device's failure.
func (failures *main10Failures) mark(device string, breaker *hardwarestall.Breaker) {
	recovered := breaker.DeviceRecovered(device)
	failures.mu.Lock()
	defer failures.mu.Unlock()
	if failures.marks == nil {
		failures.marks = make(map[string]main10Failure)
	}
	failures.marks[device] = main10Failure{at: failures.clock(), recovered: recovered}
}

// held reports a marked device until its probes pass after the failure or the breaker's cooldown ends.
func (failures *main10Failures) held(device string, breaker *hardwarestall.Breaker) bool {
	failures.mu.Lock()
	failure, marked := failures.marks[device]
	failures.mu.Unlock()
	if !marked {
		return false
	}
	if failures.clock().Sub(failure.at) < breaker.Cooldown() &&
		(failure.recovered || !breaker.DeviceRecovered(device)) {
		return true
	}
	failures.mu.Lock()
	if failures.marks[device] == failure {
		delete(failures.marks, device)
	}
	failures.mu.Unlock()
	return false
}

// Main10Class is the Main10 HDR class device proved for operation, none while its Main10 encode failed.
func (service *Service) Main10Class(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass {
	if service.hevcHDRClass == nil ||
		service.main10.held(hardwarestall.DeviceKey(executor, selector), service.stall) {
		return hwgraph.HEVCNone
	}
	return service.hevcHDRClass(executor, selector, operation)
}

// Main10Failed marks device (hardwarestall.DeviceKey) after its Main10 HDR encode stalled or failed its check.
func (service *Service) Main10Failed(device string) {
	service.main10.mark(device, service.stall)
}

// hevcOutputOn is what executor proved for HEVC and Main10 HDR.
func (service *Service) hevcOutputOn(executor ExecutorPlan, cpuReady bool) hevcOutput {
	if service.hevcClass == nil || executor.Preferred == "none" || executor.Preferred == "software" {
		return hevcOutput{}
	}
	output := hevcOutput{executor: executor,
		onGPU:          service.hevcClass(executor.Preferred, executor.runtimeSelector, hwgraph.PlaybackTranscode),
		onCPU:          service.hevcClass(executor.Preferred, executor.runtimeSelector, hwgraph.PlaybackEncode),
		cpuDecodeReady: cpuReady,
		quarantined:    func(blobID string) bool { return service.stall.FileExcluded(blobID) }}
	// A device whose Main10 encode failed tone-maps until it is proven again.
	output.hdrOnGPU = service.Main10Class(executor.Preferred, executor.runtimeSelector, hwgraph.PlaybackTranscode)
	output.hdrOnCPU = service.Main10Class(executor.Preferred, executor.runtimeSelector, hwgraph.PlaybackEncode)
	return output
}

// hevcOutputFor reads the proof candidates can use before the planner selects one.
func (service *Service) hevcOutputFor(ctx context.Context, capabilities ClientCapabilities, conversion func() executorSelection) hevcOutput {
	if service.hevcClass == nil || !capabilities.AllowTranscode || !contains(capabilities.VideoCodecs, transcode.CodecHEVC) {
		return hevcOutput{}
	}
	selection := conversion()
	executor := selection.executor
	if executor.Preferred == "software" {
		return hevcOutput{}
	}
	proofFor := func(e ExecutorPlan) hevcOutput {
		return service.hevcOutputOn(e, deviceCPUDecodeReady(service.cpuDecodeReady, e.Preferred, e.runtimeSelector))
	}
	output := proofFor(executor)
	// Quick Sync and VAAPI can drive the same Intel node, but only one
	// may have passed the HEVC probe. Never borrow another device's proof.
	if executor.Preferred != "qsv" || output.onGPU != hwgraph.HEVCNone || output.onCPU != hwgraph.HEVCNone {
		return output
	}
	if _, _, remote := remotedevice.Split(executor.runtimeSelector); remote {
		return output
	}
	sameNode := func(candidates []generatedassets.Capability) ExecutorPlan {
		for _, candidate := range candidates {
			if candidate.Backend == "vaapi" && candidate.RuntimeSelector == executor.runtimeSelector {
				if alternate, _ := executorPlan(true, []generatedassets.Capability{candidate}, service.devicePaused); alternate.Preferred == "vaapi" {
					return alternate
				}
			}
		}
		return ExecutorPlan{}
	}
	alternate := sameNode(selection.candidates)
	if alternate.Preferred == "" && !selection.sensed {
		alternate = sameNode(sensedPlaybackEncoders(ctx, service.capabilities))
	}
	if alternate.Preferred != "" {
		if proof := proofFor(alternate); proof.onGPU != hwgraph.HEVCNone || proof.onCPU != hwgraph.HEVCNone {
			return proof
		}
	}
	return output
}

type executorSelection struct {
	candidates []generatedassets.Capability
	sensed     bool
	executor   ExecutorPlan
	paused     bool
	err        error
}

// conversionExecutor finds the preferred executor for the request, on a
// device whose runner has every feature in need.
func (service *Service) conversionExecutor(ctx context.Context, need ...string) executorSelection {
	available, err := service.capabilities.GeneratedAssetCapabilities(ctx)
	if err != nil {
		return executorSelection{executor: ExecutorPlan{Preferred: "software", Fallback: "software"}, err: err}
	}
	candidates := service.runnable(available, need)
	executor, paused := executorPlan(true, candidates, service.devicePaused)
	if executor.Preferred != "software" {
		return executorSelection{executor: executor, paused: paused, candidates: candidates}
	}
	// Sensed devices include other GPUs of the same vendor when the first is paused.
	candidates = service.runnable(sensedPlaybackEncoders(ctx, service.capabilities), need)
	sensed, sensedPaused := executorPlan(true, candidates, service.devicePaused)
	return executorSelection{executor: sensed, paused: paused || sensedPaused, candidates: candidates, sensed: true}
}

// runnable drops devices whose runner lacks a feature in need: a remote
// worker that cannot map a non-default audio stream. Local devices run all.
func (service *Service) runnable(capabilities []generatedassets.Capability, need []string) []generatedassets.Capability {
	if len(need) == 0 || service.remoteSupports == nil {
		return capabilities
	}
	kept := make([]generatedassets.Capability, 0, len(capabilities))
	for _, capability := range capabilities {
		if service.canRun(capability.RuntimeSelector, need) {
			kept = append(kept, capability)
		}
	}
	return kept
}

// canRun reports whether selector's runner has every feature in need.
func (service *Service) canRun(selector string, need []string) bool {
	return len(need) == 0 || service.remoteSupports == nil || service.remoteSupports(selector, need)
}

// holdHEVCProof keeps a selected HEVC conversion within its graph's proof, else replans it as H.264 (tone-mapping Main10).
func holdHEVCProof(graph storage.CanonicalSceneGraph, request Request, blocks map[storage.DirectPlayFailureKey]blockedCopy,
	selected *candidate, proof hevcOutput, quarantined bool) error {
	streams := selected.streams
	if streams.OutputHDR == "" {
		if proof.classFor(selected.rendition, quarantined).Holds(streams.ExpectedWidth, streams.ExpectedHeight,
			streams.HEVCFrameRate()) || asH264(graph, request, blocks, selected) {
			return nil
		}
		return ErrNoPlayableRendition
	}
	// Main10 needs the selected graph's Main10 proof; without it the conversion tone-maps as H.264.
	if proof.hdrClassFor(selected.rendition, quarantined).Holds(streams.ExpectedWidth, streams.ExpectedHeight,
		streams.HEVCFrameRate()) || asH264(graph, request, blocks, selected) {
		return nil
	}
	if !contains(request.Capabilities.VideoCodecs, transcode.CodecH264) {
		return ErrNoPlayableRendition
	}
	transcode.PlanAsH264(&selected.streams, request.Capabilities.MaxH264Level, streams.HEVCFrameRate())
	return nil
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
