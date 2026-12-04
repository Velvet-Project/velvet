package playback

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

const (
	sideMastering = "Mastering display metadata"
	sideHDR10Plus = "HDR Dynamic Metadata SMPTE2094-40 (HDR10+)"
)

func requireFFmpeg(t *testing.T, encoder string) string {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe unavailable")
	}
	if encoders, _ := exec.Command(ffmpeg, "-hide_banner", "-encoders").Output(); !bytes.Contains(encoders, []byte(encoder)) {
		t.Skipf("%s unavailable", encoder)
	}
	return ffmpeg
}

// withoutLevel drops the -level:v and -tier:v pairs x265 does not take as GPU encoders do.
func withoutLevel(arguments []string) []string {
	var kept []string
	for index := 0; index < len(arguments); index++ {
		if arguments[index] == "-level:v" || arguments[index] == "-tier:v" {
			index++
			continue
		}
		kept = append(kept, arguments[index])
	}
	return kept
}

// packageHLS runs ffmpeg with the given input and encode arguments and packages fMP4 HLS into a new directory.
func packageHLS(t *testing.T, ffmpeg string, extraInput []string, input string, filters string, encode []string) string {
	t.Helper()
	root := t.TempDir()
	arguments := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y"}, extraInput...)
	arguments = append(arguments, "-i", input, "-map", "0:v:0", "-vf", filters)
	arguments = append(arguments, encode...)
	arguments = append(arguments, "-f", "hls", "-hls_time", "2", "-hls_playlist_type", "vod", "-hls_segment_type", "fmp4",
		"-hls_fmp4_init_filename", "init.mp4", "-hls_segment_filename", filepath.Join(root, "segment-%06d.m4s"),
		filepath.Join(root, "media.m3u8"))
	if output, err := exec.Command(ffmpeg, arguments...).CombinedOutput(); err != nil {
		t.Fatalf("encode: %v %s\n%q", err, output, arguments)
	}
	return root
}

func packageMain10(t *testing.T, input, format string, plan transcode.Plan, sourceHDR string) string {
	t.Helper()
	ffmpeg := requireFFmpeg(t, "libx265")
	encode := append([]string{"-c:v", "libx265", "-x265-params", "log-level=error"},
		withoutLevel(transcode.HEVCHDROutputArgs("videotoolbox", 0, format))...)
	filters := strings.Join(append(transcode.HDRFrameFilters(format), "format=yuv420p10le"), ",")
	return packageHLS(t, ffmpeg, transcode.HDRInputArgs(plan, sourceHDR), input, filters, encode)
}

type probedFrames struct {
	Frames []struct {
		SideDataList []struct {
			SideDataType string `json:"side_data_type"`
		} `json:"side_data_list"`
	} `json:"frames"`
}

// frameSideData lists the side data types on the first frames of the init plus first segment.
func frameSideData(t *testing.T, root string) []string {
	t.Helper()
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	init, err := os.ReadFile(filepath.Join(root, "init.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	segment, err := os.ReadFile(filepath.Join(root, "segment-000000.m4s"))
	if err != nil {
		t.Fatal(err)
	}
	joined := filepath.Join(root, "joined.mp4")
	if err := os.WriteFile(joined, append(init, segment...), 0o600); err != nil {
		t.Fatal(err)
	}
	return probeFrameSideData(t, ffprobe, joined)
}

func probeFrameSideData(t *testing.T, ffprobe, path string) []string {
	t.Helper()
	output, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "v", "-read_intervals", "%+#2", "-show_frames",
		"-show_entries", "frame_side_data=side_data_type", "-of", "json", path).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe: %v %s", err, output)
	}
	var frames probedFrames
	if err := json.Unmarshal(output, &frames); err != nil {
		t.Fatalf("ffprobe json: %v %s", err, output)
	}
	if len(frames.Frames) == 0 {
		t.Fatalf("no frames probed: %s", output)
	}
	var types []string
	for _, frame := range frames.Frames {
		for _, side := range frame.SideDataList {
			types = append(types, side.SideDataType)
		}
	}
	return types
}

// streamFields reads the first video stream's pix_fmt, color_transfer, profile and stream side data.
func streamFields(t *testing.T, path string) (pixFmt, transfer, profile string, sideData []string) {
	t.Helper()
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	output, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries",
		"stream=pix_fmt,color_transfer,profile:stream_side_data=side_data_type", "-of", "json", path).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe: %v %s", err, output)
	}
	var parsed struct {
		Streams []struct {
			PixFmt       string `json:"pix_fmt"`
			Transfer     string `json:"color_transfer"`
			Profile      string `json:"profile"`
			SideDataList []struct {
				SideDataType string `json:"side_data_type"`
			} `json:"side_data_list"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(output, &parsed); err != nil || len(parsed.Streams) != 1 {
		t.Fatalf("ffprobe json: %v %s", err, output)
	}
	stream := parsed.Streams[0]
	for _, side := range stream.SideDataList {
		sideData = append(sideData, side.SideDataType)
	}
	return stream.PixFmt, stream.Transfer, stream.Profile, sideData
}

func hasDolbyVision(types []string) bool {
	return slices.ContainsFunc(types, func(value string) bool {
		return strings.Contains(strings.ToLower(value), "dolby vision") || strings.Contains(strings.ToLower(value), "dovi")
	})
}

// showinfoSideData decodes input (with extra input arguments and filters) and returns the showinfo side data lines.
func showinfoSideData(t *testing.T, ffmpeg string, extraInput []string, input, filters string) string {
	t.Helper()
	arguments := append([]string{"-hide_banner", "-nostdin", "-y"}, extraInput...)
	arguments = append(arguments, "-i", input, "-map", "0:v:0", "-vf", filters+"showinfo", "-f", "null", "-")
	output, err := exec.Command(ffmpeg, arguments...).CombinedOutput()
	if err != nil {
		t.Fatalf("showinfo: %v %s", err, output)
	}
	var lines []string
	for _, line := range strings.Split(string(output), "\n") {
		if strings.Contains(line, "Parsed_showinfo") && strings.Contains(line, "side data -") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "\n")
}

// hasRPUUnits reports whether Annex B video holds a Dolby Vision RPU NAL unit (type 62).
func hasRPUUnits(stream []byte) bool {
	return bytes.Contains(stream, []byte{0, 0, 1, 0x7c, 0x01})
}

// annexB extracts a package's video (init plus segments) as Annex B.
func annexB(t *testing.T, ffmpeg, root string) []byte {
	t.Helper()
	joined := filepath.Join(root, "joined.mp4")
	if _, err := os.Stat(joined); err != nil {
		init, _ := os.ReadFile(filepath.Join(root, "init.mp4"))
		segments, _ := filepath.Glob(filepath.Join(root, "segment-*.m4s"))
		for _, segment := range segments {
			data, err := os.ReadFile(segment)
			if err != nil {
				t.Fatal(err)
			}
			init = append(init, data...)
		}
		if err := os.WriteFile(joined, init, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	raw := filepath.Join(root, "out.hevc")
	if output, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", joined, "-c:v", "copy",
		"-bsf:v", "hevc_mp4toannexb", "-f", "hevc", raw).CombinedOutput(); err != nil {
		t.Fatalf("annexb: %v %s", err, output)
	}
	stream, err := os.ReadFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	return stream
}

func checkMain10(t *testing.T, root, transfer, videoRange string) []string {
	t.Helper()
	pixFmt, gotTransfer, profile, streamSide := streamFields(t, filepath.Join(root, "init.mp4"))
	if pixFmt != "yuv420p10le" || gotTransfer != transfer || !strings.Contains(profile, "Main 10") {
		t.Fatalf("init: pix_fmt %q transfer %q profile %q", pixFmt, gotTransfer, profile)
	}
	if hasDolbyVision(streamSide) {
		t.Fatalf("init carries Dolby Vision configuration: %v", streamSide)
	}
	if info := parseInit(filepath.Join(root, "init.mp4")); info.videoRange != videoRange || !strings.HasPrefix(info.codecs, "hvc1.") {
		t.Fatalf("master attributes codecs %q range %q, want range %q", info.codecs, info.videoRange, videoRange)
	}
	frames := frameSideData(t, root)
	if hasDolbyVision(frames) {
		t.Fatalf("frames carry Dolby Vision data: %v", frames)
	}
	if slices.Contains(frames, sideHDR10Plus) {
		t.Fatalf("frames carry HDR10+: %v", frames)
	}
	return frames
}

func TestMain10HDR10KeepsMetadata(t *testing.T) {
	root := packageMain10(t, "testdata/hdr/hdr10.mp4", "hdr10", transcode.Plan{}, "")
	frames := checkMain10(t, root, "smpte2084", "PQ")
	if !slices.Contains(frames, sideMastering) {
		t.Fatalf("mastering display metadata lost: %v", frames)
	}
}

func TestMain10HLG(t *testing.T) {
	root := packageMain10(t, "testdata/hdr/hlg.mp4", "hlg", transcode.Plan{}, "")
	checkMain10(t, root, "arib-std-b67", "HLG")
}

func TestMain10FiltersDropHDR10Plus(t *testing.T) {
	ffmpeg := requireFFmpeg(t, "libx265")
	if control := showinfoSideData(t, ffmpeg, nil, "testdata/hdr/hdr10plus.mp4", ""); !strings.Contains(control, "HDR10+") {
		t.Fatalf("control shows no HDR10+ on the fixture:\n%s", control)
	}
	filtered := showinfoSideData(t, ffmpeg, nil, "testdata/hdr/hdr10plus.mp4", strings.Join(transcode.HDRFrameFilters("hdr10"), ",")+",")
	if strings.Contains(filtered, "HDR10+") || strings.Contains(filtered, "Dolby Vision") {
		t.Fatalf("filters kept dynamic metadata:\n%s", filtered)
	}
	if !strings.Contains(filtered, "Mastering display") {
		t.Fatalf("filters dropped mastering metadata:\n%s", filtered)
	}
}

func TestMain10DropsHDR10Plus(t *testing.T) {
	root := packageMain10(t, "testdata/hdr/hdr10plus.mp4", "hdr10", transcode.Plan{}, "")
	if frames := checkMain10(t, root, "smpte2084", "PQ"); !slices.Contains(frames, sideMastering) {
		t.Fatalf("mastering display metadata lost: %v", frames)
	}
}

func TestMain10StripAndFiltersDropDolbyVision(t *testing.T) {
	ffmpeg := requireFFmpeg(t, "libx265")
	const input = "testdata/dolbyvision/dv81.mp4"
	if control := showinfoSideData(t, ffmpeg, nil, input, ""); !strings.Contains(control, "Dolby Vision RPU") {
		t.Fatalf("control shows no Dolby Vision on the fixture:\n%s", control)
	}
	strip := transcode.HDRInputArgs(transcode.Plan{OutputHDR: "hdr10"}, "dolby_vision")
	if stripped := showinfoSideData(t, ffmpeg, strip, input, ""); strings.Contains(stripped, "Dolby Vision") {
		t.Fatalf("input strip kept Dolby Vision:\n%s", stripped)
	}
	if filtered := showinfoSideData(t, ffmpeg, nil, input, strings.Join(transcode.HDRFrameFilters("hdr10"), ",")+","); strings.Contains(filtered, "Dolby Vision") {
		t.Fatalf("filters kept Dolby Vision:\n%s", filtered)
	}
	raw := filepath.Join(t.TempDir(), "source.hevc")
	if output, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", input, "-c:v", "copy", "-bsf:v",
		"hevc_mp4toannexb", "-f", "hevc", raw).CombinedOutput(); err != nil {
		t.Fatalf("annexb control: %v %s", err, output)
	}
	if source, _ := os.ReadFile(raw); !hasRPUUnits(source) {
		t.Fatal("control: the fixture holds no RPU NAL units, so the scan proves nothing")
	}
}

func TestMain10UntaggedSourceIsLabeledPQ(t *testing.T) {
	ffmpeg := requireFFmpeg(t, "libx265")
	untagged := filepath.Join(t.TempDir(), "untagged.mp4")
	if output, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", "testdata/hdr/hdr10.mp4",
		"-vf", "setparams=color_primaries=unknown:color_trc=unknown:colorspace=unknown", "-c:v", "libx265", "-pix_fmt", "yuv420p10le",
		"-x265-params", "log-level=error", untagged).CombinedOutput(); err != nil {
		t.Fatalf("untagged source: %v %s", err, output)
	}
	if _, transfer, _, _ := streamFields(t, untagged); transfer != "unknown" && transfer != "" {
		t.Fatalf("source is tagged %q", transfer)
	}
	encode := append([]string{"-c:v", "libx265", "-x265-params", "log-level=error"},
		withoutLevel(transcode.HEVCHDROutputArgs("videotoolbox", 0, "hdr10"))...)
	filters := strings.Join(append(transcode.HDRFrameFilters("hdr10"), "format=yuv420p10le"), ",")
	root := packageHLS(t, ffmpeg, nil, untagged, filters, encode)
	checkMain10(t, root, "smpte2084", "PQ")
}

func TestMain10FromDolbyVisionBaseLayer(t *testing.T) {
	plan := transcode.Plan{OutputHDR: "hdr10"}
	input := transcode.HDRInputArgs(plan, "dolby_vision")
	if len(input) == 0 {
		t.Fatal("no input strip for a Dolby Vision source")
	}
	root := packageMain10(t, "testdata/dolbyvision/dv81.mp4", "hdr10", plan, "dolby_vision")
	checkMain10(t, root, "smpte2084", "PQ")
	if hasRPUUnits(annexB(t, requireFFmpeg(t, "libx265"), root)) {
		t.Fatal("output carries Dolby Vision RPU NAL units")
	}
}

func TestMain10VideoToolbox(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("VideoToolbox is macOS only")
	}
	ffmpeg := requireFFmpeg(t, "hevc_videotoolbox")
	for _, test := range []struct{ name, input, format, transfer, videoRange string }{
		{"hdr10", "testdata/hdr/hdr10.mp4", "hdr10", "smpte2084", "PQ"},
		{"hlg", "testdata/hdr/hlg.mp4", "hlg", "arib-std-b67", "HLG"},
	} {
		t.Run(test.name, func(t *testing.T) {
			encode := append([]string{"-c:v", "hevc_videotoolbox"}, transcode.HEVCHDROutputArgs("videotoolbox", 0, test.format)...)
			filters := strings.Join(append(transcode.HDRFrameFilters(test.format), "scale_vt=w=320:h=180"), ",")
			root := packageHLS(t, ffmpeg, []string{"-hwaccel", "videotoolbox", "-hwaccel_output_format", "videotoolbox_vld"},
				test.input, filters, encode)
			frames := checkMain10(t, root, test.transfer, test.videoRange)
			if hasRPUUnits(annexB(t, ffmpeg, root)) {
				t.Fatal("output carries Dolby Vision RPU NAL units")
			}
			if test.format == "hdr10" && !slices.Contains(frames, sideMastering) {
				t.Fatalf("mastering display metadata lost: %v", frames)
			}
		})
	}
}
