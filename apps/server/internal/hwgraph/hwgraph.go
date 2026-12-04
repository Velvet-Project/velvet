// Package hwgraph is the one table of FFmpeg graphs per hardware backend and
// operation (NVIDIA, AMD, Intel, Apple and ARM; no
// hardware path is Intel- or VAAPI-only).
//
// For every operation that decodes media (preview segments, sprite tiles,
// cover frames, stereo eye crops, seek video, pHash frame grabs, playback
// transcode) Plan says, per backend, where each step runs:
//
//   - Decode on the GPU whenever the backend has a decoder.
//   - Scale on the GPU, with the frames kept on the device until they are
//     small ("resident"), when the backend has a GPU scaler and this FFmpeg
//     build has it. Otherwise the decoded frames are copied off and the scale
//     runs on the CPU, and the graph's Notes say why.
//   - Crop (stereo eyes, seek video eyes) on the GPU where the scaler honors
//     a crop, else on the CPU after the GPU downscale, on the small frame.
//   - Encode playback on the backend's hardware H.264 or HEVC encoder; small
//     generated assets (previews, sprites, covers, seek video) encode on the
//     CPU, the same recipe on every backend.
//
// Software is always the last fallback. A pHash frame grab never scales on
// the GPU: Stash's CPU scale is the reference and every GPU scaler resamples
// differently, so hardware may only speed up its decode, whose pixels are the
// same (fingerprints must equal Stash on every backend).
//
// The table is pure: callers keep their software filter strings, which are
// the reference, and take only the hardware half from here. Whether a graph
// really works on a machine is proven by a capability probe (see
// generatedassets), never assumed from this table.
package hwgraph

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Backend is a hardware video backend, as the capability planner names it.
type Backend string

const (
	Software     Backend = "software"
	NVIDIA       Backend = "nvidia"
	VAAPI        Backend = "vaapi"
	QSV          Backend = "qsv"
	VideoToolbox Backend = "videotoolbox"
	AMF          Backend = "amf"
	V4L2M2M      Backend = "v4l2m2m"
)

// String is the backend's name.
func (backend Backend) String() string { return string(backend) }

// Backends is every backend, software last.
var Backends = []Backend{NVIDIA, VAAPI, QSV, VideoToolbox, AMF, V4L2M2M, Software}

// PlaybackOrder ranks the hardware encoders playback prefers, strongest
// first: discrete NVIDIA and AMD encoders, then Intel QSV (a better encoder
// than VAAPI on the same Intel GPU), VAAPI, Apple and ARM. Playback takes the
// first healthy device in this order.
var PlaybackOrder = []Backend{NVIDIA, AMF, QSV, VAAPI, VideoToolbox, V4L2M2M}

// BackgroundOrder ranks the devices background decodes (generated assets and
// fingerprints) try first when no device is pinned. VAAPI comes before QSV
// because the two drive the same Intel render node and VAAPI's graphs are the
// long-proven ones; a stall on that node pauses both.
var BackgroundOrder = []Backend{NVIDIA, VAAPI, QSV, VideoToolbox, AMF, V4L2M2M}

// Rank is backend's position in order, or len(order) when it is absent.
func Rank(order []Backend, backend Backend) int {
	for index, candidate := range order {
		if candidate == backend {
			return index
		}
	}
	return len(order)
}

// Operation is one media operation with its own graph.
type Operation string

const (
	PreviewSegments   Operation = "preview_segments"
	SpriteTile        Operation = "sprite_tile"
	CoverFrame        Operation = "cover_frame"
	StereoEyeCrop     Operation = "stereo_eye_crop"
	SeekVideo         Operation = "seek_video"
	PHashFrame        Operation = "phash_frame"
	PlaybackTranscode Operation = "playback_transcode"
	// PlaybackEncode is playback with the decode on the CPU and the encode on
	// the GPU: a fallback for a decode this device should not run. It is
	// internal and never a client-visible code; the conversion keeps the
	// problem-report code scan from listing it.
	PlaybackEncode = Operation("playback_encode")
)

// Operations is every operation, in the order the table lists them.
var Operations = []Operation{PreviewSegments, SpriteTile, CoverFrame, StereoEyeCrop, SeekVideo, PHashFrame,
	PlaybackTranscode, PlaybackEncode}

// Step is where one step of a graph runs.
type Step string

const (
	GPU  Step = "gpu"
	CPU  Step = "cpu"
	None Step = "none"
)

// backendSpec is one backend's row of the table.
type backendSpec struct {
	// hwaccel is FFmpeg's -hwaccel name; v4l2m2m has none and decodes with a
	// named decoder (<codec>_v4l2m2m) instead.
	hwaccel string
	// outputFormat keeps decoded frames on the device (-hwaccel_output_format).
	outputFormat string
	// deviceFlag names the device on the command line; "" means the backend
	// has one implicit device (VideoToolbox).
	deviceFlag string
	// scalers are the GPU scale filters in preference order; none means the
	// scale always runs on the CPU, for noScaler's reason.
	scalers  []string
	noScaler string
	// fitOptions: the scalers take force_original_aspect_ratio, force_divisible_by and a pixel format, else an expression.
	fitOptions bool
	// formatOption: the scalers convert to a pixel format on the device.
	formatOption bool
	// cropFrames: the scaler reads only the region a preceding crop filter
	// marks on a GPU frame, so a crop costs nothing (VAAPI, VideoToolbox).
	cropFrames bool
	// cropScaler is a scaler that crops and scales in one step (vpp_qsv).
	cropScaler string
	// encoder is the backend's H.264 encoder for playback.
	encoder string
	// hevcEncoder is the backend's HEVC encoder for playback.
	hevcEncoder string
	// decodeLimits are the source layouts its decoder is trusted with.
	decodeLimits map[string]decodeLimit
}

// decodeLimit is the profiles and largest side one codec decodes in on a
// backend's GPU.
type decodeLimit struct {
	profiles []string
	maxSide  int
}

var (
	h264Profiles = []string{"Constrained Baseline", "Main", "High"}
	hevcProfiles = []string{"Main", "Main 10"}
	// commonLimits are the sizes every listed decoder handles: H.264 to
	// 4096x4096 (7K H.264 VR needs software), HEVC to 8192x8192.
	commonLimits = map[string]decodeLimit{"h264": {h264Profiles, 4096}, "hevc": {hevcProfiles, 8192}}
	// armLimits are a typical ARM SoC's: 4K in either codec.
	armLimits = map[string]decodeLimit{"h264": {h264Profiles, 4096}, "hevc": {hevcProfiles, 4096}}
)

var table = map[Backend]backendSpec{
	NVIDIA: {hwaccel: "cuda", outputFormat: "cuda", deviceFlag: "-hwaccel_device",
		scalers: []string{"scale_cuda", "scale_npp"}, fitOptions: true, formatOption: true,
		encoder: "h264_nvenc", hevcEncoder: "hevc_nvenc", decodeLimits: commonLimits},
	VAAPI: {hwaccel: "vaapi", outputFormat: "vaapi", deviceFlag: "-hwaccel_device",
		scalers: []string{"scale_vaapi"}, fitOptions: true, formatOption: true, cropFrames: true,
		encoder: "h264_vaapi", hevcEncoder: "hevc_vaapi", decodeLimits: commonLimits},
	QSV: {hwaccel: "qsv", outputFormat: "qsv", deviceFlag: "-qsv_device",
		scalers: []string{"vpp_qsv", "scale_qsv"}, formatOption: true, cropScaler: "vpp_qsv",
		encoder: "h264_qsv", hevcEncoder: "hevc_qsv", decodeLimits: commonLimits},
	VideoToolbox: {hwaccel: "videotoolbox", outputFormat: "videotoolbox_vld",
		scalers: []string{"scale_vt"}, cropFrames: true, encoder: "h264_videotoolbox", hevcEncoder: "hevc_videotoolbox", decodeLimits: commonLimits},
	AMF: {hwaccel: "d3d11va", deviceFlag: "-hwaccel_device",
		noScaler: "no D3D11 scaler in the table: d3d11va frames are copied off after decode and scaled on the CPU",
		encoder:  "h264_amf", hevcEncoder: "hevc_amf", decodeLimits: commonLimits},
	V4L2M2M: {noScaler: "v4l2m2m decoders return frames in memory: scale on the CPU",
		encoder: "h264_v4l2m2m", hevcEncoder: "hevc_v4l2m2m", decodeLimits: armLimits},
}

// Build is what one FFmpeg build offers. The zero value (AnyBuild) is an
// unknown build: every filter, encoder and decoder in the table is assumed
// present, and the capability probe is what proves the graph.
type Build struct {
	known                       bool
	filters, encoders, decoders map[string]bool
}

// AnyBuild is an unknown build.
var AnyBuild = Build{}

// ParseBuild reads the outputs of ffmpeg -filters, -encoders and -decoders.
func ParseBuild(filters, encoders, decoders string) Build {
	return Build{known: true, filters: names(filters), encoders: names(encoders), decoders: names(decoders)}
}

// NewBuild is a build that offers exactly the named filters, encoders and
// decoders, for tests.
func NewBuild(filters, encoders, decoders []string) Build {
	set := func(values []string) map[string]bool {
		result := make(map[string]bool, len(values))
		for _, value := range values {
			result[value] = true
		}
		return result
	}
	return Build{known: true, filters: set(filters), encoders: set(encoders), decoders: set(decoders)}
}

// names are the second column of an FFmpeg listing: " .. scale_vt  V->V ...".
func names(listing string) map[string]bool {
	result := make(map[string]bool)
	for line := range strings.Lines(listing) {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			result[strings.ToLower(fields[1])] = true
		}
	}
	return result
}

// Known reports whether the build was read from FFmpeg.
func (build Build) Known() bool { return build.known }

// HasFilter, HasEncoder and HasDecoder report what the build offers; an
// unknown build offers everything.
func (build Build) HasFilter(name string) bool  { return !build.known || build.filters[name] }
func (build Build) HasEncoder(name string) bool { return !build.known || build.encoders[name] }
func (build Build) HasDecoder(name string) bool { return !build.known || build.decoders[name] }

// Source is what a graph needs to know of its input: the codec (ARM's named
// decoder), the pixel format (the layout a 10-bit surface is copied off
// in), and the frame size (a whole-frame GPU downscale before a CPU crop).
// Zero fields are unknown.
type Source struct {
	Codec, PixelFormat string
	Width, Height      int64
}

// TenBit reports whether the source decodes to a 10-bit surface.
func (source Source) TenBit() bool {
	return strings.Contains(source.PixelFormat, "10") || source.PixelFormat == "p010le"
}

// Graph is one operation's graph on one backend and device: where each step
// runs, and the filters and encoder it uses.
type Graph struct {
	Backend   Backend
	Device    string
	Operation Operation
	Decode    Step
	Scale     Step
	Crop      Step
	Encode    Step
	// Scaler is the GPU scale filter when Scale is GPU.
	Scaler string
	// Encoder is the encoder the graph's output uses.
	Encoder string
	// Notes say why a step that could use the GPU runs on the CPU.
	Notes []string

	spec    backendSpec
	source  Source
	decoder string
}

// Plan selects the operation graph with H.264 playback output for the given device, build, and source.
func Plan(backend Backend, device string, operation Operation, build Build, source Source) Graph {
	return PlanOutput(backend, device, operation, build, source, "h264")
}

// PlanOutput selects the operation graph for the requested playback output codec.
func PlanOutput(backend Backend, device string, operation Operation, build Build, source Source, codec string) Graph {
	graph := Graph{Backend: backend, Device: device, Operation: operation, Decode: CPU, Scale: CPU,
		Crop: None, Encode: CPU, source: source}
	if operation == StereoEyeCrop || operation == SeekVideo {
		graph.Crop = CPU
	}
	graph.Encoder = cpuEncoder(operation)
	spec, hardware := table[backend]
	if !hardware {
		graph.Backend = Software
		if codec == "hevc" && (operation == PlaybackTranscode || operation == PlaybackEncode) {
			graph.Notes = []string{"encode: software playback converts to H.264 only"}
		}
		return graph
	}
	graph.spec = spec
	note := func(format string, arguments ...any) {
		graph.Notes = append(graph.Notes, fmt.Sprintf(format, arguments...))
	}
	if operation == PHashFrame {
		// A fingerprint always decodes on the
		// CPU. A matching hash would not prove the sampled pixels identical.
		graph.Encode = None
		note("decode: fingerprints always decode on the CPU, on every backend: a matching hash would not " +
			"prove that the pixels a GPU sampled were the software decoder's")
		return graph
	}

	// Decode.
	switch {
	case operation == PlaybackEncode:
		note("decode: on the CPU by design; the GPU only encodes")
	case spec.hwaccel != "":
		graph.Decode = GPU
	case source.Codec != "" && build.HasDecoder(source.Codec+"_v4l2m2m"):
		graph.Decode, graph.decoder = GPU, source.Codec+"_v4l2m2m"
	case source.Codec == "":
		note("decode: the source codec is unknown, so no %s decoder can be named; decode on the CPU", backend)
	default:
		note("decode: %s_v4l2m2m is missing from this FFmpeg build; decode on the CPU", source.Codec)
	}

	// Encode.
	if operation == PlaybackTranscode || operation == PlaybackEncode {
		encoder := PlaybackEncoder(backend, codec)
		switch {
		case encoder != "" && build.HasEncoder(encoder):
			graph.Encode, graph.Encoder = GPU, encoder
		case codec == "hevc":
			note("encode: %s is missing from this FFmpeg build; this device converts to H.264 only", encoder)
		default:
			note("encode: %s is missing from this FFmpeg build; encode with libx264", encoder)
		}
	} else if operation == PHashFrame {
		graph.Encode = None
	}

	// Scale (and crop).
	switch {
	case graph.Decode != GPU:
	case operation == PHashFrame:
		note("scale: Stash's CPU scale is the fingerprint reference and every GPU scaler resamples differently; " +
			"the GPU only decodes, and the frame is copied off in its own layout")
	case len(spec.scalers) == 0:
		note("scale: %s", spec.noScaler)
	default:
		skipped := ""
		for _, scaler := range spec.scalers {
			if !build.HasFilter(scaler) || (operation != PlaybackTranscode && !build.HasFilter("hwdownload")) {
				continue
			}
			if eightBitScalers[scaler] && source.TenBit() {
				skipped = scaler
				continue
			}
			graph.Scale, graph.Scaler = GPU, scaler
			break
		}
		if graph.Scale != GPU && skipped != "" {
			note("scale: %s takes only 8-bit frames and this source is 10-bit; decoded frames are copied off and scaled on the CPU",
				skipped)
		} else if graph.Scale != GPU {
			note("scale: %s missing from this FFmpeg build; decoded frames are copied off and scaled on the CPU",
				strings.Join(spec.scalers, " and ")+pluralIs(len(spec.scalers)))
		}
	}
	if graph.Scale == GPU && operation == StereoEyeCrop {
		if spec.cropFrames || (spec.cropScaler != "" && graph.Scaler == spec.cropScaler) {
			graph.Crop = GPU
		} else {
			note("crop: %s cannot crop; the whole frame is shrunk on the GPU and the eye is cropped on the CPU from the small frame",
				graph.Scaler)
		}
	}
	if graph.Scale == GPU && operation == SeekVideo {
		note("crop: the whole frame is shrunk on the GPU into a box twice the eye's size, and the eye is cropped on the CPU from the small frame")
	}
	if operation != PlaybackTranscode && operation != PlaybackEncode && operation != PHashFrame {
		note("encode: small output encodes on the CPU with %s, the same recipe on every backend", graph.Encoder)
	}
	return graph
}

// EncodeVerified reports whether a hardware encode on backend's device is
// one this project has proven. An AMF encode on a D3D11 adapter other than
// the default (amf:1 and up, offered only when VELVET_HARDWARE_DEVICES lists
// it) is not: FFmpeg should hand h264_amf the decode's adapter, but that was
// never run on a second AMD adapter, so such encodes use software.
// Decodes on that adapter are unaffected.
func EncodeVerified(backend Backend, selector string) bool {
	return backend != AMF || selector == "" || selector == "0"
}

// reportCodecs are the codecs a report without a source plans a backend
// that names its decoder by codec (ARM v4l2m2m) with, in preference order.
var reportCodecs = []string{"h264", "hevc", "vp9", "av1", "mpeg2video", "vp8"}

// ReportSource is the source a device report, which has no source, plans
// backend's graphs with, and a note on it. A backend that names its
// decoder by codec (v4l2m2m) is planned with the first codec this build
// decodes on it, noting that the real decoder is chosen per source and
// which ones exist; without any, a note says so and the decode is the CPU's.
// Every other backend gets the empty source and no note.
func ReportSource(backend Backend, build Build) (Source, string) {
	spec, hardware := table[backend]
	if !hardware || spec.hwaccel != "" {
		return Source{}, ""
	}
	var decoders []string
	for _, codec := range reportCodecs {
		if build.HasDecoder(codec + "_v4l2m2m") {
			decoders = append(decoders, codec+"_v4l2m2m")
		}
	}
	if len(decoders) == 0 {
		return Source{}, "decode: this FFmpeg build has no *_v4l2m2m decoder, so every source decodes on the CPU"
	}
	return Source{Codec: strings.TrimSuffix(decoders[0], "_v4l2m2m")},
		"decode: the decoder is chosen per source (" + decoders[0] + " shown); this build decodes with " +
			strings.Join(decoders, ", ") + ", and any other codec decodes on the CPU"
}

// eightBitScalers are the GPU scalers that refuse 10-bit frames: FFmpeg's
// vf_scale_npp accepts only yuv420p, yuva420p, nv12 and yuv444p (8.x), so a
// 10-bit source scales on the CPU instead of failing.
var eightBitScalers = map[string]bool{"scale_npp": true}

func pluralIs(count int) string {
	if count == 1 {
		return " is"
	}
	return " are"
}

func cpuEncoder(operation Operation) string {
	switch operation {
	case SpriteTile, CoverFrame:
		return "mjpeg"
	case PHashFrame:
		return "bmp"
	}
	return "libx264"
}

// Resident reports whether decoded frames stay on the device until the GPU
// scaler has shrunk them.
func (graph Graph) Resident() bool { return graph.Decode == GPU && graph.Scale == GPU }

// HWAccel is the backend's FFmpeg -hwaccel name, "" for software and ARM.
func (graph Graph) HWAccel() string { return graph.spec.hwaccel }

// HardwareDecodeThreads is the decoder thread count of every hardware decode,
// on every backend. A GPU decodes the
// frames; FFmpeg's frame threads only keep more pictures in flight on the
// device at once, and concurrent beyond-UHD HEVC decodes on an Intel GPU hang
// it. A software decode keeps its own thread count.
const HardwareDecodeThreads = 1

// DecodeArgs are the input options that decode on the GPU, with
// HardwareDecodeThreads decoder threads and FFmpeg's default copy of each
// frame to memory in its own layout; nothing for a CPU decode. They are the
// one place a hardware decode's thread count is set.
func (graph Graph) DecodeArgs() []string {
	if graph.Decode != GPU {
		return nil
	}
	arguments := []string{"-threads", strconv.Itoa(HardwareDecodeThreads)}
	if graph.decoder != "" {
		return append(arguments, "-c:v", graph.decoder)
	}
	arguments = append(arguments, "-hwaccel", graph.spec.hwaccel)
	if graph.spec.deviceFlag != "" && strings.TrimSpace(graph.Device) != "" {
		arguments = append(arguments, graph.spec.deviceFlag, graph.Device)
	}
	return arguments
}

// InputArgs are the input options of the graph: DecodeArgs, on a resident
// graph the output format that keeps the frames on the device, and on a
// CPU-decoded GPU encode the encoder's device.
func (graph Graph) InputArgs() []string {
	arguments := append(graph.DecodeArgs(), graph.KeepOnDevice()...)
	return append(arguments, graph.EncodeDeviceArgs()...)
}

// cpuFramesToGPU reports a graph whose CPU frames go to a GPU encoder.
func (graph Graph) cpuFramesToGPU() bool { return graph.Decode != GPU && graph.Encode == GPU }

// EncodeDeviceArgs open the encoder's device when nothing decoded on it:
// VAAPI and QSV upload frames to it. Other encoders take memory frames.
func (graph Graph) EncodeDeviceArgs() []string {
	if !graph.cpuFramesToGPU() {
		return nil
	}
	switch graph.Backend {
	case VAAPI:
		return []string{"-init_hw_device", "vaapi=velvet:" + graph.Device, "-filter_hw_device", "velvet"}
	case QSV:
		return []string{"-init_hw_device", "vaapi=velvetva:" + graph.Device,
			"-init_hw_device", "qsv=velvet@velvetva", "-filter_hw_device", "velvet"}
	}
	return nil
}

// ReuploadDeviceArgs name the device a GPU-decoded VAAPI graph uploads its
// memory frames to for the encoder: hwupload cannot use the decoder's
// device that -hwaccel_device opens. Nothing on other graphs.
func (graph Graph) ReuploadDeviceArgs() []string {
	if graph.Backend != VAAPI || graph.Decode != GPU || graph.Encode != GPU || strings.TrimSpace(graph.Device) == "" {
		return nil
	}
	return []string{"-init_hw_device", "vaapi=velvetup:" + graph.Device, "-filter_hw_device", "velvetup"}
}

// UploadFilters hand CPU frames to the GPU encoder.
func (graph Graph) UploadFilters() []string {
	if !graph.cpuFramesToGPU() {
		return nil
	}
	switch graph.Backend {
	case VAAPI:
		return []string{"format=nv12", "hwupload"}
	case QSV:
		return []string{"format=nv12", "hwupload=extra_hw_frames=64"}
	case NVIDIA, AMF, VideoToolbox:
		return []string{"format=nv12"}
	}
	return nil // v4l2m2m negotiates its own input format
}

// HDRUploadFilters hand 10-bit CPU frames to a Main10 GPU encoder.
func (graph Graph) HDRUploadFilters() []string {
	if !graph.cpuFramesToGPU() {
		return nil
	}
	switch graph.Backend {
	case VAAPI:
		return []string{"format=p010le", "hwupload"}
	case QSV:
		return []string{"format=p010le", "hwupload=extra_hw_frames=64"}
	case NVIDIA, AMF, VideoToolbox:
		return []string{"format=p010le"}
	}
	return nil
}

// KeepOnDevice is the input option that keeps a resident graph's decoded
// frames on the device; nothing on any other graph.
func (graph Graph) KeepOnDevice() []string {
	if !graph.Resident() {
		return nil
	}
	return []string{"-hwaccel_output_format", graph.spec.outputFormat}
}

// WithCPUScale is the graph with its scale (and crop) on the CPU, for a
// caller whose other filters need frames in memory (an HDR tone map, a
// derived 2D eye conversion); the decode stays on the GPU and the frames are
// copied off in their own layout.
func (graph Graph) WithCPUScale(reason string) Graph {
	if graph.Scale != GPU {
		return graph
	}
	graph.Scale, graph.Scaler = CPU, ""
	if graph.Crop == GPU {
		graph.Crop = CPU
	}
	graph.Notes = append(append([]string(nil), graph.Notes...), "scale: "+reason+"; frames are copied off and scaled on the CPU")
	return graph
}

// Download copies a scaled GPU frame to memory as nv12 (p010le from a
// VideoToolbox 10-bit surface, which scale_vt cannot convert).
func (graph Graph) Download() string {
	if !graph.spec.formatOption && graph.source.TenBit() {
		return "hwdownload,format=p010le"
	}
	return "hwdownload,format=nv12"
}

// Shrink is the chain that takes a resident graph's decoded frames to fit
// within width x height, keeping the aspect, with even sides, and copies
// them to memory; "" on a graph that scales on the CPU.
func (graph Graph) Shrink(width, height int64) string {
	if !graph.Resident() {
		return ""
	}
	return graph.fit(strconv.FormatInt(width, 10), strconv.FormatInt(height, 10), true) + "," + graph.Download()
}

// TranscodeScale is the resident scale of a hardware encode: within
// width x height, never larger than the source, keeping the aspect, even,
// left on the device for the encoder; "" on a graph that scales on the CPU.
func (graph Graph) TranscodeScale(width, height int64) string {
	if !graph.Resident() {
		return ""
	}
	return graph.fit(fmt.Sprintf("min(iw,%d)", width), fmt.Sprintf("min(ih,%d)", height), true)
}

// HDRScale is TranscodeScale keeping 10-bit frames for a Main10 encode; "" where the scaler cannot (scale_npp).
func (graph Graph) HDRScale(width, height int64) string {
	if !graph.Resident() || eightBitScalers[graph.Scaler] {
		return ""
	}
	return graph.fitFormat(fmt.Sprintf("min(iw,%d)", width), fmt.Sprintf("min(ih,%d)", height), true, "p010")
}

// fit is the scaler shrinking into the box boxW x boxH (FFmpeg expressions), writing nv12 where it takes a format.
func (graph Graph) fit(boxW, boxH string, quote bool) string {
	return graph.fitFormat(boxW, boxH, quote, "nv12")
}

// fitFormat is fit writing pixelFormat where the scaler takes one.
func (graph Graph) fitFormat(boxW, boxH string, quote bool, pixelFormat string) string {
	scaler := graph.Scaler
	format := ""
	if graph.spec.formatOption {
		format = ":format=" + pixelFormat
	}
	q := func(value string) string {
		if quote && strings.ContainsAny(value, "(),") {
			return "'" + value + "'"
		}
		return value
	}
	if graph.spec.fitOptions {
		return fmt.Sprintf("%s=w=%s:h=%s:force_original_aspect_ratio=decrease:force_divisible_by=2%s", scaler,
			q(boxW), q(boxH), format)
	}
	// The fit as an expression: within the box, keeping the aspect, even.
	width := fmt.Sprintf("trunc(min(%s,%s*iw/ih)/2)*2", boxW, boxH)
	height := fmt.Sprintf("trunc(min(%s,%s*ih/iw)/2)*2", boxH, boxW)
	return fmt.Sprintf("%s=w=%s:h=%s%s", scaler, q(width), q(height), format)
}

// exact is the scaler to exactly width x height.
func (graph Graph) exact(width, height int64) string {
	format := ""
	if graph.spec.formatOption {
		format = ":format=nv12"
	}
	return fmt.Sprintf("%s=w=%d:h=%d%s", graph.Scaler, width, height, format)
}

// Rect is a pixel rectangle of the source frame.
type Rect struct{ X, Y, Width, Height int64 }

// EyeCrop is the chain that takes one decoded frame of a resident graph to
// the region crop scaled to exactly width x height, in memory; "" on a graph
// that scales on the CPU (crop then scale there). The crop runs on the GPU
// where the scaler honors it (VAAPI, VideoToolbox) or crops itself
// (vpp_qsv). Elsewhere the whole frame is shrunk on the GPU so that the
// region becomes width x height, copied off, and the region is cropped on
// the CPU from the small frame: that needs the source's size.
func (graph Graph) EyeCrop(crop Rect, width, height int64) string {
	if !graph.Resident() || crop.Width < 1 || crop.Height < 1 {
		return ""
	}
	switch {
	case graph.spec.cropFrames:
		return fmt.Sprintf("crop=w=%d:h=%d:x=%d:y=%d,%s,%s", crop.Width, crop.Height, crop.X, crop.Y,
			graph.exact(width, height), graph.Download())
	case graph.spec.cropScaler != "" && graph.Scaler == graph.spec.cropScaler:
		return fmt.Sprintf("%s=cx=%d:cy=%d:cw=%d:ch=%d:w=%d:h=%d:format=nv12,%s", graph.Scaler, crop.X, crop.Y,
			crop.Width, crop.Height, width, height, graph.Download())
	}
	if graph.source.Width < crop.X+crop.Width || graph.source.Height < crop.Y+crop.Height {
		return ""
	}
	scaleX := float64(width) / float64(crop.Width)
	scaleY := float64(height) / float64(crop.Height)
	frameWidth := ceilEven(float64(graph.source.Width) * scaleX)
	frameHeight := ceilEven(float64(graph.source.Height) * scaleY)
	x := clamp(int64(math.Round(float64(crop.X)*scaleX)), 0, frameWidth-width)
	y := clamp(int64(math.Round(float64(crop.Y)*scaleY)), 0, frameHeight-height)
	return fmt.Sprintf("%s,%s,crop=w=%d:h=%d:x=%d:y=%d", graph.exact(frameWidth, frameHeight), graph.Download(),
		width, height, x, y)
}

func ceilEven(value float64) int64 {
	rounded := int64(math.Ceil(value - 1e-9))
	return rounded + rounded&1
}

func clamp(value, low, high int64) int64 {
	return max(low, min(value, high))
}

// HardwareEncoder is backend's H.264 playback encoder, "" for software.
func HardwareEncoder(backend Backend) string { return PlaybackEncoder(backend, "h264") }

// PlaybackEncoder is backend's hardware playback encoder for codec, "" when it has none.
func PlaybackEncoder(backend Backend, codec string) string {
	switch codec {
	case "", "h264":
		return table[backend].encoder
	case "hevc":
		return table[backend].hevcEncoder
	}
	return ""
}

// EncodeMode is one way of opening a backend's hardware H.264 encoder. Some
// drivers refuse an encoder's defaults and accept it in another mode: on an
// Intel Raptor Lake iGPU h264_qsv is refused at open with FFmpeg's defaults
// and opens with -low_power 1. So no mode is assumed: the capability probe
// tries a backend's modes in order, stops at the first that passes, and
// every encode on that device uses the mode it proved (every mode is
// allowed).
type EncodeMode struct {
	// ID names the mode in probe results, logs and the administrator's page.
	ID string
	// Args are the encoder options the mode adds after the encoder's own.
	Args []string
}

// DefaultEncodeMode is the encoder's own defaults: no options added. Every
// backend tries it first, so a device that opens with the defaults encodes
// exactly as it did before modes were probed.
const DefaultEncodeMode = "default"

// encodeModes are the modes tried after the defaults, per backend. A
// backend is listed only when FFmpeg (8.x) has an option that commonly
// decides whether its encoder opens at all on a working device:
//
//   - QSV (h264_qsv): low_power is a tri-state, -1 by default (the runtime
//     chooses). Some runtimes choose a path the GPU lacks, so both explicit
//     values are tried: the low-power fixed-function encoder (VDEnc), then
//     the full encoder.
//   - VAAPI (h264_vaapi): low_power (default 0) selects the driver's
//     low-power entrypoint (VAEntrypointEncSliceLP). Some Intel GPUs offer
//     only that entrypoint; a driver without it refuses the open and the
//     probe moves on.
//
// NVENC, AMF, VideoToolbox and v4l2m2m have none: their refusals at open
// (no session left, no such device) are not fixed by an option, and
// VideoToolbox's allow_sw would encode on the CPU while reporting a GPU.
var encodeModes = map[Backend][]EncodeMode{
	QSV: {
		{ID: "low_power_on", Args: []string{"-low_power", "1"}},
		{ID: "low_power_off", Args: []string{"-low_power", "0"}},
	},
	VAAPI: {
		{ID: "low_power_on", Args: []string{"-low_power", "1"}},
	},
}

// EncodeModes are the modes backend's hardware encoder is probed in, in
// order: the defaults first, then the backend's others. Software and every
// backend without other modes have the defaults alone.
func EncodeModes(backend Backend) []EncodeMode {
	modes := []EncodeMode{{ID: DefaultEncodeMode}}
	for _, mode := range encodeModes[backend] {
		modes = append(modes, EncodeMode{ID: mode.ID, Args: append([]string(nil), mode.Args...)})
	}
	return modes
}

// EncodeModeArgs are the encoder options of backend's mode id; "" is the
// defaults. ok is false for a mode backend does not have.
func EncodeModeArgs(backend Backend, id string) (args []string, ok bool) {
	if id == "" {
		id = DefaultEncodeMode
	}
	for _, mode := range EncodeModes(backend) {
		if mode.ID == id {
			return mode.Args, true
		}
	}
	return nil, false
}

// EncodeModeSignature names backend's mode list ("default,low_power_on"),
// so a result proven against one list is never read against another.
func EncodeModeSignature(backend Backend) string {
	modes := EncodeModes(backend)
	ids := make([]string, len(modes))
	for index, mode := range modes {
		ids[index] = mode.ID
	}
	return strings.Join(ids, ",")
}

// ForHWAccel is the backend an FFmpeg -hwaccel name (or ARM's v4l2m2m)
// belongs to; software for "".
func ForHWAccel(hwaccel string) Backend {
	switch strings.ToLower(strings.TrimSpace(hwaccel)) {
	case "":
		return Software
	case "cuda", "nvidia", "nvenc":
		return NVIDIA
	case "d3d11va", "amf":
		return AMF
	case "vaapi":
		return VAAPI
	case "qsv":
		return QSV
	case "videotoolbox":
		return VideoToolbox
	case "v4l2m2m":
		return V4L2M2M
	}
	return Backend(hwaccel)
}

// HWAccel is backend's FFmpeg -hwaccel name; ARM's v4l2m2m has none and is
// named for itself, so a generator can carry it.
func HWAccel(backend Backend) string {
	if backend == V4L2M2M {
		return "v4l2m2m"
	}
	return table[backend].hwaccel
}

// DecodesSource reports whether backend's GPU decoder is trusted with a
// source: a resident graph cannot take the frames FFmpeg decodes in software
// when a hardware decoder refuses a stream, so such a source goes to the
// software executor instead. MPEG-4 Part 2, VC-1, AV1 and other profiles are
// not listed. An unreadable layout (empty codec) keeps the hardware attempt.
func DecodesSource(backend Backend, codec, profile string, width, height int) bool {
	if codec == "" {
		return true
	}
	limit, ok := table[backend].decodeLimits[codec]
	if !ok {
		return false
	}
	if width > limit.maxSide || height > limit.maxSide {
		return false
	}
	for _, candidate := range limit.profiles {
		if candidate == profile {
			return true
		}
	}
	return false
}

// Table is every backend's graph for every operation on an unnamed device,
// for the administrator's capability page and the documentation.
func Table(build Build, source Source) []Graph {
	var graphs []Graph
	for _, backend := range Backends {
		for _, operation := range Operations {
			graphs = append(graphs, Plan(backend, "", operation, build, source))
		}
	}
	return graphs
}
