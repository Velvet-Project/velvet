package playback

import (
	"context"

	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// Auto transcode limits: flat by height, VR by width.
const (
	autoFlatGPUHeight int64 = 2160
	autoFlatHeight    int64 = 1080
	autoVRHEVCWidth   int64 = 8192
	autoVRH264Width   int64 = 4096
)

// transcodeLimits are a plan's resolved transcode sizes; zero is no limit.
type transcodeLimits struct {
	flatHeight, vrWidth int64
}

// within tightens the limits by another pair.
func (limits transcodeLimits) within(flatHeight, vrWidth int64) transcodeLimits {
	return transcodeLimits{flatHeight: transcode.MinLimit(limits.flatHeight, flatHeight),
		vrWidth: transcode.MinLimit(limits.vrWidth, vrWidth)}
}

// box limits immersive output by width and flat or derived 2D output by height.
func (limits transcodeLimits) box(immersive bool) (width, height int64) {
	if immersive {
		return limits.vrWidth, 0
	}
	return 0, limits.flatHeight
}

// immersiveOutput reports a plan that sends the VR frame itself.
func immersiveOutput(presentation storage.Presentation, viewMode ViewMode) bool {
	return viewMode != ViewModeDerived2D &&
		transcode.ImmersivePresentation(presentation.Kind, presentation.Projection, presentation.StereoLayout)
}

// resolvedTranscodeLimit resolves Auto and applies it alongside an explicit limit when requested.
func resolvedTranscodeLimit(rule int64, alsoAuto bool, auto int64) int64 {
	switch {
	case rule == storage.TranscodeLimitAuto:
		return auto
	case rule > 0 && alsoAuto:
		return transcode.MinLimit(rule, auto)
	case rule > 0:
		return rule
	}
	return 0
}

// SetTranscodeProven tells Auto which GPUs passed their playback transcode probe.
func (service *Service) SetTranscodeProven(proven func(executor, selector string) bool) {
	service.transcodeProven = proven
}

// SetSoftwareVRMaxWidth sets Auto's software VR limit; zero uses the default.
func (service *Service) SetSoftwareVRMaxWidth(width int) {
	service.softwareVRMaxWidth = int64(width)
}

// transcodeLimitsFor resolves the policy's limits for the device a conversion would run on.
func (service *Service) transcodeLimitsFor(ctx context.Context, capabilities ClientCapabilities) transcodeLimits {
	var flatAuto, vrAuto int64
	if capabilities.AllowTranscode &&
		(capabilities.PolicyMaxTranscodeHeight == storage.TranscodeLimitAuto || capabilities.PolicyTranscodeHeightAuto ||
			capabilities.PolicyMaxVRTranscodeWidth == storage.TranscodeLimitAuto || capabilities.PolicyVRTranscodeWidthAuto) {
		flatAuto, vrAuto = service.autoTranscodeLimits(ctx, capabilities)
	}
	return transcodeLimits{
		flatHeight: resolvedTranscodeLimit(capabilities.PolicyMaxTranscodeHeight, capabilities.PolicyTranscodeHeightAuto, flatAuto),
		vrWidth:    resolvedTranscodeLimit(capabilities.PolicyMaxVRTranscodeWidth, capabilities.PolicyVRTranscodeWidthAuto, vrAuto),
	}
}

// autoTranscodeLimits uses the preferred GPU's proven sizes or the software defaults.
func (service *Service) autoTranscodeLimits(ctx context.Context, capabilities ClientCapabilities) (flatHeight, vrWidth int64) {
	software := service.softwareVRMaxWidth
	if software <= 0 {
		software = int64(config.DefaultPlaybackSoftwareVRMaxWidth)
	}
	if service.transcodeProven == nil {
		return autoFlatHeight, software
	}
	executor := service.conversionExecutor(ctx)
	if executor.Preferred == "software" || !service.transcodeProven(executor.Preferred, executor.runtimeSelector) {
		return autoFlatHeight, software
	}
	vrWidth = autoVRH264Width
	if service.hevcClass != nil && contains(capabilities.VideoCodecs, transcode.CodecHEVC) &&
		service.hevcClass(executor.Preferred, executor.runtimeSelector, hwgraph.PlaybackTranscode) == hwgraph.HEVC8K {
		vrWidth = autoVRHEVCWidth
	}
	return autoFlatGPUHeight, vrWidth
}
