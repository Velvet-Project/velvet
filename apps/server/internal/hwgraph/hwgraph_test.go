package hwgraph

import (
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every vendor has a row, none is VAAPI-only, and software
// is last.
func TestEveryVendorHasAGraphForEveryOperation(t *testing.T) {
	if Backends[len(Backends)-1] != Software {
		t.Fatal("software is not the last backend")
	}
	for _, backend := range []Backend{NVIDIA, VAAPI, QSV, VideoToolbox, AMF, V4L2M2M} {
		for _, operation := range Operations {
			graph := Plan(backend, "0", operation, AnyBuild, Source{Codec: "h264", Width: 3840, Height: 1920})
			// A fingerprint and the CPU-decode playback fallback always
			// decode on the CPU; every other operation decodes on the GPU.
			cpuDecode := operation == PHashFrame || operation == PlaybackEncode
			if want := map[bool]Step{true: CPU, false: GPU}[cpuDecode]; graph.Backend != backend ||
				graph.Decode != want {
				t.Errorf("%s %s decodes on %s, want %s: %+v", backend, operation, graph.Decode, want, graph)
			}
			if (operation == PlaybackTranscode || operation == PlaybackEncode) &&
				(graph.Encode != GPU || graph.Encoder != HardwareEncoder(backend)) {
				t.Errorf("%s playback does not encode on its GPU: %+v", backend, graph)
			}
			if graph.Scale == CPU && len(graph.Notes) == 0 {
				t.Errorf("%s %s scales on the CPU without saying why", backend, operation)
			}
		}
	}
	if graph := Plan("unknown", "", PreviewSegments, AnyBuild, Source{}); graph.Backend != Software || graph.Decode != CPU {
		t.Fatalf("an unknown backend is not software: %+v", graph)
	}
}

// The pHash graph never scales on a GPU, on any backend or build.
func TestPHashFrameNeverScalesOnTheGPU(t *testing.T) {
	for _, backend := range Backends {
		graph := Plan(backend, "0", PHashFrame, AnyBuild, Source{Codec: "h264"})
		if graph.Scale != CPU || graph.Scaler != "" || graph.Resident() || graph.Shrink(160, 90) != "" {
			t.Fatalf("%s pHash graph = %+v", backend, graph)
		}
	}
}

func TestBuildParsesFFmpegListings(t *testing.T) {
	build := ParseBuild(" .. scale_vt          V->V       Scale Videotoolbox frames\n T. crop  V->V  Crop\n",
		" V....D h264_videotoolbox    VideoToolbox H.264 Encoder (codec h264)\n",
		" V....D h264_v4l2m2m  V4L2 mem2mem H.264 decoder wrapper\n")
	if !build.Known() || !build.HasFilter("scale_vt") || !build.HasFilter("crop") || build.HasFilter("scale_cuda") ||
		!build.HasEncoder("h264_videotoolbox") || !build.HasDecoder("h264_v4l2m2m") {
		t.Fatalf("parsed build = %+v", build)
	}
	if AnyBuild.Known() || !AnyBuild.HasFilter("scale_cuda") {
		t.Fatal("an unknown build must offer everything")
	}
}

func TestDeviceSelectorsParseAndMatch(t *testing.T) {
	for value, want := range map[string]DeviceSelector{
		"nvidia:0":                     {Backend: NVIDIA, Selector: "0"},
		" VAAPI : /dev/dri/renderD129": {Backend: VAAPI, Selector: "/dev/dri/renderD129"},
		"videotoolbox":                 {Backend: VideoToolbox},
		"software":                     {Backend: Software},
		"amf:1":                        {Backend: AMF, Selector: "1"},
	} {
		got, err := ParseDeviceSelector(value)
		if err != nil || got != want {
			t.Errorf("ParseDeviceSelector(%q) = %+v, %v; want %+v", value, got, err, want)
		}
	}
	for _, value := range []string{"intel", "software:0", "videotoolbox:1", ""} {
		if _, err := ParseDeviceSelector(value); !errors.Is(err, ErrInvalidDeviceSelector) {
			t.Errorf("ParseDeviceSelector(%q) accepted", value)
		}
	}
	allow := []DeviceSelector{{Backend: VAAPI, Selector: "/dev/dri/renderD128"}, {Backend: NVIDIA}}
	if !Allowed(allow, NVIDIA, "1") || !Allowed(allow, VAAPI, "/dev/dri/renderD128") ||
		Allowed(allow, VAAPI, "/dev/dri/renderD129") || Allowed(allow, QSV, "/dev/dri/renderD128") ||
		!Allowed(nil, AMF, "0") {
		t.Fatal("allowlist matching")
	}
}

func TestDecodeLimitsPerBackend(t *testing.T) {
	for _, test := range []struct {
		backend        Backend
		codec, profile string
		width, height  int
		want           bool
	}{
		{VAAPI, "h264", "High", 3840, 1920, true},
		{VAAPI, "h264", "High", 7680, 3840, false},
		{NVIDIA, "hevc", "Main 10", 8192, 4096, true},
		{VideoToolbox, "hevc", "Main 10", 8192, 4096, true},
		{V4L2M2M, "hevc", "Main", 7680, 3840, false},
		{QSV, "av1", "Main", 1920, 1080, false},
		{AMF, "", "", 0, 0, true},
	} {
		if got := DecodesSource(test.backend, test.codec, test.profile, test.width, test.height); got != test.want {
			t.Errorf("DecodesSource(%s, %s %s %dx%d) = %t", test.backend, test.codec, test.profile, test.width,
				test.height, got)
		}
	}
}

// A whole-frame GPU downscale before a CPU crop keeps the eye exactly its
// size and inside the shrunk frame, whatever the rounding.
func TestEyeCropAfterWholeFrameDownscaleStaysInsideTheFrame(t *testing.T) {
	for _, crop := range []Rect{{X: 1024, Y: 1024, Width: 2048, Height: 2048}, {X: 5120, Y: 1024, Width: 2048, Height: 2048},
		{X: 0, Y: 0, Width: 4096, Height: 4096}, {X: 4097, Y: 3, Width: 4095, Height: 4093}} {
		graph := Plan(NVIDIA, "0", StereoEyeCrop, AnyBuild, Source{Codec: "hevc", Width: 8192, Height: 4096})
		chain := graph.EyeCrop(crop, 480, 480)
		frameW, frameH, w, h, x, y, err := parseWholeFrameCrop(chain)
		if err != nil {
			t.Fatalf("chain %q: %v", chain, err)
		}
		if w != 480 || h != 480 || x < 0 || y < 0 || x+w > frameW || y+h > frameH || frameW%2 != 0 || frameH%2 != 0 {
			t.Fatalf("crop %+v: chain %q leaves the frame", crop, chain)
		}
	}
	if chain := Plan(NVIDIA, "0", StereoEyeCrop, AnyBuild, Source{}).EyeCrop(Rect{Width: 10, Height: 10}, 4, 4); chain != "" {
		t.Fatalf("a whole-frame crop without the source size = %q", chain)
	}
}

var wholeFrameCrop = regexp.MustCompile(`^scale_cuda=w=(\d+):h=(\d+):format=nv12,hwdownload,format=nv12,crop=w=(\d+):h=(\d+):x=(\d+):y=(\d+)$`)

func parseWholeFrameCrop(chain string) (frameW, frameH, w, h, x, y int64, err error) {
	match := wholeFrameCrop.FindStringSubmatch(chain)
	if match == nil {
		return 0, 0, 0, 0, 0, 0, errors.New("not a whole-frame crop chain")
	}
	values := make([]int64, 6)
	for index := range values {
		values[index], _ = strconv.ParseInt(match[index+1], 10, 64)
	}
	return values[0], values[1], values[2], values[3], values[4], values[5], nil
}

// Scale_npp takes only 8-bit frames (yuv420p,
// yuva420p, nv12, yuv444p in FFmpeg 8.x vf_scale_npp.c), so a build with
// scale_npp but no scale_cuda scales a 10-bit source on the CPU, for every
// operation, and still uses scale_npp for an 8-bit one.
func TestNPPScalesOnlyEightBitSources(t *testing.T) {
	nppOnly := NewBuild([]string{"scale_npp", "hwdownload"}, []string{"h264_nvenc"}, nil)
	tenBit := Source{Codec: "hevc", PixelFormat: "yuv420p10le", Width: 3840, Height: 2160}
	eightBit := Source{Codec: "h264", PixelFormat: "yuv420p", Width: 3840, Height: 2160}
	for _, operation := range []Operation{PreviewSegments, SpriteTile, CoverFrame, StereoEyeCrop, SeekVideo, PlaybackTranscode} {
		graph := Plan(NVIDIA, "0", operation, nppOnly, tenBit)
		if graph.Decode != GPU || graph.Scale != CPU || graph.Scaler != "" || graph.Resident() {
			t.Errorf("%s on 10-bit with scale_npp only: decode=%s scale=%s scaler=%q; want GPU decode, CPU scale",
				operation, graph.Decode, graph.Scale, graph.Scaler)
		}
		if !strings.Contains(strings.Join(graph.Notes, " "), "8-bit") {
			t.Errorf("%s: notes %q do not say why", operation, graph.Notes)
		}
		if graph := Plan(NVIDIA, "0", operation, nppOnly, eightBit); graph.Scaler != "scale_npp" {
			t.Errorf("%s on 8-bit with scale_npp only: scaler=%q", operation, graph.Scaler)
		}
	}
	// scale_cuda takes 10-bit frames, so a full build keeps the GPU scale.
	full := NewBuild([]string{"scale_cuda", "scale_npp", "hwdownload"}, []string{"h264_nvenc"}, nil)
	if graph := Plan(NVIDIA, "0", SpriteTile, full, tenBit); graph.Scaler != "scale_cuda" {
		t.Fatalf("10-bit with scale_cuda: scaler=%q", graph.Scaler)
	}
}

// Each backend's encoder modes, in the order the playback probe
// tries them: the defaults first everywhere; QSV then low_power on and off;
// VAAPI then its low-power entrypoint; every other backend the defaults
// alone.
func TestEncodeModeOrderPerBackend(t *testing.T) {
	for _, test := range []struct {
		backend Backend
		want    string
	}{
		{QSV, "default|low_power_on=-low_power 1|low_power_off=-low_power 0"},
		{VAAPI, "default|low_power_on=-low_power 1"},
		{NVIDIA, "default"},
		{AMF, "default"},
		{VideoToolbox, "default"},
		{V4L2M2M, "default"},
		{Software, "default"},
	} {
		var parts []string
		for _, mode := range EncodeModes(test.backend) {
			part := mode.ID
			if len(mode.Args) > 0 {
				part += "=" + strings.Join(mode.Args, " ")
			}
			parts = append(parts, part)
		}
		if got := strings.Join(parts, "|"); got != test.want {
			t.Errorf("%s modes = %s; want %s", test.backend, got, test.want)
		}
		var ids []string
		for _, part := range parts {
			id, _, _ := strings.Cut(part, "=")
			ids = append(ids, id)
		}
		if signature := EncodeModeSignature(test.backend); signature != strings.Join(ids, ",") {
			t.Errorf("%s signature = %s", test.backend, signature)
		}
	}
	if args, ok := EncodeModeArgs(QSV, ""); !ok || len(args) != 0 {
		t.Fatalf("QSV defaults = %v %v", args, ok)
	}
	if _, ok := EncodeModeArgs(NVIDIA, "low_power_on"); ok {
		t.Fatal("NVIDIA has a low-power mode")
	}
	// The table is not shared with callers.
	EncodeModes(QSV)[1].Args[1] = "9"
	if args, _ := EncodeModeArgs(QSV, "low_power_on"); args[1] != "1" {
		t.Fatalf("a caller changed the mode table: %v", args)
	}
}

func TestPlaybackEncodeDecodesOnTheCPUAndEncodesOnEveryGPU(t *testing.T) {
	for _, backend := range []Backend{NVIDIA, VAAPI, QSV, VideoToolbox, AMF, V4L2M2M} {
		graph := Plan(backend, "/dev/dri/renderD128", PlaybackEncode, AnyBuild, Source{Codec: "hevc"})
		if graph.Decode != CPU || graph.Encode != GPU || graph.Resident() {
			t.Fatalf("%s: decode %s encode %s resident %t", backend, graph.Decode, graph.Encode, graph.Resident())
		}
		if len(graph.DecodeArgs()) != 0 {
			t.Fatalf("%s: CPU decode has hwaccel args %v", backend, graph.DecodeArgs())
		}
	}
	if graph := Plan(Software, "", PlaybackEncode, AnyBuild, Source{}); graph.Encode != CPU {
		t.Fatal("software PlaybackEncode encodes on a GPU")
	}
}

func TestPlaybackEncodeOpensAndUploadsToTheEncoderDevice(t *testing.T) {
	node := "/dev/dri/renderD128"
	vaapi := Plan(VAAPI, node, PlaybackEncode, AnyBuild, Source{Codec: "hevc"})
	if got := strings.Join(vaapi.InputArgs(), " "); got != "-init_hw_device vaapi=velvet:"+node+" -filter_hw_device velvet" {
		t.Fatalf("vaapi input args %q", got)
	}
	if got := strings.Join(vaapi.UploadFilters(), ","); got != "format=nv12,hwupload" {
		t.Fatalf("vaapi upload %q", got)
	}
	qsv := Plan(QSV, node, PlaybackEncode, AnyBuild, Source{Codec: "hevc"})
	if got := strings.Join(qsv.InputArgs(), " "); !strings.Contains(got, "qsv=velvet@velvetva") {
		t.Fatalf("qsv input args %q", got)
	}
	nvidia := Plan(NVIDIA, "0", PlaybackEncode, AnyBuild, Source{Codec: "hevc"})
	if len(nvidia.InputArgs()) != 0 || strings.Join(nvidia.UploadFilters(), ",") != "format=nv12" {
		t.Fatalf("nvidia: %v %v", nvidia.InputArgs(), nvidia.UploadFilters())
	}
	transcode := Plan(VAAPI, node, PlaybackTranscode, AnyBuild, Source{Codec: "hevc"})
	if len(transcode.EncodeDeviceArgs()) != 0 || len(transcode.UploadFilters()) != 0 {
		t.Fatal("GPU-decoded graph got CPU-decode upload args")
	}
	// Memory frames of a GPU decode go back to a named VAAPI device: hwupload
	// cannot find the one -hwaccel_device opens.
	if got := strings.Join(transcode.ReuploadDeviceArgs(), " "); got !=
		"-init_hw_device vaapi=velvetup:"+node+" -filter_hw_device velvetup" {
		t.Fatalf("vaapi reupload args %q", got)
	}
	for _, graph := range []Graph{vaapi, qsv, nvidia, Plan(QSV, node, PlaybackTranscode, AnyBuild, Source{Codec: "hevc"})} {
		if len(graph.ReuploadDeviceArgs()) != 0 {
			t.Fatalf("%s %s got reupload args", graph.Backend, graph.Operation)
		}
	}
}

func TestPHashGraphIsUnchangedByPlaybackEncode(t *testing.T) {
	for _, backend := range []Backend{NVIDIA, VAAPI, QSV, VideoToolbox, AMF, V4L2M2M} {
		graph := Plan(backend, "/dev/dri/renderD128", PHashFrame, AnyBuild, Source{Codec: "hevc"})
		if graph.Decode != CPU || graph.Encode != None || graph.Scale != CPU {
			t.Fatalf("%s pHash graph changed: %+v", backend, graph)
		}
	}
}

// Both playback graphs require the backend's HEVC encoder in the build.
func TestEveryBackendHasAnHEVCPlaybackEncoder(t *testing.T) {
	want := map[Backend]string{NVIDIA: "hevc_nvenc", VAAPI: "hevc_vaapi", QSV: "hevc_qsv",
		VideoToolbox: "hevc_videotoolbox", AMF: "hevc_amf", V4L2M2M: "hevc_v4l2m2m"}
	for _, backend := range PlaybackOrder {
		if got := PlaybackEncoder(backend, "hevc"); got != want[backend] {
			t.Errorf("%s HEVC encoder = %q, want %q", backend, got, want[backend])
		}
		if got := PlaybackEncoder(backend, "h264"); got != HardwareEncoder(backend) {
			t.Errorf("%s H.264 encoder = %q, want %q", backend, got, HardwareEncoder(backend))
		}
		for _, operation := range []Operation{PlaybackTranscode, PlaybackEncode} {
			graph := PlanOutput(backend, "0", operation, AnyBuild, Source{Codec: "hevc"}, "hevc")
			if graph.Encode != GPU || graph.Encoder != want[backend] {
				t.Errorf("%s %s: encode=%s encoder=%s", backend, operation, graph.Encode, graph.Encoder)
			}
			missing := PlanOutput(backend, "0", operation, NewBuild(nil, []string{HardwareEncoder(backend)}, nil),
				Source{Codec: "hevc"}, "hevc")
			if missing.Encode == GPU {
				t.Errorf("%s %s planned %s on a build without it", backend, operation, want[backend])
			}
		}
	}
	if PlaybackEncoder(Software, "hevc") != "" || PlaybackEncoder(NVIDIA, "av1") != "" {
		t.Fatal("software or an unknown codec has a hardware encoder")
	}
	for _, operation := range []Operation{PlaybackTranscode, PlaybackEncode} {
		software := PlanOutput(Software, "", operation, AnyBuild, Source{Codec: "hevc"}, "hevc")
		if software.Encoder != "libx264" || !strings.Contains(strings.Join(software.Notes, " "), "H.264 only") {
			t.Errorf("software %s: encoder %s, notes %v", operation, software.Encoder, software.Notes)
		}
	}
	if Plan(NVIDIA, "0", PlaybackTranscode, AnyBuild, Source{}).Encoder != "h264_nvenc" {
		t.Fatal("Plan is no longer H.264")
	}
}

func residentGraphFor(t *testing.T, backend Backend) Graph {
	t.Helper()
	graph := Plan(backend, "/dev/dri/renderD128", PlaybackTranscode, AnyBuild, Source{Codec: "hevc", PixelFormat: "yuv420p10le", Width: 3840, Height: 2160})
	if !graph.Resident() {
		t.Fatalf("%s: graph is not resident (decode %s scale %s)", backend, graph.Decode, graph.Scale)
	}
	return graph
}

func cpuToGPUGraphFor(t *testing.T, backend Backend) Graph {
	t.Helper()
	graph := Plan(backend, "/dev/dri/renderD128", PlaybackEncode, AnyBuild, Source{Codec: "hevc", PixelFormat: "yuv420p10le"})
	if !graph.cpuFramesToGPU() {
		t.Fatalf("%s: graph does not upload CPU frames", backend)
	}
	return graph
}

func TestHDRScaleKeepsTenBit(t *testing.T) {
	for backend, want := range map[Backend]string{
		NVIDIA: ":format=p010",
		VAAPI:  ":format=p010",
		QSV:    ":format=p010",
	} {
		graph := residentGraphFor(t, backend)
		if got := graph.HDRScale(1920, 1080); !strings.HasSuffix(got, want) {
			t.Errorf("%s: %q, want suffix %q", backend, got, want)
		}
		if got := graph.TranscodeScale(1920, 1080); !strings.HasSuffix(got, ":format=nv12") {
			t.Errorf("%s: 8-bit scale changed to %q", backend, got)
		}
	}
	if got := residentGraphFor(t, VideoToolbox).HDRScale(1920, 1080); strings.Contains(got, "format=") {
		t.Errorf("videotoolbox names a format: %q", got)
	}
	// scale_npp cannot output p010, so the caller scales on the CPU.
	npp := residentGraphFor(t, NVIDIA)
	npp.Scaler = "scale_npp"
	if got := npp.HDRScale(1920, 1080); got != "" {
		t.Errorf("scale_npp HDRScale = %q, want empty", got)
	}
}

func TestHDRUploadFiltersAreTenBit(t *testing.T) {
	for backend, want := range map[Backend][]string{
		VAAPI:  {"format=p010le", "hwupload"},
		QSV:    {"format=p010le", "hwupload=extra_hw_frames=64"},
		NVIDIA: {"format=p010le"},
	} {
		if got := cpuToGPUGraphFor(t, backend).HDRUploadFilters(); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", backend, got, want)
		}
	}
}
