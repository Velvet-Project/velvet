package scanner

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/processing"
)

const (
	minCephReaders = 2
	maxCephReaders = 6
	largeCephFile  = 64 << 20
	samplePeriod   = 10 * time.Second
)

// One controller per scanner, shared by path and library scans. Count bytes
// delivered to the hasher, including time waiting on the actual filesystem.
// No dependency on host PSI, file names, or a dashboard polling for progress.
type cephPacing struct {
	mu                        sync.Mutex
	open, large               int
	changed                   chan struct{}
	target                    int
	since, lastRead, cooldown time.Time
	bytes, rate, baseline     int64
	readTime, stalled         time.Duration
	pressure                  bool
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

func (p *cephPacing) limit(now time.Time) int {
	if p.playback() || p.slow(now) {
		return minCephReaders
	}
	return max(minCephReaders, p.target)
}

func (p *cephPacing) slow(now time.Time) bool {
	return p.pressure || (p.large > 0 && now.Sub(p.lastRead) >= samplePeriod)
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
		if p.open < p.limit(time.Now()) {
			p.open++
			p.mu.Unlock()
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
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-changed:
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
func (p *cephPacing) observe(now time.Time, n int, elapsed time.Duration, streaming bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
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
	case p.pressure:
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
	now := time.Now()
	if p.slow(now) || p.playback() {
		return minCephReaders, 1
	}
	return p.target, 2
}

func (s *Service) VerificationReading() string {
	p := &s.readGate.pace
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.large == 0 {
		return ""
	}
	now := time.Now()
	state := "sampling"
	switch {
	case p.playback():
		state = "yielding to playback"
	case p.slow(now):
		state = "slow storage reads"
	case p.rate > 0:
		state = "verifying"
	}
	return fmt.Sprintf("Ceph verification (%s): %d active readers, target %d, last sample %.1f MiB/s.", state, p.large, p.limit(now), float64(p.rate)/(1<<20))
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
