package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// frameCoverJob queues scene's automatic frame cover, unbound, as the walk
// asks for it, and returns its job.
func (scene coverScene) frameCoverJob(t *testing.T, interactive bool) storage.Job {
	t.Helper()
	ctx := context.Background()
	recipe, err := scene.database.ResolveArtworkRecipe(ctx, scene.libraryID, storage.ArtworkTargetScene, scene.sceneID,
		string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	_, job, _, err := scene.database.RequestThumbnail(ctx, scene.libraryID, recipe.BlobID,
		"presentation-artwork-"+scene.sceneID, storage.ThumbnailParameters{Width: recipe.Width,
			Height: recipe.Height, TimestampMS: recipe.TimestampMS, RecipeVersion: recipe.Version,
			Interactive: interactive})
	if err != nil {
		t.Fatal(err)
	}
	return job
}

// listedBackground reports which of ids the background asset lane lists.
func (scene coverScene) listedBackground(t *testing.T, ids ...string) map[string]bool {
	t.Helper()
	listed, err := scene.database.ListRunnableGeneratedAssetJobs(context.Background(),
		storage.GeneratedAssetJobLaneBackground, 50)
	if err != nil {
		t.Fatal(err)
	}
	result := map[string]bool{}
	for _, job := range listed {
		for _, id := range ids {
			if job.ID == id {
				result[id] = true
			}
		}
	}
	return result
}

// A frame whose gate cannot be
// read is not listed again until its backoff passes, which doubles with each
// deferral up to a cap, so the lane goes on to its other work instead of
// claiming the same frame back at once.
func TestADeferredFrameClaimBacksOffAndLeavesTheLaneToOthers(t *testing.T) {
	ctx := context.Background()
	scene := newCoverScene(t)
	frame := scene.frameCoverJob(t, false)
	_, other, _, err := scene.database.RequestThumbnail(ctx, scene.libraryID, scene.blobID, "other-thumbnail",
		storage.ThumbnailParameters{Width: 640, Height: 360, TimestampMS: 1_000, RecipeVersion: "marker-frame-v2"})
	if err != nil {
		t.Fatal(err)
	}
	if listed := scene.listedBackground(t, frame.ID, other.ID); !listed[frame.ID] || !listed[other.ID] {
		t.Fatalf("listed before the gate fails = %v; want both", listed)
	}
	reset := storage.SetSceneCoverGateFaultForTest(errors.New("gate unavailable"))
	defer reset()
	previous := time.Duration(0)
	for attempt := 1; attempt <= 10; attempt++ {
		before := time.Now()
		if _, err := scene.database.ClaimJob(ctx, frame.ID, "worker", time.Minute); !errors.Is(err, storage.ErrClaimDeferred) {
			t.Fatalf("claim %d with the gate unreadable = %v; want it deferred", attempt, err)
		}
		if listed := scene.listedBackground(t, frame.ID, other.ID); listed[frame.ID] || !listed[other.ID] {
			t.Fatalf("listed after deferral %d = %v; want only the other thumbnail", attempt, listed)
		}
		deferrals, notBefore, err := storage.JobClaimBackoffForTest(scene.database, frame.ID)
		if err != nil {
			t.Fatal(err)
		}
		wait := notBefore.Sub(before)
		if deferrals != int64(attempt) || wait < previous-time.Second || wait > 5*time.Minute+time.Second {
			t.Fatalf("after deferral %d: %d deferrals, waits %v (previous %v); want it doubling up to 5 minutes",
				attempt, deferrals, wait, previous)
		}
		if attempt == 1 && (wait < 4*time.Second || wait > 6*time.Second) {
			t.Fatalf("first backoff = %v; want about 5 s", wait)
		}
		previous = wait
	}
	if previous < 5*time.Minute-time.Second {
		t.Fatalf("backoff after 10 deferrals = %v; want the 5 minute cap", previous)
	}
	// A claim once the gate reads again (a person's promotion, or the
	// backoff passed) runs, and starts the next backoff afresh.
	reset()
	if claimed, err := scene.database.ClaimJob(ctx, frame.ID, "worker", time.Minute); err != nil ||
		claimed.Status != storage.JobRunning {
		t.Fatalf("claim with the gate readable = %+v, %v; want it running", claimed, err)
	}
	if deferrals, _, err := storage.JobClaimBackoffForTest(scene.database, frame.ID); err != nil || deferrals != 0 {
		t.Fatalf("deferrals after a claim = %d, %v; want 0", deferrals, err)
	}
}

// The gate's statement bound
// ends with the gate. A claim write held up longer than it, by a slow or
// blocked writer, still claims the job once it gets through, never failing it.
func TestASlowClaimWriteAfterTheGateStillClaims(t *testing.T) {
	ctx := context.Background()
	scene := newCoverScene(t)
	frame := scene.frameCoverJob(t, false)
	released, err := storage.HoldJobRowForTest(scene.database, frame.ID, 6*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := scene.database.ClaimJob(ctx, frame.ID, "worker", time.Minute)
	<-released
	if err != nil || claimed.Status != storage.JobRunning {
		t.Fatalf("claim held up 6 s after the gate released the frame = %+v, %v; want it running", claimed, err)
	}
}

// A claim write canceled by
// the session's own statement bound (an operator's statement_timeout, here
// 1 s, against a row held 3 s) leaves the job queued and backing off; it is
// never failed for it. Any job's claim, not only a frame's.
func TestAClaimWriteThatTimesOutIsDeferred(t *testing.T) {
	ctx := context.Background()
	scene := newCoverScene(t)
	_, frame, _, err := scene.database.RequestThumbnail(ctx, scene.libraryID, scene.blobID, "slow-claim",
		storage.ThumbnailParameters{Width: 640, Height: 360, TimestampMS: 1_000, RecipeVersion: "marker-frame-v2"})
	if err != nil {
		t.Fatal(err)
	}
	reset, err := storage.SetDatabaseStatementTimeoutForTest(scene.database, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer reset()
	released, err := storage.HoldJobRowForTest(scene.database, frame.ID, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	_, claimErr := scene.database.ClaimJob(ctx, frame.ID, "worker", time.Minute)
	<-released
	err = claimErr
	if !errors.Is(err, storage.ErrClaimDeferred) {
		t.Fatalf("claim write canceled by the statement timeout = %v; want it deferred", err)
	}
	if queued, getErr := scene.database.GetJob(ctx, scene.libraryID, frame.ID); getErr != nil ||
		queued.Status != storage.JobQueued {
		t.Fatalf("job after a timed-out claim write = %+v, %v; want it queued", queued, getErr)
	}
	// The row was still held when the backoff was written, so storage could
	// not record it; the deferral names a retry time the scheduler holds.
	var deferred *storage.ClaimDeferredError
	if !errors.As(err, &deferred) || !deferred.RetryAt.After(time.Now()) {
		t.Fatalf("timed-out claim = %v; want a deferral with a retry time", err)
	}
}

// A person asking for a frame is
// always allowed, so an explicit request is claimed even while the gate
// cannot be read.
func TestAnExplicitFrameRequestIsClaimedWhileTheGateCannotBeRead(t *testing.T) {
	ctx := context.Background()
	scene := newCoverScene(t)
	frame := scene.frameCoverJob(t, true)
	reset := storage.SetSceneCoverGateFaultForTest(errors.New("gate unavailable"))
	defer reset()
	if claimed, err := scene.database.ClaimJob(ctx, frame.ID, "worker", time.Minute); err != nil ||
		claimed.Status != storage.JobRunning {
		t.Fatalf("explicit frame claim with the gate unreadable = %+v, %v; want it running", claimed, err)
	}
}

// A scene discovery whose last
// attempt's worker is lost is failed by recovery, but the scene keeps its
// hold: the run's intent is restored in the same write, before the run stops
// counting, so the provider tries the scene again.
func TestAnAbandonedLastAttemptKeepsItsScenesHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", false)
	request, _ := json.Marshal(map[string]string{"providerId": provider.ID, "entityId": scene.sceneID,
		"actor": "system:stash-migration-discovery", "purpose": "discovery", "kind": "scene"})
	job, _, err := scene.database.CreateJob(ctx, storage.CreateJobParams{LibraryID: scene.libraryID,
		Type: storage.JobTypeMetadataProvider, IdempotencyKey: "abandoned-discovery", MaxAttempts: 1,
		ProgressTotal: 1, ProgressUnit: "entity", RequestJSON: request})
	if err != nil {
		t.Fatal(err)
	}
	if err := scene.database.RecordSceneMetadataDiscoveryRun(ctx, provider.ID, scene.sceneID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := storage.RemoveSceneDiscoveryForTest(scene.database, provider.ID, scene.sceneID); err != nil {
		t.Fatal(err)
	}
	if _, err := scene.database.ClaimJob(ctx, job.ID, "lost-worker", time.Second); err != nil {
		t.Fatal(err)
	}
	if scene.needsCover(t) {
		t.Fatal("the scene is not held while its discovery runs")
	}
	if _, err := scene.database.RecoverAbandonedJobs(ctx, time.Now().UTC().Add(time.Minute), 10); err != nil {
		t.Fatal(err)
	}
	if ended, err := scene.database.GetJob(ctx, scene.libraryID, job.ID); err != nil || ended.Status != storage.JobFailed {
		t.Fatalf("abandoned last attempt = %+v, %v; want it failed", ended, err)
	}
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover once its discovery's last attempt was abandoned")
	}
}
