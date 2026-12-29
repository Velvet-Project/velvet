package jobs

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type startupRepository struct {
	*storage.Database
	leaseErr  error
	leases    func()
	listing   func(context.Context) error
	discovery chan struct{}
	stopped   chan struct{}
}

func (r startupRepository) RecoverExpiredJobLeases(ctx context.Context, now time.Time, limit int) ([]storage.Job, error) {
	if r.leaseErr != nil {
		return nil, r.leaseErr
	}
	if r.leases != nil {
		r.leases()
	}
	return r.Database.RecoverExpiredJobLeases(ctx, now, limit)
}

func (r startupRepository) ListRunnableJobs(ctx context.Context, jobType storage.JobType, limit int) ([]storage.Job, error) {
	if r.listing != nil && jobType == storage.JobTypeSyntheticMedia {
		if err := r.listing(ctx); err != nil {
			return nil, err
		}
	}
	return r.Database.ListRunnableJobs(ctx, jobType, limit)
}

func (r startupRepository) ListFingerprintGenerationTargetPage(ctx context.Context, _ storage.FingerprintTargetPage) ([]storage.FingerprintGenerationTarget, string, error) {
	if r.discovery == nil {
		return nil, "", nil
	}
	close(r.discovery)
	<-ctx.Done()
	close(r.stopped)
	return nil, "", ctx.Err()
}

func TestStartDefersCatalogDiscoveryAndJoinsItOnClose(t *testing.T) {
	f := newBackfillFixture(t)
	repo := startupRepository{Database: f.database, discovery: make(chan struct{}), stopped: make(chan struct{})}
	service, err := New(repo)
	if err != nil {
		t.Fatal(err)
	}
	service.safetyNetInterval = 20 * time.Millisecond
	service.SetGeneratedAssetRunner(parkedAssetRunner{})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	if err := service.Start(ctx); err != nil {
		t.Fatal(err)
	}
	cancel() // the startup deadline must not own background work
	select {
	case <-repo.discovery:
	case <-time.After(5 * time.Second):
		_ = service.Close()
		t.Fatal("maintenance did not run")
	}
	select {
	case <-repo.stopped:
		t.Fatal("maintenance used startup context")
	default:
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repo.stopped:
	default:
		t.Fatal("Close did not wait for maintenance")
	}
}

func TestStartRequiresLeaseRecovery(t *testing.T) {
	f := newBackfillFixture(t)
	failure := errors.New("lease recovery failed")
	service, err := New(startupRepository{Database: f.database, leaseErr: failure})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Start(t.Context()); !errors.Is(err, failure) {
		t.Fatalf("lost lease recovery failure: %v", err)
	}
	if service.recoveryCancel != nil {
		t.Fatal("started background work despite failed recovery")
	}
}

func queueSynthetic(t *testing.T, f backfillFixture, key string) storage.Job {
	t.Helper()
	job, _, err := f.database.CreateJob(t.Context(), storage.CreateJobParams{LibraryID: f.library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: key, MaxAttempts: 3, ProgressTotal: 2, ProgressUnit: "steps"})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

func startupJob(t *testing.T, f backfillFixture, id string) storage.Job {
	t.Helper()
	job, err := f.database.GetJob(t.Context(), f.library.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// Listing a long queue takes minutes on a cold disk. Start does not wait for it, a job somebody asks for meanwhile
// runs at once, and the queued one still runs exactly once.
func TestStartServesWhileTheQueueIsListed(t *testing.T) {
	f := newBackfillFixture(t)
	queued := queueSynthetic(t, f, "queued-before-the-start")
	listing, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	service, err := New(startupRepository{Database: f.database, listing: func(ctx context.Context) error {
		first.Do(func() {
			close(listing)
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
		return ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	service.safetyNetInterval = 50 * time.Millisecond
	if err := service.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-listing: // At once, not at the first tick.
	case <-time.After(5 * time.Second):
		t.Fatal("the queue was not listed")
	}
	asked, _, err := service.StartSynthetic(t.Context(), f.library.ID, StartSyntheticParams{IdempotencyKey: "asked-for"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the requested job to finish during the listing", func() bool {
		return startupJob(t, f, asked.ID).Status == storage.JobSucceeded
	})
	if job := startupJob(t, f, queued.ID); job.Status != storage.JobQueued {
		t.Fatalf("queued job ran before it was listed: %+v", job)
	}
	close(release)
	waitFor(t, 5*time.Second, "the queued job to finish", func() bool {
		return startupJob(t, f, queued.ID).Status == storage.JobSucceeded
	})
	time.Sleep(200 * time.Millisecond) // Several more passes.
	for _, id := range []string{queued.ID, asked.ID} {
		if job := startupJob(t, f, id); job.Attempt != 1 || job.Status != storage.JobSucceeded {
			t.Fatalf("job did not run exactly once: %+v", job)
		}
	}
}

// Stopping in the middle of the listing ends it and loses nothing. Two servers that start together share the work.
func TestStopDuringTheListingLeavesTheQueueToTheNextStart(t *testing.T) {
	f := newBackfillFixture(t)
	queued := queueSynthetic(t, f, "survives-a-stop")
	listing := make(chan struct{})
	var first sync.Once
	stopped, err := New(startupRepository{Database: f.database, listing: func(ctx context.Context) error {
		first.Do(func() { close(listing) })
		<-ctx.Done()
		return ctx.Err()
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := stopped.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-listing
	closed := make(chan error, 1)
	go func() { closed <- stopped.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("a stop is no recovery failure: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited for the listing instead of ending it")
	}
	if job := startupJob(t, f, queued.ID); job.Status != storage.JobQueued || job.Attempt != 0 {
		t.Fatalf("stopped start changed the queued job: %+v", job)
	}
	for range 2 {
		service, err := New(startupRepository{Database: f.database})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		if err := service.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, 5*time.Second, "the queued job to finish", func() bool {
		return startupJob(t, f, queued.ID).Status == storage.JobSucceeded
	})
	if job := startupJob(t, f, queued.ID); job.Attempt != 1 {
		t.Fatalf("two starts ran the job twice: %+v", job)
	}
}

// A listing that fails no longer stops the start, so it must be seen, be repeated and not fill the log.
func TestFailedListingIsLoggedAndTriedAgain(t *testing.T) {
	f := newBackfillFixture(t)
	queued := queueSynthetic(t, f, "after-a-failure")
	logs := &lockedLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer slog.SetDefault(previous)
	var broken atomic.Bool
	broken.Store(true)
	var tries atomic.Int64
	service, err := New(startupRepository{Database: f.database, listing: func(context.Context) error {
		if tries.Add(1); broken.Load() {
			return errors.New("listing is broken")
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	service.safetyNetInterval = 20 * time.Millisecond
	if err := service.Start(t.Context()); err != nil {
		t.Fatalf("the start waits for the listing: %v", err)
	}
	waitFor(t, 5*time.Second, "repeated tries", func() bool { return tries.Load() > 4 })
	service.mutex.Lock()
	recoveryErr := service.recoveryErr
	service.mutex.Unlock()
	if recoveryErr == nil || !strings.Contains(recoveryErr.Error(), "listing is broken") {
		t.Fatalf("recovery error: %v", recoveryErr)
	}
	if count := strings.Count(logs.String(), "queued jobs could not be recovered"); count != 1 ||
		strings.Contains(logs.String(), "queued jobs listed after the start") {
		t.Fatalf("logged %d times:\n%s", count, logs)
	}
	broken.Store(false)
	waitFor(t, 5*time.Second, "the queued job to finish", func() bool {
		return startupJob(t, f, queued.ID).Status == storage.JobSucceeded
	})
	waitFor(t, 5*time.Second, "the recovery to be reported", func() bool {
		return strings.Contains(logs.String(), "queued jobs are recovered again")
	})
	if err := service.Close(); err != nil {
		t.Fatalf("an error that is over is reported at the stop: %v", err)
	}
}

type lockedLog struct {
	mutex sync.Mutex
	text  strings.Builder
}

func (log *lockedLog) Write(line []byte) (int, error) {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	return log.text.Write(line)
}

func (log *lockedLog) String() string {
	log.mutex.Lock()
	defer log.mutex.Unlock()
	return log.text.String()
}

// The listing and the refill share one loop. A viewer lane that ran dry is refilled between two lanes, a
// background lane keeps its turn for the loop.
func TestViewerLanesAreRefilledDuringTheListing(t *testing.T) {
	f := newBackfillFixture(t)
	service, err := New(startupRepository{Database: f.database})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	full := 2 * service.laneWaitingLimit(laneInteractiveAsset)
	service.laneLaunches = map[workerLane]int{laneInteractiveAsset: 0, laneSceneOpenAsset: full + 100, laneSprite: 0}
	service.launchLanes = map[string]workerLane{}
	service.laneBacklog = map[workerLane]bool{laneInteractiveAsset: true, laneSceneOpenAsset: true, laneSprite: true}
	if err := service.refillViewerLanes(t.Context()); err != nil {
		t.Fatal(err)
	}
	service.mutex.Lock()
	defer service.mutex.Unlock()
	if service.laneBacklog[laneInteractiveAsset] || !service.laneBacklog[laneSceneOpenAsset] || !service.laneBacklog[laneSprite] {
		t.Fatalf("backlog after the refill: %v", service.laneBacklog)
	}
}

// A lease that runs out during a long listing is returned between two lanes, at most once an interval.
func TestLeasesAreRecoveredDuringTheListing(t *testing.T) {
	f := newBackfillFixture(t)
	leases := 0
	service, err := New(startupRepository{Database: f.database, leases: func() { leases++ }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	for _, test := range []struct {
		interval time.Duration
		want     int
	}{{0, len(assetJobLanes)}, {time.Hour, 0}} {
		leases, service.safetyNetInterval = 0, test.interval
		if err := service.launchRunnable(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if leases != test.want {
			t.Errorf("interval %s: leases were read %d times, want %d", test.interval, leases, test.want)
		}
	}
}

// Some errors name a different job each time. They must not fill the log either.
func TestChangingRecoveryErrorsAreLoggedOnceAMinute(t *testing.T) {
	logs := &lockedLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, nil)))
	defer slog.SetDefault(previous)
	service := &Service{}
	report := func(text string) int {
		service.reportRecovery(errors.New(text))
		return strings.Count(logs.String(), "queued jobs could not be recovered")
	}
	for pass := range 100 {
		if count := report("job " + strings.Repeat("x", pass)); count != 1 {
			t.Fatalf("pass %d: logged %d times", pass, count)
		}
	}
	service.recoveryLogged = time.Now().Add(-2 * recoveryLogInterval)
	if count := report("job again"); count != 2 {
		t.Fatalf("a changed error after a minute: %d", count)
	}
	service.recoveryLogged = time.Now().Add(-2 * recoveryLogInterval)
	if count := report("job again"); count != 2 {
		t.Fatalf("the same error after two minutes: %d", count)
	}
	service.recoveryLogged = time.Now().Add(-2 * recoveryRepeatInterval)
	if count := report("job again"); count != 3 {
		t.Fatalf("the same error after a long time: %d", count)
	}
	service.reportRecovery(nil)
	service.reportRecovery(nil)
	if count := strings.Count(logs.String(), "queued jobs are recovered again"); count != 1 || service.recoveryErr != nil {
		t.Fatalf("the end was logged %d times, error %v", count, service.recoveryErr)
	}
}

// Until the caller says so, StartHeld launches no queued job, not even at the loop's ticks. A job somebody asks for
// runs all the same.
func TestHeldStartLaunchesNoQueuedJob(t *testing.T) {
	f := newBackfillFixture(t)
	queued := queueSynthetic(t, f, "waits-for-the-caller")
	service, err := New(startupRepository{Database: f.database})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	service.safetyNetInterval = 20 * time.Millisecond
	launch, err := service.StartHeld(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	asked, _, err := service.StartSynthetic(t.Context(), f.library.ID, StartSyntheticParams{IdempotencyKey: "asked-while-held"})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "the requested job to finish", func() bool {
		return startupJob(t, f, asked.ID).Status == storage.JobSucceeded
	})
	time.Sleep(300 * time.Millisecond) // Many ticks.
	if job := startupJob(t, f, queued.ID); job.Status != storage.JobQueued || job.Attempt != 0 {
		t.Fatalf("queued job ran before the caller was ready: %+v", job)
	}
	launch()
	launch() // Only the first call counts.
	waitFor(t, 5*time.Second, "the queued job to finish", func() bool {
		return startupJob(t, f, queued.ID).Status == storage.JobSucceeded
	})
	if job := startupJob(t, f, queued.ID); job.Attempt != 1 {
		t.Fatalf("queued job ran %d times", job.Attempt)
	}
}

// Close before the caller is ready waits for nothing, and a late call starts nothing.
func TestCloseBeforeAHeldStartIsLetGo(t *testing.T) {
	f := newBackfillFixture(t)
	queued := queueSynthetic(t, f, "never-let-go")
	service, err := New(startupRepository{Database: f.database})
	if err != nil {
		t.Fatal(err)
	}
	launch, err := service.StartHeld(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- service.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close waits for a loop that never began")
	}
	launch()
	service.waiters.Wait()
	if job := startupJob(t, f, queued.ID); job.Status != storage.JobQueued || job.Attempt != 0 {
		t.Fatalf("a closed service ran the job: %+v", job)
	}
}
