package generatedassets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A seek video (storage.SeekAssetVideo) is the whole rendition at a few
// frames a second, one eye of a stereo source, silent, in H.264 with a
// keyframe every second, so a player can show the frame under the scrub
// position by seeking it. Only keyframes are decoded (-skip_frame nokey):
// the video shows the source's keyframes, held until the next one, which is
// all a scrub preview needs and keeps the decode a small fraction of the
// source's. On every backend with a GPU scaler the frames stay on the GPU
// until it has shrunk them, as for previews and sprites; the crop to one eye
// and the encode run in software on the small frames (hwgraph SeekVideo).
const (
	seekVideoFrameRate    = 2
	seekVideoKeyframeGOP  = 2
	seekVideoMaxTimeout   = 3 * time.Hour
	seekVideoMinCoverage  = 0.98
	seekVideoVideoCodec   = "h264"
	seekVideoFFmpegPreset = "veryfast"
	seekVideoCRF          = "30"
)

func init() {
	seekRuntimeRecipes[string(storage.SeekAssetVideo)] = seekRuntimeRecipe{TemporaryPattern: "seek-video-*.mp4",
		Generate: func(generator ffmpegGenerator, ctx context.Context, input, output string, params GenerateThumbnailParams) error {
			return generator.generateSeekVideo(ctx, input, output, params)
		}, Validate: func(service *Service, ctx context.Context, path string, params GenerateThumbnailParams) error {
			return validateSeekVideo(ctx, path, params, service.config.FFprobePath)
		}}
}

// seekVideoDecodePlan decodes a seek video on the first healthy device of
// any vendor whose seek video graph passed its probe, before software
// (see hardwareDecodePlan).
func (service *Service) seekVideoDecodePlan(ctx context.Context) ExecutionPlan {
	return service.hardwareDecodePlan(ctx, string(storage.SeekAssetVideo))
}

// seekVideoTimeout gives a seek video the seek timeout plus a quarter of its
// source's duration, at most seekVideoMaxTimeout: it reads the whole source.
func seekVideoTimeout(base time.Duration, parameters json.RawMessage) time.Duration {
	if base <= 0 {
		base = defaultSeekTimeout
	}
	var identity struct {
		DurationMS int64 `json:"durationMs"`
	}
	_ = json.Unmarshal(parameters, &identity)
	timeout := base + time.Duration(max(identity.DurationMS, 0))*time.Millisecond/4
	return min(timeout, seekVideoMaxTimeout)
}

// seekVideoCrop keeps one half of a stereo frame with an even width or
// height, so the encoder's 4:2:0 frame stays whole.
func seekVideoCrop(eye string) string {
	switch eye {
	case storage.SeekVideoEyeLeftHalf:
		return "crop=trunc(iw/4)*2:ih:0:0"
	case storage.SeekVideoEyeRightHalf:
		return "crop=trunc(iw/4)*2:ih:iw-trunc(iw/4)*2:0"
	case storage.SeekVideoEyeTopHalf:
		return "crop=iw:trunc(ih/4)*2:0:0"
	case storage.SeekVideoEyeBottomHalf:
		return "crop=iw:trunc(ih/4)*2:0:ih-trunc(ih/4)*2"
	}
	return ""
}

// seekVideoArgs builds the FFmpeg command of one seek video. On every
// backend with a GPU scaler (hwgraph SeekVideo) the frames stay on the GPU
// until it has shrunk the whole frame into a box twice as wide (side by
// side) or tall (top and bottom) as the eye, so the eye it keeps fills the
// box; the eye is cropped on the CPU from the small frame. Elsewhere the GPU
// only decodes and the crop and scale run on the CPU. Software adds nothing.
func seekVideoArgs(generator ffmpegGenerator, input, output string, params GenerateThumbnailParams) []string {
	graph := generator.graph(hwgraph.SeekVideo)
	arguments := []string{"-nostdin", "-v", "error"}
	arguments = append(arguments, graph.InputArgs()...)
	arguments = append(arguments, "-skip_frame", "nokey", "-i", input)
	crop := seekVideoCrop(params.Eye)
	filters := make([]string, 0, 6)
	width, height := params.Width, params.Height
	switch params.Eye {
	case storage.SeekVideoEyeLeftHalf, storage.SeekVideoEyeRightHalf:
		width *= 2
	case storage.SeekVideoEyeTopHalf, storage.SeekVideoEyeBottomHalf:
		height *= 2
	}
	if shrink := graph.Shrink(width, height); shrink != "" {
		filters = append(filters, shrink)
		if crop != "" {
			filters = append(filters, crop)
		}
		filters = append(filters, fmt.Sprintf("fps=%d", seekVideoFrameRate), "setsar=1")
	} else {
		if crop != "" {
			filters = append(filters, crop)
		}
		filters = append(filters, fmt.Sprintf("fps=%d", seekVideoFrameRate), fmt.Sprintf(
			"scale=%d:%d:force_original_aspect_ratio=decrease:force_divisible_by=2:flags=fast_bilinear",
			params.Width, params.Height), "setsar=1")
	}
	// The last keyframe can be seconds before the end of the source: hold it to
	// the end, so the seek video covers the whole timeline.
	filters = append(filters, "tpad=stop_mode=clone:stop=-1")
	gop := strconv.Itoa(seekVideoKeyframeGOP)
	return append(arguments, "-map", "0:V:0", "-vf", strings.Join(filters, ","),
		"-t", strconv.FormatFloat(float64(params.DurationMS)/1000, 'f', 3, 64), "-an", "-sn", "-dn",
		"-c:v", "libx264", "-preset", seekVideoFFmpegPreset, "-crf", seekVideoCRF, "-g", gop, "-keyint_min", gop,
		"-sc_threshold", "0", "-pix_fmt", "yuv420p", "-movflags", "+faststart",
		// Progress on stdout feeds the stall watchdog (watchSeekVideoProgress).
		"-progress", "pipe:1", "-nostats", "-f", "mp4", "-y", output)
}

func (generator ffmpegGenerator) generateSeekVideo(ctx context.Context, input, output string, params GenerateThumbnailParams) error {
	if params.Width < 16 || params.Height < 16 || params.DurationMS < 1_000 {
		return errors.New("seek video geometry is missing")
	}
	generator, err := generator.checkHardwareSource(ctx, input)
	if err != nil {
		return err
	}
	if err := newBackgroundReadGate(ctx, input).wait(ctx); err != nil {
		return err
	}
	return generator.runSeekVideo(ctx, seekVideoArgs(generator, input, output, params))
}

// seekVideoSoftwareStallWindow is how long a software seek video may go
// without a new frame before it is killed: a CPU decode does not wedge like a
// GPU, so only a far longer silence ends it, and then the job fails and
// retries like any other failure.
const seekVideoSoftwareStallWindow = 10 * time.Minute

// runSeekVideo runs a seek video's FFmpeg under a progress watchdog. A seek
// video reads the whole source, so a fixed stall timer would kill healthy
// long decodes; instead the watchdog kills one that writes no new frame for
// a window. On hardware that window is the breaker's stall timeout: the
// breaker trips for the device and the attempt goes on to the software
// executor (see Service.Run), so a wedged GPU never holds the job's
// processing permit until its deadline. While the breaker is open the
// hardware executor does not start.
func (generator ffmpegGenerator) runSeekVideo(ctx context.Context, arguments []string) error {
	hardware := generator.hwaccel != "" && generator.decode != nil
	window := seekVideoSoftwareStallWindow
	if hardware {
		if err := generator.launchRefused(ctx, "seek video decode"); err != nil {
			return err
		}
		window = generator.decode.timeout()
	}
	decodeCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	slotWatch := generator.hardwareWatch("seek video decode", hardwarestall.OperationSeekVideo, false)
	if hardware {
		// The device's slot for the source's decode class,
		// checked again once held (refusedAfterSlot).
		release, err := slotWatch.acquireSlot(ctx, func() { cancel(errDecodeYielded) })
		if err != nil {
			return err
		}
		defer release()
	}
	progress := newSeekVideoProgress()
	stderr := &seekVideoStderr{}
	command := assetFFmpeg(decodeCtx, generator.path, arguments...)
	command.Stdout, command.Stderr = progress, stderr
	var decodeErrors *hardwarestall.DecodeErrorWatch
	if hardware {
		// A GPU decode error kills the decode at once rather
		// than leaving it to limp on (decodeErrorFound judges it).
		decodeErrors = watchDecodeErrors(command, func(hardwarestall.DecodeError) { cancel(errHardwareDecodeError) })
	}
	run, err := startKillableCommand(command, nil)
	if err != nil {
		return err
	}
	// The stall is published, recorded and on hardware the breaker trips under
	// stallMu, which the run reads only once wait returns, so the kill is
	// always read as a stall, never as a generic failure, however quickly
	// wait returns (as decodeWatch.run does). A yield that canceled first
	// wins (publishStall): a decode stopped for playback is never blamed.
	var stallMu sync.Mutex
	stalled := false
	go func() {
		if !watchSeekVideoProgress(decodeCtx, progress, window) {
			return
		}
		stallMu.Lock()
		defer stallMu.Unlock()
		if !generator.decode.publishStall(decodeCtx, cancel) {
			return
		}
		stalled = true
		if hardware && generator.decode.trip(ctx, seekVideoStall(generator, window)) && generator.onStall != nil {
			generator.onStall()
		}
	}()
	err, _ = run.Wait(decodeCtx)
	stallMu.Lock()
	wasStalled := stalled
	stallMu.Unlock()
	if decodeErrors != nil && !wasStalled {
		// A decode stopped for playback is never blamed for what its kill
		// printed.
		if yielded := slotWatch.yieldedDecodeError(decodeCtx, err); yielded != nil {
			return yielded
		}
		if found, ok := decodeErrors.Found(); ok {
			return slotWatch.decodeErrorFound(ctx, found, errors.Is(err, errCommandAbandoned))
		}
	}
	if wasStalled && hardware && errors.Is(err, errCommandAbandoned) {
		// Killed and still running: the driver holds it, whatever the file.
		generator.decode.tripAbandoned(seekVideoStall(generator, window))
		if generator.onStall != nil {
			generator.onStall()
		}
	}
	if wasStalled || errors.Is(context.Cause(decodeCtx), errHardwareDecodeStalled) {
		if hardware {
			return stalledDecodeError("seek video decode", window)
		}
		return fmt.Errorf("generate seek video: no new frame for %s", window)
	}
	if errors.Is(err, errCommandAbandoned) {
		return err
	}
	if err != nil {
		return fmt.Errorf("generate seek video: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// seekVideoStderr keeps the last 8 KiB of FFmpeg's diagnostics and never
// fails a write, so a chatty decode is not killed by its own logging.
type seekVideoStderr struct {
	mu   sync.Mutex
	tail []byte
}

func (buffer *seekVideoStderr) Write(payload []byte) (int, error) {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	buffer.tail = append(buffer.tail, payload...)
	if len(buffer.tail) > 8<<10 {
		buffer.tail = append([]byte(nil), buffer.tail[len(buffer.tail)-8<<10:]...)
	}
	return len(payload), nil
}

func (buffer *seekVideoStderr) String() string {
	buffer.mu.Lock()
	defer buffer.mu.Unlock()
	return string(buffer.tail)
}

// seekVideoProgress reads FFmpeg's -progress output and records when the
// output frame count last advanced.
type seekVideoProgress struct {
	mu       sync.Mutex
	partial  []byte
	frame    string
	advanced chan struct{}
}

func newSeekVideoProgress() *seekVideoProgress {
	return &seekVideoProgress{advanced: make(chan struct{}, 1)}
}

func (progress *seekVideoProgress) Write(payload []byte) (int, error) {
	progress.mu.Lock()
	defer progress.mu.Unlock()
	progress.partial = append(progress.partial, payload...)
	for {
		index := bytes.IndexByte(progress.partial, '\n')
		if index < 0 {
			break
		}
		line := strings.TrimSpace(string(progress.partial[:index]))
		progress.partial = progress.partial[index+1:]
		if value, ok := strings.CutPrefix(line, "frame="); ok && value != progress.frame {
			progress.frame = value
			select {
			case progress.advanced <- struct{}{}:
			default:
			}
		}
	}
	if len(progress.partial) > 4096 {
		progress.partial = progress.partial[:0]
	}
	return len(payload), nil
}

// watchSeekVideoProgress reports true when no new frame arrives for window
// before ctx ends.
func watchSeekVideoProgress(ctx context.Context, progress *seekVideoProgress, window time.Duration) bool {
	timer := time.NewTimer(window)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-progress.advanced:
			if !timer.Stop() {
				<-timer.C
			}
			timer.Reset(window)
		case <-timer.C:
			return true
		}
	}
}

// validateSeekVideo accepts an H.264 video without audio inside the box that
// covers the source's whole timeline (98% or more, and no more than a second
// past its end).
func validateSeekVideo(ctx context.Context, path string, params GenerateThumbnailParams, ffprobePath string) error {
	if strings.TrimSpace(ffprobePath) == "" {
		return errors.New("seek video validation is unavailable")
	}
	command := mediaexec.FFprobe(ctx, ffprobePath, "-v", "error", "-show_entries",
		"stream=codec_type,codec_name,width,height:format=duration", "-of", "json", path)
	output, err := command.Output()
	if err != nil {
		return fmt.Errorf("probe seek video: %w", err)
	}
	return checkSeekVideoProbe(output, params)
}

func checkSeekVideoProbe(output []byte, params GenerateThumbnailParams) error {
	var probe struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
			CodecName string `json:"codec_name"`
			Width     int64  `json:"width"`
			Height    int64  `json:"height"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(output, &probe); err != nil {
		return fmt.Errorf("decode seek video probe: %w", err)
	}
	videos := 0
	for _, stream := range probe.Streams {
		switch stream.CodecType {
		case "video":
			if stream.CodecName != seekVideoVideoCodec || stream.Width < 2 || stream.Height < 2 ||
				stream.Width > params.Width || stream.Height > params.Height {
				return errors.New("seek video stream is outside its recipe")
			}
			videos++
		case "audio":
			return errors.New("seek video has audio")
		}
	}
	duration, err := strconv.ParseFloat(probe.Format.Duration, 64)
	if err != nil || math.IsNaN(duration) || math.IsInf(duration, 0) || videos != 1 ||
		duration < seekVideoMinCoverage*float64(params.DurationMS)/1000 ||
		duration > float64(params.DurationMS)/1000+1 {
		return errors.New("seek video does not cover its source")
	}
	return nil
}

// seekVideoStall is the breaker's record of a hardware seek video decode
// that wrote no frame for window.
func seekVideoStall(generator ffmpegGenerator, window time.Duration) hardwarestall.Stall {
	return hardwarestall.Stall{Device: hardwarestall.DeviceKey(generator.hwaccel, generator.device),
		Backend: string(hwgraph.ForHWAccel(generator.hwaccel)),
		Reason:  "seek video decode wrote no frame for the stall timeout", Trigger: hardwarestall.TriggerStallTimeout,
		Operation: hardwarestall.OperationSeekVideo, Media: generator.stallMedia(hardwarestall.OperationSeekVideo),
		Timeout: window}
}
