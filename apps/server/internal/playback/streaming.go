package playback

import (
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
	inFlight     atomic.Int64
	startupUntil atomic.Int64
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

// Leave room for a cold source seek and the first segment. A burst of
// retries must not keep the scanner paused indefinitely.
func (monitor *StreamingMonitor) prioritizeStartup() {
	if monitor == nil || monitor.now == nil {
		return
	}
	now := monitor.now()
	previous := monitor.startupUntil.Load()
	if previous == 0 || now.UnixNano() >= previous+int64(18*time.Second) {
		monitor.startupUntil.CompareAndSwap(previous, now.Add(12*time.Second).UnixNano())
	}
}

// StartupRemaining is the bounded pause for background media reads.
func (monitor *StreamingMonitor) StartupRemaining() time.Duration {
	if monitor == nil || monitor.now == nil {
		return 0
	}
	return max(0, time.Duration(monitor.startupUntil.Load()-monitor.now().UnixNano()))
}
