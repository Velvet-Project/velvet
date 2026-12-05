package playback

import "sync"

// MasterPreparing reports whether a playback session is still waiting for the
// first probe-valid master. Pending has not published anything. Running has
// published only when the master resource exists. Playback Trust and the
// manifest response both use this, so "ready" is not a second definition.
func MasterPreparing(status string, masterPublished bool) bool {
	switch status {
	case "pending":
		return true
	case "running":
		return !masterPublished
	default:
		return false
	}
}

// masterWatch is one session's open wait for its first publication.
type masterWatch struct {
	ready   chan struct{}
	waiters int
}

// masterWatches wakes master requests waiting for a session's first
// publication, failure or end (WatchMaster).
type masterWatches struct {
	mu      sync.Mutex
	watches map[string]*masterWatch
}

// WatchMaster returns a channel closed once sessionID first publishes, fails
// or ends in this process, and a release the caller must call. Take it before
// reading the session, so a publication after that read still wakes it.
func (service *DeliveryService) WatchMaster(sessionID string) (<-chan struct{}, func()) {
	watches := &service.masterWatches
	watches.mu.Lock()
	defer watches.mu.Unlock()
	watch := watches.watches[sessionID]
	if watch == nil {
		if watches.watches == nil {
			watches.watches = map[string]*masterWatch{}
		}
		watch = &masterWatch{ready: make(chan struct{})}
		watches.watches[sessionID] = watch
	}
	watch.waiters++
	var once sync.Once
	return watch.ready, func() {
		once.Do(func() {
			watches.mu.Lock()
			defer watches.mu.Unlock()
			watch.waiters--
			if watch.waiters == 0 && watches.watches[sessionID] == watch {
				delete(watches.watches, sessionID)
			}
		})
	}
}

// notifyMaster wakes sessionID's master waiters.
func (service *DeliveryService) notifyMaster(sessionID string) {
	watches := &service.masterWatches
	watches.mu.Lock()
	defer watches.mu.Unlock()
	if watch := watches.watches[sessionID]; watch != nil {
		close(watch.ready)
		delete(watches.watches, sessionID)
	}
}
