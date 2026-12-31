package playback

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultStreamingWindow is how long after the last media response a server
// still counts as streaming. HLS players fetch a segment every few seconds,
// and VR players reading an original with range requests pause for tens of
// seconds while their buffer is full, so a short window would flap.
const DefaultStreamingWindow = 90 * time.Second

// StreamingMonitor knows whether anyone is streaming media from this server.
// The HTTP handlers that send media bytes (HLS manifests and segments, the
// original-file and external-player media routes) mark each response with
// Begin, and playback delivery marks each running encode, so a viewer
// polling a session that is still preparing counts too. A server is streaming while such a response is in flight or ended
// within the window. It counts responses, not sessions: a playback session
// stays open for up to a day after its viewer stopped, and client activity
// reports are optional, so neither says whether bytes are flowing now. The
// zero value and nil are valid and never report streaming.
type StreamingMonitor struct {
	inFlight      atomic.Int64
	resolving     atomic.Int64
	highBitrate   atomic.Int64
	startupUntil  atomic.Int64
	pressureUntil atomic.Int64
	// last is the Unix nanosecond time the latest media response began or
	// ended.
	last   atomic.Int64
	window time.Duration
	now    func() time.Time
}

// NewStreamingMonitor returns a monitor with the given window; values below
// one second use DefaultStreamingWindow.
func NewStreamingMonitor(window time.Duration) *StreamingMonitor {
	if window < time.Second {
		window = DefaultStreamingWindow
	}
	return &StreamingMonitor{window: window, now: time.Now}
}

// Begin marks one media response in flight. The returned function ends it
// and is safe to call once.
func (monitor *StreamingMonitor) Begin() func() {
	if monitor == nil {
		return func() {}
	}
	monitor.inFlight.Add(1)
	monitor.touch()
	var ended atomic.Bool
	return func() {
		if ended.CompareAndSwap(false, true) {
			monitor.touch()
			monitor.inFlight.Add(-1)
		}
	}
}

// Streaming reports whether a media response is in flight or ended within
// the window.
func (monitor *StreamingMonitor) Streaming() bool {
	if monitor == nil || monitor.now == nil {
		return false
	}
	if monitor.inFlight.Load() > 0 {
		return true
	}
	last := monitor.last.Load()
	return last != 0 && monitor.now().UnixNano()-last < int64(monitor.window)
}

// InFlight is how many media responses are being sent now.
func (monitor *StreamingMonitor) InFlight() int64 {
	if monitor == nil {
		return 0
	}
	return monitor.inFlight.Load()
}

func (monitor *StreamingMonitor) touch() {
	if monitor.now != nil {
		monitor.last.Store(monitor.now().UnixNano())
	}
}

const (
	backgroundReadPause   = 12 * time.Second
	backgroundRecovery    = 10 * time.Second
	slowPlaybackThreshold = 1500 * time.Millisecond
)

// Protect the lookup itself, including a blocking stat before FFmpeg exists.
// A cancelled viewer releases the budget even if a filesystem call is stuck.
// Only genuinely slow lookups leave a recovery period behind.
func (monitor *StreamingMonitor) beginSourceLookup(ctx context.Context) func() {
	return monitor.beginSourceRead(ctx, true)
}

// A cached stat can finish long before FFmpeg receives a single byte.
// Keep new background work out of that gap, under the same bounded
// startup budget. The FFmpeg watchdog handles stalls after launch.
func (monitor *StreamingMonitor) beginSourceRead(ctx context.Context, lookup bool) func() {
	if monitor == nil || monitor.now == nil || ctx.Err() != nil {
		return func() {}
	}
	monitor.prioritizeStartup()
	start := monitor.now()
	monitor.resolving.Add(1)
	finish := sync.OnceFunc(func() {
		defer monitor.resolving.Add(-1)
		if elapsed := monitor.now().Sub(start); lookup && ctx.Err() == nil && elapsed >= slowPlaybackThreshold && monitor.slowPlayback() {
			slog.Info("background processing reduced for playback", "phase", "source", "wait_ms", elapsed.Milliseconds())
		}
	})
	stop := context.AfterFunc(ctx, finish)
	return func() {
		stop()
		finish()
	}
}

// Leave room for a cold source seek and the first segment. A burst of
// retries must not keep the scanner paused indefinitely.
func (monitor *StreamingMonitor) prioritizeStartup() {
	if monitor == nil || monitor.now == nil {
		return
	}
	now := monitor.now()
	previous := monitor.startupUntil.Load()
	if previous == 0 || now.UnixNano() >= previous+int64(18*time.Second) {
		monitor.startupUntil.CompareAndSwap(previous, now.Add(backgroundReadPause).UnixNano())
	}
}

// StartupRemaining is the bounded pause for background media reads.
func (monitor *StreamingMonitor) StartupRemaining() time.Duration {
	if monitor == nil || monitor.now == nil {
		return 0
	}
	return max(0, time.Duration(monitor.startupUntil.Load()-monitor.now().UnixNano()))
}

// slowPlayback shares the bounded read pause with startup. Repeated stalls
// can keep concurrency low, but cannot continually postpone the next job.
// Report only the first transition so concurrent viewers don't flood logs.
func (monitor *StreamingMonitor) slowPlayback() bool {
	if monitor == nil || monitor.now == nil {
		return false
	}
	monitor.prioritizeStartup()
	now := monitor.now()
	until := now.Add(backgroundRecovery).UnixNano()
	for {
		old := monitor.pressureUntil.Load()
		if old >= until {
			return false
		}
		if monitor.pressureUntil.CompareAndSwap(old, until) {
			return old == 0 || old <= now.UnixNano()
		}
	}
}

// HighBitratePlayback covers only the time a local encoder is consuming
// a large source. Paused runs and idle sessions do not reserve capacity.
func (monitor *StreamingMonitor) HighBitratePlayback() bool {
	return monitor != nil && monitor.highBitrate.Load() > 0
}

func (monitor *StreamingMonitor) beginHighBitratePlayback() func() {
	if monitor == nil || monitor.now == nil {
		return func() {}
	}
	monitor.highBitrate.Add(1)
	return sync.OnceFunc(func() { monitor.highBitrate.Add(-1) })
}

// BackgroundMediaLimit bounds simultaneous background generators during
// a slow local delivery. A negative value leaves the operator's policy alone.
// The zero-grant interval is part of the existing bounded startup window,
// never a sliding pause. Even continuous pressure allows work to drain.
func (monitor *StreamingMonitor) BackgroundMediaLimit() int {
	if monitor == nil || monitor.now == nil {
		return -1
	}
	resolving := monitor.resolving.Load() > 0
	until := monitor.pressureUntil.Load()
	heavy := monitor.HighBitratePlayback()
	if until == 0 && !resolving && !heavy {
		return -1
	}
	now := monitor.now().UnixNano()
	switch {
	case resolving || now < until:
		if monitor.startupUntil.Load()-now > int64(backgroundReadPause-4*time.Second) {
			return 0
		}
		return 1
	case heavy:
		return 1
	case now < until+int64(backgroundRecovery):
		return 2
	default:
		return -1
	}
}
