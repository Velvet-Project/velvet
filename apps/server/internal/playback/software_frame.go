package playback

import (
	"math"
	"runtime"
	"strconv"

	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// A software playback transcode must keep up with real time, or the viewer
// rebuffers. Decoding 7-8K HEVC VR and encoding H.264 at the 4096 client cap
// may not on a desktop CPU, so a software VR transcode gets a smaller frame
// (DeliveryConfig.SoftwareVRMaxWidth, 2880 by default: a 2880x1440 SBS 180
// frame), a fast x264 preset and every CPU the server may use. No benchmark
// of this host's software speed exists yet; the deploy check measures it.

func (service *DeliveryService) softwareVRMaxWidth() int {
	if service.config.SoftwareVRMaxWidth > 0 {
		return service.config.SoftwareVRMaxWidth
	}
	return config.DefaultPlaybackSoftwareVRMaxWidth
}

func (service *DeliveryService) softwarePreset() string {
	if service.config.SoftwarePreset != "" {
		return service.config.SoftwarePreset
	}
	return config.DefaultPlaybackSoftwarePreset
}

func (service *DeliveryService) softwareThreads() int {
	if service.config.SoftwareThreads > 0 {
		return service.config.SoftwareThreads
	}
	// GOMAXPROCS follows the container's CPU limit.
	return runtime.GOMAXPROCS(0)
}

// softwareVRFrame is the output box for a software transcode of session:
// for a VR frame, the longer edge at most maxEdge and the area at most a 2:1
// frame maxEdge wide, never larger than the client's box or the source.
// Flat video and derived 2D eyes (whose geometry the client requested
// exactly) keep the plan's box; capped is false then.
func softwareVRFrame(session storage.PlaybackSession, plan transcode.Plan, maxEdge int) (width, height int64, capped bool) {
	presentation := storage.Presentation{Projection: session.Projection, StereoLayout: session.StereoLayout}
	if maxEdge <= 0 || plan.Video.Action != transcode.ActionTranscode || !immersiveOutput(presentation, ViewMode(session.ViewMode)) {
		return plan.ExpectedWidth, plan.ExpectedHeight, false
	}
	edge := float64(maxEdge)
	sourceWidth, sourceHeight := plan.SourceWidth, plan.SourceHeight
	if sourceWidth <= 0 || sourceHeight <= 0 {
		sourceWidth, sourceHeight = session.RenditionWidth, session.RenditionHeight
	}
	boxed := plan.ExpectedWidth > 0 && plan.ExpectedHeight > 0
	w, h := float64(sourceWidth), float64(sourceHeight)
	switch {
	case w > 0 && h > 0 && boxed:
		scale := math.Min(1, math.Min(float64(plan.ExpectedWidth)/w, float64(plan.ExpectedHeight)/h))
		w, h = w*scale, h*scale
	case boxed:
		w, h = float64(plan.ExpectedWidth), float64(plan.ExpectedHeight)
	case w <= 0 || h <= 0:
		// Nothing known: a square box lets the filter keep the aspect, sized
		// so a square frame stays within the area cap too.
		side := int64(math.Sqrt(edge*edge/2)+1e-6) / 2 * 2
		return side, side, true
	}
	scale := math.Min(1, math.Min(edge/math.Max(w, h), math.Sqrt(edge*edge/2/(w*h))))
	if scale >= 1 {
		return plan.ExpectedWidth, plan.ExpectedHeight, false
	}
	// The epsilon keeps an exact 2880.0 computed as 2879.9999 at 2880.
	even := func(value float64) int64 { return int64((value+1e-6)/2) * 2 }
	return even(w * scale), even(h * scale), true
}

// splitSoftwareThreads shares a software transcode's thread budget between
// the decoder (the larger share: an 8K HEVC decode is most of the cost) and
// the encoder, so together they use no more than total; each gets at least
// one.
func splitSoftwareThreads(total int) (decode, encode int) {
	if total < 2 {
		return 1, 1
	}
	encode = max(1, total*2/5)
	return total - encode, encode
}

// softwareEncoderArguments replaces the software encoder's preset with the
// configured one and sets its threads.
func (service *DeliveryService) softwareEncoderArguments(extra []string, threads int) []string {
	result := make([]string, 0, len(extra)+2)
	for index := 0; index < len(extra); index++ {
		if extra[index] == "-preset" && index+1 < len(extra) {
			result = append(result, "-preset", service.softwarePreset())
			index++
			continue
		}
		result = append(result, extra[index])
	}
	return append(result, "-threads", strconv.Itoa(threads))
}
