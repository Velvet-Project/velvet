package storage

import (
	"context"
	"testing"
	"time"
)

func TestLeaseSweepContinuesPastFailedTransition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	claim := func(key string, lease time.Duration) Job {
		t.Helper()
		job, _, err := db.CreateJob(ctx, CreateJobParams{LibraryID: defaultLibraryID, Type: JobTypeSyntheticMedia, IdempotencyKey: key, MaxAttempts: 2, ProgressTotal: 1})
		if err != nil {
			t.Fatal(err)
		}
		claimed, err := db.ClaimJob(ctx, job.ID, "worker", lease)
		if err != nil {
			t.Fatal(err)
		}
		return claimed
	}
	first := claim("first", time.Second)
	second := claim("second", time.Minute)
	// Reject only the first retry. Its transaction should roll back independently.
	if _, err := db.sql.ExecContext(ctx, `ALTER TABLE operational_jobs ADD CONSTRAINT fail_first_retry CHECK (idempotency_key <> 'first' OR status <> 'queued')`); err != nil {
		t.Fatal(err)
	}
	now := second.LeaseExpiresAt.Add(time.Second)
	jobs, err := db.RecoverAbandonedJobs(ctx, now, 10)
	if err == nil || len(jobs) != 1 || jobs[0].ID != second.ID || jobs[0].Status != JobQueued {
		t.Fatalf("unexpected partial recovery: %v %v", jobs, err)
	}
	if _, err := db.sql.ExecContext(ctx, `ALTER TABLE operational_jobs DROP CONSTRAINT fail_first_retry`); err != nil {
		t.Fatal(err)
	}
	jobs, err = db.RecoverAbandonedJobs(ctx, now, 10)
	if err != nil || len(jobs) != 1 || jobs[0].ID != first.ID {
		t.Fatalf("unexpected retry: %v %v", jobs, err)
	}
}
