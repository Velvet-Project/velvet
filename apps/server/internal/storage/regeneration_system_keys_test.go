package storage_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// assertRepairPromoted checks a request under the walk's own key promoted the
// repair's queued job: the asset is on a new job of the request's priority,
// and the repair's job is canceled.
func assertRepairPromoted(t *testing.T, database *storage.Database, libraryID, assetID string, repair,
	job storage.Job, created bool, err error, sceneOpen bool) {
	t.Helper()
	ctx := context.Background()
	if err != nil || !created || job.ID == repair.ID || !storage.JobRequestInteractive(string(job.RequestJSON)) ||
		storage.JobRequestSceneOpen(string(job.RequestJSON)) != sceneOpen {
		t.Fatalf("request under the walk's key = job %s (%s) created=%t, %v; want the repair's job %s promoted",
			job.ID, job.RequestJSON, created, err, repair.ID)
	}
	if asset, err := database.GetGeneratedAsset(ctx, libraryID, assetID); err != nil || asset.JobID != job.ID ||
		asset.Status != string(storage.GeneratedAssetPending) {
		t.Fatalf("asset = %+v, %v; want it pending on the promoted job %s", asset, err, job.ID)
	}
	if replaced, err := database.GetJob(ctx, libraryID, repair.ID); err != nil || replaced.Status != storage.JobCancelled {
		t.Fatalf("repair's job = %+v, %v; want it replaced", replaced, err)
	}
}

// Walk, repair and scene-open keys are system
// identities reused for new work, never one job for good. The walk's preview
// job W failed and the presentation repair queued the asset again under its
// own key (job B). A scene open asks under the walk's key: it promotes B to
// scene-open priority, and is never answered with the old W.
func TestASceneOpenUnderTheWalksKeyPromotesTheRepairsJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, libraryID, blobID, renditionID := sceneOpenFixture(t)
	walkKey := "presentation-preview-" + renditionID
	params := storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: renditionID, Width: 320,
		Height: 180, DurationMS: 10_000}
	asset, walk, _, err := database.RequestSeekAsset(ctx, libraryID, blobID, walkKey, params)
	if err != nil {
		t.Fatal(err)
	}
	failJob(t, database, asset.ID, walk.ID)
	repair := queueAgainInTheBackground(t, database, libraryID, asset.ID, "presentation-repair-"+asset.ID+"-1")
	open := params
	open.SceneOpen, open.SceneOpenAccount = true, "viewer"
	_, job, created, err := database.RequestSeekAsset(ctx, libraryID, blobID, walkKey, open)
	assertRepairPromoted(t, database, libraryID, asset.ID, repair, job, created, err, true)
}

// The same for a person's manifest, which a person's
// sprite asks for under the walk's manifest key (requestSeekManifest).
func TestAPersonsManifestUnderTheWalksKeyPromotesTheRepairsJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, libraryID, blobID, renditionID := sceneOpenFixture(t)
	sprite, spriteJob, _, err := database.RequestSeekAsset(ctx, libraryID, blobID, "presentation-sprite-"+renditionID,
		storage.SeekAssetParameters{Kind: storage.SeekAssetSprite, RenditionID: renditionID, Width: 160, Height: 90,
			IntervalMS: 10_000, Columns: 6, Rows: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, sprite.ID, spriteJob.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, sprite.ID, spriteJob.ID, "test", "test:software"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, sprite.ID, spriteJob.ID, sprite.ID+".jpg",
		strings.Repeat("e", 64), 10); err != nil {
		t.Fatal(err)
	}
	walkKey := "presentation-vtt-" + renditionID
	params := storage.SeekAssetParameters{Kind: storage.SeekAssetVTT, RenditionID: renditionID, SpriteAssetID: sprite.ID}
	manifest, walk, _, err := database.RequestSeekAsset(ctx, libraryID, blobID, walkKey, params)
	if err != nil {
		t.Fatal(err)
	}
	failJob(t, database, manifest.ID, walk.ID)
	repair := queueAgainInTheBackground(t, database, libraryID, manifest.ID, "presentation-repair-"+manifest.ID+"-1")
	person := params
	person.Interactive = true
	_, job, created, err := database.RequestSeekAsset(ctx, libraryID, blobID, walkKey, person)
	assertRepairPromoted(t, database, libraryID, manifest.ID, repair, job, created, err, false)
}

// The walk's key keeps no job once a scene open has
// promoted. A scene open promoted the walk's queued preview W (W canceled,
// still holding the walk's key) to S; S failed and the repair queued B. The
// next scene open under the walk's key promotes B, never answered with W.
func TestASecondSceneOpenAfterARepairPromotesTheRepairsJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, libraryID, blobID, renditionID := sceneOpenFixture(t)
	walkKey := "presentation-preview-" + renditionID
	params := storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: renditionID, Width: 320,
		Height: 180, DurationMS: 10_000}
	asset, walk, _, err := database.RequestSeekAsset(ctx, libraryID, blobID, walkKey, params)
	if err != nil {
		t.Fatal(err)
	}
	open := params
	open.SceneOpen, open.SceneOpenAccount = true, "viewer"
	_, first, created, err := database.RequestSeekAsset(ctx, libraryID, blobID, walkKey, open)
	if err != nil || !created || first.ID == walk.ID || !storage.JobRequestSceneOpen(string(first.RequestJSON)) {
		t.Fatalf("first open = %+v created=%t, %v; want the walk's job promoted", first, created, err)
	}
	failJob(t, database, asset.ID, first.ID)
	repair := queueAgainInTheBackground(t, database, libraryID, asset.ID, "presentation-repair-"+asset.ID+"-1")
	_, job, created, err := database.RequestSeekAsset(ctx, libraryID, blobID, walkKey, open)
	assertRepairPromoted(t, database, libraryID, asset.ID, repair, job, created, err, true)
}
