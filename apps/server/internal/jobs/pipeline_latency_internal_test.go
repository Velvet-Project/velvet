package jobs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func newPipelineFixture(t *testing.T) backfillFixture {
	t.Helper()
	ctx := context.Background()
	config := storage.Config{DSN: storagetest.DSN(t)}
	database, err := storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{
		Name: "Pipeline " + strconv.FormatInt(time.Now().UnixNano(), 10)})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return backfillFixture{database: database, library: library, source: source}
}

// addNamedVideo observes and inspects a one-minute video whose digest comes
// from its name, so any number of them are distinct blobs.
func (fixture backfillFixture) addNamedVideo(t *testing.T, name string) (string, string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	digest := sha256.Sum256([]byte(name))
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: fixture.library.ID,
		SourceID: fixture.source.ID, RelativePath: name, SHA256: hex.EncodeToString(digest[:]), Size: 100,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	inspection, err := fixture.database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.CompleteInspection(ctx, storage.InspectionResult{BlobID: inspection.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 60_000}); err != nil {
		t.Fatal(err)
	}
	targets, _, err := fixture.database.ListFingerprintGenerationTargetPage(ctx, storage.FingerprintTargetPage{
		BlobIDs: []string{inspection.BlobID}, Limit: 10})
	if err != nil || len(targets) != 1 {
		t.Fatalf("target for %s = %#v, %v", name, targets, err)
	}
	return inspection.BlobID, targets[0].RenditionID
}

// queuedPHashBlobs counts blobs whose current pHash work is queued or running,
// without creating anything.
func (fixture backfillFixture) queuedPHashBlobs(t *testing.T) int64 {
	t.Helper()
	status, err := fixture.database.GetLibraryFingerprintStatus(context.Background(), fixture.library.ID,
		time.Now().UTC())
	if err != nil {
		t.Fatalf("fingerprint status: %v", err)
	}
	return status.Queued + status.Running
}

func (fixture backfillFixture) fingerprintJobs(t *testing.T) []storage.Job {
	t.Helper()
	jobs, err := fixture.database.ListJobs(context.Background(), storage.ListJobsParams{
		LibraryID: fixture.library.ID, Type: storage.JobTypeGeneratedAsset, Limit: 100})
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	fingerprints := make([]storage.Job, 0, len(jobs))
	for _, job := range jobs {
		if job.AssetType == string(storage.SeekAssetFingerprint) {
			fingerprints = append(fingerprints, job)
		}
	}
	return fingerprints
}

func waitFor(t *testing.T, within time.Duration, what string, done func() bool) {
	t.Helper()
	deadline := time.Now().Add(within)
	for !done() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %s waiting for %s", within, what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// newPipelineService returns a service whose safety-net pass never fires on
// its own during the test, so anything queued came from a wake.
func newPipelineService(t *testing.T, repository Repository, runner GeneratedAssetRunner) *Service {
	t.Helper()
	service, err := New(repository)
	if err != nil {
		t.Fatal(err)
	}
	service.safetyNetInterval = time.Hour
	service.SetGeneratedAssetRunner(runner)
	t.Cleanup(func() { _ = service.Close() })
	return service
}

func TestStoredInspectionQueuesPHashWithoutWaitingForRecoveryPass(t *testing.T) {
	fixture := newPipelineFixture(t)
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	if err := service.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	blob, _ := fixture.addVideo(t, "new.mp4", 'a', 60_000)
	service.InspectionStored(blob)
	waitFor(t, 2*time.Second, "the stored inspection's pHash to be queued", func() bool {
		return fixture.queuedPHashBlobs(t) == 1
	})
}

// failingNamedPageRepository loses every wake: pages that name blobs fail.
type failingNamedPageRepository struct {
	*storage.Database
}

func (repository failingNamedPageRepository) ListFingerprintGenerationTargetPage(ctx context.Context,
	page storage.FingerprintTargetPage) ([]storage.FingerprintGenerationTarget, string, error) {
	if len(page.BlobIDs) > 0 {
		return nil, "", errors.New("named page unavailable")
	}
	return repository.Database.ListFingerprintGenerationTargetPage(ctx, page)
}

func TestLostInspectionNotificationsAreRepairedBySafetyNet(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	service := newPipelineService(t, failingNamedPageRepository{fixture.database}, parkedAssetRunner{})
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	// One notification is never sent; the other is sent but its
	// scheduling fails.
	fixture.addVideo(t, "silent.mp4", 'b', 60_000)
	failed, _ := fixture.addVideo(t, "failed.mp4", 'c', 60_000)
	service.InspectionStored(failed)
	time.Sleep(100 * time.Millisecond)
	if queued := fixture.queuedPHashBlobs(t); queued != 0 {
		t.Fatalf("queued %d pHash jobs without a notification", queued)
	}
	if err := service.recoverAndLaunch(ctx, true); err != nil {
		t.Fatalf("safety-net pass: %v", err)
	}
	if queued := fixture.queuedPHashBlobs(t); queued != 2 {
		t.Fatalf("safety-net pass queued %d of 2 lost pHash jobs", queued)
	}
}

// recordingAssetRunner records the assets it was asked to run and parks them.
type recordingAssetRunner struct {
	mutex   sync.Mutex
	started map[string]bool
}

func (runner *recordingAssetRunner) Run(ctx context.Context, assetID, _ string) (storage.GeneratedAsset, error) {
	runner.mutex.Lock()
	runner.started[assetID] = true
	runner.mutex.Unlock()
	<-ctx.Done()
	return storage.GeneratedAsset{}, ctx.Err()
}

func (runner *recordingAssetRunner) Capabilities(context.Context) ([]generatedassets.Capability, error) {
	return []generatedassets.Capability{}, nil
}

// The fake runs no hardware: fingerprints decode in software, no playback
// encoder is sensed and capability results are not recorded.
func (*recordingAssetRunner) FingerprintHardwareReady(context.Context) bool { return false }

func (*recordingAssetRunner) SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error) {
	return generatedassets.Capability{}, false, nil
}

func (*recordingAssetRunner) RecordCapabilityResult(string, bool) {}

func (runner *recordingAssetRunner) count() int {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	return len(runner.started)
}

func TestRestartRecoversFingerprintsWokenBeforeShutdown(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	// The first process stores two inspections but stops before it
	// schedules anything: one wake is still pending, and the other's
	// job is queued but was never started.
	first, err := New(fixture.database)
	if err != nil {
		t.Fatal(err)
	}
	first.SetGeneratedAssetRunner(parkedAssetRunner{})
	pending, _ := fixture.addVideo(t, "pending.mp4", 'd', 60_000)
	first.InspectionStored(pending)
	unstarted, unstartedRendition := fixture.addVideo(t, "unstarted.mp4", 'e', 60_000)
	if _, err := first.scheduleFingerprintTarget(ctx, storage.FingerprintGenerationTarget{
		LibraryID: fixture.library.ID, BlobID: unstarted, RenditionID: unstartedRendition,
		DurationMS: 60_000}, false); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	var mutex sync.Mutex
	done := 0
	second := newPipelineService(t, fixture.database,
		finishingAssetRunner{database: fixture.database, mutex: &mutex, done: &done})
	if err := second.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "both pHash jobs to finish after restart", func() bool {
		mutex.Lock()
		defer mutex.Unlock()
		return done == 2
	})
}

func TestRepeatedWakesAndRecoveryQueueOnePHashJob(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	blob, _ := fixture.addVideo(t, "twice.mp4", 'f', 60_000)
	var notified sync.WaitGroup
	for range 3 {
		notified.Add(1)
		go func() {
			defer notified.Done()
			service.InspectionStored(blob)
		}()
	}
	if err := service.recoverAndLaunch(ctx, true); err != nil {
		t.Fatal(err)
	}
	notified.Wait()
	waitFor(t, 2*time.Second, "the pHash job", func() bool { return fixture.queuedPHashBlobs(t) == 1 })
	if err := service.recoverAndLaunch(ctx, true); err != nil {
		t.Fatal(err)
	}
	service.InspectionStored(blob)
	time.Sleep(100 * time.Millisecond)
	if jobs := fixture.fingerprintJobs(t); len(jobs) != 1 {
		t.Fatalf("repeated wakes and passes queued %d jobs: %#v", len(jobs), jobs)
	}
}

func TestSafetyNetCursorWrapsAndIgnoresWokenBlobs(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	service := newPipelineService(t, fixture.database, parkedAssetRunner{})
	service.fingerprintBatch = 1
	blobs := make([]string, 0, 3)
	for index, name := range []string{"x.mp4", "y.mp4", "z.mp4"} {
		blob, _ := fixture.addVideo(t, name, byte('g'+index), 60_000)
		blobs = append(blobs, blob)
	}
	sort.Strings(blobs)
	cursor := func() string {
		service.mutex.Lock()
		defer service.mutex.Unlock()
		return service.fingerprintCursor
	}
	if err := service.scheduleMissingMediaFingerprints(ctx); err != nil {
		t.Fatal(err)
	}
	if cursor() != blobs[0] {
		t.Fatalf("cursor after the first page = %q, want %q", cursor(), blobs[0])
	}
	// A wake for the last blob queues it without moving the cursor.
	service.InspectionStored(blobs[2])
	if err := service.scheduleWokenFingerprints(ctx); err != nil {
		t.Fatal(err)
	}
	if cursor() != blobs[0] {
		t.Fatalf("a wake moved the cursor to %q", cursor())
	}
	if queued := fixture.queuedPHashBlobs(t); queued != 2 {
		t.Fatalf("queued %d pHash jobs, want 2", queued)
	}
	if err := service.scheduleMissingMediaFingerprints(ctx); err != nil {
		t.Fatal(err)
	}
	if cursor() != blobs[1] {
		t.Fatalf("cursor after the second page = %q, want %q", cursor(), blobs[1])
	}
	// Every remaining blob has queued work, so the walk reaches the end
	// and wraps.
	if err := service.scheduleMissingMediaFingerprints(ctx); err != nil {
		t.Fatal(err)
	}
	if cursor() != "" {
		t.Fatalf("cursor did not wrap: %q", cursor())
	}
	late, _ := fixture.addVideo(t, "late.mp4", 'w', 60_000)
	if err := service.scheduleMissingMediaFingerprints(ctx); err != nil {
		t.Fatal(err)
	}
	if queued := fixture.queuedPHashBlobs(t); queued != 4 {
		t.Fatalf("the wrapped walk missed %s: %d queued", late, queued)
	}
}

func TestRecoveryBoundsWaitingGoroutinesByLaneWorkers(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	const videos = 40
	seeder, err := New(fixture.database)
	if err != nil {
		t.Fatal(err)
	}
	seeder.SetGeneratedAssetRunner(parkedAssetRunner{})
	for index := range videos {
		blob, rendition := fixture.addNamedVideo(t, "bulk-"+strconv.Itoa(index)+".mp4")
		if _, err := seeder.scheduleFingerprintTarget(ctx, storage.FingerprintGenerationTarget{
			LibraryID: fixture.library.ID, BlobID: blob, RenditionID: rendition, DurationMS: 60_000},
			false); err != nil {
			t.Fatal(err)
		}
	}
	if err := seeder.Close(); err != nil {
		t.Fatal(err)
	}

	runtime.GC()
	before := runtime.NumGoroutine()
	runner := &recordingAssetRunner{started: map[string]bool{}}
	service := newPipelineService(t, fixture.database, runner)
	// Recovery also queues presentation assets for these renditions, so
	// the bound covers every lane.
	workers := 0
	for _, lane := range []workerLane{laneGeneral, laneMetadata, laneInteractiveMetadata, laneGeneratedAsset,
		laneFingerprint, laneInteractiveAsset, laneSprite, lanePeople} {
		workers += cap(service.workerPool(lane))
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	for pass := range 3 {
		if err := service.recoverAndLaunch(ctx, true); err != nil {
			t.Fatalf("recovery pass %d: %v", pass, err)
		}
		service.InspectionStored("unknown-blob")
	}
	waitFor(t, 2*time.Second, "running pHash jobs", func() bool { return runner.count() > 0 })
	service.mutex.Lock()
	launched := len(service.active)
	service.mutex.Unlock()
	// Each lane holds at most its workers plus as many waiting jobs.
	if launched > 2*workers {
		t.Fatalf("recovery launched %d jobs for %d workers", launched, workers)
	}
	// The recovery loop, the database pool and a few timers are the
	// fixed overhead.
	if grown := runtime.NumGoroutine() - before; grown > 2*workers+8 {
		t.Fatalf("recovery added %d goroutines for %d workers", grown, workers)
	}
}

// finishingAssetRunner completes every asset at once and counts finished
// fingerprint assets.
type finishingAssetRunner struct {
	database *storage.Database
	mutex    *sync.Mutex
	done     *int
}

func (runner finishingAssetRunner) Run(ctx context.Context, assetID, jobID string) (storage.GeneratedAsset, error) {
	if _, err := runner.database.ClaimGeneratedAsset(ctx, assetID, jobID); err != nil {
		return storage.GeneratedAsset{}, err
	}
	if err := runner.database.StartGeneratedAssetAttempt(ctx, assetID, jobID, "test", "test:software"); err != nil {
		return storage.GeneratedAsset{}, err
	}
	asset, err := runner.database.CompleteGeneratedAsset(ctx, assetID, jobID, assetID+".bin", strings.Repeat("a", 64), 1)
	if err == nil && asset.Type == string(storage.SeekAssetFingerprint) {
		runner.mutex.Lock()
		*runner.done++
		runner.mutex.Unlock()
	}
	return asset, err
}

func (finishingAssetRunner) Capabilities(context.Context) ([]generatedassets.Capability, error) {
	return []generatedassets.Capability{}, nil
}

// The fake runs no hardware: fingerprints decode in software, no playback
// encoder is sensed and capability results are not recorded.
func (finishingAssetRunner) FingerprintHardwareReady(context.Context) bool { return false }

func (finishingAssetRunner) SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error) {
	return generatedassets.Capability{}, false, nil
}

func (finishingAssetRunner) RecordCapabilityResult(string, bool) {}

func TestBoundedLaneRefillsAsJobsFinishWithoutWaitingForRecoveryPass(t *testing.T) {
	ctx := context.Background()
	fixture := newPipelineFixture(t)
	const videos = 12
	seeder, err := New(fixture.database)
	if err != nil {
		t.Fatal(err)
	}
	seeder.SetGeneratedAssetRunner(parkedAssetRunner{})
	for index := range videos {
		blob, rendition := fixture.addNamedVideo(t, "refill-"+strconv.Itoa(index)+".mp4")
		if _, err := seeder.scheduleFingerprintTarget(ctx, storage.FingerprintGenerationTarget{
			LibraryID: fixture.library.ID, BlobID: blob, RenditionID: rendition, DurationMS: 60_000},
			false); err != nil {
			t.Fatal(err)
		}
	}
	if err := seeder.Close(); err != nil {
		t.Fatal(err)
	}
	var mutex sync.Mutex
	done := 0
	service := newPipelineService(t, fixture.database,
		finishingAssetRunner{database: fixture.database, mutex: &mutex, done: &done})
	if err := service.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 5*time.Second, "every queued pHash job to finish", func() bool {
		mutex.Lock()
		defer mutex.Unlock()
		return done == videos
	})
}

// Occupy both explicit video workers with long-running fingerprints. Even
// without a retry pass, newly queued covers must reach both photo workers.
func TestProviderArtworkStartsBehindBlockedInteractiveFingerprints(t *testing.T) {
	ctx := t.Context()
	fixture := newPipelineFixture(t)
	runner := &recordingAssetRunner{started: map[string]bool{}}
	service := newPipelineService(t, fixture.database, runner)
	var blobs []string
	for index := range 2*cap(service.interactiveAssetWorkers) + 2 {
		blob, rendition := fixture.addNamedVideo(t, "photo-lane-"+strconv.Itoa(index)+".mp4")
		blobs = append(blobs, blob)
		_, _, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, blob, "force-"+rendition, storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: rendition, IntervalMS: 10000, Interactive: true})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := service.launchRunnable(ctx, map[workerLane]bool{laneInteractiveAsset: true}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "every interactive video worker to block", func() bool { return runner.count() == cap(service.interactiveAssetWorkers) })
	var covers []string
	for i, interactive := range []bool{true, false} {
		cover, _, _, err := fixture.database.RequestThumbnail(ctx, fixture.library.ID, blobs[i], "photo-"+strconv.Itoa(i), storage.ThumbnailParameters{Width: 640, Height: 360, RecipeVersion: "provider-scene-cover-v1", Interactive: interactive})
		if err != nil {
			t.Fatal(err)
		}
		covers = append(covers, cover.ID)
	}
	if err := service.launchRunnable(ctx, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, "both interactive and background photos to start", func() bool {
		runner.mutex.Lock()
		defer runner.mutex.Unlock()
		return runner.started[covers[0]] && runner.started[covers[1]]
	})
}

func TestFullLaneReservesRefillWithoutQueueRead(t *testing.T) {
	service := &Service{laneLaunches: map[workerLane]int{laneSprite: 2}, launchLanes: map[string]workerLane{"a": laneSprite}}
	if !service.laneFullLocked(laneSprite, 2) || !service.releaseLaneLocked("a") {
		t.Fatal("full lane lost its refill")
	}
	if service.laneFullLocked(laneSprite, 2) {
		t.Fatal("released lane still blocked")
	}
}
