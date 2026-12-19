package scanner

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestReadMeterRollsAndExpires(t *testing.T) {
	var meter readMeter
	start := time.Unix(10, 0)
	meter.sample(start)
	for i := 1; i <= 370; i++ {
		if i <= 60 {
			meter.bytes.Add(30)
		} else {
			meter.bytes.Add(10)
		}
		_, rate := meter.sample(start.Add(time.Duration(i) * time.Second))
		switch {
		case i < 15 && rate != 0, i == 15 && rate != 30, i >= 361 && rate != 10:
			t.Fatalf("at %d seconds, got %d bytes/s", i, rate)
		}
	}
	if _, rate := meter.sample(start.Add(400 * time.Second)); rate != 0 {
		t.Fatalf("stale speed %d", rate)
	}
}

func TestLiveEstimateCountsPartialReadsAndWithholdsUnreliableETA(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := New(&lifecycleRepository{})
		run := &scanRun{restarted: true}
		service.active["scan"] = run
		p := &run.progress
		p.walkComplete = true
		p.counters = storage.ScanCounters{ObservedFiles: 4, UnchangedFiles: 2, HashedFiles: 1, BytesHashed: 100}
		p.plannedBytes = 1001
		p.reads.sample(time.Now())
		time.Sleep(20 * time.Second)
		p.reads.bytes.Store(200)
		estimate := func() *storage.ScanVerification {
			job := storage.ScanJob{ID: "scan", Status: storage.ScanJobRunning, Phase: storage.ScanPhaseVerifying}
			service.addVerification(t.Context(), &job)
			return job.Verification
		}
		if got := estimate(); got == nil || !got.Restarted || got.KnownFiles != 4 || got.VerifiedFiles != 3 || got.RemainingBytes != 801 || got.BytesPerSecond != 10 || got.EstimatedSeconds != 81 {
			t.Fatalf("estimate %+v", got)
		}
		p.counters.FailedFiles++
		if estimate().EstimatedSeconds != 0 {
			t.Fatal("failed pass still offers ETA")
		}
		p.counters.FailedFiles = 0
		time.Sleep(30 * time.Second)
		if got := estimate(); got.EstimatedSeconds != 0 || got.BytesPerSecond != 0 {
			t.Fatalf("stopped scan: %+v", got)
		}
	})
}

func TestDiscoveryCanFinishWhileLargeReadIsBlocked(t *testing.T) {
	var files []string
	for i := range 24 {
		files = append(files, fmt.Sprintf("%03d.mp4", i))
	}
	db, lib, source := openScannerLibrary(t, "Large queue", files...)
	s := New(db)
	defer s.Close()
	s.workerCount = 1
	s.discoveryBatchSize = 8
	entered := make(chan struct{})
	unblock := make(chan struct{})
	release := sync.OnceFunc(func() { close(unblock) })
	defer release()
	s.hashFile = func(ctx context.Context, scanID, libraryID string, task scanTask) (*storage.ObservedFile, error) {
		if task.relativePath == files[0] {
			task.readBytes.Add(7)
			close(entered)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-unblock:
			}
			task.readBytes.Add(-7)
		}
		return hashTask(ctx, scanID, libraryID, task)
	}
	job, _, err := s.StartSource(t.Context(), lib.ID, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("hash never started")
	}
	status := pollScan(t, s, lib.ID, job.ID, 5*time.Second, 10*time.Millisecond, "hash blocked discovery", func(j storage.ScanJob) bool {
		return j.Phase == storage.ScanPhaseVerifying && j.Verification != nil
	})
	v := status.Verification
	if v.KnownFiles != 24 || v.VerifiedFiles != 0 || v.RemainingBytes != 24*int64(len("media contents"))-7 || status.Counters.BytesHashed != 0 {
		t.Fatalf("partial progress %+v job %+v", v, status)
	}
	release()
	done := waitForScan(t, s, lib.ID, job.ID)
	if done.Verification != nil || done.Counters.HashedFiles != 24 || done.Counters.BytesHashed != 24*int64(len("media contents")) {
		t.Fatalf("terminal scan %+v", done)
	}
}

func TestDiscoveryShowsScopedInventoryAcrossRestart(t *testing.T) {
	db, lib, source := openScannerLibrary(t, "Interrupted", "a.mp4", "b.mp4")
	ctx := t.Context()
	other, err := db.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: lib.ID, Name: "Other", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	initial := New(db)
	runScanToEnd(t, initial, lib.ID)
	if err := initial.Close(); err != nil {
		t.Fatal(err)
	}
	job, _, err := db.StartSourceScanJob(ctx, lib.ID, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.MarkScanJobRunning(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.CommitDiscoveredFiles(ctx, []storage.DiscoveredFile{
		{ScanID: job.ID, LibraryID: lib.ID, SourceID: source.ID, RelativePath: "pending.mp4", Size: 9000, ModifiedAt: time.Now()},
		{ScanID: job.ID, LibraryID: lib.ID, SourceID: other.ID, RelativePath: "excluded.mp4", Size: 6000, ModifiedAt: time.Now()},
	}); err != nil {
		t.Fatal(err)
	}
	s := New(db)
	defer s.Close()
	wait := make(chan struct{})
	defer close(wait)
	s.beforeNextFile = func() { <-wait }
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	jobs, err := s.List(ctx, lib.ID)
	if err != nil {
		t.Fatal(err)
	}
	v := jobs[0].Verification
	if v == nil || v.KnownFiles != 3 || v.VerifiedFiles != 2 || v.RemainingBytes != 9000 || !v.Restarted || v.EstimatedSeconds != 0 {
		t.Fatalf("restart inventory %+v", v)
	}
}
