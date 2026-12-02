package transcode

import (
	"errors"
	"fmt"
	"math"
	"strconv"
)

// EyeRegion is one eye's part of a packed stereo frame, as fractions of the
// frame (the presentation's stored LeftEyeRegion or RightEyeRegion).
type EyeRegion struct {
	U      float64 `json:"u"`
	V      float64 `json:"v"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

// Valid reports whether the region lies inside the frame and is not empty.
func (region EyeRegion) Valid() bool {
	return region.U >= 0 && region.V >= 0 && region.Width > 0 && region.Height > 0 &&
		region.U+region.Width <= 1.000001 && region.V+region.Height <= 1.000001
}

// derived2DEyeCrop crops a packed stereo frame to one eye for a derived 2D
// picture: the presentation's chosen eye region when it carries one (so a
// right-eye-first file shows the eye asked for), else the first half, as
// before. Sizes and offsets stay even for 4:2:0 output.
func derived2DEyeCrop(presentation Presentation) (string, error) {
	if presentation.EyeRegion == nil {
		if normalize(presentation.StereoLayout) == "side_by_side" || normalize(presentation.StereoLayout) == "sbs" {
			return "crop=iw/2:ih:0:0", nil
		}
		return "crop=iw:ih/2:0:0", nil
	}
	region := *presentation.EyeRegion
	if !region.Valid() {
		return "", errors.New("invalid eye region for 2D playback")
	}
	return fmt.Sprintf("crop=trunc(iw*%.6f/2)*2:trunc(ih*%.6f/2)*2:trunc(iw*%.6f/2)*2:trunc(ih*%.6f/2)*2",
		region.Width, region.Height, region.U, region.V), nil
}

// derived2DCropSize is the size Derived2DFilter's eye crop outputs for a source
// frame: the crop expressions evaluated as FFmpeg does, then rounded down to
// even sides (the crop filter keeps 4:2:0 chroma whole).
func derived2DCropSize(width, height int64, presentation Presentation) (int64, int64, bool) {
	even := func(value int64) int64 { return value - value%2 }
	switch normalize(presentation.StereoLayout) {
	case "mono", "":
		return width, height, width > 0 && height > 0
	case "side_by_side", "sbs", "top_bottom", "over_under":
	default:
		return 0, 0, false
	}
	if presentation.EyeRegion == nil {
		if normalize(presentation.StereoLayout) == "side_by_side" || normalize(presentation.StereoLayout) == "sbs" {
			return even(width / 2), even(height), width > 1 && height > 0
		}
		return even(width), even(height / 2), width > 0 && height > 1
	}
	region := *presentation.EyeRegion
	if !region.Valid() {
		return 0, 0, false
	}
	// trunc(iw*%.6f/2)*2, with the fraction exactly as the filter prints it.
	fraction := func(value float64) float64 {
		parsed, _ := strconv.ParseFloat(strconv.FormatFloat(value, 'f', 6, 64), 64)
		return parsed
	}
	cropW := int64(math.Trunc(float64(width)*fraction(region.Width)/2)) * 2
	cropH := int64(math.Trunc(float64(height)*fraction(region.Height)/2)) * 2
	return cropW, cropH, cropW > 0 && cropH > 0
}

// Derived2DFrameSize is the derived picture's full size, which the delivery
// fits into the client's box: the eye crop, as large as the eye for a full
// equirectangular frame and twice as wide for a half equirectangular (180
// degree) one. A sphere's view is rendered straight at the fitted size.
func Derived2DFrameSize(width, height int64, presentation Presentation) (int64, int64, bool) {
	cropW, cropH, ok := derived2DCropSize(width, height, presentation)
	if !ok {
		return 0, 0, false
	}
	switch normalize(presentation.Projection) {
	case "rectilinear", "", "equirectangular", "equirectangular_360":
		return cropW, cropH, true
	case "equirectangular_180":
		return 2 * cropW, cropH, true
	}
	return 0, 0, false
}

// ScaleDecreaseSize is the size FFmpeg's scale (and scale_vaapi) outputs for
// an input with w='min(iw,boxW)', h='min(ih,boxH)',
// force_original_aspect_ratio=decrease and force_divisible_by=2: the
// arithmetic of ff_scale_adjust_dimensions, where av_rescale rounds to the
// nearest.
func ScaleDecreaseSize(inputW, inputH, boxW, boxH int64) (int64, int64) {
	if inputW < 1 || inputH < 1 || boxW < 1 || boxH < 1 {
		return 0, 0
	}
	const divisor = 2
	rescale := func(a, b, c int64) int64 { return (a*b + c/2) / c }
	w, h := min(inputW, boxW), min(inputH, boxH)
	fitW := rescale(h, inputW, inputH*divisor) * divisor
	fitH := rescale(w, inputH, inputW*divisor) * divisor
	w, h = min(fitW, w), min(fitH, h)
	return w / divisor * divisor, h / divisor * divisor
}

// Derived2DOutputSize is the picture a derived 2D delivery produces when its
// scale is given the box it reports itself: the fixed point of
// ScaleDecreaseSize for the derived frame, starting from the plan's box. The
// delivery passes the plan's expected size to its scale filter, so the
// expected size must be one FFmpeg reproduces exactly.
func Derived2DOutputSize(frameW, frameH, boxW, boxH int64) (int64, int64) {
	w, h := ScaleDecreaseSize(frameW, frameH, boxW, boxH)
	for range 8 {
		nextW, nextH := ScaleDecreaseSize(frameW, frameH, w, h)
		if nextW == w && nextH == h {
			break
		}
		w, h = nextW, nextH
	}
	return w, h
}
