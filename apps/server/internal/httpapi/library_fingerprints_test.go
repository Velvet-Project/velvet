package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// parkedFingerprintRunner never finishes generated assets, so queued
// fingerprint jobs stay countable for the test.
type parkedFingerprintRunner struct{}

func (parkedFingerprintRunner) Run(ctx context.Context, _, _ string) (storage.GeneratedAsset, error) {
	<-ctx.Done()
	return storage.GeneratedAsset{}, ctx.Err()
}

func (parkedFingerprintRunner) Capabilities(context.Context) ([]generatedassets.Capability, error) {
	return []generatedassets.Capability{}, nil
}

// The fake runs no hardware: fingerprints decode in software, no playback
// encoder is sensed and capability results are not recorded.
func (parkedFingerprintRunner) FingerprintHardwareReady(context.Context) bool { return false }

func (parkedFingerprintRunner) SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error) {
	return generatedassets.Capability{}, false, nil
}

func (parkedFingerprintRunner) RecordCapabilityResult(string, bool) {}

type fingerprintStatusBody struct {
	Videos, WithFingerprint, Missing, Queueable, Queued, Running, Failed int64
	FailedByReason                                                       []storage.FingerprintFailureCount
	QueueMissing, RetryFailed                                            *struct{ ID, Status string }
}

type fingerprintOperationBody struct {
	Created bool
	Job     struct {
		ID, Type, Status string
		Result           jobservice.FingerprintOperationResult
	}
}

func newFingerprintAdminFixture(t *testing.T) (*storage.Database, storage.Library) {
	t.Helper()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Library fingerprints"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Videos", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	for index := range 3 {
		now := time.Now().UTC()
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID,
			SourceID: source.ID, RelativePath: fmt.Sprintf("video-%d.mp4", index), SHA256: fmt.Sprintf("%064x", index+1),
			Size: 10, ModifiedAt: now, ObservedAt: now}}); err != nil {
			t.Fatal(err)
		}
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
			VideoCodec: "h264", Width: 320, Height: 180, DurationMS: 60_000}); err != nil {
			t.Fatal(err)
		}
	}
	targets, _, err := database.ListFingerprintGenerationTargetPage(ctx,
		storage.FingerprintTargetPage{LibraryID: library.ID, Limit: 10})
	if err != nil || len(targets) != 3 {
		t.Fatalf("fixture targets = %#v, %v", targets, err)
	}
	// The first video stays untouched; the others fail in ways the automatic
	// backfill never repairs: damage and a reproduced decode failure.
	for index, code := range []string{"media_undecodable", "media_damaged"} {
		target := targets[index+1]
		asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, target.BlobID, "fixture-"+target.BlobID,
			storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: target.RenditionID,
				IntervalMS: storage.FingerprintIntervalMS(target.DurationMS)})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
			t.Fatal(err)
		}
		if err := database.FailGeneratedAsset(ctx, asset.ID, job.ID, code, "fixture failure"); err != nil {
			t.Fatal(err)
		}
	}
	return database, library
}

func fingerprintAdminRoutes(t *testing.T, database *storage.Database, roles ...string) http.Handler {
	t.Helper()
	jobs, err := jobservice.New(database)
	if err != nil {
		t.Fatal(err)
	}
	jobs.SetGeneratedAssetRunner(parkedFingerprintRunner{})
	t.Cleanup(func() { _ = jobs.Close() })
	return httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "fingerprint-operator", Roles: roles}},
		Audit: database, Jobs: jobs, JobRecords: database, Libraries: database,
	}).Routes()
}

func serveFingerprintRequest(t *testing.T, routes http.Handler, method, target string, want int, into any) {
	t.Helper()
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(method, target, nil))
	if response.Code != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, target, response.Code, want, response.Body.String())
	}
	if into != nil {
		if err := json.Unmarshal(response.Body.Bytes(), into); err != nil {
			t.Fatalf("decode %s: %v", target, err)
		}
	}
}

func awaitFingerprintOperation(t *testing.T, database *storage.Database, libraryID, jobID string) storage.Job {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		job, err := database.GetJob(context.Background(), libraryID, jobID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Status == storage.JobSucceeded || job.Status == storage.JobFailed || job.Status == storage.JobCancelled {
			if job.Status != storage.JobSucceeded {
				t.Fatalf("fingerprint operation finished %s: %#v", job.Status, job.Error)
			}
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("fingerprint operation stayed %s", job.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func startFingerprintOperation(t *testing.T, routes http.Handler, database *storage.Database, libraryID,
	action string) jobservice.FingerprintOperationResult {
	t.Helper()
	var started fingerprintOperationBody
	serveFingerprintRequest(t, routes, http.MethodPost, "/api/v1/libraries/"+libraryID+"/fingerprints/"+action,
		http.StatusAccepted, &started)
	if !started.Created || started.Job.ID == "" {
		t.Fatalf("%s did not start an operation: %#v", action, started)
	}
	var result jobservice.FingerprintOperationResult
	job := awaitFingerprintOperation(t, database, libraryID, started.Job.ID)
	if err := json.Unmarshal(job.ResultJSON, &result); err != nil {
		t.Fatalf("decode %s result: %v", action, err)
	}
	return result
}

func TestLibraryFingerprintAdministrationRequiresAnAdministrator(t *testing.T) {
	database, library := newFingerprintAdminFixture(t)
	routes := fingerprintAdminRoutes(t, database, "user")
	base := "/api/v1/libraries/" + library.ID + "/fingerprints"
	serveFingerprintRequest(t, routes, http.MethodGet, base, http.StatusForbidden, nil)
	serveFingerprintRequest(t, routes, http.MethodPost, base+"/queue-missing", http.StatusForbidden, nil)
	serveFingerprintRequest(t, routes, http.MethodPost, base+"/retry-failed", http.StatusForbidden, nil)
	jobs, err := database.ListJobs(context.Background(), storage.ListJobsParams{LibraryID: library.ID, Limit: 100})
	if err != nil || len(jobs) != 2 {
		t.Fatalf("a forbidden request queued work: %d jobs, %v", len(jobs), err)
	}
}

func TestLibraryFingerprintOperationsQueueOnceAndReportCounts(t *testing.T) {
	ctx := context.Background()
	database, library := newFingerprintAdminFixture(t)
	routes := fingerprintAdminRoutes(t, database, "admin")
	base := "/api/v1/libraries/" + library.ID + "/fingerprints"
	read := func() fingerprintStatusBody {
		t.Helper()
		var status fingerprintStatusBody
		serveFingerprintRequest(t, routes, http.MethodGet, base, http.StatusOK, &status)
		return status
	}
	status := read()
	if status.Videos != 3 || status.Missing != 3 || status.Queueable != 1 || status.Queued != 0 ||
		status.Failed != 2 || len(status.FailedByReason) != 2 || status.QueueMissing != nil || status.RetryFailed != nil {
		t.Fatalf("initial status = %#v", status)
	}

	// An operation that is still queued is returned instead of starting another.
	active, created, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeFingerprintBackfill, IdempotencyKey: "fixture-active", MaxAttempts: 3})
	if err != nil || !created {
		t.Fatalf("seed active operation: %v", err)
	}
	var repeated fingerprintOperationBody
	serveFingerprintRequest(t, routes, http.MethodPost, base+"/queue-missing", http.StatusOK, &repeated)
	if repeated.Created || repeated.Job.ID != active.ID {
		t.Fatalf("an active operation was duplicated: %#v", repeated)
	}
	if _, err := database.RequestJobCancellation(ctx, library.ID, active.ID); err != nil {
		t.Fatal(err)
	}

	if result := startFingerprintOperation(t, routes, database, library.ID, "queue-missing"); result.Queued != 1 ||
		result.Examined != 1 {
		t.Fatalf("queue-missing result = %#v", result)
	}
	status = read()
	if status.Queued != 1 || status.Queueable != 0 || status.QueueMissing == nil ||
		status.QueueMissing.Status != string(storage.JobSucceeded) {
		t.Fatalf("status after queue-missing = %#v", status)
	}
	if result := startFingerprintOperation(t, routes, database, library.ID, "queue-missing"); result.Queued != 0 {
		t.Fatalf("pressing queue-missing again queued more work: %#v", result)
	}

	if result := startFingerprintOperation(t, routes, database, library.ID, "retry-failed"); result.Queued != 2 ||
		result.Examined != 2 {
		t.Fatalf("retry-failed result = %#v", result)
	}
	status = read()
	if status.Queued != 3 || status.Failed != 0 || len(status.FailedByReason) != 0 || status.RetryFailed == nil {
		t.Fatalf("status after retry-failed = %#v", status)
	}
	if result := startFingerprintOperation(t, routes, database, library.ID, "retry-failed"); result.Queued != 0 {
		t.Fatalf("pressing retry-failed again queued more work: %#v", result)
	}
	if result := startFingerprintOperation(t, routes, database, library.ID, "queue-missing"); result.Queued != 0 {
		t.Fatalf("queue-missing duplicated retried work: %#v", result)
	}
	serveFingerprintRequest(t, routes, http.MethodGet, "/api/v1/libraries/00000000-0000-0000-0000-000000000000/fingerprints",
		http.StatusNotFound, nil)
}

// staleFailedPageRepository hands the bulk retry its page of failed
// fingerprints and then, once, runs afterList, as concurrent recovery would
// between the listing and the loop reaching an asset.
type staleFailedPageRepository struct {
	*storage.Database
	afterList func()
}

func (repository *staleFailedPageRepository) ListFailedFingerprintAssetPage(ctx context.Context, libraryID,
	afterAssetID string, limit int, now time.Time) ([]storage.FailedFingerprintAsset, error) {
	page, err := repository.Database.ListFailedFingerprintAssetPage(ctx, libraryID, afterAssetID, limit, now)
	if afterList := repository.afterList; afterList != nil {
		repository.afterList = nil
		afterList()
	}
	return page, err
}

// TestRetryFailedFingerprintsRechecksTheDeferralWhenQueuing lists the third
// video as an ordinary failure, then lets recovery repair it and defer it
// before the bulk loop reaches it. Queuing it checks the deferral again, in
// the same update, so the stale listing cannot reopen it.
func TestRetryFailedFingerprintsRechecksTheDeferralWhenQueuing(t *testing.T) {
	ctx := context.Background()
	database, library := newFingerprintAdminFixture(t)
	targets, _, err := database.ListFingerprintGenerationTargetPage(ctx,
		storage.FingerprintTargetPage{LibraryID: library.ID, Limit: 10})
	if err != nil || len(targets) != 1 {
		t.Fatalf("untouched targets = %#v, %v", targets, err)
	}
	asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, targets[0].BlobID, "fixture-"+targets[0].BlobID,
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: targets[0].RenditionID,
			IntervalMS: storage.FingerprintIntervalMS(targets[0].DurationMS)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.FailGeneratedAsset(ctx, asset.ID, job.ID, "source_unavailable", "offline"); err != nil {
		t.Fatal(err)
	}
	repository := &staleFailedPageRepository{Database: database, afterList: func() {
		repaired, _, created, err := database.RepairFingerprintAsset(ctx, library.ID, asset.ID, time.Now().UTC())
		if err != nil || !created {
			t.Errorf("concurrent repair: created %t, %v", created, err)
			return
		}
		if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, repaired.JobID); err != nil {
			t.Error(err)
			return
		}
		if err := database.FailGeneratedAsset(ctx, asset.ID, repaired.JobID, storage.FingerprintDeferredSlowSeek,
			"deferred"); err != nil {
			t.Error(err)
		}
	}}
	jobs, err := jobservice.New(repository)
	if err != nil {
		t.Fatal(err)
	}
	jobs.SetGeneratedAssetRunner(parkedFingerprintRunner{})
	t.Cleanup(func() { _ = jobs.Close() })
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "fingerprint-operator", Roles: []string{"admin"}}},
		Audit: database, Jobs: jobs, JobRecords: database, Libraries: database,
	}).Routes()
	if result := startFingerprintOperation(t, routes, database, library.ID, "retry-failed"); result.Examined != 3 ||
		result.Queued != 2 || result.Deferred != 1 {
		t.Fatalf("retry-failed result = %#v, want the asset deferred after the listing left alone", result)
	}
	if current, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID); err != nil ||
		current.Status != string(storage.GeneratedAssetFailed) || current.Error.Code != storage.FingerprintDeferredSlowSeek {
		t.Fatalf("asset after the bulk retry = %#v, %v; want it still deferred", current, err)
	}
}

// TestRetryFailedFingerprintsLeavesDeferredPHashesToTheirBackoff defers the
// fixture's third video (its accurate-seek fallback ran past its budget):
// the bulk retry queues the other two failures and skips it, counting it as
// deferred, while retrying that one asset on its own still overrides the
// backoff.
func TestRetryFailedFingerprintsLeavesDeferredPHashesToTheirBackoff(t *testing.T) {
	ctx := context.Background()
	database, library := newFingerprintAdminFixture(t)
	routes := fingerprintAdminRoutes(t, database, "admin")
	targets, _, err := database.ListFingerprintGenerationTargetPage(ctx,
		storage.FingerprintTargetPage{LibraryID: library.ID, Limit: 10})
	if err != nil || len(targets) != 1 {
		t.Fatalf("untouched targets = %#v, %v", targets, err)
	}
	asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, targets[0].BlobID, "fixture-"+targets[0].BlobID,
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: targets[0].RenditionID,
			IntervalMS: storage.FingerprintIntervalMS(targets[0].DurationMS)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.FailGeneratedAsset(ctx, asset.ID, job.ID, storage.FingerprintDeferredSlowSeek, "deferred"); err != nil {
		t.Fatal(err)
	}
	if result := startFingerprintOperation(t, routes, database, library.ID, "retry-failed"); result.Examined != 3 ||
		result.Queued != 2 || result.Deferred != 1 || result.Skipped != 1 {
		t.Fatalf("retry-failed result = %#v, want the deferred pHash skipped and counted", result)
	}
	if current, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID); err != nil ||
		current.Status != string(storage.GeneratedAssetFailed) {
		t.Fatalf("deferred asset after the bulk retry = %#v, %v; want it still failed", current, err)
	}
	if _, _, created, err := database.RegenerateThumbnail(ctx, library.ID, asset.ID, "operator-single-retry", false); err != nil ||
		!created {
		t.Fatalf("a single-asset retry of the deferred pHash: created %t, %v; want it to override the backoff", created, err)
	}
}

func TestFingerprintRetryByReason(t *testing.T) {
	database, library := newFingerprintAdminFixture(t)
	routes := fingerprintAdminRoutes(t, database, "admin")
	base := "/api/v1/libraries/" + library.ID + "/fingerprints"
	var before, after fingerprintStatusBody
	serveFingerprintRequest(t, routes, http.MethodGet, base, http.StatusOK, &before)
	if len(before.FailedByReason) != 2 {
		t.Fatal(before)
	}
	serveFingerprintRequest(t, routes, http.MethodPost, base+"/retry-failed?reason=", http.StatusBadRequest, nil)
	serveFingerprintRequest(t, routes, http.MethodPost, base+"/retry-failed?reason=absent", http.StatusBadRequest, nil)
	reason := before.FailedByReason[0].Reason
	result := startFingerprintOperation(t, routes, database, library.ID, "retry-failed?reason="+reason)
	serveFingerprintRequest(t, routes, http.MethodGet, base, http.StatusOK, &after)
	if result.Queued != 1 || result.Examined != 1 || len(after.FailedByReason) != 1 || after.FailedByReason[0].Reason == reason {
		t.Fatalf("retry %s: %+v, %+v", reason, result, after)
	}
}
