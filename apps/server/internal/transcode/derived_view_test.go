package transcode

import (
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
)

// The view's angles follow the output's aspect (no stretch) and never reach
// past what the source covers.
func TestDerived2DViewAnglesFollowTheOutputAspect(t *testing.T) {
	for _, test := range []struct {
		projection    string
		storedH       float64
		width, height int64
		wantH         float64
	}{
		{"equirectangular_180", 180, 1920, 960, 100},
		{"equirectangular_180", 180, 1920, 1080, 100},
		{"equirectangular", 360, 960, 1920, 0},
		{"equirectangular_180", 80, 1920, 960, 80},
		{"equirectangular_180", 0, 0, 0, 100},
	} {
		view, err := PlanDerived2DView(Presentation{Projection: test.projection, StereoLayout: "side_by_side",
			HorizontalFOV: test.storedH}, Derived2DSize{SourceWidth: 7200, SourceHeight: 3600,
			Width: test.width, Height: test.height})
		if err != nil {
			t.Fatal(err)
		}
		aspect := 2.0
		if test.width > 0 {
			aspect = float64(test.width) / float64(test.height)
		}
		ratio := math.Tan(radians(view.HorizontalFOV/2)) / math.Tan(radians(view.VerticalFOV/2))
		if math.Abs(ratio-aspect) > 1e-9 {
			t.Fatalf("%+v: %.3f x %.3f degrees stretches a %.3f picture", test, view.HorizontalFOV, view.VerticalFOV, aspect)
		}
		if test.wantH > 0 && math.Abs(view.HorizontalFOV-test.wantH) > 1e-9 {
			t.Fatalf("%+v: horizontal %.3f", test, view.HorizontalFOV)
		}
		if test.wantH == 0 && math.Abs(view.VerticalFOV-derived2DViewFOV) > 1e-9 {
			t.Fatalf("%+v: a tall view spans %.3f vertically", test, view.VerticalFOV)
		}
		if test.width > 0 && !strings.Contains(view.Project(view.ScaledWidth, view.ScaledHeight),
			fmt.Sprintf(":w=%d:h=%d", test.width, test.height)) {
			t.Fatalf("%+v: v360 does not render at the output size", test)
		}
	}
}

var ffmpegPSNR = regexp.MustCompile(`average:([0-9.]+|inf)`)

// psnr is the PSNR of picture b against a.
func psnr(t *testing.T, ffmpeg, a, b string) float64 {
	t.Helper()
	output, err := exec.Command(ffmpeg, "-hide_banner", "-nostdin", "-i", a, "-i", b, "-lavfi", "psnr", "-f", "null",
		"-").CombinedOutput()
	if err != nil {
		t.Fatalf("psnr: %v\n%s", err, output)
	}
	match := ffmpegPSNR.FindStringSubmatch(string(output))
	if match == nil {
		t.Fatalf("no PSNR in\n%s", output)
	}
	if match[1] == "inf" {
		return math.Inf(1)
	}
	value, _ := strconv.ParseFloat(match[1], 64)
	return value
}

// render runs filter over input's first frame into a PNG at path.
func render(t *testing.T, ffmpeg string, input []string, filter, path string) {
	t.Helper()
	arguments := append([]string{"-hide_banner", "-nostdin", "-v", "error", "-y"}, input...)
	arguments = append(arguments, "-frames:v", "1", "-vf", filter, path)
	if output, err := exec.Command(ffmpeg, arguments...).CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg %q: %v\n%s", filter, err, output)
	}
}

// The view rendered from only its region of the eye is the view of the
// whole eye: the region and v360's input field of view line up pixel for
// pixel, also when the region is shrunk first.
func TestDerived2DViewRegionIsTheWholeEyeViewWithRealFFmpeg(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	dir := t.TempDir()
	for index, test := range []struct {
		width, height int64
		layout, input string
		projection    string
		outW, outH    int64
		reference     string
	}{
		{2400, 1200, "side_by_side", "hequirect", "equirectangular_180", 640, 320, "crop=iw/2:ih:0:0"},
		{2400, 2400, "top_bottom", "equirect", "equirectangular", 640, 320, "crop=iw:ih/2:0:0"},
		{2400, 1200, "mono", "equirect", "equirectangular_360", 480, 640, "null"},
	} {
		presentation := Presentation{Projection: test.projection, StereoLayout: test.layout}
		size := Derived2DSize{SourceWidth: test.width, SourceHeight: test.height, Width: test.outW, Height: test.outH}
		view, err := PlanDerived2DView(presentation, size)
		if err != nil {
			t.Fatal(err)
		}
		source := filepath.Join(dir, fmt.Sprintf("source-%d.png", index))
		render(t, ffmpeg, []string{"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=s=%dx%d:r=1:d=1", test.width, test.height)},
			"null", source)
		input := []string{"-i", source}
		reference := filepath.Join(dir, fmt.Sprintf("reference-%d.png", index))
		render(t, ffmpeg, input, fmt.Sprintf("format=yuv420p,%s,v360=input=%s:output=flat:h_fov=%.4f:v_fov=%.4f:w=%d:h=%d",
			test.reference, test.input, view.HorizontalFOV, view.VerticalFOV, test.outW, test.outH), reference)
		filter, err := view.CPUFilter()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(filter, "crop=") {
			t.Fatalf("%+v: the view's region is not cropped first: %q", test, filter)
		}
		region := filepath.Join(dir, fmt.Sprintf("region-%d.png", index))
		render(t, ffmpeg, input, "format=yuv420p,"+filter, region)
		value := psnr(t, ffmpeg, reference, region)
		t.Logf("%s region PSNR %.1f", test.projection, value)
		if value < 45 {
			t.Fatalf("%+v: the region's view differs from the whole eye's (PSNR %.1f): %q", test, value, filter)
		}
		// Shrunk to half first (a GPU scaler's step), still the same view.
		half := filepath.Join(dir, fmt.Sprintf("half-%d.png", index))
		w, h := view.Region.Width/4*2, view.Region.Height/4*2
		render(t, ffmpeg, input, fmt.Sprintf("format=yuv420p,crop=%d:%d:%d:%d,scale=%d:%d,%s", view.Region.Width,
			view.Region.Height, view.Region.X, view.Region.Y, w, h, view.Project(w, h)), half)
		value = psnr(t, ffmpeg, reference, half)
		t.Logf("%s shrunk region PSNR %.1f", test.projection, value)
		if value < 28 {
			t.Fatalf("%+v: the shrunk region's view is misplaced (PSNR %.1f)", test, value)
		}
	}
}

// The same view through VideoToolbox: the eye's region cropped and scaled on
// the GPU (hwgraph's EyeCrop), copied off, then projected.
func TestDerived2DViewOnVideoToolboxWithRealFFmpeg(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("VideoToolbox is macOS only")
	}
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	dir := t.TempDir()
	source := filepath.Join(dir, "sbs.mp4")
	if output, err := exec.Command(ffmpeg, "-hide_banner", "-nostdin", "-v", "error", "-y", "-f", "lavfi", "-i",
		"testsrc2=s=2400x1200:r=30:d=1", "-c:v", "hevc_videotoolbox", "-q:v", "90", "-tag:v", "hvc1",
		source).CombinedOutput(); err != nil {
		t.Skipf("no VideoToolbox HEVC encoder: %v\n%s", err, output)
	}
	presentation := Presentation{Projection: "equirectangular_180", StereoLayout: "side_by_side",
		EyeRegion: &EyeRegion{U: .5, Width: .5, Height: 1}}
	view, err := PlanDerived2DView(presentation, Derived2DSize{SourceWidth: 2400, SourceHeight: 1200, Width: 640, Height: 320})
	if err != nil {
		t.Fatal(err)
	}
	graph := hwgraph.Plan(hwgraph.VideoToolbox, "", hwgraph.PlaybackTranscode, hwgraph.AnyBuild,
		hwgraph.Source{Codec: "hevc", Width: 2400, Height: 1200})
	crop := graph.EyeCrop(view.Region, view.ScaledWidth, view.ScaledHeight)
	if crop == "" || !strings.Contains(crop, "scale_vt") {
		t.Fatalf("VideoToolbox does not crop the view on the GPU: %q", crop)
	}
	gpu := filepath.Join(dir, "gpu.png")
	render(t, ffmpeg, append(graph.InputArgs(), "-i", source), crop+","+view.Project(view.ScaledWidth, view.ScaledHeight), gpu)
	filter, err := view.CPUFilter()
	if err != nil {
		t.Fatal(err)
	}
	cpu := filepath.Join(dir, "cpu.png")
	render(t, ffmpeg, []string{"-i", source}, "format=yuv420p,"+filter, cpu)
	value := psnr(t, ffmpeg, cpu, gpu)
	t.Logf("VideoToolbox PSNR %.1f", value)
	if value < 30 {
		t.Fatalf("VideoToolbox view differs from the CPU's (PSNR %.1f): %q", value, crop)
	}
}
