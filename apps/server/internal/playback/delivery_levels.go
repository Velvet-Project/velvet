package playback

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// Delivery rules here cover the frame-rate filter and the profile and level arguments, plus validation of the resulting package.

// deliveryLimitFilters is the filter a conversion's frame-rate limit adds
// (fps); empty for a copy, no limit, or VAAPI, which takes -r instead.
func deliveryLimitFilters(plan transcode.Plan, executor string, gpuFrames bool) []string {
	filter, _ := transcode.LiveOutputLimitsFor(plan, executor, gpuFrames)
	if filter == "" {
		return nil
	}
	return []string{filter}
}

// deliveryLevelArguments are the encoder arguments a conversion adds: the output rate of frames on the GPU, and the codec's profile, level and sample entry.
func deliveryLevelArguments(plan transcode.Plan, executor string, gpuFrames bool) []string {
	_, arguments := transcode.LiveOutputLimitsFor(plan, executor, gpuFrames)
	return arguments
}

// deliveryAudioArguments size an AAC conversion to the plan's audio budget.
func deliveryAudioArguments(plan transcode.Plan) []string {
	if plan.Audio.Action != transcode.ActionTranscode || plan.ExpectedAudioBitrate <= 0 {
		return nil
	}
	return []string{"-b:a", strconv.FormatInt(plan.ExpectedAudioBitrate, 10)}
}

// validateDeliveredMedia checks what a package really delivers, beyond its
// stream graph:
//   - a conversion's produced H.264 level against the client's ceiling (a
//     stream above it, or with no measurable level, fails the attempt so a
//     hardware encoder falls back to software);
//   - the measured bitrate of its media against the plan's budget, for video
//     and audio-only conversions alike. The first fragments fail only when
//     two segments each run at twice the budget (one heavy keyframe segment
//     holds publication for one more segment instead); a complete package
//     fails over 125%.
//
// An overshoot found only after the package was published does not stop a
// viewer who is watching: the package is served but not cached. The
// encoder is remembered for the conversion's envelope only when the
// overshoot is confirmed: two consecutive 20 s windows of published media
// each over 125% (checkRunningBitrate, while it is delivered, so an encode
// abandoned before it finishes is remembered as well), or the twice-the-
// budget start above. The window path needs 40 s of published media, so a
// shorter package is never remembered by it (only left uncached); the
// early path, two first segments at twice the budget, can remember a short
// one. Only the producer's first publication runs the early path: a viewer
// joining a published encode never does.
func (service *DeliveryService) validateDeliveredMedia(ctx context.Context, root string,
	session storage.PlaybackSession, probeDuration time.Duration) error {
	plan := playbackStreamPlan(session)
	if plan.Video.Action == transcode.ActionTranscode && (plan.LevelCeiling != "" || plan.OutputLevel != "") {
		level, err := probeHLSLevel(ctx, service.config.FFprobePath, root)
		if err != nil {
			level = 0
		}
		if err := deliveredLevelWithin(plan, level); err != nil {
			return err
		}
	}
	if !budgetMeasured(plan) {
		return nil
	}
	segments, err := measureHLSSegments(root)
	if err != nil {
		return err
	}
	if probeDuration != 0 {
		return deliveredEarlyBitrateWithin(plan, segments)
	}
	bytes, seconds := totalHLSMedia(segments)
	err = deliveredBitrateWithin(plan, bytes, seconds)
	mark := loadStageMark(root)
	if mark == nil {
		return err
	}
	if !mark.isPublished() {
		// Never published (the first publication was still held, or the
		// encode outran it): the live first-fragment rule applies to its
		// first two segments exactly as it would have at the first
		// publication. Both over twice the budget fail the attempt and
		// remember the encoder, whatever the average; otherwise the average
		// decides as for any complete package.
		var early *earlyOvershootError
		if overshoot := deliveredEarlyBitrateWithin(plan, segments[:min(2, len(segments))]); errors.As(overshoot, &early) {
			service.rememberStageOvershoot(ctx, mark, session, plan, overshoot)
			return overshoot
		}
		return err
	}
	// Published: a viewer may be watching. Serve it; never cache an
	// overshoot; remember the encoder only for a confirmed one.
	if err != nil {
		mark.setUncacheable()
	}
	service.observeBitrateWindows(ctx, mark, session, plan, segments)
	return nil
}

// budgetMeasured reports whether a plan's delivered bitrate is held to its
// budget: every video conversion, and an audio-only one with a budget.
func budgetMeasured(plan transcode.Plan) bool {
	return plan.Video.Action == transcode.ActionTranscode || plan.BitrateBudget > 0
}

// overshootTolerance is how far over its budget delivered media may run;
// overshootWindow is the published media one bitrate window covers, and
// overshootConfirmations how many consecutive windows over the tolerance
// confirm an overshoot worth remembering: one window can be a burst.
const (
	overshootTolerance     = 1.25
	overshootWindow        = 20.0 // seconds
	overshootConfirmations = 2
)

// checkRunningBitrate follows a published package's bitrate while it is
// still being encoded, each time a new segment is published. A window over
// 125% of the budget leaves the package uncached; two consecutive ones
// remember the encoder at once, so a viewer who leaves before the end still
// spares the next play the same overshoot.
func (service *DeliveryService) checkRunningBitrate(ctx context.Context, root string,
	session storage.PlaybackSession) {
	plan := playbackStreamPlan(session)
	mark := loadStageMark(root)
	if mark == nil || !mark.isPublished() || !budgetMeasured(plan) || transcode.DeliveredBitrateLimit(plan) <= 0 {
		return
	}
	segments, err := measureHLSSegments(root)
	if err != nil || !mark.newSegments(len(segments)) {
		return
	}
	service.observeBitrateWindows(ctx, mark, session, plan, segments)
}

// observeBitrateWindows judges every complete window of published media not
// judged yet, and remembers the encoder once an overshoot is confirmed.
func (service *DeliveryService) observeBitrateWindows(ctx context.Context, mark *stageMark,
	session storage.PlaybackSession, plan transcode.Plan, segments []hlsSegment) {
	limit := transcode.DeliveredBitrateLimit(plan)
	if limit <= 0 {
		return
	}
	if confirmed := mark.judgeWindows(segments, float64(limit)*overshootTolerance); confirmed {
		service.rememberStageOvershoot(ctx, mark, session, plan,
			fmt.Errorf("%d consecutive %.0f s windows over %.0f%% of the %d bit/s budget", overshootConfirmations,
				overshootWindow, overshootTolerance*100, limit))
	}
}

// rememberEarlyOvershoot remembers the encoder whose first segments ran at
// twice the budget; the attempt itself fails over to software.
func (service *DeliveryService) rememberEarlyOvershoot(ctx context.Context, root string,
	session storage.PlaybackSession, overshoot error) {
	if mark := loadStageMark(root); mark != nil {
		service.rememberStageOvershoot(ctx, mark, session, playbackStreamPlan(session), overshoot)
	}
}

// rememberStageOvershoot remembers, once per package, the encoder that wrote
// it.
func (service *DeliveryService) rememberStageOvershoot(ctx context.Context, mark *stageMark,
	session storage.PlaybackSession, plan transcode.Plan, overshoot error) {
	executor, first := mark.claimMemory()
	if !first {
		return
	}
	slog.Warn("playback package exceeds its bitrate budget", "session", session.ID, "executor", executor,
		"error", overshoot)
	service.rememberOvershoot(ctx, session, plan, executor)
}

// errEarlyBitrateUndecided holds a first publication whose only segment runs
// at twice the budget: a heavy keyframe (a large VR IDR) can do that alone,
// so the next segment decides.
var errEarlyBitrateUndecided = errors.New("first segment over twice the budget; waiting for the next")

// deliveredEarlyBitrateWithin judges the first segments of a package before
// anything is published: two segments each over twice the budget fail the
// attempt (an encoder ignoring its rate control); one such segment alone
// waits for the next (errEarlyBitrateUndecided).
func deliveredEarlyBitrateWithin(plan transcode.Plan, segments []hlsSegment) error {
	limit := float64(transcode.DeliveredBitrateLimit(plan))
	if limit <= 0 {
		return nil
	}
	over := 0
	for _, segment := range segments {
		if segment.seconds > 0 && float64(segment.bytes*8)/segment.seconds > limit*2 {
			over++
		}
	}
	switch {
	case over >= 2:
		return &earlyOvershootError{err: fmt.Errorf("%d HLS segments run at twice the %.0f bit/s budget", over, limit)}
	case over == 1 && len(segments) == 1:
		return errEarlyBitrateUndecided
	}
	return nil
}

// earlyOvershootError is first fragments at twice the budget.
type earlyOvershootError struct{ err error }

func (err *earlyOvershootError) Error() string { return err.err.Error() }

func (err *earlyOvershootError) Unwrap() error { return err.err }

// rememberOvershoot records, for 7 days (storage.EncoderMemoryLifetime),
// that the hardware encoder which produced the package overshot the budget
// for the conversion's envelope,
// in the encoder memory (an executor device key in the direct-play failure
// table), so the next plan of that envelope encodes in software. A software
// fallback's output never blames the planned hardware encoder, and a plan
// without an envelope (an uninspected source) is never remembered.
func (service *DeliveryService) rememberOvershoot(ctx context.Context, session storage.PlaybackSession,
	plan transcode.Plan, executor string) {
	memory, ok := service.repository.(DirectPlayMemory)
	key, shaped := parseEncodeEnvelope(plan.EncodeEnvelope)
	if !ok || !shaped || executor == "" || executor == "software" || executor != session.Executor {
		return
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := memory.RecordDirectPlayFailure(recordCtx, storage.EncoderMemoryOwnerDigest,
		executorDeviceKey(executor, session.ExecutorDevice), key, ReasonExecutorOvershoot, time.Now()); err != nil {
		slog.Warn("remember encoder bitrate overshoot", "executor", executor, "error", err)
	}
}

// stageMarks follow one package's staging directory while it is encoded:
// which executor wrote it, whether a viewer may already be watching it,
// whether it overshot after that (served, never cached), its bitrate
// windows, and whether its encoder was already remembered. The entry lives
// from the first encode until the package work ends (forgetStage).
var stageMarks sync.Map

type stageMark struct {
	mu                     sync.Mutex
	executor               string
	published, uncacheable bool
	remembered             bool
	// segments is how many segments the running check has seen; windowNext
	// is the first segment of the next bitrate window, and overStreak how
	// many consecutive windows were over the tolerance.
	segments, windowNext, overStreak int
}

// noteStageExecutor starts, or updates, a stage's marks for an encode.
func noteStageExecutor(root, executor string) {
	value, _ := stageMarks.LoadOrStore(root, &stageMark{})
	mark := value.(*stageMark)
	mark.mu.Lock()
	mark.executor = executor
	mark.mu.Unlock()
}

func loadStageMark(root string) *stageMark {
	if value, ok := stageMarks.Load(root); ok {
		return value.(*stageMark)
	}
	return nil
}

// markStagePublished notes that a viewer may be watching the stage's
// package. A cached package was never encoded here and has no marks.
func markStagePublished(root string) {
	if mark := loadStageMark(root); mark != nil {
		mark.mu.Lock()
		mark.published = true
		mark.mu.Unlock()
	}
}

func (mark *stageMark) isPublished() bool {
	mark.mu.Lock()
	defer mark.mu.Unlock()
	return mark.published
}

func (mark *stageMark) setUncacheable() {
	mark.mu.Lock()
	defer mark.mu.Unlock()
	mark.uncacheable = true
}

// newSegments reports whether the stage has segments the running check has
// not seen: the check runs per published segment, not per poll.
func (mark *stageMark) newSegments(count int) bool {
	mark.mu.Lock()
	defer mark.mu.Unlock()
	if count <= mark.segments {
		return false
	}
	mark.segments = count
	return true
}

// judgeWindows judges each complete window (overshootWindow seconds of
// segments) not judged yet against limit. A window over it makes the package
// uncacheable; overshootConfirmations consecutive ones confirm the
// overshoot, reported once true.
func (mark *stageMark) judgeWindows(segments []hlsSegment, limit float64) bool {
	mark.mu.Lock()
	defer mark.mu.Unlock()
	confirmed := false
	for {
		var bytes int64
		var seconds float64
		end := mark.windowNext
		for end < len(segments) && seconds < overshootWindow {
			bytes += segments[end].bytes
			seconds += segments[end].seconds
			end++
		}
		if seconds < overshootWindow {
			return confirmed
		}
		mark.windowNext = end
		if float64(bytes*8)/seconds > limit {
			mark.uncacheable = true
			mark.overStreak++
			confirmed = confirmed || mark.overStreak >= overshootConfirmations
		} else {
			mark.overStreak = 0
		}
	}
}

func (mark *stageMark) executorName() string {
	mark.mu.Lock()
	defer mark.mu.Unlock()
	return mark.executor
}

// claimMemory returns the stage's executor, and true only the first time:
// one package remembers its encoder once.
func (mark *stageMark) claimMemory() (string, bool) {
	mark.mu.Lock()
	defer mark.mu.Unlock()
	first := !mark.remembered
	mark.remembered = true
	return mark.executor, first
}

// takeStageUncacheable reports whether the package must not be cached.
func takeStageUncacheable(root string) bool {
	mark := loadStageMark(root)
	if mark == nil {
		return false
	}
	mark.mu.Lock()
	defer mark.mu.Unlock()
	return mark.uncacheable
}

// forgetStage drops a stage's marks when its package work ends.
func forgetStage(root string) {
	stageMarks.Delete(root)
}

// outputValidationError is a failed check of an encode's own output (its
// playlist and segment shape, stream graph, level, bitrate): the attempt
// failed, not a viewer. A viewer's own cancellation or I/O is never one.
type outputValidationError struct{ err error }

func (err *outputValidationError) Error() string { return err.err.Error() }

func (err *outputValidationError) Unwrap() error { return err.err }

// deliveredLevelWithin fails a conversion whose measured level_idc is above
// the client's ceiling or could not be measured.
func deliveredLevelWithin(plan transcode.Plan, measured int64) error {
	if transcode.OutputLevelWithin(plan, measured) {
		return nil
	}
	codec := "H.264"
	if transcode.HEVCOutput(plan) {
		codec = "HEVC"
	}
	if measured <= 0 {
		return fmt.Errorf("HLS output %s level could not be measured", codec)
	}
	return fmt.Errorf("HLS output %s level %d exceeds the client's level %s", codec, measured, plan.LevelCeiling)
}

// deliveredBitrateWithin compares a package's measured media bitrate (all
// streams, copied audio included) with the plan's limit plus 25%. A plan
// that has a limit and a package that cannot be measured fails: an unproven
// total is not a pass.
func deliveredBitrateWithin(plan transcode.Plan, bytes int64, seconds float64) error {
	limit := transcode.DeliveredBitrateLimit(plan)
	if limit <= 0 {
		return nil
	}
	if bytes <= 0 || seconds <= 0 {
		return errors.New("HLS output bitrate could not be measured")
	}
	measured := float64(bytes*8) / seconds
	if measured > float64(limit)*overshootTolerance {
		return fmt.Errorf("HLS output measures %.0f bit/s, over the %d bit/s budget", measured, limit)
	}
	return nil
}

// measureHLSMedia sums the bytes and EXTINF durations of the media segments
// media.m3u8 lists (the init segment holds no media). FFprobe's container
// bit_rate on the playlist describes the playlist text, not the media. A
// segment given as an EXT-X-BYTERANGE counts only its range.
func measureHLSMedia(root string) (int64, float64, error) {
	segments, err := measureHLSSegments(root)
	if err != nil {
		return 0, 0, err
	}
	bytes, seconds := totalHLSMedia(segments)
	return bytes, seconds, nil
}

// hlsSegment is one media segment's bytes and EXTINF duration.
type hlsSegment struct {
	bytes   int64
	seconds float64
}

func totalHLSMedia(segments []hlsSegment) (int64, float64) {
	var bytes int64
	var seconds float64
	for _, segment := range segments {
		bytes += segment.bytes
		seconds += segment.seconds
	}
	return bytes, seconds
}

// measureHLSSegments lists the media segments media.m3u8 names, with their
// bytes (a segment given as an EXT-X-BYTERANGE counts only its range) and
// EXTINF durations. A byte range must be well formed and inside its file,
// and one without an offset must continue the previous media segment's
// range of the same file (RFC 8216 4.3.2.2).
func measureHLSSegments(root string) ([]hlsSegment, error) {
	file, err := os.Open(filepath.Join(root, "media.m3u8"))
	if err != nil {
		return nil, fmt.Errorf("read HLS playlist: %w", err)
	}
	defer file.Close()
	segments := make([]hlsSegment, 0, 64)
	var pending float64
	var subrange *hlsByteRange
	// previous is the previous media segment's file and, when it was a
	// sub-range, where that range ended.
	var previousFile string
	previousEnd := int64(-1)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			duration, err := hlsSegmentDuration(line)
			if err != nil {
				return nil, err
			}
			pending = duration
		case strings.HasPrefix(line, "#EXT-X-BYTERANGE:"):
			parsed, err := parseHLSByteRange(strings.TrimPrefix(line, "#EXT-X-BYTERANGE:"))
			if err != nil {
				return nil, err
			}
			subrange = &parsed
		case line == "" || strings.HasPrefix(line, "#"):
		default:
			if line != filepath.Base(line) {
				return nil, errors.New("unsafe HLS segment name")
			}
			info, err := os.Stat(filepath.Join(root, line))
			if err != nil {
				return nil, fmt.Errorf("measure HLS segment: %w", err)
			}
			segment := hlsSegment{bytes: info.Size(), seconds: pending}
			end := int64(-1)
			if subrange != nil {
				start := subrange.offset
				if !subrange.explicit {
					if previousFile != line || previousEnd < 0 {
						return nil, errors.New("HLS byte range without an offset does not continue the previous segment's file")
					}
					start = previousEnd
				}
				if subrange.length > info.Size() || start > info.Size()-subrange.length {
					return nil, errors.New("HLS byte range is outside its file")
				}
				segment.bytes, end = subrange.length, start+subrange.length
			}
			segments = append(segments, segment)
			previousFile, previousEnd = line, end
			pending, subrange = 0, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read HLS playlist: %w", err)
	}
	return segments, nil
}

// hlsByteRange is an EXT-X-BYTERANGE: a length, and an offset when given.
type hlsByteRange struct {
	length, offset int64
	explicit       bool
}

// hlsByteRangePattern is "<n>[@<o>]", decimal digits only.
var hlsByteRangePattern = regexp.MustCompile(`^([0-9]{1,18})(?:@([0-9]{1,18}))?$`)

func parseHLSByteRange(value string) (hlsByteRange, error) {
	match := hlsByteRangePattern.FindStringSubmatch(strings.TrimSpace(value))
	if match == nil {
		return hlsByteRange{}, errors.New("invalid HLS byte range")
	}
	length, _ := strconv.ParseInt(match[1], 10, 64)
	if length <= 0 {
		return hlsByteRange{}, errors.New("invalid HLS byte range")
	}
	parsed := hlsByteRange{length: length}
	if match[2] != "" {
		parsed.offset, _ = strconv.ParseInt(match[2], 10, 64)
		parsed.explicit = true
	}
	return parsed, nil
}

// probeHLSLevel reads the video level_idc of a package through its
// playlist; FFprobe reports -99 for the fMP4 init segment alone. An HLS
// probe lists the stream under its program.
func probeHLSLevel(ctx context.Context, ffprobe, root string) (int64, error) {
	if _, err := os.Stat(filepath.Join(root, "init.mp4")); err != nil {
		return 0, fmt.Errorf("probe HLS level: %w", err)
	}
	command := mediaexec.FFprobe(ctx, ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries",
		"stream=level", "-of", "json", filepath.Join(root, "media.m3u8"))
	output, err := command.Output()
	if err != nil {
		return 0, fmt.Errorf("probe HLS level: %w", err)
	}
	type levelStream struct {
		Level int64 `json:"level"`
	}
	var probe struct {
		Programs []struct {
			Streams []levelStream `json:"streams"`
		} `json:"programs"`
		Streams []levelStream `json:"streams"`
	}
	if err := json.Unmarshal(output, &probe); err != nil {
		return 0, fmt.Errorf("probe HLS level: %w", err)
	}
	streams := probe.Streams
	for _, program := range probe.Programs {
		streams = append(streams, program.Streams...)
	}
	for _, stream := range streams {
		if stream.Level > 0 {
			return stream.Level, nil
		}
	}
	return 0, errors.New("probe HLS level: no level")
}
