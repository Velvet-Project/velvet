package storage_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// preview queues the scene's background hover preview, as the presentation
// walk does.
func (fixture *scrubberFixture) preview(t *testing.T, scene scrubberScene) (storage.GeneratedAsset, storage.Job) {
	t.Helper()
	asset, job, created, err := fixture.database.RequestSeekAsset(context.Background(), fixture.library.ID,
		scene.blobID, "presentation-preview-"+scene.renditionID, storage.SeekAssetParameters{
			Kind: storage.SeekAssetPreview, RenditionID: scene.renditionID, Width: 320, Height: 180, DurationMS: 10_000})
	if err != nil || !created {
		t.Fatalf("queue preview: %+v %t %v", job, created, err)
	}
	return asset, job
}

// cover queues the scene's background cover frame.
func (fixture *scrubberFixture) cover(t *testing.T, scene scrubberScene) storage.Job {
	t.Helper()
	_, job, created, err := fixture.database.RequestThumbnail(context.Background(), fixture.library.ID, scene.blobID,
		"cover-"+scene.renditionID, storage.ThumbnailParameters{Width: 320, Height: 180, RecipeVersion: "scene-cover-v1"})
	if err != nil || !created {
		t.Fatalf("queue cover: %+v %t %v", job, created, err)
	}
	return job
}

func TestPreviewGenerationPolicyDefaultsToTrickleAndRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storagetest.Open(t)
	policy, err := database.GetProcessingPolicy(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := policy.PreviewGenerationPolicy(); got != storage.DefaultPreviewGeneration() ||
		got.Mode != storage.PreviewGenerationTrickle || got.TricklePerHour != storage.DefaultPreviewTricklePerHour ||
		got.BackgroundGPU {
		t.Fatalf("new installation policy = %+v; want trickle, %d an hour, software only", got,
			storage.DefaultPreviewTricklePerHour)
	}
	// A policy stored before the setting existed reads as the default too, and keeps its other fields.
	if err := database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "low", BackgroundCPUPercent: 30}); err != nil {
		t.Fatal(err)
	}
	if policy, err = database.GetProcessingPolicy(ctx); err != nil ||
		policy.PreviewGenerationPolicy() != storage.DefaultPreviewGeneration() || policy.CPUPercent() != 30 {
		t.Fatalf("existing installation policy = %+v, %v", policy, err)
	}
	for _, want := range []storage.PreviewGenerationPolicy{
		{Mode: storage.PreviewGenerationOnDemandOnly, TricklePerHour: 12, BackgroundGPU: true},
		{Mode: storage.PreviewGenerationTrickle, TricklePerHour: storage.MaxPreviewTricklePerHour},
		{Mode: storage.PreviewGenerationBackground, TricklePerHour: 1},
	} {
		stored, err := database.UpdateProcessingPolicy(ctx, func(policy storage.ProcessingPolicy) storage.ProcessingPolicy {
			policy.PreviewGeneration = &want
			return policy
		})
		if err != nil || stored.PreviewGenerationPolicy() != want {
			t.Fatalf("stored %+v, %v; want %+v", stored.PreviewGeneration, err, want)
		}
		read, err := database.GetProcessingPolicy(ctx)
		if err != nil || read.PreviewGenerationPolicy() != want || read.Mode != "low" || read.CPUPercent() != 30 {
			t.Fatalf("read back %+v, %v; want %+v beside the other settings", read, err, want)
		}
	}
	for _, invalid := range []storage.PreviewGenerationPolicy{
		{Mode: "fast"}, {Mode: ""}, {Mode: storage.PreviewGenerationTrickle, TricklePerHour: -1},
		{Mode: storage.PreviewGenerationTrickle, TricklePerHour: storage.MaxPreviewTricklePerHour + 1},
	} {
		if _, err := database.UpdateProcessingPolicy(ctx, func(policy storage.ProcessingPolicy) storage.ProcessingPolicy {
			policy.PreviewGeneration = &invalid
			return policy
		}); !errors.Is(err, storage.ErrProcessingPolicyInvalid) {
			t.Fatalf("stored invalid policy %+v: %v", invalid, err)
		}
	}
}

func TestPreviewGenerationHoldLeavesOtherWorkListedAndHeldJobsQueued(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storagetest.Open(t)
	fixture := newScrubberFixture(t, database, "Preview generation")
	first, second := fixture.scene(t), fixture.scene(t)
	_, firstPreview := fixture.preview(t, first)
	cover := fixture.cover(t, first)
	_, secondPreview := fixture.preview(t, second)
	_, firstSprite := fixture.sprite(t, first, false)
	_, secondSprite := fixture.sprite(t, second, false)
	held := []storage.SeekAssetKind{storage.SeekAssetPreview, storage.SeekAssetStereoPreview}

	// The background lane lists its cover while its previews are held, so held
	// previews never fill the listing ahead of it.
	background, err := database.ListRunnableGeneratedAssetJobsHolding(ctx, storage.GeneratedAssetJobLaneBackground,
		1, false, held)
	if err != nil || len(background) != 1 || background[0].ID != cover.ID {
		t.Fatalf("background lane while previews are held = %v, %v; want the cover", jobIDs(background), err)
	}
	sprites, err := database.ListRunnableGeneratedAssetJobsHolding(ctx, storage.GeneratedAssetJobLaneSprite, 10,
		false, []storage.SeekAssetKind{storage.SeekAssetSprite})
	if err != nil || len(sprites) != 0 {
		t.Fatalf("sprite lane while sprites are held = %v, %v", jobIDs(sprites), err)
	}
	// Only the policy's own asset types can be held.
	if _, err := database.ListRunnableGeneratedAssetJobsHolding(ctx, storage.GeneratedAssetJobLaneBackground, 10,
		false, []storage.SeekAssetKind{storage.SeekAssetFingerprint}); !errors.Is(err, storage.ErrInvalidJob) {
		t.Fatalf("held fingerprints: %v", err)
	}

	backlog, err := database.CountPreviewGenerationBacklog(ctx)
	if err != nil || backlog.Previews != 2 || backlog.Sprites != 2 || backlog.StereoPreviews != 0 || backlog.OldestDueAt == "" {
		t.Fatalf("backlog = %+v, %v", backlog, err)
	}
	// A viewer's mark makes the second scene's work on demand: it leaves the backlog.
	if marked, err := database.PrioritizeSceneScrubbers(ctx, fixture.library.ID, []string{second.sceneID},
		time.Now()); err != nil || marked != 2 {
		t.Fatalf("marked = %d, %v; want the scene's preview and sprite", marked, err)
	}
	for _, job := range []storage.Job{secondPreview, secondSprite} {
		if priority, err := database.GeneratedAssetJobViewPriority(ctx, job.ID); err != nil || !priority.Marked {
			t.Fatalf("job %s priority = %+v, %v", job.ID, priority, err)
		}
	}
	if priority, err := database.GeneratedAssetJobViewPriority(ctx, firstSprite.ID); err != nil || priority.Marked {
		t.Fatalf("unasked sprite priority = %+v, %v", priority, err)
	}
	marked, err := database.ListViewPriorityGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 10, false)
	if err != nil || len(marked) != 1 || marked[0].ID != secondPreview.ID {
		t.Fatalf("marked previews = %v, %v", jobIDs(marked), err)
	}
	if backlog, err = database.CountPreviewGenerationBacklog(ctx); err != nil ||
		backlog.Previews != 1 || backlog.Sprites != 1 || backlog.StereoPreviews != 0 || backlog.OldestDueAt == "" {
		t.Fatalf("backlog after the mark = %+v, %v", backlog, err)
	}

	// Releasing the hold lists every job again in its original order: none
	// was moved, claimed or changed.
	all, err := database.ListRunnableGeneratedAssetJobsHolding(ctx, storage.GeneratedAssetJobLaneBackground, 10, false, nil)
	if err != nil || !slices.Equal(jobIDs(all), []string{cover.ID, firstPreview.ID, secondPreview.ID}) {
		t.Fatalf("background lane without a hold = %v, %v", jobIDs(all), err)
	}
	for _, job := range all {
		if job.Status != storage.JobQueued || job.Attempt != 0 {
			t.Fatalf("holding changed a job: %+v", job)
		}
	}
	if sprites, err = database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 10); err != nil ||
		!slices.Equal(jobIDs(sprites), []string{firstSprite.ID, secondSprite.ID}) {
		t.Fatalf("sprite lane without a hold = %v, %v", jobIDs(sprites), err)
	}
}
