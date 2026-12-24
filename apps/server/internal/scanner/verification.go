package scanner

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A meter lives only for this pass. File verification is durable, but a partial
// read must start over after a restart. Never persist it as verified work.
type scanRun struct {
	libraryID string
	priority  titlePriority
	cancel    context.CancelFunc
	sources   []string
	restarted bool
	progress  scanProgress

	// Only needed while walking, or resuming a cancelled walk's inventory.
	// Do not hold the scanner or progress locks across a storage call.
	inventoryMu     sync.Mutex
	inventoryAt     time.Time
	inventory       storage.ScanVerification
	sampledCounters storage.ScanCounters
}

type readSample struct {
	at    time.Time
	bytes int64
}

type readMeter struct {
	bytes      atomic.Int64
	mu         sync.Mutex
	samples    []readSample
	lastChange time.Time
}

// Sample on the existing checkpoint timer even with no dashboard open. Use
// actual elapsed time (including waits for playback) across up to five minutes.
func (meter *readMeter) sample(now time.Time) (int64, int64) {
	meter.mu.Lock()
	defer meter.mu.Unlock()
	total := meter.bytes.Load()
	s := meter.samples
	for len(s) > 0 && now.Sub(s[0].at) > 5*time.Minute {
		s = s[1:]
	}
	if len(s) == 0 || total != s[len(s)-1].bytes {
		meter.lastChange = now
	}
	if len(s) == 0 || now.Sub(s[len(s)-1].at) >= 5*time.Second {
		s = append(s, readSample{now, total})
	}
	meter.samples = s
	elapsed := now.Sub(s[0].at)
	if elapsed < 15*time.Second || now.Sub(meter.lastChange) >= 30*time.Second {
		return total, 0
	}
	return total, int64(float64(total-s[0].bytes) / elapsed.Seconds())
}

func (service *Service) running(id string) *scanRun {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	return service.active[id]
}

func (service *Service) addVerification(ctx context.Context, job *storage.ScanJob) {
	if job.Status != storage.ScanJobRunning || (job.Phase != storage.ScanPhaseDiscovering && job.Phase != storage.ScanPhaseVerifying) {
		return
	}
	run := service.running(job.ID)
	if run == nil {
		return
	}
	p := &run.progress
	p.mu.Lock()
	counters, planned, complete := p.counters, p.plannedBytes, p.walkComplete
	p.mu.Unlock()
	read, speed := p.reads.sample(time.Now())
	var v storage.ScanVerification
	if complete {
		// The actual walk supersedes prior inventory, which may include
		// deleted files. Include rechecks even if a blob already exists.
		v.KnownFiles = counters.ObservedFiles - counters.EmptyFiles.Count
		v.VerifiedFiles = counters.HashedFiles + counters.UnchangedFiles
		v.RemainingBytes = max(0, planned-max(read, counters.BytesHashed))
	} else {
		// The walker can be several batches behind large hashes. Count the
		// whole available inventory in the original scope across restarts.
		store, ok := service.repository.(interface {
			ScanVerificationTotals(context.Context, string, []string) (storage.ScanVerification, error)
		})
		if !ok {
			return
		}
		run.inventoryMu.Lock()
		defer run.inventoryMu.Unlock()
		if run.inventoryAt.IsZero() || time.Since(run.inventoryAt) >= 30*time.Second {
			totals, err := store.ScanVerificationTotals(ctx, job.LibraryID, run.sources)
			if err != nil {
				return
			}
			run.inventory, run.sampledCounters, run.inventoryAt = totals, job.Counters, time.Now()
		}
		v = run.inventory
		v.VerifiedFiles += max(0, job.Counters.HashedFiles-run.sampledCounters.HashedFiles)
		v.VerifiedFiles = min(v.KnownFiles, v.VerifiedFiles)
		v.RemainingBytes = max(0, v.RemainingBytes-max(0, read-run.sampledCounters.BytesHashed))
	}
	if v.KnownFiles == 0 {
		return
	}
	v.Restarted = run.restarted
	v.BytesPerSecond = speed
	if speed > 0 && v.RemainingBytes > 0 && counters.FailedFiles == 0 && len(job.SourceErrors) == 0 {
		v.EstimatedSeconds = 1 + (v.RemainingBytes-1)/speed
	}
	job.Verification = &v
}

type meteredReader struct {
	io.ReadSeeker
	bytes *atomic.Int64
}

func (r meteredReader) Read(buf []byte) (int, error) {
	n, err := r.ReadSeeker.Read(buf)
	r.bytes.Add(int64(n))
	return n, err
}
