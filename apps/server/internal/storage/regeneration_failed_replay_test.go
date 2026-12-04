package storage_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// failJob runs job on assetID to a failure as a worker does: it claims the
// job, fails the asset's attempt, and finishes the job failed, so the job a
// replay meets is a real failed row (JobFailed), not one left queued.
func failJob(t *testing.T, database *storage.Database, assetID, jobID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.ClaimJob(ctx, jobID, "test-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, assetID, jobID); err != nil {
		t.Fatal(err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, assetID, jobID, "test", "test:software"); err != nil {
		t.Fatal(err)
	}
	if err := database.FailGeneratedAsset(ctx, assetID, jobID, "generation_failed", "fixture failure"); err != nil {
		t.Fatal(err)
	}
	failure := storage.JobError{Code: "generation_failed", Message: "fixture failure"}
	finished, err := database.FinishJob(ctx, jobID, storage.FinishJobParams{WorkerID: "test-worker",
		Status: storage.JobFailed, Error: failure, Result: json.RawMessage(`{}`)})
	if err != nil || finished.Status != storage.JobFailed {
		t.Fatalf("fixture job = %+v, %v; want it failed", finished, err)
	}
}

// queueAgainInTheBackground is recovery queuing assetID again in the
// background under key, which it returns the job of.
func queueAgainInTheBackground(t *testing.T, database *storage.Database, libraryID, assetID, key string) storage.Job {
	t.Helper()
	_, job, created, err := database.RegenerateThumbnail(context.Background(), libraryID, assetID, key, false)
	if err != nil || !created || storage.JobRequestInteractive(string(job.RequestJSON)) {
		t.Fatalf("background requeue %s = %+v created=%t, %v", key, job, created, err)
	}
	return job
}

// assertTheReplayIsJ checks a replay of K returned K's job J, created
// nothing, and left recovery's background job B queued with the asset on it.
func assertTheReplayIsJ(t *testing.T, database *storage.Database, libraryID, assetID string, replayed storage.Job,
	created bool, err error, j, b storage.Job) {
	t.Helper()
	ctx := context.Background()
	if err != nil || created || replayed.ID != j.ID {
		t.Fatalf("replay of K = job %s created=%t, %v; want K's job %s", replayed.ID, created, err, j.ID)
	}
	if background, err := database.GetJob(ctx, libraryID, b.ID); err != nil || background.Status != storage.JobQueued {
		t.Fatalf("recovery's job = %+v, %v; want it still queued", background, err)
	}
	if asset, err := database.GetGeneratedAsset(ctx, libraryID, assetID); err != nil || asset.JobID != b.ID ||
		asset.Status != string(storage.GeneratedAssetPending) {
		t.Fatalf("asset = %+v, %v; want it pending on recovery's job %s", asset, err, b.ID)
	}
}

// The same request key always means the same job. A
// person's regeneration K promoted the asset (job J under K's key); J failed
// and recovery queued the asset again in the background (job B). A replay of
// K is J: it neither inserts K's key again, which failed with a duplicate
// key, nor cancels B.
func TestAReplayedRegenerationAfterItsJobFailedIsThatJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, libraryID, asset := failedThumbnail(t)
	queueAgainInTheBackground(t, database, libraryID, asset.ID, "recovery-1")
	_, j, created, err := database.RegenerateThumbnail(ctx, libraryID, asset.ID, "person-k", true)
	if err != nil || !created {
		t.Fatalf("promotion = %+v created=%t, %v", j, created, err)
	}
	failJob(t, database, asset.ID, j.ID)
	b := queueAgainInTheBackground(t, database, libraryID, asset.ID, "recovery-2")
	_, replayed, created, err := database.RegenerateThumbnail(ctx, libraryID, asset.ID, "person-k", true)
	assertTheReplayIsJ(t, database, libraryID, asset.ID, replayed, created, err, j, b)
}

// A person's request (requestGeneratedAsset,
// which an interactive thumbnail request is too) is keyed by its asset, not
// by its key, once the asset exists: K made the asset's job J; J failed and
// recovery queued B. A replay of K promotes B, the job now queued, to a
// person's priority, with no error and no duplicate key (the promotion is
// keyed by B), and leaves J as it ended.
func TestAReplayedRequestAfterItsJobFailedPromotesTheQueuedJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, libraryID, asset := failedThumbnail(t)
	params := storage.ThumbnailParameters{Width: 320, Height: 180, Interactive: true}
	person, j, created, err := database.RequestThumbnail(ctx, libraryID, asset.BlobID, "person-k", params)
	if err != nil || !created || person.ID == asset.ID {
		t.Fatalf("request = %+v created=%t, %v", j, created, err)
	}
	failJob(t, database, person.ID, j.ID)
	b := queueAgainInTheBackground(t, database, libraryID, person.ID, "recovery")
	before, err := database.GetJob(ctx, libraryID, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, replayed, created, err := database.RequestThumbnail(ctx, libraryID, asset.BlobID, "person-k", params)
	if err != nil || !created || replayed.ID == j.ID || replayed.ID == b.ID ||
		!storage.JobRequestInteractive(string(replayed.RequestJSON)) {
		t.Fatalf("replay of K = job %s (%s) created=%t, %v; want B %s promoted", replayed.ID, replayed.RequestJSON,
			created, err, b.ID)
	}
	if current, err := database.GetGeneratedAsset(ctx, libraryID, person.ID); err != nil || current.JobID != replayed.ID {
		t.Fatalf("asset = %+v, %v; want it on the promoted job", current, err)
	}
	if after, err := database.GetJob(ctx, libraryID, j.ID); err != nil || after.Status != before.Status {
		t.Fatalf("K's job = %+v, %v; want it left %s", after, err, before.Status)
	}
}

// A promotion after a lost race checks K's key too, in
// its own transaction: with K's job J already there, it is J, and the
// background job B is left queued.
func TestALostRacePromotionUnderAnUsedKeyIsThatKeysJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, libraryID, asset := failedThumbnail(t)
	queueAgainInTheBackground(t, database, libraryID, asset.ID, "recovery-1")
	_, j, created, err := database.RegenerateThumbnail(ctx, libraryID, asset.ID, "person-k", true)
	if err != nil || !created {
		t.Fatalf("promotion = %+v created=%t, %v", j, created, err)
	}
	failJob(t, database, asset.ID, j.ID)
	b := queueAgainInTheBackground(t, database, libraryID, asset.ID, "recovery-2")
	_, replayed, created, err := storage.PromoteQueuedAssetForTest(ctx, database, libraryID, asset.ID, "person-k")
	assertTheReplayIsJ(t, database, libraryID, asset.ID, replayed, created, err, j, b)
}
