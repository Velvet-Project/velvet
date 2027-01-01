package jobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/jobs"
	metadataservice "github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// openClassificationDatabase opens a new migrated database of the test's
// own.
func openClassificationDatabase(t *testing.T) *storage.Database {
	t.Helper()
	database, _ := openClassificationDatabaseDSN(t)
	return database
}

// openClassificationDatabaseDSN is openClassificationDatabase that also
// returns the DSN, for a test that must write rows as an older server did.
func openClassificationDatabaseDSN(t *testing.T) (*storage.Database, string) {
	t.Helper()
	return storagetest.OpenDSN(t)
}

// deferralRecordingDatabase forwards to storage and records the refresh
// deferrals the job runner asks for, on their own or with a run's end.
type deferralRecordingDatabase struct {
	*storage.Database
	mutex    sync.Mutex
	deferred []storage.MetadataProviderRefreshTarget
}

func (database *deferralRecordingDatabase) DeferMetadataProviderRefresh(ctx context.Context,
	target storage.MetadataProviderRefreshTarget) error {
	database.mutex.Lock()
	database.deferred = append(database.deferred, target)
	database.mutex.Unlock()
	return database.Database.DeferMetadataProviderRefresh(ctx, target)
}

// FinishJob records the deferral a cover-holding run writes with its end,
// as the same deferral.
func (database *deferralRecordingDatabase) FinishJob(ctx context.Context, jobID string,
	params storage.FinishJobParams) (storage.Job, error) {
	job, err := database.Database.FinishJob(ctx, jobID, params)
	if err == nil && params.SceneCoverHold != nil && params.SceneCoverHold.Deferral != nil {
		database.mutex.Lock()
		database.deferred = append(database.deferred, *params.SceneCoverHold.Deferral)
		database.mutex.Unlock()
	}
	return job, err
}

func (database *deferralRecordingDatabase) deferrals() []storage.MetadataProviderRefreshTarget {
	database.mutex.Lock()
	defer database.mutex.Unlock()
	return append([]storage.MetadataProviderRefreshTarget(nil), database.deferred...)
}

type failingMetadataRunner struct {
	mutex sync.Mutex
	err   error
	calls int
}

func (runner *failingMetadataRunner) RunWithIDOptions(context.Context, string, string, string, string,
	metadataservice.RunOptions) (metadataservice.RunResult, error) {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	runner.calls++
	return metadataservice.RunResult{}, runner.err
}

// ProviderPluginReady reports every provider ready, as one without a plugin is.
func (*failingMetadataRunner) ProviderPluginReady(context.Context, string, string) (bool, error) {
	return true, nil
}

func (runner *failingMetadataRunner) callCount() int {
	runner.mutex.Lock()
	defer runner.mutex.Unlock()
	return runner.calls
}

type classificationFixture struct {
	database   *deferralRecordingDatabase
	libraryID  string
	providerID string
	entityID   string
}

func newClassificationFixture(t *testing.T) classificationFixture {
	t.Helper()
	ctx := context.Background()
	database := &deferralRecordingDatabase{Database: openClassificationDatabase(t)}
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Refresh classification"})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "classification", Name: "Classification provider", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/graphql", AllowedFields: []string{"external_alias", "title"},
	})
	if err != nil {
		t.Fatal(err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Classified performer"})
	if err != nil {
		t.Fatal(err)
	}
	return classificationFixture{database: database, libraryID: library.ID, providerID: provider.ID, entityID: performer.ID}
}

// runClassifiedJob queues one metadata provider job whose request carries
// requestJSON verbatim, as an older server would have written it, and waits
// for it to finish.
func runClassifiedJob(t *testing.T, fixture classificationFixture, runner *failingMetadataRunner,
	key string, requestJSON []byte) storage.Job {
	t.Helper()
	ctx := context.Background()
	service, err := jobs.New(fixture.database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetMetadataProviderRunner(runner)
	t.Cleanup(func() { _ = service.Close() })
	if _, _, err := fixture.database.CreateJob(ctx, storage.CreateJobParams{LibraryID: fixture.libraryID,
		Type: storage.JobTypeMetadataProvider, IdempotencyKey: key, MaxAttempts: 3, ProgressTotal: 1,
		ProgressUnit: "entity", RequestJSON: requestJSON}); err != nil {
		t.Fatalf("queue legacy metadata job: %v", err)
	}
	if err := service.Recover(ctx); err != nil {
		t.Fatalf("recover queued metadata job: %v", err)
	}
	job, err := fixture.database.GetJobByIdempotencyKey(ctx, fixture.libraryID, storage.JobTypeMetadataProvider, key)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		job, err = fixture.database.GetJob(ctx, fixture.libraryID, job.ID)
		if err == nil && (job.Status == storage.JobSucceeded || job.Status == storage.JobFailed) {
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("metadata job did not finish: %#v, %v", job, err)
	return storage.Job{}
}

// typedRequest writes a metadata provider request. Without a purpose it is
// the legacy actor-only form; with one it is the form the scheduler writes.
func typedRequest(t *testing.T, providerID, entityID, actor, purpose string) []byte {
	t.Helper()
	request := map[string]string{"providerId": providerID, "entityId": entityID, "actor": actor, "kind": "performer"}
	if purpose != "" {
		request["purpose"] = purpose
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

// TestRefreshClassificationCharacterization pins, on both databases, what a
// metadata provider job does with each class of run failure for each refresh
// purpose. Most requests are written in the legacy actor-only form, so the
// test also proves old queued jobs keep running the same way; the typed
// cases are the form the scheduler writes now.
func TestRefreshClassificationCharacterization(t *testing.T) {
	retryAt := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	type expectation struct {
		status   storage.JobStatus
		code     string
		message  string
		outcome  string
		attempts int
		// deferPurpose names the refresh target purpose the runner asks
		// storage to defer, or "" when nothing is deferred.
		deferPurpose string
		deferAt      time.Time
	}
	cases := []struct {
		name  string
		actor string
		// purpose, when set, writes the request in the typed form instead
		// of the legacy actor-only form.
		purpose string
		err     error
		want    expectation
	}{
		{name: "operator no match", actor: "admin",
			err:  &metadataservice.RunFailure{Code: "no_match", Cause: metadataservice.ErrAmbiguousMatch},
			want: expectation{status: storage.JobSucceeded, outcome: "no_match", attempts: 1}},
		{name: "scheduled review required", actor: "system:metadata-refresh",
			err:  &metadataservice.RunFailure{Code: "match_review_required", Cause: metadataservice.ErrAmbiguousMatch},
			want: expectation{status: storage.JobSucceeded, outcome: "review_required", attempts: 1}},
		{name: "transient upstream retries", actor: "system:metadata-refresh",
			err: &metadataservice.RunFailure{Code: "upstream_unavailable", Cause: metadataservice.ErrProviderFailed},
			want: expectation{status: storage.JobFailed, code: "upstream_unavailable", attempts: 3,
				message: "The metadata provider is temporarily unavailable."}},
		{name: "uncoded provider failure retries", actor: "admin", err: metadataservice.ErrProviderFailed,
			want: expectation{status: storage.JobFailed, code: "metadata_provider_failed", attempts: 3,
				message: "The metadata provider refresh failed."}},
		{name: "invalid result is permanent", actor: "admin",
			err: &metadataservice.RunFailure{Code: "invalid_result", Cause: metadataservice.ErrInvalidResult},
			want: expectation{status: storage.JobFailed, code: "invalid_result", attempts: 1,
				message: "The metadata provider returned an invalid response."}},
		{name: "credentials rejected is permanent", actor: "system:metadata-refresh",
			err: &metadataservice.RunFailure{Code: "authentication_failed", Cause: metadataservice.ErrProviderFailed},
			want: expectation{status: storage.JobFailed, code: "authentication_failed", attempts: 1,
				message: "The metadata provider rejected its credentials. Check the provider configuration."}},
		{name: "operator rate limit is not deferred", actor: "admin",
			err: &metadataservice.RunFailure{Code: "rate_limited", Cause: metadataservice.ErrProviderFailed, RetryAt: retryAt},
			want: expectation{status: storage.JobFailed, code: "rate_limited", attempts: 1,
				message: "The metadata provider rate limit was reached. Try again later."}},
		{name: "fingerprint match rate limit is not deferred", actor: "fingerprint-match",
			err: &metadataservice.RunFailure{Code: "rate_limited", Cause: metadataservice.ErrProviderFailed, RetryAt: retryAt},
			want: expectation{status: storage.JobFailed, code: "rate_limited", attempts: 1,
				message: "The metadata provider rate limit was reached. Try again later."}},
		{name: "recurring rate limit defers to Retry-After", actor: "system:metadata-refresh",
			err: &metadataservice.RunFailure{Code: "rate_limited", Cause: metadataservice.ErrProviderFailed, RetryAt: retryAt},
			want: expectation{status: storage.JobFailed, code: "rate_limited", attempts: 1,
				message:      "The provider rate limit was reached. An automatic retry is scheduled.",
				deferPurpose: "recurring", deferAt: retryAt}},
		{name: "discovery rate limit defers to Retry-After", actor: "system:stash-migration-discovery",
			err: &metadataservice.RunFailure{Code: "rate_limited", Cause: metadataservice.ErrProviderFailed, RetryAt: retryAt},
			want: expectation{status: storage.JobFailed, code: "rate_limited", attempts: 1,
				message:      "The provider rate limit was reached. An automatic retry is scheduled.",
				deferPurpose: "discovery", deferAt: retryAt}},
		{name: "discovery rate limit without Retry-After waits a minute", actor: "system:stash-migration-discovery",
			err: &metadataservice.RunFailure{Code: "rate_limited", Cause: metadataservice.ErrProviderFailed},
			want: expectation{status: storage.JobFailed, code: "rate_limited", attempts: 1,
				message:      "The provider rate limit was reached. An automatic retry is scheduled.",
				deferPurpose: "discovery"}},
		{name: "typed recurring rate limit defers to Retry-After", actor: "system:metadata-refresh", purpose: "recurring",
			err: &metadataservice.RunFailure{Code: "rate_limited", Cause: metadataservice.ErrProviderFailed, RetryAt: retryAt},
			want: expectation{status: storage.JobFailed, code: "rate_limited", attempts: 1,
				message:      "The provider rate limit was reached. An automatic retry is scheduled.",
				deferPurpose: "recurring", deferAt: retryAt}},
		{name: "typed interest rate limit defers as recurring", actor: "system:metadata-refresh", purpose: "interest",
			err: &metadataservice.RunFailure{Code: "rate_limited", Cause: metadataservice.ErrProviderFailed, RetryAt: retryAt},
			want: expectation{status: storage.JobFailed, code: "rate_limited", attempts: 1,
				message:      "The provider rate limit was reached. An automatic retry is scheduled.",
				deferPurpose: "recurring", deferAt: retryAt}},
		{name: "typed discovery rate limit defers to Retry-After", actor: "system:stash-migration-discovery", purpose: "discovery",
			err: &metadataservice.RunFailure{Code: "rate_limited", Cause: metadataservice.ErrProviderFailed, RetryAt: retryAt},
			want: expectation{status: storage.JobFailed, code: "rate_limited", attempts: 1,
				message:      "The provider rate limit was reached. An automatic retry is scheduled.",
				deferPurpose: "discovery", deferAt: retryAt}},
		{name: "typed recurring transient failure retries", actor: "system:metadata-refresh", purpose: "recurring",
			err: &metadataservice.RunFailure{Code: "timeout", Cause: metadataservice.ErrProviderFailed},
			want: expectation{status: storage.JobFailed, code: "timeout", attempts: 3,
				message: "The metadata provider request timed out."}},
		{name: "typed interest no match", actor: "system:metadata-refresh", purpose: "interest",
			err:  &metadataservice.RunFailure{Code: "no_match", Cause: metadataservice.ErrAmbiguousMatch},
			want: expectation{status: storage.JobSucceeded, outcome: "no_match", attempts: 1}},
	}
	for index, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			fixture := newClassificationFixture(t)
			runner := &failingMetadataRunner{err: test.err}
			started := time.Now()
			job := runClassifiedJob(t, fixture, runner, "classification-"+strconv.Itoa(index),
				typedRequest(t, fixture.providerID, fixture.entityID, test.actor, test.purpose))
			if job.Status != test.want.status || job.Error.Code != test.want.code ||
				job.Error.Message != test.want.message || job.Attempt != int64(test.want.attempts) ||
				runner.callCount() != test.want.attempts {
				t.Fatalf("job = status %s code %q message %q attempt %d calls %d, want %#v",
					job.Status, job.Error.Code, job.Error.Message, job.Attempt, runner.callCount(), test.want)
			}
			if test.want.outcome != "" {
				var result struct {
					Outcome    string                        `json:"outcome"`
					Diagnostic metadataservice.RunDiagnostic `json:"diagnostic"`
				}
				if err := json.Unmarshal(job.ResultJSON, &result); err != nil || result.Outcome != test.want.outcome ||
					result.Diagnostic.Retryable {
					t.Fatalf("outcome result = %s, %v", job.ResultJSON, err)
				}
				var failure *metadataservice.RunFailure
				if errors.As(test.err, &failure) && result.Diagnostic.Code != failure.Code {
					t.Fatalf("outcome diagnostic code = %q, want %q", result.Diagnostic.Code, failure.Code)
				}
			}
			// A rate-limited lookup counts as waiting to retry only when its
			// retry was deferred; an on-demand one stays a failure the
			// administrator sees.
			if test.want.code == "rate_limited" {
				summary, err := fixture.database.GetProcessingSummary(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				rateLimitedReason := int64(0)
				for _, reason := range summary.FailedReasons {
					if reason.Code == "rate_limited" {
						rateLimitedReason = reason.Count
					}
				}
				if scheduled := test.want.deferPurpose != ""; scheduled &&
					(summary.RateLimited != 1 || summary.Failed != 0 || rateLimitedReason != 0) ||
					!scheduled && (summary.RateLimited != 0 || summary.Failed != 1 || rateLimitedReason != 1) {
					t.Fatalf("summary rateLimited %d failed %d rate_limited reason %d, deferred %t",
						summary.RateLimited, summary.Failed, rateLimitedReason, scheduled)
				}
			}
			deferred := fixture.database.deferrals()
			if test.want.deferPurpose == "" {
				if len(deferred) != 0 {
					t.Fatalf("unexpected deferral: %#v", deferred)
				}
				return
			}
			if len(deferred) != 1 || deferred[0].Purpose != test.want.deferPurpose ||
				deferred[0].ProviderID != fixture.providerID || deferred[0].EntityID != fixture.entityID ||
				deferred[0].LibraryID != fixture.libraryID {
				t.Fatalf("deferral = %#v, want purpose %q", deferred, test.want.deferPurpose)
			}
			if !test.want.deferAt.IsZero() && !deferred[0].DueAt.Equal(test.want.deferAt) {
				t.Fatalf("deferral due %s, want Retry-After %s", deferred[0].DueAt, test.want.deferAt)
			}
			if test.want.deferAt.IsZero() && (deferred[0].DueAt.Before(started.Add(time.Minute)) ||
				deferred[0].DueAt.After(time.Now().Add(time.Minute))) {
				t.Fatalf("deferral due %s is not one minute out", deferred[0].DueAt)
			}
		})
	}
}

// TestStartMetadataProviderRunOptionValidation pins which run-option
// combinations the job runner refuses before queuing.
func TestStartMetadataProviderRunOptionValidation(t *testing.T) {
	ctx := context.Background()
	database := openClassificationDatabase(t)
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Run options"})
	if err != nil {
		t.Fatal(err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatal(err)
	}
	service.SetMetadataProviderRunner(&failingMetadataRunner{err: metadataservice.ErrProviderFailed})
	t.Cleanup(func() { _ = service.Close() })
	long := func(length int) string { return strings.Repeat("a", length) }
	cases := []struct {
		name    string
		params  jobs.StartMetadataProviderParams
		invalid bool
		cause   error
	}{
		{name: "plain", params: jobs.StartMetadataProviderParams{}},
		{name: "search", params: jobs.StartMetadataProviderParams{SearchQuery: "query"}},
		{name: "external id", params: jobs.StartMetadataProviderParams{ExternalID: "remote"}},
		{name: "background", params: jobs.StartMetadataProviderParams{Background: true}},
		{name: "gallery pull", params: jobs.StartMetadataProviderParams{PullGalleries: true}},
		{name: "whitespace search is empty", params: jobs.StartMetadataProviderParams{Background: true, SearchQuery: "  "}},
		{name: "search at limit", params: jobs.StartMetadataProviderParams{SearchQuery: " " + long(500) + " "}},
		{name: "external id at limit", params: jobs.StartMetadataProviderParams{ExternalID: long(512)}},
		{name: "search too long", params: jobs.StartMetadataProviderParams{SearchQuery: long(501)}, invalid: true},
		{name: "external id too long", params: jobs.StartMetadataProviderParams{ExternalID: long(513)}, invalid: true},
		{name: "search and external id", params: jobs.StartMetadataProviderParams{SearchQuery: "q", ExternalID: "e"}, invalid: true,
			cause: metadataservice.ErrRunLookupConflict},
		{name: "background search", params: jobs.StartMetadataProviderParams{Background: true, SearchQuery: "q"}, invalid: true,
			cause: metadataservice.ErrRunLookupConflict},
		{name: "background external id", params: jobs.StartMetadataProviderParams{Background: true, ExternalID: "e"}, invalid: true,
			cause: metadataservice.ErrRunLookupConflict},
		{name: "gallery pull search", params: jobs.StartMetadataProviderParams{PullGalleries: true, SearchQuery: "q"}, invalid: true},
		{name: "gallery pull external id", params: jobs.StartMetadataProviderParams{PullGalleries: true, ExternalID: "e"}, invalid: true},
		{name: "gallery pull background", params: jobs.StartMetadataProviderParams{PullGalleries: true, Background: true}, invalid: true,
			cause: metadataservice.ErrRunGalleryPullCombined},
	}
	for index, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			params := test.params
			params.ProviderID, params.EntityID, params.Actor = "provider", "entity", "admin"
			params.IdempotencyKey = "run-options-" + strconv.Itoa(index)
			_, _, err := service.StartMetadataProvider(ctx, library.ID, params)
			if test.invalid != errors.Is(err, storage.ErrInvalidJob) || (!test.invalid && err != nil) {
				t.Fatalf("StartMetadataProvider(%s) err = %v, want invalid=%t", test.name, err, test.invalid)
			}
			if test.cause != nil && !errors.Is(err, test.cause) {
				t.Fatalf("StartMetadataProvider(%s) err = %v, want cause %v", test.name, err, test.cause)
			}
		})
	}
}
