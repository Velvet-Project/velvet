package playback

import (
	"log/slog"
	"slices"
	"sync"
	"time"
)

const (
	startupSampleCapacity = 200
	maxPendingStartups    = 1024
	pendingStartupTTL     = 30 * time.Minute
	// StartupMinimumSamples matches the journey-timing summary threshold.
	StartupMinimumSamples = 5
)

// Startup stage names, in pipeline order. The final stage is the end-to-end
// server-observed play-to-first-segment time.
var startupStageNames = [4]string{
	"session_to_pipeline",
	"pipeline_to_first_segment",
	"first_segment_to_served",
	"session_to_first_served",
}

// StartupStageSummary aggregates one stage over the retained sample window.
// Percentiles are nil until StartupMinimumSamples samples exist.
type StartupStageSummary struct {
	Stage string
	Count int
	P50MS *float64
	P75MS *float64
	P95MS *float64
}

// StartupSummary is the bounded, numbers-only view of recent playback starts.
type StartupSummary struct {
	Capacity    int
	SampleCount int
	Stages      []StartupStageSummary
}

type startupTimeline struct {
	details                      map[string]any
	created, pipeline, published time.Time
	mode, delivery               string
}

// StartupTracker records monotonic per-session play-to-first-frame stage marks
// in memory. It keeps at most maxPendingStartups incomplete timelines and the
// latest startupSampleCapacity completed samples. Nothing is persisted, and
// samples carry no session, scene, user, or path identity. A nil tracker is a
// valid no-op.
type StartupTracker struct {
	mu      sync.Mutex
	now     func() time.Time
	logger  *slog.Logger
	pending map[string]*startupTimeline
	samples [startupSampleCapacity][len(startupStageNames)]float64
	next    int
	size    int
	// firstPublished, set by tests, runs once a session's first-publication mark is recorded.
	firstPublished func(sessionID string)
}

func NewStartupTracker() *StartupTracker {
	return &StartupTracker{now: time.Now, pending: make(map[string]*startupTimeline)}
}

// SessionCreated starts a timeline once the opaque session exists.
func (tracker *StartupTracker) SessionCreated(sessionID string) {
	tracker.sessionCreated(sessionID, "unknown")
}

// Keep planned delivery separate from pipeline reuse (shared or cached).
func (tracker *StartupTracker) sessionCreated(sessionID, delivery string) {
	if tracker == nil || sessionID == "" {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	now := tracker.now()
	if _, exists := tracker.pending[sessionID]; exists {
		return
	}
	tracker.expire(now)
	if len(tracker.pending) >= maxPendingStartups {
		tracker.evictOldest()
	}
	tracker.pending[sessionID] = &startupTimeline{created: now, delivery: delivery}
}

// PipelineStarted records when packaging began for the session: an encoder or
// remuxer started ("transcode"/"copy"), a completed package was reused
// ("cached"), or the session joined an in-flight package ("shared").
func (tracker *StartupTracker) PipelineStarted(sessionID, mode string) {
	if tracker == nil {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if timeline := tracker.pending[sessionID]; timeline != nil && timeline.pipeline.IsZero() {
		timeline.pipeline, timeline.mode = tracker.now(), mode
	}
}

// Capture the first attempt at each phase. Keys are internal constants.
// Repeated publications, retries and stream switches never grow the timeline.
func (tracker *StartupTracker) detail(id, key string, value any) {
	if tracker == nil {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	t := tracker.pending[id]
	if t == nil || !t.published.IsZero() {
		return
	}
	if t.details == nil {
		t.details = make(map[string]any)
	}
	if _, found := t.details[key]; found || len(t.details) >= 24 {
		return
	}
	if value == nil {
		value = nonNegative(tracker.now().Sub(t.created)).Milliseconds()
	}
	t.details[key] = value
}

// FirstSegmentPublished records the first catalog publication containing a
// playable segment. Later publications do not move the mark.
func (tracker *StartupTracker) FirstSegmentPublished(sessionID string) {
	if tracker == nil {
		return
	}
	tracker.mu.Lock()
	timeline := tracker.pending[sessionID]
	marked := timeline != nil && timeline.published.IsZero()
	if marked {
		timeline.published = tracker.now()
	}
	hook := tracker.firstPublished
	tracker.mu.Unlock()
	if marked && hook != nil {
		hook(sessionID)
	}
}

// FirstSegmentServed completes the timeline, emits one structured log line,
// and records the stage durations. Later calls for the session are no-ops.
func (tracker *StartupTracker) FirstSegmentServed(sessionID string) {
	if tracker == nil {
		return
	}
	tracker.mu.Lock()
	timeline := tracker.pending[sessionID]
	if timeline == nil {
		tracker.mu.Unlock()
		return
	}
	served := tracker.now()
	delete(tracker.pending, sessionID)
	// A mark can be missing only when publication raced the HTTP read; collapse
	// that stage to zero rather than inventing a duration.
	published := timeline.published
	if published.IsZero() {
		published = served
	}
	pipeline := timeline.pipeline
	if pipeline.IsZero() {
		pipeline = published
	}
	durations := [len(startupStageNames)]time.Duration{
		nonNegative(pipeline.Sub(timeline.created)),
		nonNegative(published.Sub(pipeline)),
		nonNegative(served.Sub(published)),
		nonNegative(served.Sub(timeline.created)),
	}
	var sample [len(startupStageNames)]float64
	for index, duration := range durations {
		sample[index] = float64(duration) / float64(time.Millisecond)
	}
	tracker.samples[tracker.next] = sample
	tracker.next = (tracker.next + 1) % startupSampleCapacity
	tracker.size = min(tracker.size+1, startupSampleCapacity)
	logger := tracker.logger
	mode, delivery := timeline.mode, timeline.delivery
	tracker.mu.Unlock()
	if logger == nil {
		logger = slog.Default()
	}
	fields := []any{"session_id", sessionID, "mode", mode, "delivery", delivery,
		"session_to_pipeline_ms", durations[0].Milliseconds(),
		"pipeline_to_first_segment_ms", durations[1].Milliseconds(),
		"first_segment_to_served_ms", durations[2].Milliseconds(),
		"session_to_first_served_ms", durations[3].Milliseconds()}
	for k, v := range timeline.details {
		fields = append(fields, k, v)
	}
	logger.Info("playback startup", fields...)
}

// Summary returns count and nearest-rank p50/p75/p95 per stage.
func (tracker *StartupTracker) Summary() StartupSummary {
	summary := StartupSummary{Capacity: startupSampleCapacity, Stages: make([]StartupStageSummary, len(startupStageNames))}
	var values [len(startupStageNames)][]float64
	if tracker != nil {
		tracker.mu.Lock()
		summary.SampleCount = tracker.size
		for stage := range startupStageNames {
			values[stage] = make([]float64, 0, tracker.size)
			for index := range tracker.size {
				values[stage] = append(values[stage], tracker.samples[index][stage])
			}
		}
		tracker.mu.Unlock()
	}
	for stage, name := range startupStageNames {
		summary.Stages[stage] = StartupStageSummary{Stage: name, Count: summary.SampleCount}
		if summary.SampleCount < StartupMinimumSamples {
			continue
		}
		slices.Sort(values[stage])
		summary.Stages[stage].P50MS = nearestRankValue(values[stage], 50)
		summary.Stages[stage].P75MS = nearestRankValue(values[stage], 75)
		summary.Stages[stage].P95MS = nearestRankValue(values[stage], 95)
	}
	return summary
}

func (tracker *StartupTracker) expire(now time.Time) {
	for sessionID, timeline := range tracker.pending {
		if now.Sub(timeline.created) > pendingStartupTTL {
			delete(tracker.pending, sessionID)
		}
	}
}

func (tracker *StartupTracker) evictOldest() {
	var oldestID string
	var oldest time.Time
	for sessionID, timeline := range tracker.pending {
		if oldestID == "" || timeline.created.Before(oldest) {
			oldestID, oldest = sessionID, timeline.created
		}
	}
	delete(tracker.pending, oldestID)
}

// nearestRankValue expects sorted values and returns the ceil(p/100*n)th value.
func nearestRankValue(sorted []float64, percentile int) *float64 {
	if len(sorted) == 0 {
		return nil
	}
	rank := max(1, (percentile*len(sorted)+99)/100)
	value := sorted[rank-1]
	return &value
}

func nonNegative(duration time.Duration) time.Duration {
	return max(duration, 0)
}
