package playback

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// packageCopy packages input's video with plan's copy arguments, as delivery does.
func packageCopy(t *testing.T, input string, plan transcode.Plan) string {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	root := t.TempDir()
	arguments := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", input, "-map", "0:v:0"},
		transcode.VideoCopyArgs(plan)...)
	arguments = append(arguments, "-f", "hls", "-hls_time", "2", "-hls_playlist_type", "vod", "-hls_segment_type", "fmp4",
		"-hls_fmp4_init_filename", "init.mp4", "-hls_segment_filename", filepath.Join(root, "segment-%06d.m4s"),
		filepath.Join(root, "media.m3u8"))
	if output, err := exec.Command(ffmpeg, arguments...).CombinedOutput(); err != nil {
		t.Fatalf("package: %v %s", err, output)
	}
	return root
}

func initSideData(t *testing.T, root string) string {
	t.Helper()
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	output, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries",
		"stream_side_data=side_data_type:stream=color_transfer", "-of", "csv=p=0", filepath.Join(root, "init.mp4")).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe: %v %s", err, output)
	}
	return strings.ToLower(string(output))
}

func TestStrippedProfile81IsPlainHDR10(t *testing.T) {
	hevc := transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "hevc", OutputCodec: "hevc"}
	plan := transcode.Plan{Video: hevc, StripDolbyVision: true, DeliveredHDRFormat: "hdr10", DolbyVisionProfile: 8,
		DolbyVisionCompatibility: 1}
	root := packageCopy(t, "testdata/dolbyvision/dv81.mp4", plan)
	probe := initSideData(t, root)
	if strings.Contains(probe, "dovi") || !strings.Contains(probe, "smpte2084") {
		t.Fatalf("stripped init: %q", probe)
	}
	info := parseInit(filepath.Join(root, "init.mp4"))
	if !strings.HasPrefix(info.codecs, "hvc1.") || info.supplemental != "" || info.videoRange != "PQ" {
		t.Fatalf("stripped master attributes %q %q %q", info.codecs, info.supplemental, info.videoRange)
	}
}

func TestStrippedProfile84IsPlainHLG(t *testing.T) {
	hevc := transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "hevc", OutputCodec: "hevc"}
	plan := transcode.Plan{Video: hevc, StripDolbyVision: true, DeliveredHDRFormat: "hlg", DolbyVisionProfile: 8,
		DolbyVisionCompatibility: 4}
	root := packageCopy(t, "testdata/dolbyvision/dv84.mp4", plan)
	probe := initSideData(t, root)
	if strings.Contains(probe, "dovi") || !strings.Contains(probe, "arib-std-b67") {
		t.Fatalf("stripped init: %q", probe)
	}
	info := parseInit(filepath.Join(root, "init.mp4"))
	if !strings.HasPrefix(info.codecs, "hvc1.") || info.supplemental != "" || info.videoRange != "HLG" {
		t.Fatalf("stripped master attributes %q %q %q", info.codecs, info.supplemental, info.videoRange)
	}
}

func TestProfile81AsIsKeepsItsConfiguration(t *testing.T) {
	hevc := transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "hevc", OutputCodec: "hevc"}
	plan := transcode.Plan{Video: hevc, DeliveredHDRFormat: "dolby_vision", DolbyVisionProfile: 8, DolbyVisionCompatibility: 1}
	root := packageCopy(t, "testdata/dolbyvision/dv81.mp4", plan)
	if probe := initSideData(t, root); !strings.Contains(probe, "dovi") {
		t.Fatalf("as-is init lost its configuration: %q", probe)
	}
	if info := parseInit(filepath.Join(root, "init.mp4")); !strings.HasPrefix(info.supplemental, "dvh1.08.") ||
		!strings.HasSuffix(info.supplemental, "/db1p") {
		t.Fatalf("as-is supplemental codecs %q", info.supplemental)
	}
}

func TestProfile5AsIsIsLabeledDolbyVision(t *testing.T) {
	hevc := transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "hevc", OutputCodec: "hevc"}
	plan := transcode.Plan{Video: hevc, DeliveredHDRFormat: "dolby_vision", DolbyVisionProfile: 5}
	root := packageCopy(t, "testdata/dolbyvision/dv5.mp4", plan)
	if info := parseInit(filepath.Join(root, "init.mp4")); !strings.HasPrefix(info.codecs, "dvh1.05.") {
		t.Fatalf("profile 5 codecs %q", info.codecs)
	}
}

func TestProfile5WithoutColorIsPQ(t *testing.T) {
	hevc := transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "hevc", OutputCodec: "hevc"}
	plan := transcode.Plan{Video: hevc, DeliveredHDRFormat: "dolby_vision", DolbyVisionProfile: 5}
	root := packageCopy(t, "testdata/dolbyvision/dv5-unspecified.mp4", plan)
	init, err := os.ReadFile(filepath.Join(root, "init.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(init, []byte("colr")) {
		t.Skip("this FFmpeg writes a colr box for unspecified color")
	}
	if info := parseInit(filepath.Join(root, "init.mp4")); !strings.HasPrefix(info.codecs, "dvh1.05.") || info.videoRange != "PQ" {
		t.Fatalf("profile 5 without color: codecs %q range %q", info.codecs, info.videoRange)
	}
}

func TestProfile7StripDropsTheEnhancementLayer(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	if encoders, _ := exec.Command(ffmpeg, "-hide_banner", "-encoders").Output(); !bytes.Contains(encoders, []byte("libx265")) {
		t.Skip("libx265 unavailable")
	}
	dir := t.TempDir()
	raw := filepath.Join(dir, "bl.hevc")
	if output, err := exec.Command(ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-f", "lavfi", "-i",
		"testsrc2=size=320x180:rate=24", "-t", "1", "-c:v", "libx265", "-x265-params", "log-level=error", "-f", "hevc", raw).CombinedOutput(); err != nil {
		t.Fatalf("encode: %v %s", err, output)
	}
	stream, err := os.ReadFile(raw)
	if err != nil {
		t.Fatal(err)
	}
	// An enhancement-layer NAL unit (type 63) before every TRAIL_R slice x265 emits.
	el := []byte{0, 0, 0, 1, 0x7e, 0x01, 0xaa, 0xbb, 0xcc}
	withEL := bytes.ReplaceAll(stream, []byte{0, 0, 0, 1, 0x02, 0x01}, append(el, 0, 0, 0, 1, 0x02, 0x01))
	input := filepath.Join(dir, "p7.hevc")
	if err := os.WriteFile(input, withEL, 0o600); err != nil {
		t.Fatal(err)
	}
	output := filepath.Join(dir, "out.hevc")
	arguments := append([]string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y", "-i", input, "-map", "0:v:0"},
		transcode.VideoCopyArgs(transcode.Plan{Video: transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "hevc"},
			StripDolbyVision: true, DolbyVisionProfile: 7, DolbyVisionCompatibility: 6})...)
	arguments = slices.DeleteFunc(arguments, func(value string) bool { return value == "-tag:v" || value == "hvc1" })
	if result, err := exec.Command(ffmpeg, append(arguments, "-f", "hevc", output)...).CombinedOutput(); err != nil {
		t.Fatalf("strip: %v %s", err, result)
	}
	if !bytes.Contains(withEL, []byte{0, 0, 1, 0x7e, 0x01}) {
		t.Fatal("test stream carries no enhancement layer")
	}
	stripped, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	if len(stripped) == 0 {
		t.Fatal("strip wrote no output")
	}
	if bytes.Contains(stripped, []byte{0, 0, 1, 0x7e, 0x01}) {
		t.Fatal("profile 7 strip kept NAL 63")
	}
}
