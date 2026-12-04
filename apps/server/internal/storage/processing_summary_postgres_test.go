package storage_test

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// TestProcessingSummaryCountsRateLimitedLookupsApartOnPostgres is the
// counting rule: a metadata lookup ended by a provider's rate limit with its
// retry scheduled is not a failure to the administrator; one with no retry
// (an on-demand refresh) still is, under its own reason. The real failures
// are grouped by code, most first.
func TestProcessingSummaryCountsRateLimitedLookupsApartOnPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: isolatedPostgresDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Processing summary"})
	if err != nil {
		t.Fatal(err)
	}
	before, err := database.GetProcessingSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Two rate-limited lookups have their retry scheduled; the third (an
	// on-demand refresh) does not, so it is still a failure.
	failures := []struct {
		code           string
		retryScheduled bool
	}{{"rate_limited", true}, {"rate_limited", true}, {"rate_limited", false}, {"provider_failed", false},
		{"provider_failed", false}, {"source_unavailable", false}}
	for index, failure := range failures {
		job, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID, Type: storage.JobTypeLibraryScan,
			IdempotencyKey: fmt.Sprintf("summary-%d", index), MaxAttempts: 1, ProgressTotal: 1, ProgressUnit: "entity"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.FinishJob(ctx, job.ID, storage.FinishJobParams{Status: storage.JobFailed,
			Error:          storage.JobError{Code: failure.code, Message: "fixture failure"},
			RetryScheduled: failure.retryScheduled}); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID, Type: storage.JobTypeLibraryScan,
		IdempotencyKey: "summary-queued", MaxAttempts: 1, ProgressTotal: 1, ProgressUnit: "entity"}); err != nil {
		t.Fatal(err)
	}

	summary, err := database.GetProcessingSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := summary.Failed - before.Failed; got != 4 {
		t.Fatalf("failed grew by %d, want 4 (only scheduled retries are not failures)", got)
	}
	if got := summary.RateLimited - before.RateLimited; got != 2 {
		t.Fatalf("rate limited grew by %d, want 2", got)
	}
	if got := summary.Queued - before.Queued; got != 1 {
		t.Fatalf("queued grew by %d, want 1", got)
	}
	var total int64
	for _, reason := range summary.FailedReasons {
		total += reason.Count
		if reason.Code == "" {
			t.Fatalf("failed reasons = %#v", summary.FailedReasons)
		}
	}
	if total != summary.Failed {
		t.Fatalf("failed reasons add to %d, failed is %d", total, summary.Failed)
	}
	if !slices.IsSortedFunc(summary.FailedReasons, func(a, b storage.ProcessingFailureReason) int {
		return int(b.Count - a.Count)
	}) {
		t.Fatalf("failed reasons are not most first: %#v", summary.FailedReasons)
	}
	count := func(code string) int64 {
		for _, reason := range summary.FailedReasons {
			if reason.Code == code {
				return reason.Count
			}
		}
		return 0
	}
	beforeCount := func(code string) int64 {
		for _, reason := range before.FailedReasons {
			if reason.Code == code {
				return reason.Count
			}
		}
		return 0
	}
	for code, want := range map[string]int64{"provider_failed": 2, "source_unavailable": 1, "rate_limited": 1} {
		if got := count(code) - beforeCount(code); got != want {
			t.Fatalf("%s grew by %d, want %d: %#v", code, got, want, summary.FailedReasons)
		}
	}
}
