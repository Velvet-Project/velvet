package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/jobs"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/scanner"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// declaredRepository exposes exactly the methods jobs.Repository declares and
// hides every other method of the database it wraps. The job runner must
// retry, defer and hold through it as it does through storage itself: a
// capability the runner relies on but does not declare would be silently
// skipped here.
type declaredRepository struct{ jobs.Repository }

// failOncePathScanRunner fails the first path scan and succeeds afterwards.
type failOncePathScanRunner struct {
	mutex sync.Mutex
	calls int
}

func (runner *failOncePathScanRunner) ResolvePath(_ context.Context, _ string, path string) (scanner.PathIdentity, error) {
	return scanner.PathIdentity{Path: path, Size: 1, ModifiedUnixNano: 1}, nil
}

func (runner *failOncePathScanRunner) RunPath(context.Context, string, string, string) (scanner.PathScanResult, error) {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	runner.calls++
	if runner.calls == 1 {
		return scanner.PathScanResult{}, errors.New("path scan test failure")
	}
	return scanner.PathScanResult{ObservedFiles: 1}, nil
}

// failOnceExtensionTaskRunner fails the first extension task and succeeds
// afterwards.
type failOnceExtensionTaskRunner struct {
	mutex sync.Mutex
	calls int
}

func (runner *failOnceExtensionTaskRunner) RunExtensionTask(context.Context, string, string, json.RawMessage,
	string, string) (json.RawMessage, error) {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	runner.calls++
	if runner.calls == 1 {
		return nil, errors.New("extension task test failure")
	}
	return json.RawMessage(`{"ok":true}`), nil
}

func waitForTerminalJob(t *testing.T, repository jobs.Repository, libraryID, jobID string) storage.Job {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err := repository.GetJob(context.Background(), libraryID, jobID)
		if err == nil && (job.Status == storage.JobSucceeded || job.Status == storage.JobFailed) {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	job, err := repository.GetJob(context.Background(), libraryID, jobID)
	t.Fatalf("job did not finish: %#v, %v", job, err)
	return storage.Job{}
}

// TestRunnerRetriesThroughTheDeclaredRepository proves that path-scan,
// extension-task and metadata-provider retries are part of the job
// repository contract: a repository offering only what jobs.Repository
// declares still retries a failed attempt rather than failing the job.
func TestRunnerRetriesThroughTheDeclaredRepository(t *testing.T) {
	t.Run("path scan", func(t *testing.T) {
		fixture := newClassificationFixture(t)
		repository := declaredRepository{fixture.database}
		service, err := jobs.New(repository)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		runner := &failOncePathScanRunner{}
		service.SetPathScanRunner(runner)
		job, created, err := service.StartPathScan(context.Background(), fixture.libraryID,
			jobs.StartPathScanParams{Path: "/library/retry.mp4", DeliveryID: "declared-path-retry"})
		if err != nil || !created {
			t.Fatalf("start path scan: created=%t err=%v", created, err)
		}
		job = waitForTerminalJob(t, repository, fixture.libraryID, job.ID)
		if job.Status != storage.JobSucceeded || job.Attempt != 2 {
			t.Fatalf("path scan was not retried: status %s attempt %d error %#v", job.Status, job.Attempt, job.Error)
		}
	})
	t.Run("extension task", func(t *testing.T) {
		fixture := newClassificationFixture(t)
		repository := declaredRepository{fixture.database}
		service, err := jobs.New(repository)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		service.SetExtensionTaskRunner(&failOnceExtensionTaskRunner{})
		job, created, err := service.StartExtensionTask(context.Background(), fixture.libraryID,
			jobs.StartExtensionTaskParams{ExtensionID: "app.velvetproject.retry", TaskName: "analyze",
				IdempotencyKey: "declared-extension-retry", Payload: json.RawMessage(`{}`),
				ActorSubject: "system", ActorRole: "system"})
		if err != nil || !created {
			t.Fatalf("start extension task: created=%t err=%v", created, err)
		}
		job = waitForTerminalJob(t, repository, fixture.libraryID, job.ID)
		if job.Status != storage.JobSucceeded || job.Attempt != 2 {
			t.Fatalf("extension task was not retried: status %s attempt %d error %#v", job.Status, job.Attempt, job.Error)
		}
	})
	t.Run("metadata provider", func(t *testing.T) {
		fixture := newClassificationFixture(t)
		repository := declaredRepository{fixture.database}
		service, err := jobs.New(repository)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		service.SetMetadataProviderRunner(&retryingMetadataRunner{})
		job, created, err := service.StartMetadataProvider(context.Background(), fixture.libraryID,
			jobs.StartMetadataProviderParams{ProviderID: fixture.providerID, EntityID: fixture.entityID,
				Actor: "system:metadata-discovery", IdempotencyKey: "declared-metadata-retry"})
		if err != nil || !created {
			t.Fatalf("start metadata provider: created=%t err=%v", created, err)
		}
		job = waitForTerminalJob(t, repository, fixture.libraryID, job.ID)
		if job.Status != storage.JobSucceeded || job.Attempt != 2 {
			t.Fatalf("metadata provider run was not retried: status %s attempt %d error %#v",
				job.Status, job.Attempt, job.Error)
		}
	})
}

// runDeclaredClassifiedJob queues one metadata provider job and runs it
// through a repository that offers only what jobs.Repository declares.
func runDeclaredClassifiedJob(t *testing.T, fixture classificationFixture, runner *failingMetadataRunner,
	key string, requestJSON []byte) storage.Job {
	t.Helper()
	ctx := context.Background()
	repository := declaredRepository{fixture.database}
	service, err := jobs.New(repository)
	if err != nil {
		t.Fatal(err)
	}
	service.SetMetadataProviderRunner(runner)
	t.Cleanup(func() { _ = service.Close() })
	job, _, err := fixture.database.CreateJob(ctx, storage.CreateJobParams{LibraryID: fixture.libraryID,
		Type: storage.JobTypeMetadataProvider, IdempotencyKey: key, MaxAttempts: 3, ProgressTotal: 1,
		ProgressUnit: "entity", RequestJSON: requestJSON})
	if err != nil {
		t.Fatalf("queue metadata job: %v", err)
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("recover queued metadata job: %v", err)
	}
	return waitForTerminalJob(t, repository, fixture.libraryID, job.ID)
}

// TestRunnerDefersAndHoldsThroughTheDeclaredRepository proves that refresh
// deferral and the Provider Hold are part of the job repository contract: a
// throttled recurring refresh moves its target and holds the provider, and a
// held provider refuses a new run, through a repository offering only what
// jobs.Repository declares.
func TestRunnerDefersAndHoldsThroughTheDeclaredRepository(t *testing.T) {
	retryAt := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	fixture := newClassificationFixture(t)
	runner := &failingMetadataRunner{err: &metadataservice.RunFailure{Code: "rate_limited",
		Cause: metadataservice.ErrProviderFailed, RetryAt: retryAt}}
	job := runDeclaredClassifiedJob(t, fixture, runner, "declared-deferral",
		typedRequest(t, fixture.providerID, fixture.entityID, "system:metadata-refresh", "recurring"))
	if job.Status != storage.JobFailed || job.Error.Code != "rate_limited" ||
		job.Error.Message != "The provider rate limit was reached. An automatic retry is scheduled." {
		t.Fatalf("throttled recurring refresh = status %s error %#v", job.Status, job.Error)
	}
	deferred := fixture.database.deferrals()
	if len(deferred) != 1 || deferred[0].Purpose != "recurring" || !deferred[0].DueAt.Equal(retryAt) {
		t.Fatalf("refresh deferral = %#v, want one recurring deferral to %s", deferred, retryAt)
	}
	hold, err := fixture.database.MetadataProviderHold(context.Background(), fixture.providerID)
	if err != nil || !hold.Equal(retryAt) {
		t.Fatalf("provider hold = %v, %v; want %v", hold, err, retryAt)
	}

	service, err := jobs.New(declaredRepository{fixture.database})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	_, created, err := service.StartMetadataProvider(context.Background(), fixture.libraryID,
		jobs.StartMetadataProviderParams{ProviderID: fixture.providerID, EntityID: fixture.entityID,
			Actor: "admin", IdempotencyKey: "declared-held-start"})
	var held *metadataservice.ProviderHeldError
	if created || !errors.As(err, &held) || !held.Until.Equal(retryAt) {
		t.Fatalf("held start = created %t err %v", created, err)
	}
}
