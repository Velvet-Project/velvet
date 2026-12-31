package playback

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// On-demand VOD delivery (DeliveryConfig.VOD).
//
// A transcoded stream session publishes a complete VOD playlist up front:
// every segment of the whole duration on a fixed grid, with ENDLIST. Segments
// are encoded on demand. A request for one not made yet waits while the
// encoder catches up, or, when it is far from the encoder, restarts FFmpeg at
// that segment. Each run seeks its input to the segment (-ss, -copyts,
// -start_at_zero, -avoid_negative_ts disabled), numbers its files from it
// (-start_number) and forces keyframes at that interval from its first frame, so its
// segments carry scene time and land on the listed indexes. Runs write to
// their own directory; complete segments are linked into the stage, and the
// first one for an index wins. When every listed segment exists the stage
// holds an ordinary complete package.
//
// Copied video is on demand too once its keyframes are known
// (keyframe_index.go): each segment starts on a source keyframe, the first
// one 2 s or more after the segment before. Its runs cut a fragment at every
// keyframe, numbered by keyframe, so every run cuts the same fragments; a
// segment is its fragments joined.
//
// Only video transcodes or copies with converted or no audio are eligible
// (copied audio keeps packets from before a seek), from seekable containers,
// for stream sessions. Everything else keeps the growing EVENT playlist.

const (
	// vodFarSegments is the most a request may be ahead of the encoder and
	// still wait for it: 12 s of media. Farther, or behind the run, restarts.
	// The window is smaller when the encode is slow (seekWindowLocked).
	vodFarSegments = 6
	// vodSeekSegments is the window before the run's speed is known.
	vodSeekSegments = 2
	// vodRestartCost is about what a restart costs a viewer: a request the
	// encoder reaches sooner waits for it.
	vodRestartCost = 3 * time.Second
	// vodBusyWindow is how recently another viewer of the same encode must
	// have requested from the current run for a far seek not to restart it.
	vodBusyWindow = 10 * time.Second
	// vodMaxSegments bounds a playlist (5 hours); longer titles keep EVENT.
	vodMaxSegments = 9000
	// vodTailMarginMS is the shortest last segment: a shorter tail joins the
	// segment before it, so the listed last segment always has frames.
	vodTailMarginMS = 500
	// vodStartTolerance bounds how far a run's first segment may start from
	// its listed time.
	vodStartTolerance = time.Second
	// vodStopAll asks the current run to stop with nothing left to encode.
	vodStopAll = -2
)

// vodThrottleAhead stops a run this far ahead of every viewer (5 min);
// vodResumeWithin starts the next once a viewer is this close (1 min). Tests
// shorten them.
var (
	vodThrottleAhead = 150
	vodResumeWithin  = 30
)

// vodSegmentWait bounds one request's wait, under common player timeouts
// (8 s); then 503 with Retry-After.
var vodSegmentWait = 6 * time.Second

var (
	// ErrSegmentUnknown: the resource is not a pending on-demand segment.
	ErrSegmentUnknown = errors.New("not a pending on-demand segment")
	// ErrSegmentPending: the segment is still being encoded; ask again.
	ErrSegmentPending = errors.New("on-demand segment is still being encoded")
	// ErrSegmentBusy: another viewer is watching from the same encode, so a
	// far seek cannot restart it; the client starts a new session there.
	ErrSegmentBusy = errors.New("another viewer is using the encode")
	// ErrSegmentBeyondEnd: the media ends before the segment.
	ErrSegmentBeyondEnd = errors.New("on-demand segment lies beyond the media")

	errVODRestart = errors.New("on-demand encoder restart")

	errVODIFramesIncomplete = errors.New("on-demand package is not complete")
)

// vodLayout lists the duration in milliseconds of each segment of a title of
// durationMS: 2 s each, the remainder in the last one.
func vodLayout(durationMS int64) []int64 {
	return gridLayout(durationMS, segmentMS)
}

func gridCount(durationMS, step int64) int64 {
	if durationMS <= 0 {
		return 0
	}
	count := int64(1)
	if durationMS > vodTailMarginMS {
		count = (durationMS-vodTailMarginMS)/step + 1
	}
	if count > vodMaxSegments {
		return 0
	}
	return count
}

func gridLayout(durationMS, step int64) []int64 {
	count := gridCount(durationMS, step)
	if count == 0 {
		return nil
	}
	layout := make([]int64, count)
	for index := range layout {
		layout[index] = step
	}
	layout[count-1] = durationMS - step*(count-1)
	return layout
}

// vodPlan is a runner's layout: each segment's duration and start (ms) and,
// for copied video, the keyframe times and each segment's first keyframe
// index (then the keyframe count).
type vodPlan struct {
	durations, starts []int64
	keyframes         []int64
	parts             []int
	// index is the cached index the keyframes came from.
	index *keyframeEntry
}

// vodLeadInMS is the latest a copy's first keyframe may come (video starting
// after audio): the first segment still starts at 0 and holds the lead-in.
const vodLeadInMS = 500

// vodGridPlan is a transcode's layout on a fixed grid.
func vodGridPlan(durationMS int64) vodPlan {
	return transcodeGrid(durationMS, segmentMS)
}

func transcodeGrid(durationMS, step int64) vodPlan {
	plan := vodPlan{durations: gridLayout(durationMS, step)}
	for index := range plan.durations {
		plan.starts = append(plan.starts, int64(index)*step)
	}
	return plan
}

// vodKeyframePlan groups a copied video's keyframes (ms from the start,
// rising, the first within vodLeadInMS) into segments: the next starts at the first
// keyframe 2 s or more after the current one's start. A short tail joins the
// segment before.
func vodKeyframePlan(keyframes []int64, durationMS int64) (vodPlan, bool) {
	if len(keyframes) == 0 || keyframes[0] < 0 || keyframes[0] > vodLeadInMS || keyframes[len(keyframes)-1] >= durationMS ||
		int64(len(keyframes)) > durationMS/keyframeMinAverageMS+1 {
		return vodPlan{}, false
	}
	plan := vodPlan{keyframes: keyframes, starts: []int64{0}, parts: []int{0}}
	for index, at := range keyframes {
		if index > 0 && at <= keyframes[index-1] {
			return vodPlan{}, false
		}
		if at-plan.starts[len(plan.starts)-1] >= segmentMS && durationMS-at >= vodTailMarginMS {
			plan.starts, plan.parts = append(plan.starts, at), append(plan.parts, index)
		}
	}
	if len(plan.starts) > vodMaxSegments {
		return vodPlan{}, false
	}
	plan.parts = append(plan.parts, len(keyframes))
	for index, at := range plan.starts {
		end := durationMS
		if index+1 < len(plan.starts) {
			end = plan.starts[index+1]
		}
		plan.durations = append(plan.durations, end-at)
	}
	return plan, true
}

// vodUnseekable are containers whose seeks may land after the target
// (no index): a run there would not start where its playlist says.
var vodUnseekable = map[string]bool{".ts": true, ".m2ts": true, ".mts": true, ".m2t": true, ".tp": true,
	".trp": true, ".vob": true, ".mpg": true, ".mpeg": true, ".mpe": true, ".m2v": true, ".evo": true, ".dat": true}

// vodEligible reports whether session is delivered on demand from input.
func (service *DeliveryService) vodEligible(session storage.PlaybackSession, input string) bool {
	if !service.config.VOD || session.Purpose == storage.PlaybackPurposeDownload {
		return false
	}
	plan := playbackStreamPlan(session)
	return (plan.Video.Action == transcode.ActionTranscode || copiesVideo(plan)) &&
		plan.Audio.Action != transcode.ActionCopy && len(vodLayout(plan.ExpectedDurationMS)) > 0 &&
		!vodUnseekable[strings.ToLower(filepath.Ext(input))]
}

// Tall video can cost as much to encode as a large VR frame. Use the
// delivered dimensions so a cropped or scaled output is classified correctly.
func portraitOutput(plan transcode.Plan) bool {
	return plan.ExpectedWidth > 0 && plan.ExpectedHeight > plan.ExpectedWidth
}

// High-resolution flat sources also benefit from early index reads and
// prompt publication on the one-second grid.
func shortGridOutput(plan transcode.Plan, immersive bool) bool {
	return immersive || portraitOutput(plan) || plan.ExpectedWidth >= 3840
}

func fastStartSource(plan transcode.Plan, immersive bool) bool {
	return shortGridOutput(plan, immersive) || plan.SourceWidth >= 3840
}

// Keep resume seeks and the encoder on the same grid without allocating
// a playlist during session planning. Workers retain the standard grid.
func (service *DeliveryService) transcodeStep(plan transcode.Plan, executor string, immersive bool) int64 {
	short := executor == "software" || executor == "qsv" || (executor == "vaapi" && shortGridOutput(plan, immersive))
	if service.config.VOD && service.config.Remote == nil && short &&
		max(plan.SourceWidth, plan.SourceHeight, plan.ExpectedWidth, plan.ExpectedHeight) >= 1920 &&
		gridCount(plan.ExpectedDurationMS, 1000) > 0 {
		return 1000
	}
	return segmentMS
}

// vodPlanFor is an eligible session's layout: a fixed grid for a transcode,
// the source's keyframes for copied video (false while they are unknown).
// Copied video is eligible only when its audio converts anyway, so a copied-
// audio session never reads an index it could not use.
func (service *DeliveryService) vodPlanFor(ctx context.Context, session storage.PlaybackSession,
	input string) (vodPlan, bool) {
	if !service.vodEligible(session, input) {
		return vodPlan{}, false
	}
	plan := playbackStreamPlan(session)
	if !copiesVideo(plan) {
		step := service.transcodeStep(plan, session.Executor, SessionImmersive(session))
		return transcodeGrid(plan.ExpectedDurationMS, step), true
	}
	entry := service.sourceKeyframes(ctx, input, false)
	if entry == nil {
		// Another container is read whole once a viewer loads the session,
		// never for a client's warm session; it serves the sessions after.
		cancel := service.config.Demand.OnViewed(session.ID, func() { service.sourceKeyframes(ctx, input, true) })
		context.AfterFunc(ctx, cancel)
		return vodPlan{}, false
	}
	layout, ok := vodKeyframePlan(entry.keyframes, plan.ExpectedDurationMS)
	layout.index = entry
	return layout, ok
}

func vodSegmentName(index int) string { return fmt.Sprintf("segment-%06d.m4s", index) }

// vodSegmentIndex is the index in a run's segment file name.
func vodSegmentIndex(name string) (int, bool) {
	value, ok := strings.CutPrefix(name, "segment-")
	if !ok {
		return 0, false
	}
	value, ok = strings.CutSuffix(value, ".m4s")
	if !ok || len(value) != 6 {
		return 0, false
	}
	index, err := strconv.Atoi(value)
	return index, err == nil && index >= 0
}

// vodRunner drives one package's on-demand encode. The producer goroutine
// collects and runs; HTTP requests read and ask under mu.
type vodRunner struct {
	stage        string
	sourceDigest string
	openingHint  <-chan struct{}
	layout       []int64
	// starts are the segments' start times (ms); keyframes and parts are a
	// copy's (vodPlan), nil for a transcode.
	starts    []int64
	keyframes []int64
	parts     []int
	index     *keyframeEntry
	// first is where the first run starts (the session's start position).
	first int

	mu       sync.Mutex
	produced []bool
	actual   []float64
	// tail are produced segments past the listed ones, kept for the cache.
	tail []vodTailSegment
	// end is how many listed segments exist: fewer when the media ended
	// early.
	end     int
	initSig []byte
	run     vodRun
	// want is a restart target, vodStopAll, or -1.
	want    int
	changed chan struct{}
	// seek wakes the producer, including while queued. want is authoritative.
	seek chan struct{}
	// Wake the local playlist probe only for real, outstanding HTTP reads.
	edge    chan struct{}
	reading atomic.Int32
	closed  bool
	viewers map[string]*vodViewer
	demand  map[string]vodDemand
	// positions are the viewers' segment requests (nil: none known).
	positions *DemandTracker
	// idle ends a paused run whose viewers asked for nothing for this long.
	idle time.Duration
	// throttled is set when a run stopped ahead of its viewers.
	throttled    bool
	waiters      *atomic.Int32
	queuedStarts *atomic.Int32
	slot         *encoderSlot
	decoder      *vodDecoder
	// A pressure pause can be inside the usual resume window. Only new
	// demand can wake it, including requests during FFmpeg shutdown.
	yieldedAt time.Time
	now       func() time.Time
}

type vodRun struct {
	start, next int
	dir         string
	began       time.Time
	// checked is set once the run's first segment start was checked.
	checked bool
}

type vodTailSegment struct {
	name     string
	duration float64
}

// vodViewer is one session's opaque segment IDs and what it has published.
type vodViewer struct {
	ids              map[string]int
	published        []bool
	openingPublished time.Time
}

type vodDemand struct {
	index int
	at    time.Time
}

// A shared runner can have viewers starting at different positions.
func vodStartIndex(starts []int64, startMS int64) int {
	return max(sort.Search(len(starts), func(index int) bool {
		return starts[index] > startMS
	})-1, 0)
}

func newVODRunner(stage string, session storage.PlaybackSession, plan vodPlan, positions *DemandTracker) *vodRunner {
	layout := plan.durations
	first := vodStartIndex(plan.starts, session.StartPositionMS)
	return &vodRunner{stage: stage, layout: layout, starts: plan.starts, keyframes: plan.keyframes, parts: plan.parts,
		index: plan.index,
		first: first, produced: make([]bool, len(layout)),
		actual: make([]float64, len(layout)), end: len(layout), want: -1, changed: make(chan struct{}), seek: make(chan struct{}, 1), edge: make(chan struct{}, 1),
		viewers: map[string]*vodViewer{}, demand: map[string]vodDemand{}, positions: positions, now: time.Now}
}

// reset forgets an attempt that published nothing (a software retry).
func (vod *vodRunner) reset() {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	vod.produced, vod.actual = make([]bool, len(vod.layout)), make([]float64, len(vod.layout))
	vod.tail, vod.end, vod.initSig, vod.run, vod.want = nil, len(vod.layout), nil, vodRun{}, -1
	vod.viewers = map[string]*vodViewer{}
	vod.notifyLocked()
}

func (vod *vodRunner) notifyLocked() {
	close(vod.changed)
	vod.changed = make(chan struct{})
}

func (vod *vodRunner) notify() {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	vod.notifyLocked()
}

// close wakes every waiter for good: the encode ended.
func (vod *vodRunner) close() {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	vod.closed = true
	vod.notifyLocked()
}

func (vod *vodRunner) runDir() string {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	return vod.run.dir
}

func (vod *vodRunner) beginRun(start int, dir string) {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	vod.yieldedAt = time.Time{}
	vod.run = vodRun{start: start, next: start, dir: dir, began: vod.now()}
}

// endRun closes the current run; produced reports whether it wrote any
// segment. A run that reached the end of its input without one means the
// media ends before its start.
func (vod *vodRunner) endRun(reachedEnd bool) {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	if reachedEnd && vod.run.next == vod.run.start && vod.run.start < vod.end {
		vod.end = vod.run.start
	}
	vod.run.dir = ""
	vod.notifyLocked()
}

// shouldStop reports whether the current run must stop: for a restart, or
// because it is far ahead, or because a queued viewer needs an idle slot.
func (vod *vodRunner) shouldStop() bool {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	if vod.want != -1 {
		return true
	}
	// Without viewer positions nothing is known to be ahead.
	if vod.positions == nil || vod.run.dir == "" {
		return false
	}
	if vod.run.next > vod.headLocked()+vod.window(vodThrottleAhead) {
		vod.throttled = true
		return true
	}
	// Active clients can keep asking for segments faster than the quiet
	// interval. Let queued starts borrow the slot once we have a cushion
	// beyond even the furthest request. Keep the existing quiet path for
	// idle clients and decoder-only pressure.
	decoderRequested := vod.decoder != nil && vod.decoder.waiters.Load() > 0
	encoderRequested := vod.waiters != nil && vod.waiters.Load() > 0
	if decoderRequested || encoderRequested {
		now := vod.now()
		quiet := vod.quietLocked(now)
		if (decoderRequested && quiet) || (encoderRequested && (quiet || vod.bufferedForHandoffLocked()) && vod.slot.reserveHandoff()) {
			vod.yieldedAt = now
			vod.throttled = true
			return true
		}
	}
	return false
}

const vodResumeCushionMS = 8_000

// Give each restarted encoder a useful batch of work, even when the
// viewer is still consuming the previous batch. Use media time for copies
// with variable segment lengths.
func (vod *vodRunner) bufferedForHandoffLocked() bool {
	// For an unstarted viewer, hand off as soon as the current viewer
	// has the full reacquisition cushion. Keep longer batches for refills.
	target := int64(12_000)
	cold := vod.queuedStarts != nil && vod.queuedStarts.Load() > 0
	if cold {
		target = vodResumeCushionMS
	} else if vod.queuedStarts != nil && vod.now().Sub(vod.run.began) < 3*time.Second {
		// Fast encoders can refill in larger batches. Fall back to the
		// regular threshold before a queued viewer runs out of cushion.
		target = 24_000
	}
	next := vod.run.next
	if next >= len(vod.starts) || next < vod.run.start+2 || vod.starts[next]-vod.starts[vod.run.start] < target {
		return false
	}
	head := vod.headLocked()
	ahead := vod.bufferedFromLocked(head, next)
	return ahead >= target || (cold && ahead >= target-2000 && ahead+vod.openingCreditLocked(head) >= target)
}

// A sequential startup burst can put the request head ahead of playback.
// Leave the current request out, budget for 2x playback and always keep at
// least six seconds server-side. Shared or restarted runs get no credit.
func (vod *vodRunner) openingCreditLocked(head int) int64 {
	if vod.run.start != vod.first || len(vod.viewers) != 1 {
		return 0
	}
	for id, viewer := range vod.viewers {
		if head <= vod.first || head >= vod.run.next || viewer.openingPublished.IsZero() || !vod.positions.sequentialOpening(id, vod.first, head) {
			return 0
		}
		elapsed := vod.now().Sub(viewer.openingPublished)
		if elapsed < 0 || elapsed > 5*time.Second {
			return 0
		}
		for i := vod.first; i <= head; i++ {
			if !vod.produced[i] || !viewer.published[i] {
				return 0
			}
		}
		return max(0, min(2000, vod.starts[head]-vod.starts[vod.first]-2*elapsed.Milliseconds()))
	}
	return 0
}

// Count contiguous output across runs, but never bridge a seek hole.
// An outstanding request for missing media always takes precedence.
func (vod *vodRunner) bufferedAheadLocked(next int) int64 {
	return vod.bufferedFromLocked(vod.headLocked(), next)
}

func (vod *vodRunner) bufferedFromLocked(head, next int) int64 {
	if next <= head+1 || next >= len(vod.starts) {
		return 0
	}
	for _, d := range vod.demand {
		if !vod.produced[d.index] {
			return 0
		}
	}
	for i := head; i < next; i++ {
		if !vod.produced[i] {
			return 0
		}
	}
	return vod.starts[next] - vod.starts[head+1]
}

// Include requests still waiting for a segment, before it can be served.
func (vod *vodRunner) lastDemandLocked() time.Time {
	var last time.Time
	for id := range vod.viewers {
		if at, ok := vod.positions.lastActive(id); ok && at.After(last) {
			last = at
		}
		if at := vod.demand[id].at; at.After(last) {
			last = at
		}
	}
	return last
}

// takeThrottled reports and clears whether the last run stopped throttled.
func (vod *vodRunner) takeThrottled() bool {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	throttled := vod.throttled
	vod.throttled = false
	return throttled
}

// headLocked is the furthest segment a viewer asked for; the first segment
// before any asked.
func (vod *vodRunner) headLocked() int {
	head := vod.first
	for id := range vod.viewers {
		if sequence, ok := vod.positions.latestSegment(id); ok {
			head = max(head, sequence-1)
		}
	}
	for _, demand := range vod.demand {
		head = max(head, demand.index)
	}
	return head
}

// errVODIdle ends a paused run none of whose viewers asked for anything for its idle time.
var errVODIdle = errors.New("the paused on-demand run's viewers asked for nothing")

// defaultPausedIdle is DeliveryConfig.PausedIdle's default.
const defaultPausedIdle = 10 * time.Minute

// idleLocked reports whether no viewer asked for anything for vod.idle since
// paused or its latest request.
func (vod *vodRunner) idleLocked(paused time.Time) bool {
	if vod.idle <= 0 {
		return false
	}
	last := vod.lastDemandLocked()
	if last.Before(paused) {
		last = paused
	}
	return vod.now().Sub(last) >= vod.idle
}

// awaitDemand waits, after a throttled run, until a viewer is within
// vodResumeWithin of next or a seek asks for a restart.
func (vod *vodRunner) awaitDemand(ctx context.Context, next int) error {
	_, err := vod.awaitDemandOrWake(ctx, next, nil, vod.now())
	return err
}

// awaitDemandOrWake is awaitDemand that also returns, woken, when wake fires,
// and errVODIdle when none of its viewers asked for anything for vod.idle
// (counted from the pause, so a viewer that already left is not cut short).
func (vod *vodRunner) awaitDemandOrWake(ctx context.Context, next int, wake <-chan struct{}, paused time.Time) (woken bool, err error) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		vod.mu.Lock()
		ready := vod.want >= 0 || vod.closed
		if !ready {
			if vod.yieldedAt.IsZero() {
				ready = vod.headLocked() >= next-vod.window(vodResumeWithin)
			} else {
				// Leave eight seconds for reacquisition and FFmpeg startup.
				// Playlist refreshes alone need not restart a buffered run.
				ready = !vod.lastDemandLocked().Before(vod.yieldedAt) &&
					vod.bufferedAheadLocked(next) <= vodResumeCushionMS
			}
		}
		changed := vod.changed
		idle := !ready && vod.idleLocked(paused)
		vod.mu.Unlock()
		if ready {
			return false, nil
		}
		if idle {
			return false, errVODIdle
		}
		select {
		case <-changed:
		case <-vod.seek:
		case <-ticker.C:
		case <-wake:
			return true, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

func (vod *vodRunner) shortGrid() bool {
	return vod.parts == nil && len(vod.starts) > 1 && vod.starts[1] == 1000
}

// window scales the standard two-second segment counts to the same
// amount of media on a one-second grid. Copied video has variable lengths.
func (vod *vodRunner) window(count int) int {
	if vod.shortGrid() {
		return 2 * count
	}
	return count
}

// seekWindowLocked is how far past the encoder a request waits for it: as far
// as the run reaches within vodRestartCost at its speed so far, at most
// vodFarSegments; vodSeekSegments before two segments show the speed.
func (vod *vodRunner) seekWindowLocked(now time.Time) int {
	produced := vod.run.next - vod.run.start
	if vod.want >= 0 || vod.run.began.IsZero() || produced < 2 {
		return vod.window(vodSeekSegments)
	}
	perSegment := now.Sub(vod.run.began) / time.Duration(produced)
	if perSegment <= 0 {
		return vod.window(vodFarSegments)
	}
	return min(int(vodRestartCost/perSegment), vod.window(vodFarSegments))
}

// firstMissingLocked is the first listed segment not produced at or after
// from, wrapping to the start; false when every one exists.
func (vod *vodRunner) firstMissingLocked(from int) (int, bool) {
	for index := max(from, 0); index < vod.end; index++ {
		if !vod.produced[index] {
			return index, true
		}
	}
	for index := 0; index < min(from, vod.end); index++ {
		if !vod.produced[index] {
			return index, true
		}
	}
	return 0, false
}

// nextStart is where the next run starts: a requested restart, else the
// first missing segment after the last run; false when all exist.
func (vod *vodRunner) nextStart() (int, bool) {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	want := vod.want
	vod.want = -1
	if want >= 0 && want < vod.end && !vod.produced[want] {
		return want, true
	}
	return vod.firstMissingLocked(vod.run.next)
}

// complete reports whether every listed segment exists.
func (vod *vodRunner) complete() bool {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	_, missing := vod.firstMissingLocked(0)
	return !missing
}

// collect links the current run's complete segments into the stage (the
// first segment for an index wins) and asks the run to skip ahead once it
// reaches segments that already exist.
func (vod *vodRunner) collect() error {
	vod.mu.Lock()
	run := vod.run
	vod.mu.Unlock()
	if run.dir == "" {
		return nil
	}
	body, err := os.ReadFile(filepath.Join(run.dir, "media.m3u8"))
	if err != nil {
		return nil
	}
	var segments []vodFragment
	duration := 0.0
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			duration, err = hlsSegmentDuration(line)
			if err != nil {
				return outputInvalid(err)
			}
		case line != "" && !strings.HasPrefix(line, "#"):
			index, ok := vodSegmentIndex(line)
			if !ok || index < run.start || vod.parts != nil && index < vod.parts[run.start] {
				return outputInvalid(errors.New("on-demand run wrote an unexpected segment"))
			}
			segments = append(segments, vodFragment{index, line, duration})
		}
	}
	if vod.parts != nil {
		if segments, err = vod.groupFragments(run, segments); err != nil {
			return vod.indexMismatch(err)
		}
	}
	if len(segments) == 0 {
		return nil
	}
	initPath := filepath.Join(run.dir, "init.mp4")
	signature, err := initSignature(initPath)
	if err != nil {
		return outputInvalid(fmt.Errorf("on-demand run init: %w", err))
	}
	vod.mu.Lock()
	known := vod.initSig
	vod.mu.Unlock()
	if known == nil {
		if err := linkNew(initPath, filepath.Join(vod.stage, "init.mp4")); err != nil {
			return err
		}
	} else if !bytes.Equal(known, signature) {
		// Its segments would need another init the static playlist cannot
		// name: the client starts a new session at its position.
		return fmt.Errorf("%w: an on-demand run produced a different init", ErrRestartRequired)
	}
	if !run.checked && run.start > 0 {
		// A seek that landed elsewhere (an unindexed file) would list
		// segments at the wrong time.
		first := filepath.Join(run.dir, segments[0].name)
		want := float64(vod.starts[run.start]) / 1000
		if started, err := segmentVideoStart(initPath, first); err == nil &&
			math.Abs(started-want) > vod.startTolerance(run.start) {
			return vod.indexMismatch(fmt.Errorf("%w: an on-demand run started at %.3f s instead of %.3f s",
				ErrRestartRequired, started, want))
		}
	}
	added := false
	vod.mu.Lock()
	defer vod.mu.Unlock()
	if vod.initSig == nil {
		vod.initSig = signature
	}
	if vod.run.dir == run.dir {
		vod.run.checked = true
	}
	for _, segment := range segments {
		if vod.run.dir == run.dir && segment.index+1 > vod.run.next {
			vod.run.next = segment.index + 1
		}
		if segment.index >= len(vod.layout) {
			if segment.index == len(vod.layout)+len(vod.tail) {
				if err := linkNew(filepath.Join(run.dir, segment.name), filepath.Join(vod.stage, segment.name)); err != nil {
					return err
				}
				vod.tail = append(vod.tail, vodTailSegment{name: segment.name, duration: segment.duration})
			}
			continue
		}
		if vod.produced[segment.index] {
			continue
		}
		stageName := vodSegmentName(segment.index)
		if err := linkNew(filepath.Join(run.dir, segment.name), filepath.Join(vod.stage, stageName)); err != nil {
			return err
		}
		vod.produced[segment.index], vod.actual[segment.index] = true, segment.duration
		added = true
	}
	if vod.run.dir == run.dir && vod.want == -1 && vod.run.next < vod.end && vod.produced[vod.run.next] {
		// The run reached segments an earlier run made: skip to the next gap.
		if next, ok := vod.firstMissingLocked(vod.run.next); ok {
			vod.want = next
		} else {
			vod.want = vodStopAll
		}
	}
	if added {
		vod.notifyLocked()
	}
	return nil
}

// vodFragment is a segment, or a copy's keyframe fragment, a run listed.
type vodFragment struct {
	index    int
	name     string
	duration float64
}

// groupFragments turns a copy run's keyframe fragments, listed in order from
// its first segment's, into its complete segments: a lone fragment as it is,
// several joined into one file in the run directory. A fragment that is not
// its keyframe's (an index that differs from the run) needs a new session.
func (vod *vodRunner) groupFragments(run vodRun, fragments []vodFragment) ([]vodFragment, error) {
	base := vod.parts[run.start]
	for offset, fragment := range fragments {
		keyframe := base + offset
		if fragment.index != keyframe || keyframe >= len(vod.keyframes) {
			return nil, fmt.Errorf("%w: an on-demand run's keyframes differ from the index", ErrRestartRequired)
		}
		// The last one may end the title anywhere near its listed end.
		if keyframe+1 < len(vod.keyframes) &&
			math.Abs(fragment.duration-float64(vod.keyframes[keyframe+1]-vod.keyframes[keyframe])/1000) > 0.1 {
			return nil, fmt.Errorf("%w: an on-demand run's keyframe %d lasts %.3f s", ErrRestartRequired,
				keyframe, fragment.duration)
		}
	}
	var segments []vodFragment
	for index := run.start; index < len(vod.layout) && vod.parts[index+1]-base <= len(fragments); index++ {
		group := fragments[vod.parts[index]-base : vod.parts[index+1]-base]
		segment := vodFragment{index: index, name: group[0].name}
		names := make([]string, 0, len(group))
		for _, fragment := range group {
			segment.duration += fragment.duration
			names = append(names, fragment.name)
		}
		if len(names) > 1 {
			segment.name = "joined-" + vodSegmentName(index)
			if err := joinFragments(run.dir, segment.name, names); err != nil {
				return nil, fmt.Errorf("join on-demand fragments: %w", err)
			}
		}
		segments = append(segments, segment)
	}
	return segments, nil
}

// joinFragments writes name in dir once: the first fragment's styp, then
// every fragment's moof and mdat boxes (their sidx would index only one).
func joinFragments(dir, name string, fragments []string) error {
	target := filepath.Join(dir, name)
	if _, err := os.Stat(target); err == nil {
		return nil
	}
	var joined []byte
	for index, fragment := range fragments {
		body, err := os.ReadFile(filepath.Join(dir, fragment))
		if err != nil {
			return err
		}
		boxes, err := mp4Children(body)
		if err != nil {
			return err
		}
		for at, box := range boxes {
			end := len(body)
			if at+1 < len(boxes) {
				end = boxes[at+1].start
			}
			if box.kind == "moof" || box.kind == "mdat" || box.kind == "styp" && index == 0 {
				joined = append(joined, body[box.start:end]...)
			}
		}
	}
	if err := os.WriteFile(target+".tmp", joined, 0o640); err != nil {
		return err
	}
	return os.Rename(target+".tmp", target)
}

// indexMismatch marks a copy's index unusable when a run disagreed with it
// (err is ErrRestartRequired): later sessions of the file keep EVENT.
func (vod *vodRunner) indexMismatch(err error) error {
	if vod.index != nil && errors.Is(err, ErrRestartRequired) {
		vod.index.unusable.Store(true)
	}
	return err
}

// startTolerance bounds how far a run's first segment may start from its
// listed time: a second, and for a copy under half the way to a neighboring
// keyframe, so a seek that landed on another keyframe is caught.
func (vod *vodRunner) startTolerance(index int) float64 {
	tolerance := vodStartTolerance.Seconds()
	if vod.parts == nil {
		return tolerance
	}
	keyframe := vod.parts[index]
	if keyframe > 0 {
		tolerance = min(tolerance, float64(vod.keyframes[keyframe]-vod.keyframes[keyframe-1])/2000)
	}
	if keyframe+1 < len(vod.keyframes) {
		tolerance = min(tolerance, float64(vod.keyframes[keyframe+1]-vod.keyframes[keyframe])/2000)
	}
	return tolerance
}

// linkNew links from to a new to; an existing to is kept.
func linkNew(from, to string) error {
	if err := os.Link(from, to); err != nil && !os.IsExist(err) {
		return fmt.Errorf("collect on-demand segment: %w", err)
	}
	return nil
}

// stagePlaylist writes the stage's media.m3u8 once every listed segment
// exists: an ordinary complete package with FFmpeg's durations.
func (vod *vodRunner) stagePlaylist() error {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	if _, missing := vod.firstMissingLocked(0); missing || vod.end == 0 {
		return outputInvalid(errors.New("on-demand package is incomplete"))
	}
	target := 1.0
	for index := range vod.end {
		target = max(target, vod.actual[index])
	}
	for _, segment := range vod.tail {
		target = max(target, segment.duration)
	}
	var playlist strings.Builder
	fmt.Fprintf(&playlist, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:0\n"+
		"#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-MAP:URI=\"init.mp4\"\n", int64(math.Round(target)))
	for index := range vod.end {
		fmt.Fprintf(&playlist, "#EXTINF:%.6f,\n%s\n", vod.actual[index], vodSegmentName(index))
	}
	if vod.end == len(vod.layout) {
		for _, segment := range vod.tail {
			fmt.Fprintf(&playlist, "#EXTINF:%.6f,\n%s\n", segment.duration, segment.name)
		}
	}
	playlist.WriteString("#EXT-X-ENDLIST\n")
	return os.WriteFile(filepath.Join(vod.stage, "media.m3u8"), []byte(playlist.String()), 0o640)
}

// viewer is session's segment index, created on its first publication with
// IDs from names (stage name to opaque resource).
func (vod *vodRunner) viewer(sessionID string, names map[string]namedPlaybackResource) *vodViewer {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	if viewer := vod.viewers[sessionID]; viewer != nil {
		return viewer
	}
	viewer := &vodViewer{ids: make(map[string]int, len(vod.layout)), published: make([]bool, len(vod.layout))}
	for index := range vod.layout {
		viewer.ids[names[vodSegmentName(index)].id] = index
	}
	vod.viewers[sessionID] = viewer
	return viewer
}

// pending lists the produced segments session has not published (all
// produced ones when all is set), and whether every listed one exists.
func (vod *vodRunner) pending(sessionID string, all bool) ([]int, bool) {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	viewer := vod.viewers[sessionID]
	var indexes []int
	for index := range vod.end {
		if vod.produced[index] && (all || viewer == nil || !viewer.published[index]) {
			indexes = append(indexes, index)
		}
	}
	_, missing := vod.firstMissingLocked(0)
	return indexes, !missing
}

// producedSegments are the produced segments' sizes in stage and listed
// durations, for the master's bandwidth.
func (vod *vodRunner) producedSegments(stage string) []hlsSegment {
	vod.mu.Lock()
	indexes := make([]int, 0, len(vod.produced))
	for index, done := range vod.produced {
		if done && index < len(vod.layout) {
			indexes = append(indexes, index)
		}
	}
	vod.mu.Unlock()
	segments := make([]hlsSegment, 0, len(indexes))
	for _, index := range indexes {
		if info, err := os.Stat(filepath.Join(stage, vodSegmentName(index))); err == nil {
			segments = append(segments, hlsSegment{bytes: info.Size(), seconds: float64(vod.layout[index]) / 1000})
		}
	}
	return segments
}

func (vod *vodRunner) markPublished(sessionID string, indexes []int) {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	if viewer := vod.viewers[sessionID]; viewer != nil {
		for _, index := range indexes {
			if index == vod.first && !viewer.published[index] {
				viewer.openingPublished = vod.now()
			}
			viewer.published[index] = true
		}
	}
	vod.notifyLocked()
}

// drop forgets a viewer that left.
func (vod *vodRunner) drop(sessionID string) {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	delete(vod.viewers, sessionID)
	delete(vod.demand, sessionID)
}

// indexOf is the segment index of session's resource, if it is one.
func (vod *vodRunner) indexOf(sessionID, resourceID string) (int, bool) {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	viewer := vod.viewers[sessionID]
	if viewer == nil {
		return 0, false
	}
	index, ok := viewer.ids[resourceID]
	return index, ok
}

// request decides what session's request for index needs: ready (it is
// published), or a channel that changes when it may be; a far request
// restarts the encoder there.
func (vod *vodRunner) request(sessionID string, index int, now time.Time) (bool, <-chan struct{}, error) {
	vod.mu.Lock()
	defer vod.mu.Unlock()
	viewer := vod.viewers[sessionID]
	if viewer == nil || vod.closed && !viewer.published[index] {
		return false, nil, ErrSegmentUnknown
	}
	if viewer.published[index] {
		return true, nil, nil
	}
	if index >= vod.end {
		return false, nil, ErrSegmentBeyondEnd
	}
	vod.demand[sessionID] = vodDemand{index: index, at: now}
	if vod.produced[index] {
		return false, vod.changed, nil
	}
	start, next := vod.run.start, vod.run.next
	if vod.want >= 0 {
		start, next = vod.want, vod.want
	}
	if index >= start && index <= next+vod.seekWindowLocked(now) {
		return false, vod.changed, nil
	}
	for id, demand := range vod.demand {
		if id != sessionID && now.Sub(demand.at) <= vodBusyWindow && demand.index >= start &&
			demand.index <= next+vod.window(vodFarSegments) {
			return false, nil, ErrSegmentBusy
		}
	}
	vod.want = index
	select {
	case vod.seek <- struct{}{}:
	default:
	}
	return false, vod.changed, nil
}

// Sample slow requests without adding lock contention to an expired wait.
func (vod *vodRunner) segmentProgress(index int) (string, int) {
	if !vod.mu.TryLock() {
		return "busy", -1
	}
	defer vod.mu.Unlock()
	next := vod.run.next
	switch {
	case index >= 0 && index < len(vod.produced) && vod.produced[index]:
		return "produced", next
	case vod.want >= 0:
		return "seeking", next
	case vod.run.dir == "":
		return "between_runs", next
	default:
		return "encoding", next
	}
}

// AwaitSegment waits until the on-demand segment resourceID of sessionID is
// published, restarting the encoder at it when it is far. It returns nil
// once the segment can be read, ErrSegmentPending after vodSegmentWait,
// ErrSegmentBusy when another viewer holds the encoder, ErrSegmentBeyondEnd,
// or ErrSegmentUnknown when the resource is no pending segment.
func (service *DeliveryService) AwaitSegment(ctx context.Context, sessionID, resourceID string) error {
	if value, ok := service.cachedSessions.Load(sessionID); ok {
		return value.(*cachedPublication).await(ctx, resourceID)
	}
	value, ok := service.vodSessions.Load(sessionID)
	if !ok {
		return ErrSegmentUnknown
	}
	vod := value.(*vodRunner)
	index, ok := vod.indexOf(sessionID, resourceID)
	if !ok {
		return ErrSegmentUnknown
	}
	// A viewer waiting here waits at the encoder's edge (stall watch).
	service.config.Demand.SegmentRequested(sessionID, index+1)
	var waiting, timedOut bool
	timer := time.NewTimer(vodSegmentWait)
	defer timer.Stop()
	for {
		ready, changed, err := vod.request(sessionID, index, time.Now())
		if err != nil || ready {
			return err
		}
		if !waiting {
			waiting = true
			began := time.Now()
			if vod.reading.Add(1) == 1 {
				select {
				case vod.edge <- struct{}{}:
				default:
				}
			}
			defer func() {
				vod.reading.Add(-1)
				if elapsed := time.Since(began); elapsed >= time.Second {
					phase, next := vod.segmentProgress(index)
					slog.Info("playback segment waited for publication", "session_id", sessionID, "segment", index, "wait_ms", elapsed.Milliseconds(),
						"cancelled", ctx.Err() != nil, "timed_out", timedOut, "phase", phase, "next_segment", next)
				}
			}()
		}
		select {
		case <-changed:
		case <-timer.C:
			timedOut = true
			return ErrSegmentPending
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// vodPlaylist is session's static media playlist: every listed segment,
// ENDLIST, and the start position.
func vodPlaylist(sessionID string, layout []int64, startMS int64, initID string, segmentIDs []string) []string {
	prefix := "/api/v1/playback-sessions/" + sessionID + "/resources/"
	target := int64(2)
	for _, length := range layout {
		target = max(target, int64(math.Round(float64(length)/1000)))
	}
	lines := make([]string, 0, 2*len(layout)+10)
	lines = append(lines, "#EXTM3U", startTag(startMS), "#EXT-X-VERSION:7",
		"#EXT-X-TARGETDURATION:"+strconv.FormatInt(target, 10), "#EXT-X-MEDIA-SEQUENCE:0",
		"#EXT-X-PLAYLIST-TYPE:VOD", "#EXT-X-INDEPENDENT-SEGMENTS", `#EXT-X-MAP:URI="`+prefix+initID+`"`)
	for index, length := range layout {
		lines = append(lines, fmt.Sprintf("#EXTINF:%.3f,", float64(length)/1000), prefix+segmentIDs[index])
	}
	return append(lines, "#EXT-X-ENDLIST")
}

// vodIFrameLines is the media playlist the I-frame playlist of a complete
// on-demand package is built from, by stage names. Before every segment
// exists there is none: AVFoundation loads an I-frame playlist's EXT-X-GAP
// entries anyway (a 404 fails the item), and trick play past the end of a
// shorter one fails it too. Without one, it fast-forwards on full segments.
// It returns the lines and their init and segment stage names by line.
func vodIFrameLines(layout []int64, initURI string,
	segmentURI func(int) string) ([]string, map[int]string, map[int]string) {
	target := int64(2)
	for _, length := range layout {
		target = max(target, int64(math.Round(float64(length)/1000)))
	}
	lines := []string{"#EXTM3U", "#EXT-X-TARGETDURATION:" + strconv.FormatInt(target, 10), "#EXT-X-MEDIA-SEQUENCE:0",
		"#EXT-X-PLAYLIST-TYPE:VOD"}
	inits, segments := map[int]string{len(lines): "init.mp4"}, map[int]string{}
	lines = append(lines, `#EXT-X-MAP:URI="`+initURI+`"`)
	for index, length := range layout {
		lines = append(lines, fmt.Sprintf("#EXTINF:%.3f,", float64(length)/1000))
		segments[len(lines)] = vodSegmentName(index)
		lines = append(lines, segmentURI(index))
	}
	return append(lines, "#EXT-X-ENDLIST"), inits, segments
}

// initSignature is what must match between runs' inits: each track's
// timescale and sample description.
func initSignature(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(data) > iframeInitMaxBytes {
		return nil, errors.New("init segment is too large")
	}
	moov, ok := mp4Child(data, "moov")
	if !ok {
		return nil, errors.New("init segment has no moov")
	}
	traks, err := mp4Children(moov)
	if err != nil {
		return nil, err
	}
	var signature []byte
	for _, trak := range traks {
		if trak.kind != "trak" {
			continue
		}
		mdhd, ok := mp4Path(trak.payload, "mdia", "mdhd")
		stsd, described := mp4Path(trak.payload, "mdia", "minf", "stbl", "stsd")
		if !ok || !described {
			return nil, errors.New("init track is incomplete")
		}
		scale, err := mdhdTimescale(mdhd)
		if err != nil {
			return nil, err
		}
		signature = binary.BigEndian.AppendUint32(signature, scale)
		signature = append(signature, stsd...)
	}
	if signature == nil {
		return nil, errors.New("init segment has no tracks")
	}
	return signature, nil
}

func mdhdTimescale(mdhd []byte) (uint32, error) {
	offset := 12
	if len(mdhd) > 0 && mdhd[0] == 1 {
		offset = 20
	}
	if len(mdhd) < offset+4 {
		return 0, errors.New("mdhd is truncated")
	}
	return binary.BigEndian.Uint32(mdhd[offset:]), nil
}

// segmentVideoStart is the decode time, in seconds, of a segment's first
// video sample (its tfdt over the track's timescale).
func segmentVideoStart(initPath, segmentPath string) (float64, error) {
	track := parseInit(initPath).video
	if track.err != nil {
		return 0, track.err
	}
	data, err := os.ReadFile(initPath)
	if err != nil {
		return 0, err
	}
	moov, _ := mp4Child(data, "moov")
	traks, err := mp4Children(moov)
	if err != nil {
		return 0, err
	}
	var scale uint32
	for _, trak := range traks {
		tkhd, ok := mp4Child(trak.payload, "tkhd")
		if trak.kind != "trak" || !ok || len(tkhd) < 24 {
			continue
		}
		idOffset := 12
		if tkhd[0] == 1 {
			idOffset = 20
		}
		if binary.BigEndian.Uint32(tkhd[idOffset:]) != track.trackID {
			continue
		}
		mdhd, ok := mp4Path(trak.payload, "mdia", "mdhd")
		if !ok {
			break
		}
		if scale, err = mdhdTimescale(mdhd); err != nil {
			return 0, err
		}
	}
	if scale == 0 {
		return 0, errors.New("video track has no timescale")
	}
	segment, err := os.ReadFile(segmentPath)
	if err != nil {
		return 0, err
	}
	boxes, err := mp4Children(segment)
	if err != nil {
		return 0, err
	}
	for _, box := range boxes {
		if box.kind != "moof" {
			continue
		}
		trafs, err := mp4Children(box.payload)
		if err != nil {
			return 0, err
		}
		for _, traf := range trafs {
			tfhd, ok := mp4Child(traf.payload, "tfhd")
			if traf.kind != "traf" || !ok || len(tfhd) < 8 || binary.BigEndian.Uint32(tfhd[4:]) != track.trackID {
				continue
			}
			tfdt, ok := mp4Child(traf.payload, "tfdt")
			if !ok || len(tfdt) < 8 {
				return 0, errors.New("video fragment has no tfdt")
			}
			var decode int64
			if tfdt[0] == 1 && len(tfdt) >= 12 {
				decode = int64(binary.BigEndian.Uint64(tfdt[4:]))
			} else {
				decode = int64(binary.BigEndian.Uint32(tfdt[4:]))
			}
			return float64(decode) / float64(scale), nil
		}
		break
	}
	return 0, errors.New("segment has no video fragment")
}

// runVOD runs FFmpeg from the session's start, restarting where viewers
// need it, until every listed segment exists; then it writes the stage's
// complete playlist. Both slots are released while waiting for viewers.
func (service *DeliveryService) runVOD(ctx context.Context, watch ffmpegWatch, build func(int) ([]string, error)) error {
	vod := watch.publisher.vod
	start := vod.first
	for {
		arguments, err := build(start)
		if err != nil {
			return err
		}
		dir, err := os.MkdirTemp(watch.outputRoot, ".run-")
		if err != nil {
			return fmt.Errorf("create on-demand run directory: %w", err)
		}
		vod.beginRun(start, dir)
		run := watch
		run.outputRoot, run.base, run.vod = dir, start, vod
		runErr := service.superviseFFmpeg(ctx, arguments, run)
		collectErr := vod.collect()
		vod.endRun(runErr == nil)
		throttled := vod.takeThrottled()
		decoderPressure := vod.decoder != nil && vod.decoder.waiters.Load() > 0
		heldDecoder := false
		// Before publication a failed attempt may retry on the same slot.
		releasedEarly := throttled && watch.publisher.started && collectErr == nil && errors.Is(runErr, errVODRestart)
		if releasedEarly {
			// FFmpeg has exited and the output is staged. Let the next
			// viewer start during directory cleanup and final publication.
			heldDecoder = vod.releaseDecoder()
			watch.publisher.slot.release()
		}
		_ = os.RemoveAll(dir)
		if runErr != nil && !errors.Is(runErr, errVODRestart) {
			return runErr
		}
		if collectErr != nil {
			return collectErr
		}
		// The run's last segments reach viewers now, not after the final
		// checks of the whole package.
		if err := watch.publisher.publish(ctx, false); err != nil {
			return err
		}
		next, ok := vod.nextStart()
		if !ok {
			break
		}
		if throttled {
			message, reason := "on-demand playback run pauses ahead of its viewers", "ahead"
			if !vod.yieldedAt.IsZero() {
				message, reason = "on-demand playback run pauses", "encoder_pressure"
				if decoderPressure {
					reason = "decoder_pressure"
				}
			}
			slog.Info(message, "session", watch.session.ID, "segment", next, "reason", reason)
			catchUp := func() error {
				slog.Info("a viewer joined a paused on-demand run; it gets the segments made so far",
					"session", watch.session.ID, "segment", next)
				return watch.publisher.publish(ctx, false)
			}

			if !releasedEarly {
				heldDecoder = vod.releaseDecoder()
			}
			err := awaitDemandWithoutSlot(ctx, vod, watch.publisher.slot, next,
				watch.publisher.broadcast.joinSignal(), catchUp)
			if errors.Is(err, errVODIdle) {
				// Ends every viewer's session as a restart: one that comes back
				// resumes in a new session at its position.
				slog.Info("a paused on-demand run ends: its viewers asked for nothing",
					"session", watch.session.ID, "segment", next, "idle", vod.idle.String())
				if watch.publisher.broadcast.endIdle() {
					return ctx.Err()
				}
				return fmt.Errorf("%w: %w", ErrRestartRequired, err)
			}
			if err != nil {
				return err
			}
			if next, ok = vod.nextStart(); !ok {
				break
			}
			if heldDecoder {
				release, err := service.acquirePlaybackDecoder(ctx, watch.session)
				if err != nil {
					return fmt.Errorf("%w: resume decoder: %w", ErrRestartRequired, err)
				}
				vod.holdDecoder(watch.session, release)
				if service.hardwareRefused(watch.session) {
					return ErrRestartRequired
				}
			}
		}
		start = next
		slog.Info("on-demand playback run restarts", "session", watch.session.ID, "segment", start)
	}
	return vod.stagePlaylist()
}
