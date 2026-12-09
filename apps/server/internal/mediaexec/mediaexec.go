// Package mediaexec builds every ffmpeg and ffprobe command Velvet runs.
//
// The packaged FFmpeg has network protocols compiled in (TLS, SSH, SRT, HTTP), and local Velvet
// operations never need network input: they read local media files, the crypto protocol a local
// encrypted HLS playlist uses, and data: URIs. So every local input is opened under
// -protocol_whitelist file,crypto,data, and a URL nested in a local HLS, DASH or concat file is
// held to the same list. Outputs are local paths or stdout that Velvet chooses, and are not
// restricted.
//
// Only a remote transcode worker's job widens the whitelist, through RemoteFFmpeg /
// RemoteFFmpegArgs, and only for the one loopback HTTP URL its local source relay serves: it opens
// that single input under -protocol_whitelist http,tcp and -format_whitelist restricted to
// single-file media demuxers so no manifest input can make FFmpeg fetch other URLs.
//
// Build every ffmpeg and ffprobe command with FFmpeg, FFprobe or RemoteFFmpeg (or, when a wrapper
// such as nice runs the tool, with FFmpegArgs, FFprobeArgs or RemoteFFmpegArgs); a contract test
// fails on a command built any other way.
package mediaexec

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

const BackgroundThreadCap = 4

type threadLimitKey struct{}

// WithThreadLimit carries the admitted per-process allotment through child
// commands. Playback and interactive work keep the zero-value tool defaults.
func WithThreadLimit(ctx context.Context, threads int) context.Context {
	return context.WithValue(ctx, threadLimitKey{}, max(1, min(BackgroundThreadCap, threads)))
}

func ThreadLimit(ctx context.Context) int {
	threads, _ := ctx.Value(threadLimitKey{}).(int)
	return threads
}

// ProtocolWhitelist is every protocol a local ffmpeg or ffprobe input may open.
const ProtocolWhitelist = "file,crypto,data"

// RemoteSourceInput is the placeholder input Velvet Server sends in a remote
// transcode job's argument list; the worker replaces it with its loopback
// source relay URL via RemoteFFmpegArgs.
const RemoteSourceInput = "velvet-remote-source:"

// RemoteSourceProtocols is the protocol whitelist for a worker's single
// loopback relay input.
const RemoteSourceProtocols = "http,tcp"

// RemoteSourceFormats restricts a worker's remote input to single-file media
// demuxers so a playlist or concat manifest cannot make FFmpeg open other URLs.
const RemoteSourceFormats = "mov,mp4,m4a,3gp,3g2,mj2,matroska,webm,avi,asf,flv,mpegts,mpeg,mpegvideo,ogg,mxf,rm,dv,h264,hevc,m4v,nut,wtv"

// informational are the flags of a call that opens no input (it prints the build's version,
// configuration or components), which take no whitelist.
var informational = []string{"-version", "-buildconf", "-formats", "-demuxers", "-muxers", "-devices",
	"-codecs", "-decoders", "-encoders", "-bsfs", "-protocols", "-filters", "-pix_fmts", "-layouts",
	"-sample_fmts", "-colors", "-hwaccels", "-L", "-h", "-help", "--help"}

func isInformational(arguments []string) bool {
	for _, argument := range arguments {
		if slices.Contains(informational, argument) {
			return true
		}
	}
	return false
}

// FFmpegArgs returns arguments with -protocol_whitelist before every -i: an ffmpeg input option
// applies to the next input only.
func FFmpegArgs(arguments []string, limits ...int) []string {
	if len(limits) != 0 && limits[0] > 0 && slices.Contains(arguments, "-i") {
		arguments = cappedFFmpegArgs(arguments, limits[0])
	}
	result := make([]string, 0, len(arguments)+4)
	for _, argument := range arguments {
		if argument == "-i" {
			result = append(result, "-protocol_whitelist", ProtocolWhitelist)
		}
		result = append(result, argument)
	}
	return result
}

// Generated media commands have one output, supplied as the last argument.
// The decoder limit is per input. An explicit lower decoder limit (such as
// pHash's one-thread variance pass) keeps its original value.
func cappedFFmpegArgs(arguments []string, limit int) []string {
	inputs := 0
	for index := 0; index < len(arguments)-1; index++ {
		if arguments[index] == "-i" {
			inputs++
			index++
		}
	}
	decodeLimit := max(1, limit/inputs)
	encoding := false
	result := make([]string, 0, len(arguments)+10)
	result = append(result, "-filter_threads", "1", "-filter_complex_threads", "1")
	explicit := false
	for index := 0; index < len(arguments); index++ {
		argument := arguments[index]
		if (argument == "-threads" || strings.HasPrefix(argument, "-threads:")) && index+1 < len(arguments) {
			index++
			cap := decodeLimit
			if encoding {
				cap = limit
			}
			count, err := strconv.Atoi(arguments[index])
			if err != nil || count <= 0 || count > cap {
				count = cap
			}
			result = append(result, argument, strconv.Itoa(count))
			explicit = argument == "-threads"
			continue
		}
		if argument == "-i" && index+1 < len(arguments) {
			if !explicit {
				result = append(result, "-threads", strconv.Itoa(decodeLimit))
			}
			index++
			result = append(result, argument, arguments[index])
			explicit = false
			inputs--
			encoding = inputs == 0
			continue
		}
		if index == len(arguments)-1 && !explicit {
			result = append(result, "-threads", strconv.Itoa(limit))
		}
		result = append(result, argument)
	}
	return result
}

// FFprobeArgs returns arguments with -protocol_whitelist first (ffprobe's input is positional),
// unless the call is informational.
func FFprobeArgs(arguments []string, limits ...int) []string {
	if isInformational(arguments) {
		return slices.Clone(arguments)
	}
	options := []string{"-protocol_whitelist", ProtocolWhitelist}
	if len(limits) != 0 && limits[0] > 0 {
		options = append(options, "-threads", strconv.Itoa(limits[0]))
	}
	return append(options, arguments...)
}

// FFmpeg is exec.CommandContext for the ffmpeg at path, with every input whitelisted.
func FFmpeg(ctx context.Context, path string, arguments ...string) *exec.Cmd {
	return exec.CommandContext(ctx, path, FFmpegArgs(arguments, ThreadLimit(ctx))...)
}

// FFprobe is exec.CommandContext for the ffprobe at path, with its input whitelisted.
func FFprobe(ctx context.Context, path string, arguments ...string) *exec.Cmd {
	return exec.CommandContext(ctx, path, FFprobeArgs(arguments, ThreadLimit(ctx))...)
}

func validateLoopbackSourceURL(sourceURL string) error {
	if sourceURL == "" || strings.TrimSpace(sourceURL) != sourceURL || strings.ContainsAny(sourceURL, "\x00\r\n") {
		return errors.New("remote source URL is invalid")
	}
	parsed, err := url.Parse(sourceURL)
	if err != nil || parsed.Scheme != "http" || parsed.User != nil || parsed.Host == "" || parsed.Opaque != "" {
		return errors.New("remote source URL must be a plain loopback http URL")
	}
	host := parsed.Hostname()
	if host != "127.0.0.1" && host != "::1" && host != "localhost" {
		return errors.New("remote source URL must target a loopback host")
	}
	return nil
}

// RemoteFFmpegArgs validates a remote job's arguments, widens the whitelist for
// its single loopback sourceURL input, and replaces RemoteSourceInput with
// sourceURL. Thread limits behave as in FFmpegArgs.
func RemoteFFmpegArgs(arguments []string, sourceURL string, limits ...int) ([]string, error) {
	if err := validateLoopbackSourceURL(sourceURL); err != nil {
		return nil, err
	}
	if err := validateRemotePlaybackArgs(arguments); err != nil {
		return nil, err
	}
	if len(limits) != 0 && limits[0] > 0 {
		arguments = cappedFFmpegArgs(arguments, limits[0])
	}
	result := make([]string, 0, len(arguments)+4)
	for index := 0; index < len(arguments); index++ {
		if arguments[index] == "-i" && index+1 < len(arguments) {
			result = append(result,
				"-protocol_whitelist", RemoteSourceProtocols,
				"-format_whitelist", RemoteSourceFormats,
				"-i", sourceURL,
			)
			index++
			continue
		}
		result = append(result, arguments[index])
	}
	return result, nil
}

// RemoteFFmpeg is exec.CommandContext for a transcode worker's ffmpeg, opening
// only its loopback source relay URL under RemoteSourceProtocols and
// RemoteSourceFormats.
func RemoteFFmpeg(ctx context.Context, path, sourceURL string, arguments ...string) (*exec.Cmd, error) {
	resolved, err := RemoteFFmpegArgs(arguments, sourceURL, ThreadLimit(ctx))
	if err != nil {
		return nil, err
	}
	return exec.CommandContext(ctx, path, resolved...), nil
}

const (
	// AACEncoderNative is FFmpeg's own AAC encoder: the default, and the one
	// in the published image.
	AACEncoderNative = "aac"
	// AACEncoderFDK is Fraunhofer's encoder. Only an operator's own FFmpeg
	// build can offer it (VELVET_AAC_ENCODER=libfdk_aac); the published image
	// never does.
	AACEncoderFDK = "libfdk_aac"
)

// AACEncoders are the values VELVET_AAC_ENCODER accepts.
var AACEncoders = []string{AACEncoderNative, AACEncoderFDK}

// aacEncoderProbeTimeout bounds the startup check of an opted-in encoder.
const aacEncoderProbeTimeout = 10 * time.Second

// AACEncoderOrNative is encoder when it is libfdk_aac, otherwise FFmpeg's
// own: a zero value, or anything unknown, encodes with aac.
func AACEncoderOrNative(encoder string) string {
	if encoder == AACEncoderFDK {
		return AACEncoderFDK
	}
	return AACEncoderNative
}

// ResolveAACEncoder is the AAC encoder local commands use for the life of the
// process. requested is the operator's VELVET_AAC_ENCODER. Anything but
// libfdk_aac is aac and runs nothing. libfdk_aac is kept only when the FFmpeg
// at ffmpegPath lists it in -encoders; otherwise logger gets one warning and
// the result is aac, so playback never fails over the setting.
func ResolveAACEncoder(ctx context.Context, logger *slog.Logger, ffmpegPath, requested string) string {
	if AACEncoderOrNative(requested) != AACEncoderFDK {
		return AACEncoderNative
	}
	if logger == nil {
		logger = slog.Default()
	}
	probe, cancel := context.WithTimeout(ctx, aacEncoderProbeTimeout)
	defer cancel()
	var reason string
	if strings.TrimSpace(ffmpegPath) == "" {
		reason = "no FFmpeg is configured"
	} else if output, err := FFmpeg(probe, ffmpegPath, "-hide_banner", "-encoders").Output(); err != nil {
		reason = "FFmpeg could not list its encoders: " + err.Error()
	} else if !listsEncoder(string(output), AACEncoderFDK) {
		reason = "this FFmpeg does not list libfdk_aac"
	} else {
		logger.Info("AAC audio uses libfdk_aac, as VELVET_AAC_ENCODER asks", "ffmpeg", ffmpegPath)
		return AACEncoderFDK
	}
	logger.Warn("VELVET_AAC_ENCODER=libfdk_aac is ignored: "+reason+"; AAC audio uses FFmpeg's aac encoder",
		"ffmpeg", ffmpegPath)
	return AACEncoderNative
}

// listsEncoder reports whether an ffmpeg -encoders listing names encoder in
// its second column (" A....D libfdk_aac  Fraunhofer FDK AAC").
func listsEncoder(listing, encoder string) bool {
	for line := range strings.Lines(listing) {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[1] == encoder {
			return true
		}
	}
	return false
}
