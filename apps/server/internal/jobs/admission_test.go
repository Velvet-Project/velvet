package jobs_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/jobs"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/scanner"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Bounds waits for work that should run. Work held by admission here stays
// held, so a slow runner cannot pass a broken check.
const settleBound = 10 * time.Second

func TestAdmissionDefersBackgroundWithoutClaimingOrBlockingManualLookup(t *testing.T) {
	for _, manualPause := range []bool{false, true} {
		t.Run(map[bool]string{false: "pressure", true: "metadata_lookups_pause"}[manualPause], func(t *testing.T) {
			ctx := context.Background()
			db, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			library, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Pressure"})
			if err != nil {
				t.Fatal(err)
			}
			service, err := jobs.New(db)
			if err != nil {
				t.Fatal(err)
			}
			defer service.Close()
			if manualPause {
				if err := db.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low", MetadataLookupsPaused: true}); err != nil {
					t.Fatal(err)
				}
			}
			var pressure atomic.Bool
			pressure.Store(true)
			service.SetBackgroundAdmission(func(context.Context) string {
				if !manualPause && pressure.Load() {
					return "Memory pressure: background work is waiting."
				}
				return ""
			}, 5*time.Millisecond)
			service.SetMetadataProviderRunner(&retryingMetadataRunner{calls: 1})
			background, _, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
				ProviderID: "provider", EntityID: "entity", Actor: "admin", Background: true, IdempotencyKey: "background"})
			if err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(settleBound)
			for service.DeferralReason(background.ID) == "" && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			queued, err := db.GetJob(ctx, library.ID, background.ID)
			if err != nil || queued.Status != storage.JobQueued || queued.Attempt != 0 || service.DeferralReason(background.ID) == "" {
				t.Fatalf("background was not safely deferred: %+v %v", queued, err)
			}
			manual, _, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
				ProviderID: "provider", EntityID: "entity", Actor: "admin", SearchQuery: "example", IdempotencyKey: "manual"})
			if err != nil {
				t.Fatal(err)
			}
			awaitSuccess := func(id string) {
				t.Helper()
				deadline := time.Now().Add(settleBound)
				for time.Now().Before(deadline) {
					job, err := db.GetJob(ctx, library.ID, id)
					if err == nil && job.Status == storage.JobSucceeded {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
				t.Fatalf("job %s did not complete", id)
			}
			awaitSuccess(manual.ID)
			pressure.Store(false)
			if manualPause {
				if err := db.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
					t.Fatal(err)
				}
			}
			awaitSuccess(background.ID)
			if service.DeferralReason(background.ID) != "" {
				t.Fatal("stale deferral after recovery")
			}
		})
	}
}

func TestMetadataSearchRunsDuringDiskStall(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	library, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Disk stall"})
	if err != nil {
		t.Fatal(err)
	}
	service, err := jobs.New(db)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	service.SetBackgroundAdmission(func(context.Context) string {
		return "Background work deferred: io stall time 40.0% (limit 20.0%)."
	}, 5*time.Millisecond)
	service.SetMetadataProviderRunner(succeedingMetadataRunner{})
	background, _, err := service.StartMetadataProvider(ctx, library.ID, jobs.StartMetadataProviderParams{
		ProviderID: "provider", EntityID: "entity", Actor: "system:metadata-refresh", Background: true, IdempotencyKey: "during-hash"})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(settleBound)
	for time.Now().Before(deadline) {
		job, err := db.GetJob(ctx, library.ID, background.ID)
		if err == nil && job.Status == storage.JobSucceeded {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("metadata search waited on disk stall")
}

func TestOperatorSceneRescanSkipsBackgroundAdmission(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	library, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Scene rescan"})
	if err != nil {
		t.Fatal(err)
	}
	service, err := jobs.New(db)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	service.SetBackgroundAdmission(func(context.Context) string {
		return "Background work deferred: io stall time 40.0% (limit 20.0%)."
	}, 5*time.Millisecond)
	runner := recordingPathScanRunner{started: make(chan string, 2)}
	service.SetPathScanRunner(runner)
	webhook, created, err := service.StartPathScan(ctx, library.ID, jobs.StartPathScanParams{
		Path: "/library/scene.mp4", EventType: "download", DeliveryID: "webhook-1"})
	if err != nil || !created {
		t.Fatalf("queue webhook scan: created=%t err=%v", created, err)
	}
	operator, created, err := service.StartPathScan(ctx, library.ID, jobs.StartPathScanParams{
		Path: "/library/scene.mp4", EventType: "scene-rescan", DeliveryID: "scene-rescan-1", Interactive: true})
	if err != nil || !created {
		t.Fatalf("queue scene rescan: created=%t err=%v", created, err)
	}
	select {
	case started := <-runner.started:
		if started != operator.ID {
			t.Fatalf("background scan ran ahead of the scene rescan: %s", started)
		}
	case <-time.After(settleBound):
		t.Fatal("scene rescan waited on background admission")
	}
	deadline := time.Now().Add(settleBound)
	for time.Now().Before(deadline) {
		operator, err = db.GetJob(ctx, library.ID, operator.ID)
		if err == nil && operator.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || operator.Status != storage.JobSucceeded {
		t.Fatalf("scene rescan did not finish: %#v, %v", operator, err)
	}
	webhook, err = db.GetJob(ctx, library.ID, webhook.ID)
	if err != nil || webhook.Status != storage.JobQueued || webhook.Attempt != 0 {
		t.Fatalf("webhook scan was not held for background admission: %#v, %v", webhook, err)
	}
}

type recordingPathScanRunner struct {
	started chan string
}

func (runner recordingPathScanRunner) ResolvePath(context.Context, string, string) (scanner.PathIdentity, error) {
	return scanner.PathIdentity{Path: "/library/scene.mp4", Size: 10, ModifiedUnixNano: 1}, nil
}

func (runner recordingPathScanRunner) RunPath(_ context.Context, jobID, _, _ string) (scanner.PathScanResult, error) {
	runner.started <- jobID
	return scanner.PathScanResult{ObservedFiles: 1}, nil
}

type succeedingMetadataRunner struct{}

func (succeedingMetadataRunner) RunWithIDOptions(context.Context, string, string, string, string, metadataservice.RunOptions) (metadataservice.RunResult, error) {
	return metadataservice.RunResult{CompletedAt: time.Now().UTC()}, nil
}

// ProviderPluginReady reports every provider ready, as one without a plugin is.
func (succeedingMetadataRunner) ProviderPluginReady(context.Context, string, string) (bool, error) {
	return true, nil
}

// The external runner is deliberately held open so admission, rather than job
// duration, determines whether a second provider request can start.
type heldMetadataRunner struct {
	started chan string
	release chan struct{}
}

func (runner *heldMetadataRunner) RunWithIDOptions(ctx context.Context, _, entityID, _, _ string, _ metadataservice.RunOptions) (metadataservice.RunResult, error) {
	select {
	case runner.started <- entityID:
	case <-ctx.Done():
		return metadataservice.RunResult{}, ctx.Err()
	}
	select {
	case <-runner.release:
		return metadataservice.RunResult{CompletedAt: time.Now().UTC()}, nil
	case <-ctx.Done():
		return metadataservice.RunResult{}, ctx.Err()
	}
}

// ProviderPluginReady reports every provider ready, as one without a plugin is.
func (*heldMetadataRunner) ProviderPluginReady(context.Context, string, string) (bool, error) {
	return true, nil
}

// Metadata lookups take no processing permit, so the intensity no longer
// bounds them: low mode runs as many as the metadata pool allows, and
// lowering the intensity interrupts none of them.
func TestProcessingIntensityDoesNotBoundOrInterruptMetadataLookups(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	lib, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Intensity"})
	if err != nil {
		t.Fatal(err)
	}
	if err = db.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "high"}); err != nil {
		t.Fatal(err)
	}
	service, err := jobs.New(db)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	service.SetMetadataWorkers(2)
	runner := &heldMetadataRunner{started: make(chan string, 2), release: make(chan struct{})}
	defer close(runner.release)
	service.SetMetadataProviderRunner(runner)
	if _, _, err := service.StartMetadataProvider(ctx, lib.ID, jobs.StartMetadataProviderParams{ProviderID: "provider", EntityID: "first", Actor: "admin", Background: true, IdempotencyKey: "first"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(settleBound):
		t.Fatal("high intensity did not start work")
	}
	if err = db.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low"}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := service.StartMetadataProvider(ctx, lib.ID, jobs.StartMetadataProviderParams{ProviderID: "provider", EntityID: "second", Actor: "admin", Background: true, IdempotencyKey: "second"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-runner.started:
	case <-time.After(settleBound):
		t.Fatal("low intensity held a second lookup the metadata pool has room for")
	}
	job, err := db.GetJobByIdempotencyKey(ctx, lib.ID, storage.JobTypeMetadataProvider, "first")
	if err != nil || job.Status != storage.JobRunning {
		t.Fatalf("lowering the intensity interrupted a running lookup: %#v %v", job, err)
	}
}

// Background work outside the job queue (the Dolby Vision profile backfill)
// waits on the same resource admission: memory pressure holds it, and it is
// admitted once the pressure clears.
func TestAwaitBackgroundAdmissionHoldsWorkOutsideTheQueueUnderMemoryPressure(t *testing.T) {
	ctx := context.Background()
	db, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	service, err := jobs.New(db)
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	var pressure atomic.Bool
	pressure.Store(true)
	service.SetBackgroundAdmission(func(context.Context) string {
		if pressure.Load() {
			return "Background work deferred: memory stall time 40.0% (limit 20.0%)."
		}
		return ""
	}, 5*time.Millisecond)
	held, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	if service.AwaitBackgroundAdmission(held, "dolby-vision-profile-backfill") {
		t.Fatal("background work was admitted under memory pressure")
	}
	admitted := make(chan bool, 1)
	go func() { admitted <- service.AwaitBackgroundAdmission(ctx, "dolby-vision-profile-backfill") }()
	time.Sleep(20 * time.Millisecond)
	pressure.Store(false)
	select {
	case ok := <-admitted:
		if !ok {
			t.Fatal("background work was refused once the pressure cleared")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("background work stayed held after the pressure cleared")
	}
}
