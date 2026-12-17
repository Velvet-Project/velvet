package mediaexec

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

var remoteHLSValues = map[string]string{
	"-f":                      "hls",
	"-hls_segment_type":       "fmp4",
	"-hls_fmp4_init_filename": "init.mp4",
	"-hls_segment_filename":   "segment-%06d.m4s",
	"-hls_time":               "2",
	"-hls_playlist_type":      "event",
	"-hls_flags":              "independent_segments+temp_file",
	"-hls_segment_options":    "movflags=+frag_discont",
}

var (
	remoteDevice = regexp.MustCompile(`^([0-9]+|/dev/dri/renderD[0-9]+)$`)
	// remoteAudioMap is one source audio stream, 0:a:0 to 0:a:63.
	remoteAudioMap    = regexp.MustCompile(`^0:a:([0-9]|[1-5][0-9]|6[0-3])$`)
	remoteScaleRatios = strings.NewReplacer("iw/ih", "", "ih/iw", "", ")/2", "")
	remoteEyeCrop     = regexp.MustCompile(`^crop=(iw/2:ih:0:0|iw:ih/2:0:0|trunc\(iw\*[0-9.]+/2\)\*2:trunc\(ih\*[0-9.]+/2\)\*2:trunc\(iw\*[0-9.]+/2\)\*2:trunc\(ih\*[0-9.]+/2\)\*2)$`)
	remoteInitDevice  = regexp.MustCompile(`^(vaapi=velvet(up|va)?:/dev/dri/renderD[0-9]+|qsv=velvet@velvetva)$`)
)

// validateRemotePlaybackArgs accepts the worker-side subset of the playback argument builder.
func validateRemotePlaybackArgs(arguments []string) error {
	if len(arguments) == 0 || arguments[len(arguments)-1] != "media.m3u8" {
		return errors.New("remote FFmpeg output must be media.m3u8")
	}
	options := arguments[:len(arguments)-1]
	input := false
	hls := make(map[string]bool, len(remoteHLSValues))
	for index := 0; index < len(options); index++ {
		option := options[index]
		switch option {
		case "-hide_banner", "-nostdin", "-y", "-copyts", "-start_at_zero", "-an":
			continue
		}
		if index+1 == len(options) {
			return fmt.Errorf("remote FFmpeg option %q is missing its value", option)
		}
		index++
		value := options[index]
		if value == "" || strings.HasPrefix(value, "-") || strings.ContainsRune(value, 0) {
			return fmt.Errorf("invalid value for remote FFmpeg option %q", option)
		}
		if option == "-i" {
			if input || value != RemoteSourceInput {
				return errors.New("remote FFmpeg requires exactly one input with the remote source placeholder")
			}
			input = true
			continue
		}
		if expected, ok := remoteHLSValues[option]; ok {
			if !input || value != expected {
				return fmt.Errorf("invalid remote FFmpeg HLS option %q", option)
			}
			hls[option] = true
			continue
		}
		if !validRemoteOption(option, value) {
			return fmt.Errorf("remote FFmpeg option %q or its value is not allowed", option)
		}
	}
	if !input {
		return errors.New("remote FFmpeg requires exactly one input with the remote source placeholder")
	}
	for _, required := range []string{"-f", "-hls_segment_type", "-hls_fmp4_init_filename", "-hls_segment_filename"} {
		if !hls[required] {
			return fmt.Errorf("remote FFmpeg requires HLS option %s", required)
		}
	}
	return nil
}

func validRemoteOption(option, value string) bool {
	switch option {
	case "-loglevel", "-threads", "-ss", "-preset", "-tune",
		"-usage", "-low_power", "-r", "-profile:v", "-pix_fmt", "-level:v", "-tier:v", "-tag:v",
		"-force_key_frames", "-b:v", "-maxrate", "-bufsize", "-b:a", "-copypriorss:a", "-start_number":
		return true
	case "-c:v":
		switch value {
		case "copy", "libx264", "h264_nvenc", "hevc_nvenc", "h264_vaapi", "hevc_vaapi", "h264_qsv", "hevc_qsv",
			"h264_videotoolbox", "hevc_videotoolbox", "h264_amf", "hevc_amf":
			return true
		}
		return strings.HasSuffix(value, "_v4l2m2m")
	case "-bsf:v":
		return value == "dovi_rpu=strip=1" || value == "dovi_rpu=strip=1,filter_units=remove_types=63"
	case "-bsf:a":
		return value == NegativeAudioDropArgs[1]
	case "-strict":
		return value == "unofficial"
	case "-c:a":
		return value == "aac" || value == "copy"
	case "-hwaccel":
		return value == "cuda" || value == "vaapi" || value == "qsv" || value == "videotoolbox" || value == "d3d11va"
	case "-hwaccel_output_format":
		return value == "cuda" || value == "vaapi" || value == "qsv" || value == "videotoolbox_vld"
	case "-hwaccel_device", "-qsv_device", "-gpu":
		return remoteDevice.MatchString(value)
	case "-init_hw_device":
		return remoteInitDevice.MatchString(value)
	case "-filter_hw_device":
		return value == "velvet" || value == "velvetup"
	case "-map":
		return value == "0:V:0" || value == "0:v:0" || remoteAudioMap.MatchString(value)
	case "-avoid_negative_ts":
		return value == "disabled"
	case "-vf", "-af":
		return validRemoteFilters(value)
	}
	return false
}

// validRemoteFilters accepts only playback filters in a simple comma-separated chain with FFmpeg's single-quoted arguments.
func validRemoteFilters(graph string) bool {
	start, quoted := 0, false
	for index, ch := range graph {
		if ch == '\'' {
			quoted = !quoted
		}
		if quoted {
			continue
		}
		switch ch {
		case '[', ']', ';':
			return false
		case ',':
			if !validRemoteFilter(graph[start:index]) {
				return false
			}
			start = index + 1
		}
	}
	return !quoted && validRemoteFilter(graph[start:])
}

func validRemoteFilter(filter string) bool {
	// FFmpeg can read an option's value from a file when its name starts with a slash; only the eye crops divide.
	if !remoteEyeCrop.MatchString(strings.TrimSpace(filter)) && strings.ContainsAny(remoteScaleRatios.Replace(filter), "/\\") {
		return false
	}
	name, _, _ := strings.Cut(filter, "=")
	switch strings.TrimSpace(name) {
	case "null", "fps", "scale", "scale_cuda", "scale_npp", "scale_vaapi", "vpp_qsv", "scale_qsv", "scale_vt",
		"crop", "v360", "zscale", "tonemap", "format", "hwupload", "hwdownload", "aformat", "pan", "alimiter":
		return true
	}
	return false
}
