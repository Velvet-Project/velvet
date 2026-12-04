package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestPreviewRefreshWaitsForBacklogsAndKeepsServingTheReadyRecipe(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storagetest.Open(t)
	fixture := newPresentationPageFixture(t, db, 2)
	libraryID := fixture.library.ID

	page := func() []storage.PresentationAssetRepairTarget {
		t.Helper()
		targets, _, err := db.ListPresentationAssetTargetPage(ctx,
			storage.PresentationAssetTargetPage{Limit: 10, MaxTargets: 10, RefreshPreviews: true})
		if err != nil || len(targets) != 2 {
			t.Fatalf("presentation targets = %+v, %v", targets, err)
		}
		return targets
	}
	targets := page()
	first, second := targets[0], targets[1]
	request := func(target storage.PresentationAssetRepairTarget, key string, params storage.SeekAssetParameters) (storage.GeneratedAsset, storage.Job, bool, error) {
		t.Helper()
		params.RenditionID = target.RenditionID
		return db.RequestSeekAsset(ctx, libraryID, target.BlobID, key, params)
	}
	complete := func(asset storage.GeneratedAsset, job storage.Job, suffix string, beforePublish func()) {
		t.Helper()
		if _, err := db.ClaimJob(ctx, job.ID, "worker", time.Minute); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
			t.Fatal(err)
		}
		if beforePublish != nil {
			beforePublish()
		}
		if _, err := db.CompleteGeneratedAsset(ctx, asset.ID, job.ID, asset.ID+suffix, strings.Repeat("b", 64), 10); err != nil {
			t.Fatal(err)
		}
		if _, err := db.FinishJob(ctx, job.ID, storage.FinishJobParams{WorkerID: "worker", Status: storage.JobSucceeded,
			Result: json.RawMessage(`{}`)}); err != nil {
			t.Fatal(err)
		}
	}

	preview := storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, Width: 320, Height: 180, DurationMS: 10_000}
	old, job, created, err := request(first, "first", preview)
	if err != nil || !created || old.GeneratorVersion != "preview-video-v3" {
		t.Fatalf("default preview = %+v, created=%t, %v", old, created, err)
	}
	complete(old, job, ".mp4", nil)
	legacy := preview
	legacy.DurationMS = 5_000 // The older preview generator still owns explicit clips.
	oldSecond, job, created, err := request(second, "second", legacy)
	if err != nil || !created || oldSecond.GeneratorVersion != "preview-video-v2" {
		t.Fatalf("older preview = %+v, created=%t, %v", oldSecond, created, err)
	}
	complete(oldSecond, job, ".mp4", nil)

	for _, status := range []storage.GeneratedAssetStatus{storage.GeneratedAssetReady, storage.GeneratedAssetPending,
		storage.GeneratedAssetRunning, storage.GeneratedAssetFailed, storage.GeneratedAssetStale} {
		assets, err := db.ListGeneratedAssets(ctx, libraryID, status, 10)
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, asset := range assets {
			if asset.Type == string(storage.SeekAssetPreview) {
				count++
			}
		}
		t.Logf("preexisting preview assets, %s: %d", status, count)
	}
	sampling := storage.PreviewSampling{
		Start: storage.PreviewSkip{Unit: storage.PreviewSkipPercent, Value: 20},
		End:   storage.PreviewSkip{Unit: storage.PreviewSkipSeconds, Value: 1},
	}
	if err := db.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "standard", PreviewSampling: &sampling}); err != nil {
		t.Fatal(err)
	}
	assertPreview := func(want string) {
		t.Helper()
		scenes, err := db.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: libraryID,
			SceneIDs: []string{first.SceneID}, Limit: 1})
		if err != nil || len(scenes.Items) != 1 || scenes.Items[0].PreviewState != "ready" ||
			scenes.Items[0].PreviewAssetID != want {
			t.Fatalf("browse preview = %+v, %v; want ready %s", scenes.Items, err, want)
		}
		assets, err := db.ListRenditionSeekAssets(ctx, libraryID, first.RenditionID)
		if err != nil {
			t.Fatal(err)
		}
		for _, asset := range assets {
			if asset.Type == string(storage.SeekAssetPreview) && asset.ID == want && asset.Status == "ready" {
				return
			}
		}
		t.Fatalf("rendition seek assets = %+v; want ready preview %s", assets, want)
	}

	sprite, spriteJob, created, err := request(second, "sprite", storage.SeekAssetParameters{
		Kind: storage.SeekAssetSprite, Width: 160, Height: 90, IntervalMS: 10_000, Columns: 6, Rows: 1})
	if err != nil || !created {
		t.Fatalf("request sprite = %+v, %t, %v", sprite, created, err)
	}
	for _, target := range page() {
		if target.NeedsPreviewRefresh {
			t.Fatalf("replacement was discovered behind a sprite: %+v", target)
		}
	}
	preview.PreviewRefresh = true
	if _, _, created, err := request(first, "first", preview); created || !errors.Is(err, storage.ErrPreviewRefreshDeferred) {
		t.Fatalf("replacement queued behind sprite: %t, %v", created, err)
	}
	complete(sprite, spriteJob, ".jpg", nil)
	for _, target := range page() {
		if !target.NeedsPreviewRefresh {
			t.Fatalf("missing replacement discovery after sprite completed: %+v", target)
		}
	}
	replacement, refresh, created, err := request(first, "first", preview)
	if err != nil || !created || replacement.ID == old.ID || replacement.IdentityDigest == old.IdentityDigest ||
		!storage.JobRequestPreviewRefresh(string(refresh.RequestJSON)) {
		t.Fatalf("replacement = %+v, job %+v, created=%t, %v", replacement, refresh, created, err)
	}
	var identity struct {
		SegmentStarts []int64
		SegmentMS     int64
	}
	if err := json.Unmarshal(replacement.Parameters, &identity); err != nil || len(identity.SegmentStarts) != 12 ||
		identity.SegmentStarts[0] != 12_000 || identity.SegmentStarts[11]+identity.SegmentMS != 59_000 {
		t.Fatalf("replacement used the wrong sampling window: %s, %v", replacement.Parameters, err)
	}
	if _, _, created, err := request(second, "second", preview); created || !errors.Is(err, storage.ErrPreviewRefreshDeferred) {
		t.Fatalf("second replacement leaked past the durable cap: %t, %v", created, err)
	}
	assertPreview(old.ID)

	// A seek video arriving after refresh enrollment still wins at claim.
	seek, seekJob, created, err := request(second, "seek-video", storage.SeekAssetParameters{Kind: storage.SeekAssetVideo})
	if err != nil || !created {
		t.Fatalf("request seek video = %+v, %t, %v", seek, created, err)
	}
	if queued, err := db.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 10); err != nil || len(queued) != 0 {
		t.Fatalf("preview jumped the seek-video lane: %+v, %v", queued, err)
	}
	if _, err := db.ClaimJob(ctx, refresh.ID, "worker", time.Minute); !errors.Is(err, storage.ErrPreviewRefreshDeferred) {
		t.Fatalf("claim before seek-video lane drained = %v", err)
	}
	complete(seek, seekJob, ".mp4", nil)

	normal, normalJob, created, err := request(second, "explicit-background", legacy)
	if err != nil || created || normal.ID != oldSecond.ID {
		t.Fatalf("explicit range changed identity: %+v, %t, %v", normal, created, err)
	}
	// A newly queued ordinary preview on the shared lane still goes first.
	legacy.StartMS = 1_000
	normal, normalJob, created, err = request(second, "ordinary-background", legacy)
	if err != nil || !created {
		t.Fatalf("request ordinary preview = %+v, %t, %v", normal, created, err)
	}
	if queued, err := db.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 10); err != nil ||
		len(queued) != 1 || queued[0].ID != normalJob.ID {
		t.Fatalf("replacement was listed ahead of ordinary work: %+v, %v", queued, err)
	}
	complete(normal, normalJob, ".mp4", nil)
	failJob(t, db, replacement.ID, refresh.ID)
	assertPreview(old.ID)
	// The replacement still has to wait for capacity if job retention
	// removed the failed job that originally recorded its priority.
	if _, err := db.PruneFinishedJobs(ctx, time.Now().Add(time.Minute), 10); err != nil {
		t.Fatal(err)
	}
	retry := queueAgainInTheBackground(t, db, libraryID, replacement.ID, "retry")
	if !storage.JobRequestPreviewRefresh(string(retry.RequestJSON)) {
		t.Fatalf("replacement lost priority on retry: %s", retry.RequestJSON)
	}
	if queued, err := db.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 10); err != nil ||
		len(queued) != 1 || queued[0].ID != retry.ID {
		t.Fatalf("eligible replacement was not listed: %+v, %v", queued, err)
	}
	complete(replacement, retry, ".mp4", func() { assertPreview(old.ID) })
	assertPreview(replacement.ID)

	if err := db.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "standard"}); err != nil {
		t.Fatal(err)
	}
	assertPreview(old.ID)
	same, _, created, err := request(first, "restored", preview)
	if err != nil || created || same.ID != old.ID {
		t.Fatalf("restoring the old settings did not reuse the old preview: %+v, %t, %v", same, created, err)
	}

	// Playback can already have queued a preview when another setting change
	// makes the next window eligible. The idle walk must leave it alone.
	sampling.Start.Value = 30
	if err := db.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "standard", PreviewSampling: &sampling}); err != nil {
		t.Fatal(err)
	}
	earlier := preview
	earlier.SceneOpen = true
	if _, _, created, err := request(first, "scene-open", earlier); err != nil || !created {
		t.Fatalf("scene-open preview = %t, %v", created, err)
	}
	sampling.Start.Value = 40
	if err := db.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "standard", PreviewSampling: &sampling}); err != nil {
		t.Fatal(err)
	}
	for _, target := range page() {
		if target.NeedsPreviewRefresh {
			t.Fatalf("idle walk offered a refresh while a preview was queued: %+v", target)
		}
	}
	if _, _, created, err := request(first, "after-change", preview); created || !errors.Is(err, storage.ErrPreviewRefreshDeferred) {
		t.Fatalf("idle walk queued beside a scene-open preview: %t, %v", created, err)
	}
}
