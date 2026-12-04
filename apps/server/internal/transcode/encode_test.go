package transcode

import (
	"slices"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
)

func TestVideoEncoderSelectsTheSensedBackend(t *testing.T) {
	t.Parallel()
	encoder, extra, err := VideoEncoder("vaapi", "/dev/dri/renderD128", true, "")
	if err != nil || encoder != "h264_vaapi" || len(extra) != 0 {
		t.Fatalf("vaapi encoder = %s %v %v", encoder, extra, err)
	}
	decode, err := HardwareDecodeArgs("vaapi", "/dev/dri/renderD128")
	if err != nil || strings.Join(decode, " ") != "-threads 1 -hwaccel vaapi -hwaccel_device /dev/dri/renderD128" {
		t.Fatalf("vaapi decode = %v %v", decode, err)
	}
	if suffix := HardwareFilterSuffix("vaapi"); len(suffix) != 2 || suffix[1] != "hwupload" {
		t.Fatalf("vaapi upload = %v", suffix)
	}
	live, extra, err := VideoEncoder("software", "", true, "")
	if err != nil || live != "libx264" || len(extra) != 4 {
		t.Fatalf("live software = %s %v %v", live, extra, err)
	}
	packaged, extra, err := VideoEncoder("", "", false, "")
	if err != nil || packaged != "libx264" || len(extra) != 2 {
		t.Fatalf("packaged software = %s %v %v", packaged, extra, err)
	}
}

// The proven encoder mode's options follow the encoder's own,
// the defaults add none, a mode the backend lacks is an error, and the rate
// control is live playback's capped form or a rendition's target.
func TestVideoEncoderAddsTheProvenMode(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		backend, device, mode, encoder, extra string
	}{
		{"qsv", "/dev/dri/renderD128", "low_power_on", "h264_qsv", "-low_power 1"},
		{"qsv", "/dev/dri/renderD128", "low_power_off", "h264_qsv", "-low_power 0"},
		{"qsv", "/dev/dri/renderD128", "default", "h264_qsv", ""},
		{"vaapi", "/dev/dri/renderD128", "low_power_on", "h264_vaapi", "-low_power 1"},
		{"nvidia", "0", "", "h264_nvenc", "-gpu 0"},
		{"d3d11va", "0", "default", "h264_amf", "-usage transcoding"},
		{"software", "", "default", "libx264", "-preset veryfast -tune zerolatency"},
	} {
		encoder, extra, err := VideoEncoder(test.backend, test.device, true, test.mode)
		if err != nil || encoder != test.encoder || strings.Join(extra, " ") != test.extra {
			t.Errorf("%s %s = %s %v %v; want %s %s", test.backend, test.mode, encoder, extra, err, test.encoder, test.extra)
		}
	}
	for _, test := range [][2]string{{"nvidia", "low_power_on"}, {"software", "low_power_on"}, {"qsv", "turbo"}} {
		if _, _, err := VideoEncoder(test[0], "0", true, test[1]); err == nil {
			t.Errorf("%s accepted mode %s", test[0], test[1])
		}
	}
	if live := strings.Join(RateControlArgs(4_000_000, true), " "); live != "-b:v 4000000 -maxrate 4000000 -bufsize 8000000" {
		t.Errorf("live rate control = %s", live)
	}
	if packaged := strings.Join(RateControlArgs(3_000_000, false), " "); packaged != "-b:v 3000000" {
		t.Errorf("rendition rate control = %s", packaged)
	}
	if none := RateControlArgs(0, true); none != nil {
		t.Errorf("no target = %v", none)
	}
}

func TestVideoEncoderForPicksEachBackendsHEVCEncoder(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		backend, device, mode, encoder, extra string
	}{
		{"nvidia", "0", "", "hevc_nvenc", "-gpu 0"},
		{"qsv", "/dev/dri/renderD128", "low_power_on", "hevc_qsv", "-low_power 1"},
		{"vaapi", "/dev/dri/renderD128", "", "hevc_vaapi", ""},
		{"videotoolbox", "", "", "hevc_videotoolbox", ""},
		{"amf", "0", "", "hevc_amf", "-usage transcoding"},
		{"v4l2m2m", "", "", "hevc_v4l2m2m", ""},
	} {
		encoder, extra, err := VideoEncoderFor("hevc", test.backend, test.device, true, test.mode)
		if err != nil || encoder != test.encoder || strings.Join(extra, " ") != test.extra {
			t.Errorf("%s: %s %q %v, want %s %q", test.backend, encoder, extra, err, test.encoder, test.extra)
		}
	}
	if _, _, err := VideoEncoderFor("hevc", "software", "", true, ""); err == nil {
		t.Fatal("software was given an HEVC encoder")
	}
	if _, _, err := VideoEncoderFor("hevc", "nvidia", "", true, ""); err == nil {
		t.Fatal("NVENC without a device was accepted")
	}
	if encoder, _, err := VideoEncoderFor("h264", "nvidia", "0", true, ""); err != nil || encoder != "h264_nvenc" {
		t.Fatalf("H.264 = %s %v", encoder, err)
	}
	if encoder, _, err := VideoEncoderFor("", "", "", true, ""); err != nil || encoder != "libx264" {
		t.Fatalf("no codec = %s %v; want H.264", encoder, err)
	}
}

func TestVideoCodecMatchesNamesEachCodecsAliases(t *testing.T) {
	t.Parallel()
	for _, observed := range []string{"hevc", "h265", "hvc1", "HEV1"} {
		if !VideoCodecMatches(observed, "hevc") {
			t.Errorf("%s did not match hevc", observed)
		}
	}
	if !VideoCodecMatches("avc1", "h264") || VideoCodecMatches("hevc", "h264") || VideoCodecMatches("h264", "hevc") {
		t.Fatal("H.264 aliases")
	}
	if strings.Join(HEVCMemoryFormat("nvidia"), ",") != "format=nv12" ||
		strings.Join(HEVCMemoryFormat("v4l2m2m"), ",") != "format=yuv420p" || len(HEVCMemoryFormat("vaapi")) != 0 {
		t.Fatal("HEVC memory formats")
	}
}

func TestVideoCopyArgsStripOrTagDolbyVision(t *testing.T) {
	hevc := Stream{Action: ActionCopy, SourceCodec: "hevc", OutputCodec: "hevc"}
	av1 := Stream{Action: ActionCopy, SourceCodec: "av1", OutputCodec: "av1"}
	h264 := Stream{Action: ActionCopy, SourceCodec: "h264", OutputCodec: "h264"}
	for _, test := range []struct {
		name string
		plan Plan
		want string
	}{
		{"sdr", Plan{Video: hevc, DeliveredHDRFormat: "sdr"}, "-c:v copy"},
		{"hdr10", Plan{Video: hevc, DeliveredHDRFormat: "hdr10"}, "-c:v copy"},
		{"8.1 stripped", Plan{Video: hevc, StripDolbyVision: true, DolbyVisionProfile: 8, DolbyVisionCompatibility: 1},
			"-c:v copy -bsf:v dovi_rpu=strip=1 -tag:v hvc1"},
		{"7 stripped", Plan{Video: hevc, StripDolbyVision: true, DolbyVisionProfile: 7, DolbyVisionCompatibility: 6},
			"-c:v copy -bsf:v dovi_rpu=strip=1,filter_units=remove_types=63 -tag:v hvc1"},
		{"4 stripped", Plan{Video: hevc, StripDolbyVision: true, DolbyVisionProfile: 4, DolbyVisionCompatibility: 2},
			"-c:v copy -bsf:v dovi_rpu=strip=1,filter_units=remove_types=63 -tag:v hvc1"},
		{"9 as is", Plan{Video: h264, DeliveredHDRFormat: "dolby_vision", DolbyVisionProfile: 9, DolbyVisionCompatibility: 2},
			"-c:v copy -strict unofficial"},
		{"10.1 stripped", Plan{Video: av1, StripDolbyVision: true, DolbyVisionProfile: 10, DolbyVisionCompatibility: 1},
			"-c:v copy -bsf:v dovi_rpu=strip=1 -tag:v av01"},
		{"8.1 as is", Plan{Video: hevc, DeliveredHDRFormat: "dolby_vision", DolbyVisionProfile: 8, DolbyVisionCompatibility: 1},
			"-c:v copy -tag:v hvc1 -strict unofficial"},
		{"5 as is", Plan{Video: hevc, DeliveredHDRFormat: "dolby_vision", DolbyVisionProfile: 5},
			"-c:v copy -tag:v dvh1 -strict unofficial"},
		{"10.0 as is", Plan{Video: av1, DeliveredHDRFormat: "dolby_vision", DolbyVisionProfile: 10},
			"-c:v copy -tag:v dav1 -strict unofficial"},
	} {
		if got := strings.Join(VideoCopyArgs(test.plan), " "); got != test.want {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
	}
}

func TestHEVCHDROutputArgs(t *testing.T) {
	const tail = "-color_primaries bt2020 -color_trc smpte2084 -colorspace bt2020nc -tag:v hvc1 -bsf:v dovi_rpu=strip=1"
	for backend, want := range map[string]string{
		"nvidia":       "-profile:v main10 -level:v 5.1 " + tail,
		"qsv":          "-profile:v main10 -level:v 51 -tier:v main " + tail,
		"vaapi":        "-profile:v main10 -level:v 5.1 " + tail,
		"videotoolbox": "-profile:v main10 " + tail,
	} {
		if got := strings.Join(HEVCHDROutputArgs(backend, hevcTable.key("5.1"), "hdr10"), " "); got != want {
			t.Errorf("%s: %q\nwant %q", backend, got, want)
		}
	}
	if got := strings.Join(HEVCHDROutputArgs("vaapi", hevcTable.key("5.1"), "hlg"), " "); !strings.Contains(got, "-color_trc arib-std-b67") {
		t.Errorf("hlg transfer: %q", got)
	}
}

func TestHDRFrameFilters(t *testing.T) {
	want := "sidedata=mode=delete:type=DYNAMIC_HDR_PLUS,sidedata=mode=delete:type=DOVI_RPU_BUFFER," +
		"sidedata=mode=delete:type=DOVI_METADATA,setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc"
	if got := strings.Join(HDRFrameFilters("hdr10"), ","); got != want {
		t.Fatalf("%q\nwant %q", got, want)
	}
	if got := strings.Join(HDRFrameFilters("hlg"), ","); !strings.HasSuffix(got, "color_trc=arib-std-b67:colorspace=bt2020nc") {
		t.Fatalf("hlg: %q", got)
	}
}

func TestHDRInputArgsStripDolbyVisionBeforeDecode(t *testing.T) {
	plan := Plan{Video: Stream{Action: ActionTranscode, SourceCodec: "hevc", OutputCodec: "hevc"}, OutputHDR: "hdr10"}
	if got := strings.Join(HDRInputArgs(plan, "dolby_vision"), " "); got != "-bsf:v dovi_rpu=strip=1" {
		t.Fatalf("dolby vision input %q", got)
	}
	if got := HDRInputArgs(plan, "hdr10"); len(got) != 0 {
		t.Fatalf("hdr10 input %v", got)
	}
	if got := HDRInputArgs(Plan{Video: plan.Video}, "dolby_vision"); len(got) != 0 {
		t.Fatalf("no Main10 output %v", got)
	}
}

func TestLiveOutputLimitsUseMain10ForHDROutput(t *testing.T) {
	plan := Plan{Video: Stream{Action: ActionTranscode, OutputCodec: "hevc"}, OutputHDR: "hdr10", OutputLevel: "5.1"}
	_, arguments := LiveOutputLimitsFor(plan, "nvidia", true)
	if !slices.Contains(arguments, "main10") || !slices.Contains(arguments, "smpte2084") {
		t.Fatalf("Main10 HDR plan arguments %v", arguments)
	}
}

// A GPU-decoded graph that scales on the CPU hands its Main10 encoder 10-bit frames, uploaded where the encoder needs it.
func TestHEVCHDRMemoryFiltersUploadTenBitFrames(t *testing.T) {
	cpuScale := hwgraph.NewBuild([]string{"scale"}, []string{"hevc_vaapi", "hevc_nvenc", "hevc_qsv"}, nil)
	source := hwgraph.Source{Codec: "hevc", PixelFormat: "yuv420p10le"}
	for backend, want := range map[hwgraph.Backend][]string{
		hwgraph.VAAPI:  {"format=p010le", "hwupload"},
		hwgraph.NVIDIA: {"format=p010le"},
	} {
		graph := hwgraph.PlanOutput(backend, "/dev/dri/renderD128", hwgraph.PlaybackTranscode, cpuScale, source, "hevc")
		if graph.Decode != hwgraph.GPU || graph.Scale != hwgraph.CPU {
			t.Fatalf("%s: graph decode %s scale %s", backend, graph.Decode, graph.Scale)
		}
		if got := HEVCHDRMemoryFilters(graph); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", backend, got, want)
		}
	}
}
