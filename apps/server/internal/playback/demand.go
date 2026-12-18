package playback

import (
	"sync"
	"time"
)

// maxDemandSessions bounds the sessions a DemandTracker remembers; past it
// the least recently active one is forgotten.
const maxDemandSessions = 4096

// DemandTracker knows where each viewer is in its HLS playlist. The HTTP
// layer reports every segment request and every media playlist request;
// the delivery watchdog asks whether a viewer waits at the live edge now:
//
//   - its latest segment request is for the newest published segment (or
//     later), so it has nothing more to fetch; and
//   - it is still asking: its latest request of any kind (a waiting player
//     reloads the playlist every target duration) is recent.
//
// A viewer whose latest segment request is lower (it seeked back, or it is
// behind a run that is ahead of it) is not waiting, nor is a silent one (it
// paused, or left). Nothing is persisted. A nil tracker knows no viewer.
//
// A readiness probe (HEAD of the master playlist) is not a viewer request:
// a client's warm session is never viewed until its player loads it.
type DemandTracker struct {
	mu       sync.Mutex
	now      func() time.Time
	sessions map[string]*segmentDemand
	// viewed holds the calls waiting for a session's first viewer request.
	viewed map[string]*viewedCall
}

type viewedCall struct{ fn func() }

type segmentDemand struct {
	// latest is the sequence of the latest segment request and latestAt its
	// time; active is the time of the latest request of any kind.
	first, latest    int
	jumped           bool
	latestAt, active time.Time
}

func NewDemandTracker() *DemandTracker {
	return &DemandTracker{now: time.Now, sessions: make(map[string]*segmentDemand),
		viewed: make(map[string]*viewedCall)}
}

// OnViewed calls fn once, in its own goroutine, when the viewer of sessionID
// first requests its media playlist or a segment, or at once if it has.
// cancel drops a call not made yet. A nil or full tracker never calls fn.
func (tracker *DemandTracker) OnViewed(sessionID string, fn func()) (cancel func()) {
	if tracker == nil || sessionID == "" {
		return func() {}
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	if tracker.sessions[sessionID] != nil {
		go fn()
		return func() {}
	}
	if len(tracker.viewed) >= maxDemandSessions {
		return func() {}
	}
	call := &viewedCall{fn: fn}
	tracker.viewed[sessionID] = call
	return func() {
		tracker.mu.Lock()
		defer tracker.mu.Unlock()
		if tracker.viewed[sessionID] == call {
			delete(tracker.viewed, sessionID)
		}
	}
}

// takeViewedLocked removes sessionID's waiting call, if any.
func (tracker *DemandTracker) takeViewedLocked(sessionID string) func() {
	call := tracker.viewed[sessionID]
	if call == nil {
		return nil
	}
	delete(tracker.viewed, sessionID)
	return call.fn
}

// SegmentRequested records that the viewer of sessionID requested the
// segment with the given 1-based sequence number.
func (tracker *DemandTracker) SegmentRequested(sessionID string, sequence int) {
	if tracker == nil || sessionID == "" || sequence < 1 {
		return
	}
	tracker.mu.Lock()
	demand := tracker.session(sessionID)
	now := tracker.now()
	if demand.latest == 0 {
		demand.first = sequence
	} else if sequence != demand.latest && sequence != demand.latest+1 {
		demand.jumped = true
	}
	demand.latest, demand.latestAt, demand.active = sequence, now, now
	viewed := tracker.takeViewedLocked(sessionID)
	tracker.mu.Unlock()
	if viewed != nil {
		go viewed()
	}
}

// lastActive is when sessionID's viewer last asked for a segment or its playlist.
func (tracker *DemandTracker) lastActive(sessionID string) (time.Time, bool) {
	if tracker == nil {
		return time.Time{}, false
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	demand := tracker.sessions[sessionID]
	if demand == nil || demand.active.IsZero() {
		return time.Time{}, false
	}
	return demand.active, true
}

// latestSegment is the 1-based sequence of sessionID's latest segment request.
func (tracker *DemandTracker) latestSegment(sessionID string) (int, bool) {
	if tracker == nil {
		return 0, false
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	demand := tracker.sessions[sessionID]
	if demand == nil || demand.latest < 1 {
		return 0, false
	}
	return demand.latest, true
}

// PlaylistRequested records that the viewer of sessionID reloaded its media
// playlist: it is still there, without moving.
func (tracker *DemandTracker) PlaylistRequested(sessionID string) {
	if tracker == nil || sessionID == "" {
		return
	}
	tracker.mu.Lock()
	tracker.session(sessionID).active = tracker.now()
	viewed := tracker.takeViewedLocked(sessionID)
	tracker.mu.Unlock()
	if viewed != nil {
		go viewed()
	}
}

func (tracker *DemandTracker) session(sessionID string) *segmentDemand {
	demand := tracker.sessions[sessionID]
	if demand == nil {
		if len(tracker.sessions) >= maxDemandSessions {
			tracker.evictOldest()
		}
		demand = &segmentDemand{}
		tracker.sessions[sessionID] = demand
	}
	return demand
}

// waitingAt reports whether a viewer of one of sessionIDs waits at the live
// edge at now: its latest segment request is for segment segments (the
// newest published) or later, and it made some request within recent. since
// is when the earliest such viewer requested that segment.
func (tracker *DemandTracker) waitingAt(sessionIDs []string, segments int, now time.Time,
	recent time.Duration) (since time.Time, waiting bool) {
	if tracker == nil || segments < 1 {
		return time.Time{}, false
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	for _, id := range sessionIDs {
		demand := tracker.sessions[id]
		if demand == nil || demand.latest < segments || now.Sub(demand.active) > recent {
			continue
		}
		if !waiting || demand.latestAt.Before(since) {
			since, waiting = demand.latestAt, true
		}
	}
	return since, waiting
}

func (tracker *DemandTracker) evictOldest() {
	var oldestID string
	var oldest time.Time
	for id, demand := range tracker.sessions {
		if oldestID == "" || demand.active.Before(oldest) {
			oldestID, oldest = id, demand.active
		}
	}
	delete(tracker.sessions, oldestID)
}

// sequentialOpening excludes seeks and out-of-order requests from prefetch credit.
func (tracker *DemandTracker) sequentialOpening(id string, first, last int) bool {
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	d := tracker.sessions[id]
	return d != nil && !d.jumped && d.first == first+1 && d.latest == last+1
}
