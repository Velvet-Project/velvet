package transcode

import (
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// derivedSizeContract is the derived 2D picture of a packed stereo source:
// the source, its layout and projection, the box a client asks for, then the
// frame Derived2DFilter outputs and the picture the delivery produces. The
// gateway's DeoVR port (apps/web/src/modules/webxr/server/derived-2d-size.js)
// checks itself against the same table, row for row.
var derivedSizeContract = []struct {
	width, height      int64
	layout, projection string
	boxW, boxH         int64
	frameW, frameH     int64
	pictureW, pictureH int64
}{
	{7680, 4320, "side_by_side", "rectilinear", 2884, 3244, 3840, 4320, 2884, 3244},
	{3840, 8640, "top_bottom", "rectilinear", 2884, 3244, 3840, 4320, 2884, 3244},
	{5000, 4800, "side_by_side", "rectilinear", 2500, 4096, 2500, 4800, 2134, 4096},
	{5000, 4800, "top_bottom", "rectilinear", 3134, 2400, 5000, 2400, 3134, 1504},
	{5002, 4800, "side_by_side", "rectilinear", 2500, 4096, 2500, 4800, 2134, 4096},
	{8192, 4096, "side_by_side", "rectilinear", 3072, 3072, 4096, 4096, 3072, 3072},
	{4096, 8192, "top_bottom", "rectilinear", 3072, 3072, 4096, 4096, 3072, 3072},
	{3840, 2160, "side_by_side", "rectilinear", 1920, 2160, 1920, 2160, 1920, 2160},
	{3840, 2160, "side_by_side", "rectilinear", 1920, 1080, 1920, 2160, 960, 1080},
	{5760, 2880, "side_by_side", "equirectangular_180", 4096, 2048, 5760, 2880, 4096, 2048},
	{4096, 2048, "side_by_side", "equirectangular_180", 2048, 1024, 4096, 2048, 2048, 1024},
	{4096, 4096, "top_bottom", "equirectangular", 4096, 2048, 4096, 2048, 4096, 2048},
	{6000, 3000, "side_by_side", "rectilinear", 2960, 2960, 3000, 3000, 2960, 2960},
	{7200, 3600, "side_by_side", "rectilinear", 2900, 2902, 3600, 3600, 2900, 2900},
	// The boxes DeoVR's gateway seals for one eye of these sources (30 and 60 fps).
	{7680, 4320, "side_by_side", "rectilinear", 2886, 3248, 3840, 4320, 2886, 3246},
	{7680, 4320, "side_by_side", "rectilinear", 2886, 720, 3840, 4320, 640, 720},
	{7680, 4320, "side_by_side", "rectilinear", 2886, 480, 3840, 4320, 426, 480},
	{7680, 4320, "side_by_side", "rectilinear", 2800, 3152, 3840, 4320, 2800, 3150},
	{7680, 4320, "side_by_side", "rectilinear", 2800, 720, 3840, 4320, 640, 720},
	{3840, 8640, "top_bottom", "rectilinear", 2886, 3248, 3840, 4320, 2886, 3246},
	{3840, 8640, "top_bottom", "rectilinear", 2800, 3152, 3840, 4320, 2800, 3150},
	{5000, 4800, "side_by_side", "rectilinear", 2132, 4096, 2500, 4800, 2132, 4094},
	{5000, 4800, "side_by_side", "rectilinear", 2132, 720, 2500, 4800, 376, 720},
	{5000, 4800, "top_bottom", "rectilinear", 4096, 1966, 5000, 2400, 4096, 1966},
	{5000, 4800, "top_bottom", "rectilinear", 4096, 720, 5000, 2400, 1500, 720},
	{7680, 4320, "side_by_side", "rectilinear", 2800, 480, 3840, 4320, 426, 480},
	{3840, 8640, "top_bottom", "rectilinear", 2886, 720, 3840, 4320, 640, 720},
	{3840, 8640, "top_bottom", "rectilinear", 2886, 480, 3840, 4320, 426, 480},
	{3840, 8640, "top_bottom", "rectilinear", 2800, 720, 3840, 4320, 640, 720},
	{3840, 8640, "top_bottom", "rectilinear", 2800, 480, 3840, 4320, 426, 480},
	{5000, 4800, "side_by_side", "rectilinear", 2132, 480, 2500, 4800, 250, 480},
	{5000, 4800, "top_bottom", "rectilinear", 4096, 480, 5000, 2400, 1000, 480},
}

// derivedSizeCustomEyeContract are rows whose stored eye region is not a
// standard half (a 0.49-wide eye, a 0.48-tall eye, a third), in the boxes the
// gateway seals for them at 30 fps. The gateway checks the same rows.
var derivedSizeCustomEyeContract = []struct {
	width, height      int64
	layout             string
	eye                EyeRegion
	boxW, boxH         int64
	frameW, frameH     int64
	pictureW, pictureH int64
}{
	{7680, 4320, "side_by_side", EyeRegion{U: 0.51, Width: 0.49, Height: 1}, 2856, 3280, 3762, 4320, 2856, 3280},
	{7680, 4320, "side_by_side", EyeRegion{U: 0.51, Width: 0.49, Height: 1}, 2856, 720, 3762, 4320, 628, 720},
	{7680, 4320, "side_by_side", EyeRegion{U: 0.51, Width: 0.49, Height: 1}, 2856, 480, 3762, 4320, 418, 480},
	{3840, 8640, "top_bottom", EyeRegion{V: 0.52, Width: 1, Height: 0.48}, 2948, 3184, 3840, 4146, 2948, 3182},
	{3840, 8640, "top_bottom", EyeRegion{V: 0.52, Width: 1, Height: 0.48}, 2948, 720, 3840, 4146, 666, 720},
	{3840, 8640, "top_bottom", EyeRegion{V: 0.52, Width: 1, Height: 0.48}, 2948, 480, 3840, 4146, 444, 480},
	{5000, 4800, "side_by_side", EyeRegion{Width: 1.0 / 3, Height: 1}, 1420, 4096, 1666, 4800, 1420, 4092},
	{5000, 4800, "side_by_side", EyeRegion{Width: 1.0 / 3, Height: 1}, 1420, 720, 1666, 4800, 250, 720},
	{5000, 4800, "side_by_side", EyeRegion{Width: 1.0 / 3, Height: 1}, 1420, 480, 1666, 4800, 166, 478},
}

// derivedSizeRow is one row of either table, with the eye Core crops.
type derivedSizeRow struct {
	width, height      int64
	layout, projection string
	eye                *EyeRegion
	boxW, boxH         int64
	frameW, frameH     int64
	pictureW, pictureH int64
}

func derivedSizeRows() []derivedSizeRow {
	rows := make([]derivedSizeRow, 0, len(derivedSizeContract)+len(derivedSizeCustomEyeContract))
	for _, row := range derivedSizeContract {
		rows = append(rows, derivedSizeRow{row.width, row.height, row.layout, row.projection, contractEye(row.layout),
			row.boxW, row.boxH, row.frameW, row.frameH, row.pictureW, row.pictureH})
	}
	for _, row := range derivedSizeCustomEyeContract {
		eye := row.eye
		rows = append(rows, derivedSizeRow{row.width, row.height, row.layout, "rectilinear", &eye,
			row.boxW, row.boxH, row.frameW, row.frameH, row.pictureW, row.pictureH})
	}
	return rows
}

// The eye a right-eye-first frame shows (the left eye, stored second).
func contractEye(layout string) *EyeRegion {
	if layout == "top_bottom" {
		return &EyeRegion{V: 0.5, Width: 1, Height: 0.5}
	}
	return &EyeRegion{U: 0.5, Width: 0.5, Height: 1}
}

// A derived 2D plan expects exactly the picture its
// own filters produce, so the delivery's strict geometry check never rejects
// Core's own output (7680 x 4320 side by side was expected 2882 x 3244 and
// produced 2882 x 3242).
func TestDerived2DEnvelopeIsWhatTheFiltersProduce(t *testing.T) {
	for _, row := range derivedSizeRows() {
		presentation := Presentation{StereoLayout: row.layout, Projection: row.projection,
			HorizontalFOV: 180, VerticalFOV: 180, EyeRegion: row.eye}
		frameW, frameH, ok := Derived2DFrameSize(row.width, row.height, presentation)
		if !ok || frameW != row.frameW || frameH != row.frameH {
			t.Fatalf("%+v: frame %dx%d", row, frameW, frameH)
		}
		plan := Plan{SourceWidth: row.width, SourceHeight: row.height,
			ExpectedWidth: min(row.width, row.boxW), ExpectedHeight: min(row.height, row.boxH)}
		if !ApplyDerived2DEnvelope(&plan, presentation) || plan.ExpectedWidth != row.pictureW ||
			plan.ExpectedHeight != row.pictureH {
			t.Fatalf("%+v: expected %dx%d", row, plan.ExpectedWidth, plan.ExpectedHeight)
		}
		// Given its own size, FFmpeg's scale keeps it: the size is stable.
		if w, h := ScaleDecreaseSize(frameW, frameH, plan.ExpectedWidth, plan.ExpectedHeight); w != row.pictureW || h != row.pictureH {
			t.Fatalf("%+v: rescaled to %dx%d", row, w, h)
		}
	}
}

var ffmpegFrameSize = regexp.MustCompile(`wrapped_avframe, [^ ]*\([^)]*\), (\d+)x(\d+)`)

// The same rows through FFmpeg: Core's own filter chain (Derived2DFilter, then
// the delivery's scale with the plan's expected size, as delivery.go builds
// it) produces exactly the expected size, which is what the delivery's
// geometry check requires.
func TestDerived2DFiltersProduceTheExpectedSizeWithRealFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	for _, row := range derivedSizeRows() {
		presentation := Presentation{StereoLayout: row.layout, Projection: row.projection,
			HorizontalFOV: 180, VerticalFOV: 180, EyeRegion: row.eye}
		plan := Plan{SourceWidth: row.width, SourceHeight: row.height,
			ExpectedWidth: min(row.width, row.boxW), ExpectedHeight: min(row.height, row.boxH)}
		if !ApplyDerived2DEnvelope(&plan, presentation) {
			t.Fatalf("%+v: no envelope", row)
		}
		filter, err := Derived2DFilter(presentation, Derived2DSize{SourceWidth: row.width, SourceHeight: row.height,
			Width: plan.ExpectedWidth, Height: plan.ExpectedHeight})
		if err != nil {
			t.Fatal(err)
		}
		chain := strings.Join([]string{"format=yuv420p", filter, fmt.Sprintf(
			"scale=w='min(iw,%d)':h='min(ih,%d)':force_original_aspect_ratio=decrease:force_divisible_by=2",
			plan.ExpectedWidth, plan.ExpectedHeight)}, ",")
		output, err := exec.Command(ffmpeg, "-hide_banner", "-nostdin", "-v", "info", "-f", "lavfi", "-i",
			fmt.Sprintf("color=c=gray:s=%dx%d:r=1:d=1", row.width, row.height), "-frames:v", "1",
			"-vf", chain, "-f", "null", "-").CombinedOutput()
		if err != nil {
			t.Fatalf("%+v: ffmpeg: %v\n%s", row, err, output)
		}
		text := string(output)
		if at := strings.Index(text, "Output #0"); at >= 0 {
			text = text[at:]
		}
		match := ffmpegFrameSize.FindStringSubmatch(text)
		if match == nil {
			t.Fatalf("%+v: no output size in\n%s", row, text)
		}
		width, _ := strconv.ParseInt(match[1], 10, 64)
		height, _ := strconv.ParseInt(match[2], 10, 64)
		if width != plan.ExpectedWidth || height != plan.ExpectedHeight {
			t.Fatalf("%+v: FFmpeg produced %dx%d, Core expects %dx%d", row, width, height,
				plan.ExpectedWidth, plan.ExpectedHeight)
		}
	}
}

// FFmpeg's scale arithmetic, checked on its own over a grid of inputs and
// boxes, including the step the old envelope missed.
func TestScaleDecreaseSizeIsFFmpegsArithmetic(t *testing.T) {
	for _, test := range []struct{ inW, inH, boxW, boxH, w, h int64 }{
		{3840, 4320, 2882, 3244, 2882, 3242},
		{3840, 4320, 2884, 3244, 2884, 3244},
		{2500, 4800, 1600, 3000, 1562, 3000},
		{4096, 2048, 2048, 2048, 2048, 1024},
		{1920, 2160, 1920, 1080, 960, 1080},
	} {
		if w, h := ScaleDecreaseSize(test.inW, test.inH, test.boxW, test.boxH); w != test.w || h != test.h {
			t.Fatalf("%+v: %dx%d", test, w, h)
		}
	}
}
