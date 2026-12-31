package generatedassets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/corona10/goimagehash"

	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// This file computes the video pHash exactly as Stash v0.32.0 does, so the
// stored value equals Stash's for the same bytes. Each step names the Stash
// source it copies:
//
//   - probe: pkg/ffmpeg/ffprobe.go NewVideoFile, ffprobe -v quiet
//     -print_format json -show_format -show_streams -show_error, plus
//     -show_entries stream_side_data=rotation from FFprobe 5; an FFprobe
//     error code fails the probe.
//   - duration: pkg/ffmpeg/ffprobe.go parse, FileDuration =
//     math.Round(format.duration*100)/100, with no stream-duration fallback;
//     pkg/file/video/scan.go stores it as the VideoFile duration.
//   - video stream: getStreamIndex, the default video stream that is not an
//     attached picture, else the first such stream.
//   - frame times: pkg/hash/videophash/phash.go generateSprite, offset 0.05*d
//     plus i steps of (0.9*d)/25, written as Stash writes it.
//   - frame grab: pkg/ffmpeg/transcoder/screenshot.go ScreenshotTime with the
//     videophash options (Width 160, BMP to "-", fast seek), which is
//     -v error -y -ss T -i INPUT -frames:v 1 -vf scale=160:-2 -c:v bmp
//     -f rawvideo -; no -threads, so FFmpeg's default decoder threads apply.
//   - fast-seek fallback: generateSprite grabs frames in order and, at the
//     first fast seek that fails, switches to an accurate seek (-ss after
//     -i) for that frame and every later one.
//   - montage and hash: combineImages (5x5 at the first frame's size) and
//     goimagehash.PerceptionHash.
//
// Velvet differs only where no value can change: frames are grabbed in
// parallel but resolved in Stash's order (see stashPHashFrames), FFmpeg's
// output is bounded far above a 160 px BMP, and a frame of another width or
// size is refused rather than hashed. Background grabs use the admitted
// thread count and run at lower CPU priority. A software accurate-seek
// fallback that outlasts its budget defers the
// pHash rather than storing anything (see slowSeekFallback).

const (
	stashPHashFrameCount = 25
	stashPHashColumns    = 5
	stashPHashRows       = 5
	stashPHashWidth      = 160
	stashPHashMaxHeight  = 4096
	stashPHashMaxPixels  = 1_000_000
)

// stashPHashFrameConcurrency bounds the frame grabs one fingerprint runs at
// once. An exact grab decodes from the preceding keyframe, which in long-GOP
// sources is hundreds of frames, and one decode stream leaves the GPU's video
// engines mostly idle. On an iGPU two per fingerprint worker already fill
// both engines, and more would starve playback transcodes. Each grab is
// independent, so this changes no pixels.
const stashPHashFrameConcurrency = 2

// Thread-variance damage check. A file whose sampled frames decode to
// different pixels with one decoder thread and with the main pass's thread
// count is damaged even when the decoder logs nothing: frame threading only
// changes output when a reference is missing or corrupt. The check runs on
// VR-resolution sources, where testing found every thread-dependent decode and
// almost all damaged files, and where a full-size decode is most expensive
// to repeat. 3840 wide covers every side-by-side VR layout (3840x1920 and up)
// and 4K UHD; 1920 high covers over-under and square fisheye layouts whose
// width is smaller.
const (
	threadVarianceMinWidth  = 3840
	threadVarianceMinHeight = 1920
)

// threadVarianceConcurrency bounds the one-thread grabs of the check that
// run at once: the CPUs this process may use (its cgroup quota, else its
// CPUs), from 2 to 8. Each grab uses a single core, so together they use no
// more CPU than the default-thread pass. With 8 CPUs allowed, a 5760x2880
// HEVC source's check took 2m25s two at a time and 59s eight at a time,
// against 2m18s for the default pass. A variable so the timing harness can
// compare settings.
var threadVarianceConcurrency = max(2, min(8, effectiveCPUs()))

// effectiveCPUs is how many CPUs this process may keep busy: the tightest
// cgroup CPU quota on its own cgroup and its ancestors (see cgroupCPULimit),
// when one is set and below the CPU count, else the CPU count.
func effectiveCPUs() int {
	cpus := runtime.NumCPU()
	if quota, ok := osCgroupCPULimit(); ok && quota < cpus {
		return quota
	}
	return cpus
}

// threadVarianceChecked reports whether a source gets the thread-variance
// damage check.
func threadVarianceChecked(layout videoLayout) bool {
	return layout.width >= threadVarianceMinWidth || layout.height >= threadVarianceMinHeight
}

// stashPHashSource is what FFprobe reports about a pHash source: Stash's
// duration in seconds and the layout of the video stream Stash selects.
type stashPHashSource struct {
	duration float64
	layout   videoLayout
}

// errStashProbeRejected marks a source FFprobe rejected as invalid data,
// which Stash would not catalog at all.
var errStashProbeRejected = errors.New("FFprobe rejected the source")

// ffprobeInvalidData is FFmpeg's AVERROR_INVALIDDATA, FFERRTAG('I','N','D','A').
const ffprobeInvalidData = -1094995529

var ffprobeVersionPattern = regexp.MustCompile(`ffprobe version n?((\d+)\.(\d+)(?:\.(\d+))?)`)

// ffprobeMajorVersions caches each FFprobe's major version, read the way
// Stash's getVersion reads it; 0 is unknown.
var ffprobeMajorVersions sync.Map

func ffprobeMajorVersion(ctx context.Context, probePath string) int {
	if cached, ok := ffprobeMajorVersions.Load(probePath); ok {
		return cached.(int)
	}
	output, err := mediaexec.FFprobe(ctx, probePath, "-version").Output()
	if err != nil {
		return 0
	}
	major := 0
	if match := ffprobeVersionPattern.FindStringSubmatch(string(output)); match != nil {
		major, _ = strconv.Atoi(match[2])
	}
	ffprobeMajorVersions.Store(probePath, major)
	return major
}

// stashProbeArgs are Stash's NewVideoFile FFprobe arguments.
func stashProbeArgs(major int, input string) []string {
	arguments := []string{"-v", "quiet", "-print_format", "json", "-show_format", "-show_streams", "-show_error"}
	if major >= 5 {
		arguments = append(arguments, "-show_entries", "stream_side_data=rotation")
	}
	return append(arguments, input)
}

// probeStashPHashSource probes the source with Stash's FFprobe invocation
// and reads Stash's duration and selected video stream. It runs within ctx,
// the job's remaining time, with no deadline of its own.
func probeStashPHashSource(ctx context.Context, probePath, input string) (stashPHashSource, error) {
	if strings.TrimSpace(probePath) == "" {
		return stashPHashSource{}, errors.New("FFprobe is required for the Stash pHash duration")
	}
	stdout := &boundedCommandBuffer{limit: 16 << 20}
	command := mediaexec.FFprobe(ctx, probePath, stashProbeArgs(ffprobeMajorVersion(ctx, probePath), input)...)
	command.Stdout = stdout
	runErr := command.Run()
	if ctx.Err() != nil {
		return stashPHashSource{}, ctx.Err()
	}
	source, parseErr := parseStashPHashSource(stdout.Bytes())
	if runErr != nil {
		// FFprobe's own error object names the failure ("Permission
		// denied", "No such file or directory", invalid data); keep it.
		if parseErr != nil && stdout.Len() > 0 {
			return stashPHashSource{}, fmt.Errorf("probe Stash pHash source: %w", parseErr)
		}
		return stashPHashSource{}, fmt.Errorf("probe Stash pHash source: %w", runErr)
	}
	return source, parseErr
}

func parseStashPHashSource(payload []byte) (stashPHashSource, error) {
	var document struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			CodecType   string `json:"codec_type"`
			CodecName   string `json:"codec_name"`
			PixFmt      string `json:"pix_fmt"`
			Profile     string `json:"profile"`
			Width       int    `json:"width"`
			Height      int    `json:"height"`
			Disposition struct {
				Default     int `json:"default"`
				AttachedPic int `json:"attached_pic"`
			} `json:"disposition"`
		} `json:"streams"`
		Error struct {
			Code   int    `json:"code"`
			String string `json:"string"`
		} `json:"error"`
	}
	if err := json.Unmarshal(payload, &document); err != nil {
		return stashPHashSource{}, fmt.Errorf("decode Stash pHash source probe: %w", err)
	}
	if document.Error.Code != 0 {
		// FFprobe reports an operating-system failure (permission denied, a
		// missing file, an I/O error) as a negative errno; only its
		// invalid-data code says anything about the content.
		if document.Error.Code != ffprobeInvalidData {
			return stashPHashSource{}, fmt.Errorf("ffprobe error code %d: %s", document.Error.Code,
				document.Error.String)
		}
		return stashPHashSource{}, fmt.Errorf("%w: ffprobe error code %d: %s", errStashProbeRejected,
			document.Error.Code, document.Error.String)
	}
	source := stashPHashSource{duration: stashFileDuration(document.Format.Duration)}
	selected := -1
	for index, stream := range document.Streams {
		if stream.CodecType != "video" || stream.Disposition.AttachedPic != 0 {
			continue
		}
		if stream.Disposition.Default == 1 {
			selected = index
			break
		}
		if selected == -1 {
			selected = index
		}
	}
	if selected >= 0 {
		stream := document.Streams[selected]
		source.layout = videoLayout{codec: stream.CodecName, pixelFormat: stream.PixFmt, profile: stream.Profile,
			width: stream.Width, height: stream.Height}
	}
	return source, nil
}

// stashFileDuration is Stash's VideoFile.FileDuration for FFprobe's
// format.duration string (pkg/ffmpeg/ffprobe.go): the parse error is
// ignored, so a missing duration is zero, and the value is rounded to
// hundredths of a second.
func stashFileDuration(formatDuration string) float64 {
	duration, _ := strconv.ParseFloat(formatDuration, 64)
	return math.Round(duration*100) / 100
}

// stashPHashFrameTimes are the 25 sample times, in montage order, for a
// video Stash measured at duration seconds. The arithmetic is copied from
// generateSprite statement for statement, so Go evaluates and rounds it the
// same way, including any fused multiply-add the compiler chooses for this
// architecture.
func stashPHashFrameTimes(duration float64) []float64 {
	chunkCount := stashPHashColumns * stashPHashRows
	offset := 0.05 * duration
	stepSize := (0.9 * duration) / float64(chunkCount)
	times := make([]float64, 0, chunkCount)
	for i := 0; i < chunkCount; i++ {
		time := offset + (float64(i) * stepSize)
		times = append(times, time)
	}
	return times
}

func (generator ffmpegGenerator) generateFingerprint(ctx context.Context, input, output string, params GenerateThumbnailParams) error {
	var source stashPHashSource
	if params.stashSource != nil {
		source = *params.stashSource
	} else {
		probed, err := probeStashPHashSource(ctx, generator.probeTool(), input)
		if err != nil {
			return err
		}
		source = probed
	}
	// The job's deadline leaves room for the thread-variance check; every
	// other source keeps the ordinary fingerprint budget.
	if params.fingerprintBudget > 0 && !threadVarianceChecked(source.layout) {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, params.fingerprintBudget)
		defer cancel()
	}
	// Every pass of this pHash runs at the same priority and shares one
	// fallback budget.
	generator.normalPriority = params.fingerprintNormalPriority
	generator.fallback = newSlowSeekFallback(params.slowSeekBudget)
	// A pHash always decodes on the CPU. A
	// matching hash would not prove the sampled pixels identical, so no
	// fingerprint frame grab ever uses a hardware decoder.
	generator = generator.softwarePHash()
	stashHash, err := generator.sampleStashVideoPHash(ctx, input, source)
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(perceptualFingerprintDocument{Version: perceptualFingerprintVersion,
		StashVideo: stashVideoFingerprintDocument{
			Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
			Value: fmt.Sprintf("%016x", stashHash), DurationMS: params.DurationMS,
		}})
	return os.WriteFile(output, payload, 0o600)
}

// probeTool is the FFprobe this generator reads sources with: its own, or the
// one beside its FFmpeg.
func (generator ffmpegGenerator) probeTool() string {
	if generator.probePath != "" {
		return generator.probePath
	}
	if dir, file := splitToolPath(generator.path); file == "ffmpeg" {
		return dir + "ffprobe"
	}
	return ""
}

func splitToolPath(path string) (string, string) {
	index := strings.LastIndex(path, "/")
	return path[:index+1], path[index+1:]
}

// forPHashSource is the generator a source's pHash frames are grabbed with:
// always a software one, whatever decoder the
// caller was given, so every grab path (the job, a graph probe, a speed
// sample) decodes on the CPU and computes Stash's values.
func (generator ffmpegGenerator) forPHashSource(videoLayout) (ffmpegGenerator, error) {
	return generator.softwarePHash(), nil
}

// softwarePHash is generator without any hardware decoder: its FFmpeg,
// FFprobe, priority and slow-seek budget only.
func (generator ffmpegGenerator) softwarePHash() ffmpegGenerator {
	return ffmpegGenerator{path: generator.path, probePath: generator.probeTool(),
		normalPriority: generator.normalPriority, fallback: generator.fallback}
}

// A one-thread admission already made the reference decode. In that case
// mediaexec gives both commands the same decoder, filter and encoder limits.
// Zero is FFmpeg's automatic mode, which still needs comparison.
func needsThreadComparison(ctx context.Context, layout videoLayout) bool {
	return threadVarianceChecked(layout) && mediaexec.ThreadLimit(ctx) != 1
}

func (generator ffmpegGenerator) sampleStashVideoPHash(ctx context.Context, input string, source stashPHashSource) (uint64, error) {
	configured, err := generator.forPHashSource(source.layout)
	if err != nil {
		return 0, err
	}
	generator = configured
	times := stashPHashFrameTimes(source.duration)
	frames, err := generator.stashPHashFrames(ctx, input, times)
	if err != nil {
		return 0, err
	}
	if generator.hwaccel == "" && needsThreadComparison(ctx, source.layout) {
		if err := generator.checkThreadVariance(ctx, input, times, frames); err != nil {
			return 0, err
		}
	}
	images := make([]image.Image, len(frames))
	for index, frame := range frames {
		images[index] = frame.image
	}
	montage, err := stashPHashMontage(images)
	if err != nil {
		return 0, err
	}
	hash, err := goimagehash.PerceptionHash(montage)
	if err != nil {
		return 0, fmt.Errorf("compute Stash pHash: %w", err)
	}
	return hash.GetHash(), nil
}

// stashPHashFrame is one decoded sample: its BMP bytes as FFmpeg wrote them,
// the decoded image, and whether it was grabbed with an accurate seek.
type stashPHashFrame struct {
	bmp      []byte
	image    image.Image
	slowSeek bool
}

// errStashFrameFailed marks a frame grab that Stash would also see fail:
// FFmpeg exited with an error or wrote no decodable image. Stash retries such
// a frame with an accurate seek; other failures, such as damage, are final.
var errStashFrameFailed = errors.New("Stash pHash frame grab failed")

// stashPHashFrames grabs the 25 Stash sample frames in montage order with
// Stash's result. Stash grabs them one by one with a fast seek and, at the
// first fast seek that fails, grabs that frame and every later one with an
// accurate seek. Velvet grabs in parallel, so it resolves the results in
// sample order: frames before the first retryable failure keep their fast
// seek, and a final failure among them (damage, a refused frame) fails the
// pHash; every fast-seek result and error from the first retryable failure
// on is discarded, because Stash would never have kept it, and those frames
// are grabbed again with an accurate seek, whose errors are final. A
// software accurate-seek pass runs within the generator's fallback budget:
// if it runs out first, the pHash is deferred (errFingerprintDeferred).
func (generator ffmpegGenerator) stashPHashFrames(ctx context.Context, input string, times []float64) ([]stashPHashFrame, error) {
	frames, errs := generator.grabStashPHashFrames(ctx, input, times, false, 0, stashPHashFrameConcurrency,
		func(int) bool { return true })
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	first := -1
	for index, err := range errs {
		if err == nil {
			continue
		}
		if !errors.Is(err, errStashFrameFailed) {
			return nil, fmt.Errorf("decode Stash pHash frame %d: %w", index, err)
		}
		first = index
		break
	}
	if first < 0 {
		return frames, nil
	}
	retryCtx, cancelRetry := generator.slowSeekContext(ctx, first, times[first])
	defer cancelRetry()
	retried, retryErrs := generator.grabStashPHashFrames(retryCtx, input, times, true, 0, stashPHashFrameConcurrency,
		func(index int) bool { return index >= first })
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	for index := first; index < len(times); index++ {
		if err := retryErrs[index]; err != nil {
			if deferred := generator.fallback.exhausted(ctx, retryCtx); deferred != nil {
				return nil, deferred
			}
			return nil, fmt.Errorf("decode Stash pHash frame %d: %w", index, err)
		}
		frames[index] = retried[index]
	}
	return frames, nil
}

// errFingerprintDeferred marks a pHash deferred because its software
// accurate-seek fallback ran past its budget. Nothing is stored and nothing
// is said about the source: it is fingerprint_deferred_slow_seek, which the
// repair pass retries after a long backoff, never damage.
var errFingerprintDeferred = errors.New("pHash deferred")

// errSlowSeekBudget is the cause of a fallback context that ran out.
var errSlowSeekBudget = errors.New("the accurate-seek fallback ran past its budget")

// errSlowSeekStarved is the cause of a fallback context that never got a
// meaningful share of its budget (minimumFallbackShare).
var errSlowSeekStarved = errors.New("too little of the job's time was left for the accurate-seek fallback")

// errFallbackStarved marks a pHash whose fallback started with less than
// its minimum share: fingerprint_fallback_starved, retried at once and on
// the short ladder, because running out of so little time says nothing
// about how slow the fallback is. Service.Run defers the pHash instead once
// it is starved fallbackStarvationLimit attempts in a row, as a file whose
// fast-seek pass always leaves too little time would otherwise be retried
// on the short ladder forever.
var errFallbackStarved = errors.New("pHash fallback starved")

// fallbackStarvationLimit is how many attempts in a row may be starved
// before the pHash is deferred onto the long ladder.
const fallbackStarvationLimit = 3

// minimumFallbackShare is the least time, or the whole budget if that is
// shorter, a fallback must have when it starts for running out to count as
// a slow fallback. A fallback that starts with less, in the last moments of
// the job, never runs (errFallbackStarved).
const minimumFallbackShare = time.Minute

// slowSeekDeadlineMargin is how long before the enclosing deadline (the
// fingerprint budget or the job's) a fallback ends at the latest, so its
// grabs are killed and the pHash deferred while the job can still record
// it: a killed FFmpeg gets up to twice killedCommandGrace to exit.
const slowSeekDeadlineMargin = 15 * time.Second

// slowSeekFallback is the time budget of one pHash's software accurate-seek
// fallback. Stash grabs a frame whose fast seek failed, and every later one,
// with -ss after -i, which decodes everything from the start of the file:
// on a damaged 8K VR file one such grab used 90 CPU-minutes in 11. The
// budget starts when the first software accurate-seek pass of the pHash
// starts, and every later one (the thread-variance check's, the software
// confirmation of a hardware pass) shares its deadline, which never falls
// later than slowSeekDeadlineMargin before the enclosing deadline. A pass
// still running when it ends is killed and the pHash deferred. A pass that
// finishes in time keeps every frame it decoded, so nothing about the value
// changes; a GPU pass has no fallback budget (its decode is not the CPU's,
// and the breaker judges it at the job's deadline).
type slowSeekFallback struct {
	budget time.Duration

	mu       sync.Mutex
	started  time.Time
	deadline time.Time
	// starved records a fallback that started with less than its minimum
	// share; left is the job's time it had then.
	starved bool
	left    time.Duration
	// frame and seconds are the sample whose failed fast seek started the
	// fallback.
	frame   int
	seconds float64
}

func newSlowSeekFallback(budget time.Duration) *slowSeekFallback {
	if budget <= 0 {
		budget = config.DefaultFingerprintSlowSeekBudget
	}
	return &slowSeekFallback{budget: budget}
}

// slowSeekContext is the context of an accurate-seek pass started by the
// failed fast seek of the sample frame at seconds: within the fallback
// budget for a software generator that has one, else ctx.
func (generator ffmpegGenerator) slowSeekContext(ctx context.Context, frame int, seconds float64) (context.Context,
	context.CancelFunc) {
	if generator.hwaccel != "" || generator.fallback == nil {
		return context.WithCancel(ctx)
	}
	return generator.fallback.context(ctx, frame, seconds)
}

func (fallback *slowSeekFallback) context(ctx context.Context, frame int, seconds float64) (context.Context,
	context.CancelFunc) {
	fallback.mu.Lock()
	if fallback.started.IsZero() {
		fallback.started = time.Now()
		fallback.deadline = fallback.started.Add(fallback.budget)
		if enclosing, ok := ctx.Deadline(); ok && enclosing.Add(-slowSeekDeadlineMargin).Before(fallback.deadline) {
			fallback.deadline = enclosing.Add(-slowSeekDeadlineMargin)
			fallback.left = enclosing.Sub(fallback.started)
		}
		fallback.starved = fallback.deadline.Sub(fallback.started) < min(fallback.budget, minimumFallbackShare)
		fallback.frame, fallback.seconds = frame, seconds
	}
	deadline, starved := fallback.deadline, fallback.starved
	fallback.mu.Unlock()
	if starved {
		passCtx, cancel := context.WithCancelCause(ctx)
		cancel(errSlowSeekStarved)
		return passCtx, func() {}
	}
	return context.WithDeadlineCause(ctx, deadline, errSlowSeekBudget)
}

// exhausted is the error of a fallback pass whose context, passCtx, ended
// on the fallback's own account while ctx is still live, else nil: the
// deferral when the budget ran out, or an ordinary timeout when the
// fallback never had its minimum share. Both name the sample that started
// the fallback and the time it really had.
func (fallback *slowSeekFallback) exhausted(ctx, passCtx context.Context) error {
	if fallback == nil || ctx.Err() != nil {
		return nil
	}
	cause := context.Cause(passCtx)
	fallback.mu.Lock()
	defer fallback.mu.Unlock()
	switch {
	case errors.Is(cause, errSlowSeekStarved):
		return fmt.Errorf("%w: frame %d at %s failed its fast seek with only %s of the job's time left, too little for "+
			"the accurate-seek fallback", errFallbackStarved, fallback.frame, formatSeconds(fallback.seconds),
			roundForMessage(fallback.left))
	case errors.Is(cause, errSlowSeekBudget):
		return fmt.Errorf("%w: frame %d at %s failed its fast seek and the accurate-seek fallback ran past its %s budget",
			errFingerprintDeferred, fallback.frame, formatSeconds(fallback.seconds),
			roundForMessage(fallback.deadline.Sub(fallback.started)))
	}
	return nil
}

// roundForMessage rounds a duration for an error message: to the second
// from a minute up, else to a tenth of a second.
func roundForMessage(duration time.Duration) time.Duration {
	if duration >= time.Minute {
		return duration.Round(time.Second)
	}
	return max(0, duration.Round(100*time.Millisecond))
}

// Only background reads from the original Ceph mount compete with playback.
// A local staged copy keeps the CPU-based parallelism.
func cephStartupDelay(ctx context.Context, input string) func() time.Duration {
	budget, _ := ctx.Value(backgroundBudgetKey{}).(*BackgroundBudget)
	if budget == nil || budget.StartupRemaining == nil {
		return nil
	}
	if !sourceroot.IsCephPath(input) {
		return nil
	}
	return budget.StartupRemaining
}

// Wait once per sample so repeated playback starts cannot starve a job.
func waitForPlayback(ctx context.Context, remaining func() time.Duration) error {
	if remaining != nil {
		if delay := remaining(); delay > 0 {
			timer := time.NewTimer(delay)
			defer timer.Stop()
			select {
			case <-ctx.Done():
			case <-timer.C:
			}
		}
	}
	return ctx.Err()
}

// grabStashPHashFrames grabs the selected frames at most concurrency at a
// time and returns every result and error by sample index. Results are
// resolved in sample order, so once a frame fails, no later frame can change
// the outcome: their grabs are stopped and never started, which keeps a
// damaged or unreadable file from decoding all 25 samples. A failure never
// stops an earlier frame's grab.
func (generator ffmpegGenerator) grabStashPHashFrames(ctx context.Context, input string, times []float64,
	slowSeek bool, threads, concurrency int, selected func(int) bool) ([]stashPHashFrame, []error) {
	if allotment, ok := ctx.Value(cpuAllotmentKey{}).(int); ok {
		perFrame := mediaexec.ThreadLimit(ctx)
		if threads > 0 {
			perFrame = min(threads, perFrame)
		}
		concurrency = min(concurrency, max(1, allotment/perFrame))
	}
	delay := cephStartupDelay(ctx, input)
	if delay != nil {
		// Eight simultaneous random seeks can saturate the mount before
		// playback starts. Limit the variance pass even between launches.
		concurrency = min(concurrency, 4)
	}
	frames := make([]stashPHashFrame, len(times))
	errs := make([]error, len(times))
	contexts := make([]context.Context, len(times))
	cancels := make([]context.CancelFunc, len(times))
	for index := range times {
		contexts[index], cancels[index] = context.WithCancel(ctx)
		defer cancels[index]()
	}
	var mutex sync.Mutex
	failedAt := len(times)
	stopAfter := func(index int) {
		mutex.Lock()
		defer mutex.Unlock()
		if index >= failedAt {
			return
		}
		failedAt = index
		for later := index + 1; later < len(times); later++ {
			cancels[later]()
		}
	}
	slots := make(chan struct{}, max(1, concurrency))
	var group sync.WaitGroup
	for index, seconds := range times {
		if !selected(index) {
			continue
		}
		// Admit samples in seek order. A failure can only invalidate up to
		// concurrency-1 speculative grabs, even when the scheduler is busy.
		grabCtx := contexts[index]
		select {
		case slots <- struct{}{}:
		case <-grabCtx.Done():
			errs[index] = grabCtx.Err()
			continue
		}
		group.Add(1)
		go func() {
			defer group.Done()
			defer func() { <-slots }()
			release, err := acquireFrameRead(grabCtx, delay)
			if err != nil {
				errs[index] = err
				return
			}
			defer release()
			frames[index], errs[index] = generator.grabStashPHashFrame(grabCtx, input, seconds, slowSeek, threads)
			if errs[index] != nil && ctx.Err() == nil && !errors.Is(errs[index], context.Canceled) {
				stopAfter(index)
			}
		}()
	}
	group.Wait()
	return frames, errs
}

// grabStashPHashFrame grabs one sample. A hardware grab with a fast seek
// runs under the stall timer (decodeWatch): one still running when it fires
// is killed and trips the breaker. An accurate seek decodes from the start of
// the file, so no fixed time tells its stall from its work: it keeps the
// job's deadline and trips the breaker if that kills it. A hardware grab that
// stalls, or that would start while the breaker is open, fails with
// errHardwareDecodeStalled, which is never an error of the sample: the pass
// ends, so no pHash mixes GPU and CPU frames, and Service.Run ends the
// attempt for a retry admitted as software.
func (generator ffmpegGenerator) grabStashPHashFrame(ctx context.Context, input string, seconds float64,
	slowSeek bool, threads int) (stashPHashFrame, error) {
	what := "pHash frame grab at " + formatSeconds(seconds)
	watch := generator.hardwareWatch(what, hardwarestall.OperationFingerprint, !slowSeek)
	if err := generator.launchRefused(ctx, what); err != nil {
		return stashPHashFrame{}, err
	}
	return generator.runStashPHashFrameGrab(ctx, input, seconds, slowSeek, threads, watch)
}

// runStashPHashFrameGrab runs one grab under watch. It returns
// errHardwareDecodeStalled only for a stalled grab while ctx is live.
func (generator ffmpegGenerator) runStashPHashFrameGrab(ctx context.Context, input string, seconds float64,
	slowSeek bool, threads int, watch decodeWatch) (stashPHashFrame, error) {
	stdout := &boundedCommandBuffer{limit: 8 << 20}
	stderr := &boundedCommandBuffer{limit: 64 << 10}
	stalled, runErr := watch.run(ctx, func(runCtx context.Context) *exec.Cmd {
		command := generator.frameGrabCommand(runCtx, stashPHashFrameArgs(generator, input, seconds, slowSeek, threads))
		command.Stdout, command.Stderr = stdout, stderr
		return command
	})
	// A process killed for the deadline, a cancellation or a stall can leave
	// a damage line behind; it is a timeout or a stall, never damage.
	if ctx.Err() != nil {
		return stashPHashFrame{}, ctx.Err()
	}
	if stalled {
		return stashPHashFrame{}, stalledDecodeError("pHash frame grab at "+formatSeconds(seconds), watch.breaker.timeout())
	}
	if errors.Is(runErr, errHardwareDecodeError) {
		// A GPU decode error is hang evidence, never damage.
		return stashPHashFrame{}, runErr
	}
	if report := streamDamageReport(stderr.String()); report != "" {
		// FFmpeg decodes forward from the keyframe before the sample, so the
		// damage lies somewhere in that GOP, not necessarily at the sample.
		return stashPHashFrame{}, fmt.Errorf("%w: decoder error within the GOP decoded for the sample at %ss: %s",
			errMediaDamaged, strconv.FormatFloat(seconds, 'f', 3, 64), report)
	}
	if runErr != nil {
		return stashPHashFrame{}, fmt.Errorf("%w: extract frame: %w: %s", errStashFrameFailed, runErr,
			strings.TrimSpace(stderr.String()))
	}
	payload := stdout.Bytes()
	configuration, _, err := image.DecodeConfig(bytes.NewReader(payload))
	if err != nil {
		return stashPHashFrame{}, fmt.Errorf("%w: decode frame: %w", errStashFrameFailed, err)
	}
	if !validStashPHashFrameDimensions(configuration.Width, configuration.Height) {
		return stashPHashFrame{}, errors.New("Stash pHash frame dimensions are invalid")
	}
	decoded, _, err := image.Decode(bytes.NewReader(payload))
	if err != nil {
		return stashPHashFrame{}, fmt.Errorf("%w: decode frame: %w", errStashFrameFailed, err)
	}
	return stashPHashFrame{bmp: bytes.Clone(payload), image: decoded, slowSeek: slowSeek}, nil
}

// checkThreadVariance decodes every sample again with one decoder thread,
// with the seek Stash kept for that frame. The source is damaged only when
// both decodes returned a frame and their bytes differ, or when the
// one-thread decode itself reports bitstream damage. Any other failure of
// the one-thread decode (a launch or read error, an OOM kill, the deadline)
// says nothing about the source and is returned unchanged. The accurate-seek
// grabs run within the pHash's fallback budget, and its end defers the
// pHash (errFingerprintDeferred), whatever the frames compared so far.
func (generator ffmpegGenerator) checkThreadVariance(ctx context.Context, input string, times []float64,
	frames []stashPHashFrame) error {
	for _, slowSeek := range []bool{false, true} {
		if err := generator.checkThreadVariancePass(ctx, input, times, frames, slowSeek); err != nil {
			return err
		}
	}
	return nil
}

// checkThreadVariancePass decodes again, with one thread, the samples Stash
// kept with the given seek.
func (generator ffmpegGenerator) checkThreadVariancePass(ctx context.Context, input string, times []float64,
	frames []stashPHashFrame, slowSeek bool) error {
	first := slices.IndexFunc(frames, func(frame stashPHashFrame) bool { return frame.slowSeek == slowSeek })
	if first < 0 {
		return nil
	}
	passCtx, cancel := ctx, context.CancelFunc(func() {})
	if slowSeek {
		passCtx, cancel = generator.slowSeekContext(ctx, first, times[first])
	}
	defer cancel()
	single, errs := generator.grabStashPHashFrames(passCtx, input, times, slowSeek, 1, threadVarianceConcurrency,
		func(index int) bool { return frames[index].slowSeek == slowSeek })
	if ctx.Err() != nil {
		return ctx.Err()
	}
	for index, err := range errs {
		if err != nil {
			if deferred := generator.fallback.exhausted(ctx, passCtx); deferred != nil {
				return deferred
			}
			return fmt.Errorf("decode Stash pHash frame %d with one thread: %w", index, err)
		}
	}
	for index, frame := range single {
		if frames[index].slowSeek != slowSeek {
			continue
		}
		if !bytes.Equal(frame.bmp, frames[index].bmp) {
			return fmt.Errorf("%w: the frame decoded for the sample at %ss differs between one and the default "+
				"number of decoder threads", errMediaDamaged, strconv.FormatFloat(times[index], 'f', 3, 64))
		}
	}
	return nil
}

// stashPHashFrameArgs grabs one frame as Stash's ScreenshotTime does: a fast
// seek puts -ss before -i and an accurate seek after it. threads above zero
// adds -threads for the thread-variance check; Stash passes none. It decodes
// on the CPU, whatever generator it is given.
func stashPHashFrameArgs(_ ffmpegGenerator, input string, seconds float64, slowSeek bool, threads int) []string {
	arguments := []string{"-v", "error", "-y"}
	filter := fmt.Sprintf("scale=%d:-2", stashPHashWidth)
	if threads > 0 {
		arguments = append(arguments, "-threads", strconv.Itoa(threads))
	}
	// Stash writes the seek time with fmt.Sprint (pkg/ffmpeg/options.go Seek).
	seek := []string{"-ss", fmt.Sprint(seconds)}
	if !slowSeek {
		arguments = append(arguments, seek...)
	}
	arguments = append(arguments, "-i", input)
	if slowSeek {
		arguments = append(arguments, seek...)
	}
	return append(arguments, "-frames:v", "1", "-vf", filter, "-c:v", "bmp", "-f", "rawvideo", "-")
}
