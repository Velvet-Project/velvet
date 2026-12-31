package scanner

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/processing"
)

const (
	minCephReaders  = 2
	maxCephReaders  = 6
	largeCephFile   = 64 << 20
	samplePeriod    = 10 * time.Second
	cephBlockedRead = 3 * time.Second
)

// One controller per scanner, shared by path and library scans. Count bytes
// delivered to the hasher, including time waiting on the actual filesystem.
// No dependency on host PSI, file names, or a dashboard polling for progress.
type cephPacing struct {
	mu                        sync.Mutex
	open, large               int
	changed                   chan struct{}
	inflight                  map[*cephHashWindow]time.Time
	target                    int
	since, lastRead, cooldown time.Time
	bytes, rate, baseline     int64
	readTime, stalled         time.Duration
	pressure                  bool
	lastStallLog              time.Time
	streaming                 func() bool
	startupRemaining          func() time.Duration
}

func (p *cephPacing) playback() bool {
	return (p.streaming != nil && p.streaming()) || (p.startupRemaining != nil && p.startupRemaining() > 0)
}

func (p *cephPacing) notify() {
	if p.changed != nil {
		close(p.changed)
		p.changed = nil
	}
}

// Only count time inside the read or its advisory I/O. A queued worker,
// hashing CPU time and intentional playback delays are not storage stalls.
func (p *cephPacing) beginRead(w *cephHashWindow, start time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.inflight == nil {
		p.inflight = make(map[*cephHashWindow]time.Time, maxCephReaders)
	}
	p.inflight[w] = start
}

func (p *cephPacing) blocked(now time.Time) int {
	n := 0
	for _, start := range p.inflight {
		if now.Sub(start) >= cephBlockedRead {
			n++
		}
	}
	return n
}

// Replace one long-blocked reader when its peer is still delivering bytes.
// If both stall, try one independent file sooner. Never fan out past three
// on a stall, even if that spare also blocks.
func (p *cephPacing) limits(now time.Time) (readers, media int) {
	if p.playback() {
		return minCephReaders, 1
	}
	blocked := p.blocked(now)
	if blocked >= minCephReaders {
		return minCephReaders + 1, 1
	}
	if blocked == 1 && p.large >= minCephReaders && now.Sub(p.lastRead) < cephBlockedRead {
		for _, start := range p.inflight {
			if now.Sub(start) >= samplePeriod && p.lastRead.After(start) {
				return minCephReaders + 1, 1
			}
		}
	}
	if blocked > 0 || p.pressure || (p.large > 0 && now.Sub(p.lastRead) >= samplePeriod) {
		return minCephReaders, 1
	}
	return max(minCephReaders, p.target), 2
}

// A Ceph-only queue reserves a reader before picking a provisional title.
// Never queue an already-selected file behind other descriptors. A smaller
// target drains existing files at their boundaries without restarting them.
// A nil control means the caller already has its processing grant.
func (p *cephPacing) acquire(ctx context.Context, control *processing.Controller) (func(), error) {
	for {
		release, err := control.Wait(ctx, processing.Hashing, nil)
		if err != nil {
			return nil, err
		}
		p.mu.Lock()
		now := time.Now()
		limit, media := p.limits(now)
		if p.open < limit {
			p.open++
			logBlocked := 0
			if media == 1 && p.open > minCephReaders {
				// Keep the temporary admission out of normal growth trials.
				p.target, p.baseline = minCephReaders, 0
				p.cooldown = now.Add(3 * samplePeriod)
				if now.Sub(p.lastStallLog) >= time.Minute {
					p.lastStallLog = now
					logBlocked = p.blocked(now)
				}
			}
			p.mu.Unlock()
			if logBlocked > 0 {
				slog.Info("Ceph verification started another file while reads are blocked", "blocked_readers", logBlocked)
			}
			return func() {
				p.mu.Lock()
				p.open--
				p.notify()
				p.mu.Unlock()
				release()
			}, nil
		}
		if p.changed == nil {
			p.changed = make(chan struct{})
		}
		changed := p.changed
		p.mu.Unlock()
		// A waiting reader must re-check any operator pause or playback
		// pressure once it wakes. Don't hold a shared permit in the queue.
		release()
		// If all reads block, there is no completion to signal changed.
		// This also covers mixed roots that already hold a processing grant.
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
		case <-time.After(time.Second):
		}
	}
}

func (p *cephPacing) startLarge() func() {
	p.mu.Lock()
	if p.large == 0 {
		now := time.Now()
		p.lastRead = now
		p.target, p.rate, p.baseline, p.pressure = minCephReaders, 0, 0, false
		p.cooldown = time.Time{}
		p.resetSample(now)
	}
	p.large++
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		p.large--
		if p.large == 0 {
			p.target, p.pressure = minCephReaders, false
		}
		p.mu.Unlock()
	}
}

func (p *cephPacing) resetSample(now time.Time) {
	p.since = now
	p.bytes, p.readTime, p.stalled = 0, 0, 0
}

// Increase the target by one only with a full set of readers. Keep the
// extra reader if aggregate throughput improves by at least 10%. Back off
// on sustained stalls even when the host has no pressure counters.
func (p *cephPacing) observe(w *cephHashWindow, now time.Time, n int, elapsed time.Duration, streaming bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.inflight, w)
	if n <= 0 {
		return
	}
	if now.After(p.lastRead) {
		p.lastRead = now
	}
	if streaming || p.playback() {
		p.target, p.baseline, p.rate = minCephReaders, 0, 0
		p.pressure = false
		p.cooldown = now.Add(samplePeriod)
		p.resetSample(now)
		return
	}
	p.bytes += int64(n)
	p.readTime += elapsed
	if elapsed >= 250*time.Millisecond {
		p.stalled += elapsed
	}
	interval := now.Sub(p.since)
	if interval < samplePeriod {
		return
	}
	p.rate = int64(float64(p.bytes) / interval.Seconds())
	p.pressure = p.stalled > 0 && p.stalled >= p.readTime/3
	switch {
	case p.pressure || p.blocked(now) > 0:
		p.target, p.baseline = minCephReaders, 0
		p.cooldown = now.Add(3 * samplePeriod)
	case p.large != p.target || now.Before(p.cooldown):
		// Fewer readers can reflect a smaller operator budget or the tail
		// of a scan. Never use that as evidence for another increase.
	case p.baseline > 0 && p.rate < p.baseline+p.baseline/10:
		p.target--
		p.baseline = 0
		p.cooldown = now.Add(3 * samplePeriod)
	case p.target < maxCephReaders && p.rate > 0:
		p.baseline = p.rate
		p.target++
		p.notify()
	default:
		p.baseline = 0
	}
	p.resetSample(now)
}

// VerificationLimits leaves room for other jobs. A blocked read is visible
// here even if no read completes to publish a new sample.
func (s *Service) VerificationLimits() (readers, media int) {
	p := &s.readGate.pace
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.large == 0 {
		return 0, 0
	}
	return p.limits(time.Now())
}

func (s *Service) VerificationReading() string {
	p := &s.readGate.pace
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.large == 0 {
		return ""
	}
	now := time.Now()
	limit, media := p.limits(now)
	blocked := p.blocked(now)
	state := "sampling"
	switch {
	case p.playback():
		state = "yielding to playback"
	case blocked > 0:
		state = fmt.Sprintf("slow storage reads, %d blocked", blocked)
	case media == 1:
		state = "slow storage reads"
	case p.rate > 0:
		state = "verifying"
	}
	return fmt.Sprintf("Ceph verification (%s): %d active readers, target %d, last sample %.1f MiB/s.", state, p.large, limit, float64(p.rate)/(1<<20))
}

// Allow larger hints for a small number of sequential readers. Keep the
// combined look-ahead bounded when extra readers join. Outstanding advice
// drains before reducing a window, including during a playback transition.
func (p *cephPacing) chunk(streaming bool) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if streaming || p.playback() {
		return (16 / int64(max(minCephReaders, p.open))) << 20
	}
	switch {
	case p.open <= 2:
		return 32 << 20
	case p.open <= 4:
		return 16 << 20
	default:
		return 8 << 20
	}
}
