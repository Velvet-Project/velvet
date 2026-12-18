package playback

import (
	"slices"
	"sync"
)

// All video encoders share this queue. A release transfers the occupied
// channel token directly, so a new arrival cannot steal a promised slot.
type encoderQueue struct {
	mu      sync.Mutex
	pending []*encoderRequest
}

type encoderRequest struct {
	slot    *encoderSlot
	urgent  bool
	startup bool
	ready   chan struct{}
}

func (q *encoderQueue) enqueue(s *encoderSlot, startup bool) *encoderRequest {
	q.mu.Lock()
	defer q.mu.Unlock()
	// A release may have raced the fast path before we took the lock.
	select {
	case s.pool <- struct{}{}:
		return nil
	default:
	}
	r := &encoderRequest{slot: s, startup: startup, urgent: startup && s.bounded, ready: make(chan struct{})}
	q.pending = append(q.pending, r)
	if s.bounded {
		s.waiters.Add(1)
		if r.startup {
			s.starts.Add(1)
		}
	}
	return r
}

// Give depleted viewers the next available slot without shortening every
// active refill batch. A far seek has no playable buffer at the target,
// so it needs the same handoff threshold as a new start.
func (q *encoderQueue) promote(r *encoderRequest, seek bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if r.slot.bounded && slices.Contains(q.pending, r) {
		r.urgent = true
		if seek && !r.startup {
			r.startup = true
			r.slot.starts.Add(1)
		}
	}
}

func (q *encoderQueue) remove(i int) *encoderRequest {
	r := q.pending[i]
	q.pending = slices.Delete(q.pending, i, i+1)
	if r.slot.bounded {
		if r.startup {
			r.slot.starts.Add(-1)
		}
		r.slot.waiters.Add(-1)
	}
	return r
}

// A cancelled waiter can lose the select race after it was granted
// capacity. Pass that token on instead of leaking it.
func (q *encoderQueue) cancel(r *encoderRequest) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if i := slices.Index(q.pending, r); i >= 0 {
		q.remove(i)
	} else {
		q.transfer(r.slot.pool)
	}
}

// FIFO within each class. Starts and depleted streams share first place,
// followed by normal refills and finally background downloads.
func (q *encoderQueue) transfer(pool chan struct{}) {
	best := -1
	for i, r := range q.pending {
		if r.urgent {
			best = i
			break
		}
		if best < 0 || (r.slot.bounded && !q.pending[best].slot.bounded) {
			best = i
		}
	}
	if best < 0 {
		<-pool
		return
	}
	close(q.remove(best).ready)
}
