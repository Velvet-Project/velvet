package playback

import (
	"context"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

func uhdHEVC(id string) storage.Rendition {
	return storage.Rendition{ID: id, BlobID: "blob-" + id, Container: "mp4", VideoCodec: "hevc", AudioCodec: "aac",
		Width: 3840, Height: 2160, Bitrate: 20_000_000, DurationMS: 60_000, FrameRate: "30/1"}
}

func autoPolicy(capabilities ClientCapabilities) ClientCapabilities {
	capabilities.PolicyMaxTranscodeHeight = storage.TranscodeLimitAuto
	capabilities.PolicyMaxVRTranscodeWidth = storage.TranscodeLimitAuto
	return capabilities
}

func resolveScene(t *testing.T, service *Service, capabilities ClientCapabilities) Plan {
	t.Helper()
	plan, err := service.Resolve(context.Background(), "scene", Request{ClientXRMode: "theater", Capabilities: capabilities})
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func vaapiTranscodeProven(executor, selector string) bool {
	return executor == "vaapi" && selector == intelNode
}

func TestAutoFlatLimitIs2160OnAProvenGPUElse1080(t *testing.T) {
	catalog := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{uhdHEVC("r4k")}}
	capabilities := autoPolicy(webCapabilities(3840, 2160, "h264"))
	software := resolveScene(t, newDirectPlayService(catalog), capabilities)
	if software.Streams.ExpectedHeight != 1080 ||
		!slices.Contains(software.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("software: %dx%d %v", software.Streams.ExpectedWidth, software.Streams.ExpectedHeight, software.ReasonCodes)
	}
	gpu := New(catalog, hardwareCapabilitySource{})
	gpu.SetDelivery(startedDelivery{})
	unproven := resolveScene(t, gpu, capabilities)
	if unproven.Executor.Preferred != "vaapi" || unproven.Streams.ExpectedHeight != 1080 {
		t.Fatalf("unproven GPU: %s %d", unproven.Executor.Preferred, unproven.Streams.ExpectedHeight)
	}
	gpu.SetTranscodeProven(vaapiTranscodeProven)
	proven := resolveScene(t, gpu, capabilities)
	if proven.Streams.ExpectedHeight != 2160 || slices.Contains(proven.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("proven GPU: %dx%d %v", proven.Streams.ExpectedWidth, proven.Streams.ExpectedHeight, proven.ReasonCodes)
	}
}

func TestAutoVRLimitInSoftwareIsTheSoftwareVRWidth(t *testing.T) {
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r8k")}}
	service := newDirectPlayService(catalog)
	capabilities := autoPolicy(webCapabilities(8192, 4096, "h264"))
	plan := resolveScene(t, service, capabilities)
	if plan.Presentation.ViewMode != ViewModeViewport2D || plan.Streams.ExpectedWidth != 2880 ||
		plan.Streams.ExpectedHeight != 1440 || !slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("software VR: %s %dx%d %v", plan.Presentation.ViewMode, plan.Streams.ExpectedWidth,
			plan.Streams.ExpectedHeight, plan.ReasonCodes)
	}
	service.SetSoftwareVRMaxWidth(3840)
	if plan = resolveScene(t, service, capabilities); plan.Streams.ExpectedWidth != 3840 {
		t.Fatalf("configured software VR width: %d", plan.Streams.ExpectedWidth)
	}
}

func TestAutoVRLimitOnAProvenGPUDependsOnOutputCodec(t *testing.T) {
	rendition := hevc8K("r8k")
	rendition.Container, rendition.VideoCodec, rendition.FrameRate = "matroska", "vp9", "30/1"
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{rendition}}
	service := New(catalog, hardwareCapabilitySource{})
	service.SetDelivery(startedDelivery{})
	service.SetTranscodeProven(vaapiTranscodeProven)
	service.SetHEVCClass(classes(hwgraph.HEVC8K, hwgraph.HEVC8K))

	for _, test := range []struct {
		output  string
		width   int64
		limited bool
	}{
		{transcode.CodecHEVC, 8192, false},
		{transcode.CodecH264, 4096, true},
	} {
		t.Run(test.output, func(t *testing.T) {
			capabilities := autoPolicy(webCapabilities(8192, 4096, test.output))
			capabilities.MaxHEVCLevel, capabilities.MaxH264Level = 62, 62
			plan := resolveScene(t, service, capabilities)
			if plan.Executor.Preferred != "vaapi" || plan.Presentation.ViewMode != ViewModeViewport2D ||
				plan.Streams.Video.Action != transcode.ActionTranscode || plan.Streams.Video.OutputCodec != test.output ||
				plan.Streams.ExpectedWidth != test.width ||
				slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) != test.limited {
				t.Fatalf("GPU VR: %s %s %+v at %dx%d %v", plan.Executor.Preferred, plan.Presentation.ViewMode,
					plan.Streams.Video, plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight, plan.ReasonCodes)
			}
		})
	}
}

func TestQuarantinedTranscodesUseAutoLimitsForTheirEncoder(t *testing.T) {
	vr := hevc8K("r8k")
	vr.FrameRate = "30/1"
	for _, test := range []struct {
		name                          string
		presentation                  storage.Presentation
		rendition                     storage.Rendition
		gpuWidth, gpuHeight           int64
		softwareWidth, softwareHeight int64
	}{
		{"flat", flatPresentation(), uhdHEVC("r4k"), 3840, 2160, 1920, 1080},
		{"VR", vrPresentation(), vr, 4096, 2048, 2880, 1440},
	} {
		t.Run(test.name, func(t *testing.T) {
			catalog := &directPlayCatalog{presentation: test.presentation, renditions: []storage.Rendition{test.rendition}}
			service := New(catalog, hardwareCapabilitySource{})
			service.SetDelivery(startedDelivery{})
			service.SetTranscodeProven(vaapiTranscodeProven)
			service.SetHardwareStallBreaker(quarantinedBreaker(t, test.rendition.BlobID))
			capabilities := autoPolicy(webCapabilities(8192, 4096, "h264"))
			software := resolveScene(t, service, capabilities)
			if software.Executor.Preferred != "software" || software.Streams.ExpectedWidth != test.softwareWidth ||
				software.Streams.ExpectedHeight != test.softwareHeight ||
				!slices.Contains(software.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
				t.Errorf("software: %s %dx%d %v", software.Executor.Preferred,
					software.Streams.ExpectedWidth, software.Streams.ExpectedHeight, software.ReasonCodes)
			}
			service.SetCPUDecodeReady(vaapiTranscodeProven)
			gpu := resolveScene(t, service, capabilities)
			if gpu.Executor.Preferred != "vaapi" || gpu.Streams.ExpectedWidth != test.gpuWidth ||
				gpu.Streams.ExpectedHeight != test.gpuHeight {
				t.Errorf("GPU encode: %s %dx%d %v", gpu.Executor.Preferred,
					gpu.Streams.ExpectedWidth, gpu.Streams.ExpectedHeight, gpu.ReasonCodes)
			}
		})
	}
}

func TestAFlatLimitNeverShrinksVRButBoundsADerived2DView(t *testing.T) {
	catalog := &directPlayCatalog{presentation: vrPresentation(), renditions: []storage.Rendition{hevc8K("r8k")}}
	capabilities := webCapabilities(8192, 4096, "h264")
	capabilities.PolicyMaxTranscodeHeight = 1080
	plan := resolveScene(t, newDirectPlayService(catalog), capabilities)
	if plan.Streams.ExpectedHeight <= 1080 || slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("VR shrunk by the flat limit: %dx%d %v", plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight,
			plan.ReasonCodes)
	}
	capabilities.VRViewModes = nil
	derived := resolveScene(t, newDirectPlayService(catalog), capabilities)
	if derived.Presentation.ViewMode != ViewModeDerived2D || derived.Streams.ExpectedHeight > 1080 ||
		!slices.Contains(derived.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("derived 2D: %s %dx%d %v", derived.Presentation.ViewMode, derived.Streams.ExpectedWidth,
			derived.Streams.ExpectedHeight, derived.ReasonCodes)
	}
}

func TestDerived2DCropThatFitsOmitsTheTranscodeLimitReason(t *testing.T) {
	presentation := flatPresentation()
	presentation.StereoLayout = "top_bottom"
	catalog := &directPlayCatalog{presentation: presentation, renditions: []storage.Rendition{uhdHEVC("r4k")}}
	capabilities := webCapabilities(3840, 2160, "h264")
	capabilities.VRViewModes = nil
	capabilities.PolicyMaxTranscodeHeight = 1080
	plan := resolveScene(t, newDirectPlayService(catalog), capabilities)
	if plan.Presentation.ViewMode != ViewModeDerived2D || plan.Streams.ExpectedWidth != 3840 ||
		plan.Streams.ExpectedHeight != 1080 || slices.Contains(plan.ReasonCodes, transcode.ReasonTranscodeResolutionLimited) {
		t.Fatalf("derived 2D crop that fits: %s %dx%d %v", plan.Presentation.ViewMode, plan.Streams.ExpectedWidth,
			plan.Streams.ExpectedHeight, plan.ReasonCodes)
	}
}

func TestResolvedTranscodeLimitTakesTheLowerOfAutoAndAnExplicitLimit(t *testing.T) {
	for _, test := range []struct {
		rule       int64
		alsoAuto   bool
		auto, want int64
	}{{storage.TranscodeLimitAuto, false, 1080, 1080}, {0, false, 2160, 0}, {1440, false, 1080, 1440},
		{1440, true, 1080, 1080}, {1440, true, 2160, 1440}} {
		if got := resolvedTranscodeLimit(test.rule, test.alsoAuto, test.auto); got != test.want {
			t.Errorf("resolvedTranscodeLimit(%d, %t, %d) = %d, want %d", test.rule, test.alsoAuto, test.auto, got, test.want)
		}
	}
}

// pausingCatalog trips the breaker for both test GPUs while the scene loads,
// after Resolve has read the executor for its Auto limits.
type pausingCatalog struct {
	*directPlayCatalog
	breaker *hardwarestall.Breaker
}

func (catalog pausingCatalog) GetCanonicalSceneGraph(ctx context.Context, sceneID string) (storage.CanonicalSceneGraph, error) {
	for _, device := range []string{intelNode, nvidiaKey} {
		catalog.breaker.Trip(hardwarestall.Stall{Source: hardwarestall.SourcePlayback, Device: device,
			SessionID: "other", SceneID: "other", Stage: hardwarestall.StageFirstOutput})
	}
	return catalog.directPlayCatalog.GetCanonicalSceneGraph(ctx, sceneID)
}

func TestGPUPausedDuringResolveUsesSoftwareAutoLimits(t *testing.T) {
	breaker := hardwarestall.New(0)
	catalog := pausingCatalog{&directPlayCatalog{presentation: flatPresentation(),
		renditions: []storage.Rendition{uhdHEVC("r4k")}}, breaker}
	service := New(catalog, hardwareCapabilitySource{})
	service.SetDelivery(startedDelivery{})
	service.SetTranscodeProven(vaapiTranscodeProven)
	service.SetHardwareStallBreaker(breaker)
	plan := resolveScene(t, service, autoPolicy(webCapabilities(3840, 2160, "h264")))
	if plan.Executor.Preferred != "software" || plan.Streams.ExpectedHeight != 1080 ||
		!slices.Contains(plan.ReasonCodes, "hardware_stall_breaker_open") {
		t.Fatalf("paused mid-plan: %s %dx%d %v", plan.Executor.Preferred,
			plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight, plan.ReasonCodes)
	}
}
