package transcode

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
)

// A derived 2D picture of a sphere projection is a flat view of the eye's
// center. v360 renders it straight at the output size, from only the part of
// the eye the view sees, so an 8K eye is never remapped (or copied off a GPU)
// whole.
//
// The view spans derived2DViewFOV across the output's longer side; the other
// side follows the output's aspect, so nothing is stretched. The stored field
// of view is what the source covers: the view never reaches past it.

// derived2DViewFOV is the view's field of view across the longer side, in
// degrees.
const derived2DViewFOV = 100.0

// derived2DRegionMargin is the source pixels kept beyond the view on each
// side, for interpolation.
const derived2DRegionMargin = 8

// Derived2DSize is the geometry a derived 2D conversion knows: the source
// frame and the output picture. Zero is unknown.
type Derived2DSize struct {
	SourceWidth, SourceHeight int64
	Width, Height             int64
}

// Derived2DView is how a derived 2D picture is made.
type Derived2DView struct {
	// Region is the source rectangle the picture is made from: the eye, or for
	// a sphere only the part of the eye the view sees. Empty when the source
	// size is unknown.
	Region hwgraph.Rect
	// ScaledWidth and ScaledHeight are the least Region may be shrunk to
	// before Project without softening the view (the output size for a flat
	// eye).
	ScaledWidth, ScaledHeight int64
	// HorizontalFOV and VerticalFOV are the view's, in degrees; zero for a
	// flat eye.
	HorizontalFOV, VerticalFOV float64

	presentation        Presentation
	size                Derived2DSize
	eyeWidth, eyeHeight int64
	spanX, spanY        float64
	input               string
}

// SourceWidth and SourceHeight are the source frame's size, zero unknown.
func (view Derived2DView) SourceWidth() int64  { return view.size.SourceWidth }
func (view Derived2DView) SourceHeight() int64 { return view.size.SourceHeight }

// derived2DSpan is what an eye of projection covers, in degrees, and v360's
// name for it; "" for a flat eye.
func derived2DSpan(projection string) (spanX, spanY float64, input string, err error) {
	switch normalize(projection) {
	case "rectilinear", "":
		return 0, 0, "", nil
	case "equirectangular", "equirectangular_360":
		return 360, 180, "equirect", nil
	case "equirectangular_180":
		return 180, 180, "hequirect", nil
	}
	return 0, 0, "", errors.New("unsupported projection for 2D playback")
}

// derived2DEyeRect is the eye derived2DEyeCrop keeps, in pixels.
func derived2DEyeRect(width, height int64, presentation Presentation) (hwgraph.Rect, bool) {
	cropW, cropH, ok := derived2DCropSize(width, height, presentation)
	if !ok {
		return hwgraph.Rect{}, false
	}
	rect := hwgraph.Rect{Width: cropW, Height: cropH}
	if region := presentation.EyeRegion; region != nil && PackedStereo(presentation.StereoLayout) {
		// trunc(iw*%.6f/2)*2, as derived2DEyeCrop prints it.
		offset := func(size int64, value float64) int64 {
			printed, _ := strconv.ParseFloat(strconv.FormatFloat(value, 'f', 6, 64), 64)
			return int64(math.Trunc(float64(size)*printed/2)) * 2
		}
		rect.X, rect.Y = offset(width, region.U), offset(height, region.V)
	}
	return rect, rect.X+rect.Width <= width && rect.Y+rect.Height <= height
}

// derived2DViewAngles is the view's field of view for an output of
// width x height (2:1, a full equirectangular eye's, when unknown), within
// what the source covers.
func derived2DViewAngles(width, height int64, presentation Presentation, spanX, spanY float64) (float64, float64) {
	aspect := 2.0
	if width > 0 && height > 0 {
		aspect = float64(width) / float64(height)
	}
	vertical := func(h float64) float64 { return 2 * degrees(math.Atan(math.Tan(radians(h/2))/aspect)) }
	horizontal := func(v float64) float64 { return 2 * degrees(math.Atan(math.Tan(radians(v/2))*aspect)) }
	h, v := derived2DViewFOV, vertical(derived2DViewFOV)
	if aspect < 1 {
		h, v = horizontal(derived2DViewFOV), derived2DViewFOV
	}
	limitH, limitV := spanX, spanY
	if presentation.HorizontalFOV > 0 && presentation.HorizontalFOV < limitH {
		limitH = presentation.HorizontalFOV
	}
	if presentation.VerticalFOV > 0 && presentation.VerticalFOV < limitV {
		limitV = presentation.VerticalFOV
	}
	if h > limitH {
		h, v = limitH, vertical(limitH)
	}
	if v > limitV {
		h, v = horizontal(limitV), limitV
	}
	return h, v
}

// PlanDerived2DView is how presentation's derived 2D picture of size is made.
func PlanDerived2DView(presentation Presentation, size Derived2DSize) (Derived2DView, error) {
	view := Derived2DView{presentation: presentation, size: size}
	switch normalize(presentation.StereoLayout) {
	case "mono", "", "side_by_side", "sbs", "top_bottom", "over_under":
	default:
		return view, errors.New("unsupported stereo layout for 2D playback")
	}
	if presentation.EyeRegion != nil && !presentation.EyeRegion.Valid() {
		return view, errors.New("invalid eye region for 2D playback")
	}
	spanX, spanY, input, err := derived2DSpan(presentation.Projection)
	if err != nil {
		return view, err
	}
	view.spanX, view.spanY, view.input = spanX, spanY, input
	if input != "" {
		view.HorizontalFOV, view.VerticalFOV = derived2DViewAngles(size.Width, size.Height, presentation, spanX, spanY)
	}
	eye, ok := derived2DEyeRect(size.SourceWidth, size.SourceHeight, presentation)
	if !ok || eye.Width < 4 || eye.Height < 4 {
		return view, nil
	}
	view.eyeWidth, view.eyeHeight = eye.Width, eye.Height
	if input == "" {
		view.Region = eye
		view.ScaledWidth, view.ScaledHeight = eye.Width, eye.Height
		if size.Width > 0 && size.Height > 0 {
			view.ScaledWidth, view.ScaledHeight = size.Width, size.Height
		}
		return view, nil
	}
	// Pixels per degree of the eye, between its first and last pixel centers
	// (v360's mapping).
	perDegreeX := float64(eye.Width-1) / spanX
	perDegreeY := float64(eye.Height-1) / spanY
	regionW := derived2DRegionSide(eye.Width, view.HorizontalFOV/2*perDegreeX)
	regionH := derived2DRegionSide(eye.Height, view.VerticalFOV/2*perDegreeY)
	view.Region = hwgraph.Rect{X: eye.X + (eye.Width-regionW)/2, Y: eye.Y + (eye.Height-regionH)/2,
		Width: regionW, Height: regionH}
	view.ScaledWidth, view.ScaledHeight = regionW, regionH
	if size.Width > 0 && size.Height > 0 {
		// The output's densest pixels are at the view's edges; never shrink
		// the region below that.
		focal := float64(size.Width) / 2 / math.Tan(radians(view.HorizontalFOV/2))
		edgeX := focal / math.Pow(math.Cos(radians(view.HorizontalFOV/2)), 2)
		edgeY := focal / math.Pow(math.Cos(radians(view.VerticalFOV/2)), 2)
		view.ScaledWidth = derived2DShrunk(regionW, edgeX/(perDegreeX*180/math.Pi))
		view.ScaledHeight = derived2DShrunk(regionH, edgeY/(perDegreeY*180/math.Pi))
	}
	return view, nil
}

// derived2DRegionSide is the pixels of an eye side of eye pixels a view
// reaching half pixels each way from its center needs, with the margin. It
// keeps (eye-side)/2 even, so the region stays centered on 4:2:0 chroma.
func derived2DRegionSide(eye int64, half float64) int64 {
	side := int64(math.Ceil(2*half)) + 1 + 2*derived2DRegionMargin
	side += ((eye-side)%4 + 4) % 4
	return min(side, eye)
}

// derived2DShrunk is side scaled by ratio, even, never larger.
func derived2DShrunk(side int64, ratio float64) int64 {
	scaled := int64(math.Ceil(float64(side)*ratio/2-1e-9)) * 2
	return max(2, min(side, scaled))
}

// Project is the filter that turns Region, at width x height, into the
// picture; "" for a flat eye. Without Region it projects the whole eye.
func (view Derived2DView) Project(width, height int64) string {
	if view.input == "" {
		return ""
	}
	output := fmt.Sprintf("output=flat:h_fov=%.4f:v_fov=%.4f", view.HorizontalFOV, view.VerticalFOV)
	if view.size.Width > 0 && view.size.Height > 0 {
		output += fmt.Sprintf(":w=%d:h=%d", view.size.Width, view.size.Height)
	}
	if view.Region.Width < 1 || width < 2 || height < 2 {
		return "v360=input=" + view.input + ":" + output
	}
	// The region's first and last pixel centers, as v360 reads an
	// equirectangular input of this field of view.
	inputH := view.spanX * float64(view.Region.Width) * float64(width-1) / float64(width) / float64(view.eyeWidth-1)
	inputV := view.spanY * float64(view.Region.Height) * float64(height-1) / float64(height) / float64(view.eyeHeight-1)
	return fmt.Sprintf("v360=input=equirect:ih_fov=%.4f:iv_fov=%.4f:%s", inputH, inputV, output)
}

// CPUFilter is the whole conversion on memory frames: the region (or eye)
// crop, then the projection. The delivery's exact scale follows it.
func (view Derived2DView) CPUFilter() (string, error) {
	filters := make([]string, 0, 2)
	region := view.Region
	switch {
	case view.input != "" && region.Width > 0:
		if region.Width != view.size.SourceWidth || region.Height != view.size.SourceHeight {
			filters = append(filters, fmt.Sprintf("crop=%d:%d:%d:%d", region.Width, region.Height, region.X, region.Y))
		}
		filters = append(filters, view.Project(region.Width, region.Height))
	default:
		switch normalize(view.presentation.StereoLayout) {
		case "side_by_side", "sbs", "top_bottom", "over_under":
			crop, err := derived2DEyeCrop(view.presentation)
			if err != nil {
				return "", err
			}
			filters = append(filters, crop)
		}
		if project := view.Project(0, 0); project != "" {
			filters = append(filters, project)
		}
	}
	if len(filters) == 0 {
		return "null", nil
	}
	return strings.Join(filters, ","), nil
}

func radians(value float64) float64 { return value * math.Pi / 180 }

func degrees(value float64) float64 { return value * 180 / math.Pi }
