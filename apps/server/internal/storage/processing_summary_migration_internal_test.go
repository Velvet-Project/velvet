package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// TestProcessingSummaryRetriesUpgradeMarksDeferredLookupsAndCoversTheCount
// upgrades a database from before migrationProcessingSummaryRetries:
// a rate-limited lookup that ended with its retry deferred is
// marked as scheduled, one that ended on demand is not, and the failure
// count gets an index that covers its reason.
func TestProcessingSummaryRetriesUpgradeMarksDeferredLookupsAndCoversTheCount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if database != nil {
			_ = database.Close()
		}
	})
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Summary upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for name, message := range map[string]string{
		"deferred":  "The provider rate limit was reached. An automatic retry is scheduled.",
		"on demand": "The metadata provider rate limit was reached. Try again later.",
	} {
		job, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: library.ID, Type: JobTypeLibraryScan,
			IdempotencyKey: "upgrade-" + name, MaxAttempts: 1, ProgressTotal: 1, ProgressUnit: "entity"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.FinishJob(ctx, job.ID, FinishJobParams{Status: JobFailed,
			Error: JobError{Code: ProcessingFailureRateLimited, Message: message}}); err != nil {
			t.Fatal(err)
		}
		ids[name] = job.ID
	}
	// The schema before the migration: no column, no failures index.
	for _, statement := range []string{
		`DROP INDEX operational_jobs_recent_failures_idx`,
		`ALTER TABLE operational_jobs DROP COLUMN retry_scheduled`,
		fmt.Sprintf(`DELETE FROM schema_migrations WHERE version>=%d`, migrationProcessingSummaryRetries),
	} {
		if _, err := database.sql.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]bool{"deferred": true, "on demand": false} {
		var scheduled bool
		if err := database.sql.QueryRowContext(ctx, `SELECT retry_scheduled FROM operational_jobs WHERE id=$1`,
			ids[name]).Scan(&scheduled); err != nil || scheduled != want {
			t.Fatalf("%s job retry_scheduled = %t, %v; want %t", name, scheduled, err, want)
		}
	}
	summary, err := database.GetProcessingSummary(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if summary.RateLimited != 1 || summary.Failed != 1 || len(summary.FailedReasons) != 1 ||
		summary.FailedReasons[0] != (ProcessingFailureReason{Code: ProcessingFailureRateLimited, Count: 1}) {
		t.Fatalf("summary after upgrade = rateLimited %d failed %d reasons %#v",
			summary.RateLimited, summary.Failed, summary.FailedReasons)
	}
	var definition string
	if err := database.sql.QueryRowContext(ctx, `SELECT indexdef FROM pg_indexes
		WHERE indexname='operational_jobs_recent_failures_idx'`).Scan(&definition); err != nil {
		t.Fatalf("recent failures index: %v", err)
	}
	if want := "(completed_at) INCLUDE (error_code, retry_scheduled) WHERE"; !strings.Contains(definition, want) {
		t.Fatalf("recent failures index = %s, want %s", definition, want)
	}
	// The queued and running counts keep the summary index.
	var kept int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_indexes
		WHERE indexname='operational_jobs_processing_summary_idx'`).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("summary index kept: %d, %v", kept, err)
	}
}
