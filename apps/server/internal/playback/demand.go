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
type DemandTracker struct {
	mu       sync.Mutex
	now      func() time.Time
	sessions map[string]*segmentDemand
}

type segmentDemand struct {
	// latest is the sequence of the latest segment request and latestAt its
	// time; active is the time of the latest request of any kind.
	latest           int
	latestAt, active time.Time
}

func NewDemandTracker() *DemandTracker {
	return &DemandTracker{now: time.Now, sessions: make(map[string]*segmentDemand)}
}

// SegmentRequested records that the viewer of sessionID requested the
// segment with the given 1-based sequence number.
func (tracker *DemandTracker) SegmentRequested(sessionID string, sequence int) {
	if tracker == nil || sessionID == "" || sequence < 1 {
		return
	}
	tracker.mu.Lock()
	defer tracker.mu.Unlock()
	demand := tracker.session(sessionID)
	now := tracker.now()
	demand.latest, demand.latestAt, demand.active = sequence, now, now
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
	defer tracker.mu.Unlock()
	tracker.session(sessionID).active = tracker.now()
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
