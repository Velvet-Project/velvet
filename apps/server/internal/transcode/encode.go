package transcode

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
)

// VideoEncoder is the one encode choice for a Rendition plan. Live playback,
// a packaged Generated Asset and the capability probe all ask it which
// encoder to run and with which options. Every vendor's H.264 encoder is one
// (hwgraph's table). mode is the encoder mode the device's capability
// probe proved (hwgraph.EncodeModes); "" is the encoder's defaults, which is
// what a device not yet probed uses. Its options follow the encoder's own,
// so this is the only place a mode reaches a command line.
func VideoEncoder(backend, device string, live bool, mode string) (string, []string, error) {
	encoder, extra, err := videoEncoder(backend, device, live)
	if err != nil {
		return "", nil, err
	}
	name := hwgraph.ForHWAccel(normalize(backend))
	if encoder == "libx264" {
		name = hwgraph.Software
	}
	modeArgs, ok := hwgraph.EncodeModeArgs(name, mode)
	if !ok {
		return "", nil, fmt.Errorf("%s has no encoder mode %q", encoder, mode)
	}
	return encoder, append(extra, modeArgs...), nil
}

// VideoEncoderFor selects the output codec's encoder and uses the backend's device options and proven mode.
func VideoEncoderFor(codec, backend, device string, live bool, mode string) (string, []string, error) {
	if normalize(codec) != CodecHEVC {
		return VideoEncoder(backend, device, live, mode)
	}
	name := hwgraph.ForHWAccel(normalize(backend))
	encoder := hwgraph.PlaybackEncoder(name, CodecHEVC)
	if encoder == "" {
		return "", nil, fmt.Errorf("%s has no HEVC encoder; software converts to H.264", name)
	}
	_, extra, err := videoEncoder(backend, device, live)
	if err != nil {
		return "", nil, err
	}
	modeArgs, ok := hwgraph.EncodeModeArgs(name, mode)
	if !ok {
		return "", nil, fmt.Errorf("%s has no encoder mode %q", encoder, mode)
	}
	return encoder, append(extra, modeArgs...), nil
}

// HEVCMemoryFormat converts memory frames to 8-bit 4:2:0 for Main when the upload does not already convert.
func HEVCMemoryFormat(backend string) []string {
	switch normalize(backend) {
	case "vaapi":
		return nil
	case "v4l2m2m":
		return []string{"format=yuv420p"}
	}
	return []string{"format=nv12"}
}

// HEVCPlaybackMemoryFilters prepares Main-profile frames for a playback encoder fed from system memory.
func HEVCPlaybackMemoryFilters(graph hwgraph.Graph) []string {
	if upload := graph.UploadFilters(); len(upload) != 0 {
		return upload
	}
	backend := string(graph.Backend)
	return append(HEVCMemoryFormat(backend), HardwareFilterSuffix(backend)...)
}

// VideoCodecMatches reports whether a probed codec name is the planned output codec.
func VideoCodecMatches(observed, planned string) bool {
	observed, planned = normalize(observed), normalize(planned)
	return observed == planned || planned == CodecH264 && observed == "avc1" ||
		planned == CodecHEVC && (observed == "h265" || observed == "hvc1" || observed == "hev1")
}

// RateControlArgs are the video rate control options of an encode with a
// bitrate target: a live package caps its rate at the target with a two
// second buffer (it is streamed as it is written); a packaged rendition only
// aims at it. Nothing without a target: the encoder's own default. The
// capability probe runs the live form, so a mode is proven with the rate
// control playback really uses.
func RateControlArgs(bitrate int64, live bool) []string {
	if bitrate <= 0 {
		return nil
	}
	target := strconv.FormatInt(bitrate, 10)
	if !live {
		return []string{"-b:v", target}
	}
	return LiveRateControlArgs(bitrate, bitrate*2)
}

// LiveRateControlArgs specifies the target in bits/s and VBV capacity in bits.
func LiveRateControlArgs(bitrate, bufferBits int64) []string {
	target := strconv.FormatInt(bitrate, 10)
	return []string{"-b:v", target, "-maxrate", target, "-bufsize", strconv.FormatInt(bufferBits, 10)}
}

func videoEncoder(backend, device string, live bool) (string, []string, error) {
	switch normalize(backend) {
	case "", "software", "libx264":
		extra := []string{"-preset", "veryfast"}
		if live {
			extra = append(extra, "-tune", "zerolatency")
		}
		return "libx264", extra, nil
	case "nvidia", "cuda", "nvenc":
		if strings.TrimSpace(device) == "" {
			return "", nil, errors.New("nvidia playback executor has no selected device")
		}
		return "h264_nvenc", []string{"-gpu", device}, nil
	case "qsv":
		if strings.TrimSpace(device) == "" {
			return "", nil, errors.New("qsv playback executor has no selected device")
		}
		return "h264_qsv", nil, nil
	case "vaapi":
		if strings.TrimSpace(device) == "" {
			return "", nil, errors.New("vaapi playback executor has no selected device")
		}
		return "h264_vaapi", nil, nil
	case "videotoolbox":
		return "h264_videotoolbox", nil, nil
	case "amf", "d3d11va":
		if strings.TrimSpace(device) == "" {
			return "", nil, errors.New("amf playback executor has no selected device")
		}
		// AMF encodes on the D3D11 device FFmpeg hands it: the decode's, which
		// -hwaccel d3d11va -hwaccel_device <adapter> registers (FFmpeg gives an
		// encoder the one device of a type it declares). So the encode takes
		// no device option of its own, and nothing may create a second D3D11
		// device (TestAMFEncodesOnItsDecodeAdapter). "transcoding" is its
		// balanced usage for file and streaming output.
		return "h264_amf", []string{"-usage", "transcoding"}, nil
	case "v4l2m2m":
		return "h264_v4l2m2m", nil, nil
	default:
		return "", nil, errors.New("unsupported playback executor")
	}
}

// HardwareDecodeArgs are the ffmpeg input flags for a sensed encoder's
// decode, from the backend graph table (hwgraph), with FFmpeg's default copy
// of each frame to memory. An empty backend is software and adds nothing.
// ARM's v4l2m2m decoder is named by codec: see HardwareDecodeArgsFor.
func HardwareDecodeArgs(backend, device string) ([]string, error) {
	return HardwareDecodeArgsFor(backend, device, "")
}

// HardwareDecodeArgsFor is HardwareDecodeArgs for a source of codec, which
// ARM's v4l2m2m needs to name its decoder; without one it decodes in
// software and adds nothing.
func HardwareDecodeArgsFor(backend, device, codec string) ([]string, error) {
	name := normalize(backend)
	switch name {
	case "", "software", "libx264":
		return nil, nil
	case "nvidia", "cuda", "nvenc", "qsv", "vaapi", "amf", "d3d11va":
		if strings.TrimSpace(device) == "" {
			return nil, errors.New(hwgraph.ForHWAccel(name).String() + " playback executor has no selected device")
		}
	case "videotoolbox", "v4l2m2m":
	default:
		return nil, errors.New("unsupported playback executor")
	}
	graph := hwgraph.Plan(hwgraph.ForHWAccel(name), device, hwgraph.PlaybackTranscode, hwgraph.AnyBuild,
		hwgraph.Source{Codec: normalize(codec)})
	return graph.DecodeArgs(), nil
}

// HardwareFilterSuffix uploads frames when the encoder cannot read them from
// system memory. VAAPI is the only backend that needs that upload today.
func HardwareFilterSuffix(backend string) []string {
	if normalize(backend) == "vaapi" {
		return []string{"format=nv12", "hwupload"}
	}
	return nil
}

// HDRToneMapFilter is the shared tone-map chain for a Rendition that cannot
// stay in its source HDR format.
func HDRToneMapFilter() string {
	return "zscale=t=linear:npl=100,format=gbrpf32le,zscale=p=bt709,tonemap=hable:desat=0,zscale=t=bt709:m=bt709:r=tv,format=yuv420p"
}

// VideoCopyArgs copies the video, stripping Dolby Vision or tagging it as is (dvh1/dav1 without a base layer, else hvc1/av01).
func VideoCopyArgs(plan Plan) []string {
	arguments := []string{"-c:v", "copy"}
	av1 := normalize(plan.Video.SourceCodec) == "av1"
	tagged := dolbyVisionStrippable(plan.Video.SourceCodec)
	switch {
	case plan.StripDolbyVision:
		filters := "dovi_rpu=strip=1"
		if plan.DolbyVisionProfile == 4 || plan.DolbyVisionProfile == 7 {
			filters += ",filter_units=remove_types=63"
		}
		arguments = append(arguments, "-bsf:v", filters)
		if !tagged {
			return arguments
		}
		tag := "hvc1"
		if av1 {
			tag = "av01"
		}
		return append(arguments, "-tag:v", tag)
	case plan.DeliveredHDRFormat == DolbyVision:
		if !tagged {
			return append(arguments, "-strict", "unofficial")
		}
		// Without a base layer (5, 10.0) only a Dolby Vision decoder may take it.
		noBaseLayer := plan.DolbyVisionProfile == 5 || plan.DolbyVisionCompatibility <= 0
		tag := "hvc1"
		switch {
		case av1 && noBaseLayer:
			tag = "dav1"
		case av1:
			tag = "av01"
		case noBaseLayer:
			tag = "dvh1"
		}
		return append(arguments, "-tag:v", tag, "-strict", "unofficial")
	}
	return arguments
}

// hdrTransfer is the FFmpeg transfer name of an HDR output format.
func hdrTransfer(format string) string {
	if format == "hlg" {
		return "arib-std-b67"
	}
	return "smpte2084"
}

// HDRFrameFilters drop HDR10+ and Dolby Vision frame data and state the output's color, ahead of scaling.
func HDRFrameFilters(format string) []string {
	return []string{"sidedata=mode=delete:type=DYNAMIC_HDR_PLUS", "sidedata=mode=delete:type=DOVI_RPU_BUFFER",
		"sidedata=mode=delete:type=DOVI_METADATA",
		"setparams=color_primaries=bt2020:color_trc=" + hdrTransfer(format) + ":colorspace=bt2020nc"}
}

// HDRInputArgs strip a Dolby Vision source's layer before decoding for a Main10 HDR encode.
func HDRInputArgs(plan Plan, sourceHDR string) []string {
	if plan.OutputHDR == "" || normalize(sourceHDR) != DolbyVision {
		return nil
	}
	return []string{"-bsf:v", "dovi_rpu=strip=1"}
}

// HEVCHDRMemoryFilters prepare 10-bit frames in memory for a Main10 GPU encoder.
func HEVCHDRMemoryFilters(graph hwgraph.Graph) []string {
	if upload := graph.HDRUploadFilters(); len(upload) != 0 {
		return upload
	}
	if graph.Backend == hwgraph.VAAPI {
		// A GPU-decoded VAAPI graph scaled on the CPU uploads to its encoder (ReuploadDeviceArgs).
		return []string{"format=p010le", "hwupload"}
	}
	return []string{"format=p010le"}
}
