package storage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestJobCompletionRejectsRetiredWorkers(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"expired completion", "expired retry", "recovered queued completion", "replacement cancellation"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			database, err := Open(ctx, Config{DSN: testDSN(t)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Lease fencing"})
			if err != nil {
				t.Fatal(err)
			}
			job, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: library.ID, Type: JobTypeMetadataProvider, IdempotencyKey: "lease", MaxAttempts: 3})
			if err != nil {
				t.Fatal(err)
			}
			job, err = database.ClaimJob(ctx, job.ID, "old-worker", time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			// Move only the durable lease clock. No sleeps or worker mocks: completion,
			// recovery, retry and cancellation all use the production storage boundary.
			if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET lease_expires_at=? WHERE id=?`), formatTime(time.Now().Add(-time.Second)), job.ID); err != nil {
				t.Fatal(err)
			}
			if scenario == "recovered queued completion" || scenario == "replacement cancellation" {
				recovered, err := database.RecoverAbandonedJobs(ctx, time.Now(), 20)
				if err != nil || len(recovered) != 1 || recovered[0].Status != JobQueued {
					t.Fatalf("recovery: %#v, %v", recovered, err)
				}
			}
			if scenario == "replacement cancellation" {
				if _, err := database.ClaimJob(ctx, job.ID, "new-worker", time.Minute); err != nil {
					t.Fatal(err)
				}
				if _, err := database.RequestJobCancellation(ctx, library.ID, job.ID); err != nil {
					t.Fatal(err)
				}
			}
			before, err := database.GetJob(ctx, library.ID, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			events, err := database.ListJobEvents(ctx, library.ID, job.ID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "expired retry" {
				_, err = database.RetryMetadataProviderJob(ctx, job.ID, "old-worker", "transient", "Retry later.")
			} else {
				status := JobSucceeded
				if scenario == "replacement cancellation" {
					status = JobCancelled
				}
				_, err = database.FinishJob(ctx, job.ID, FinishJobParams{WorkerID: "old-worker", Status: status})
			}
			if !errors.Is(err, ErrJobLeaseLost) {
				t.Fatalf("retired worker mutation = %v; want lease lost", err)
			}
			after, err := database.GetJob(ctx, library.ID, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			later, err := database.ListJobEvents(ctx, library.ID, job.ID, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			if after.Status != before.Status || after.LeaseOwner != before.LeaseOwner || after.Attempt != before.Attempt || len(later) != len(events) {
				t.Fatalf("retired worker changed job/events: before=%#v after=%#v events=%d/%d", before, after, len(events), len(later))
			}
			if scenario == "replacement cancellation" {
				terminal, err := database.FinishJob(ctx, job.ID, FinishJobParams{WorkerID: "new-worker", Status: JobCancelled})
				if err != nil || terminal.Status != JobCancelled {
					t.Fatalf("current worker cancellation: %#v, %v", terminal, err)
				}
			}
		})
	}
}

func TestGeneratedAssetRetryRejectsExpiredLease(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Asset retry"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID, Name: "Source", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: library.ID, SourceID: source.ID, RelativePath: "media.mp4", SHA256: strings.Repeat("a", 64), Size: 16, ModifiedAt: time.Now(), ObservedAt: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations: %v, %v", locations, err)
	}
	asset, job, _, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "retry", ThumbnailParameters{Width: 640, Height: 360})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimJob(ctx, job.ID, "old-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.FailGeneratedAsset(ctx, asset.ID, job.ID, "transient", "Try later."); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET lease_expires_at=? WHERE id=?`), formatTime(time.Now().Add(-time.Second)), job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.RetryGeneratedAssetJob(ctx, job.ID, "old-worker", "transient", "Try later."); !errors.Is(err, ErrJobLeaseLost) {
		t.Fatalf("expired asset retry = %v; want lease lost", err)
	}
	current, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	if err != nil || current.Status != string(GeneratedAssetFailed) {
		t.Fatalf("expired retry changed asset: %#v, %v", current, err)
	}
}
