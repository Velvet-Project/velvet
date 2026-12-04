package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A clip thumbnail's identity is the file, the moment and the size only:
// no clip ID or account can reach it, since the request has
// nowhere to carry one, and the exact millisecond is kept.
func TestClipThumbnailIdentityIsTheMomentAndSizeOnly(t *testing.T) {
	t.Parallel()
	if got, want := string(clipThumbnailIdentity(83_251)),
		`{"width":640,"height":360,"timestampMs":83251,"recipeVersion":"clip-thumbnail-v1"}`; got != want {
		t.Fatalf("identity = %s, want %s", got, want)
	}
	params := ClipThumbnailParameters(83_251)
	if !params.Interactive || !params.KeepQueuedBackground || params.TimestampMS != 83_251 {
		t.Fatalf("parameters = %#v", params)
	}
}

// Two clips at the same moment, saved by anyone, share one thumbnail; another
// moment is another thumbnail; and asking for one never pushes the file's
// queued background cover out of its queue.
func TestClipThumbnailsAreSharedByMomentAndKeepBackgroundWork(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ranking := newRankingFixture(t, ctx)
	database := ranking.database
	sceneID := createCoverFixtureScene(t, ctx, database, ranking.library.ID)

	if _, err := database.ResolveClipThumbnailSource(ctx, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, ErrGeneratedAssetNotFound) {
		t.Fatalf("unknown scene = %v", err)
	}
	if _, err := database.ResolveClipThumbnailSource(ctx, "not-a-scene"); !errors.Is(err, ErrGeneratedAssetNotFound) {
		t.Fatalf("malformed scene = %v", err)
	}
	source, err := database.ResolveClipThumbnailSource(ctx, sceneID)
	if err != nil || source.LibraryID != ranking.library.ID || source.BlobID == "" || source.DurationMS != 60_000 {
		t.Fatalf("source = %#v, %v", source, err)
	}

	cover, coverJob, _, err := database.RequestThumbnail(ctx, source.LibraryID, source.BlobID, "walk-cover",
		ThumbnailParameters{Width: 1280, Height: 720, TimestampMS: 12_000, RecipeVersion: "scene-cover-v1"})
	if err != nil || coverJob.Status != JobQueued {
		t.Fatalf("background cover = %#v, %#v, %v", cover, coverJob, err)
	}

	if _, found, err := database.FindClipThumbnail(ctx, source, 5_000); err != nil || found {
		t.Fatalf("before any request: found %t, %v", found, err)
	}
	first, firstJob, created, err := database.RequestThumbnail(ctx, source.LibraryID, source.BlobID,
		"clip-thumbnail-a", ClipThumbnailParameters(5_000))
	if err != nil || !created || !JobRequestInteractive(string(firstJob.RequestJSON)) {
		t.Fatalf("first clip thumbnail = %#v, %#v, %t, %v", first, firstJob, created, err)
	}
	second, _, created, err := database.RequestThumbnail(ctx, source.LibraryID, source.BlobID,
		"clip-thumbnail-b", ClipThumbnailParameters(5_000))
	if err != nil || created || second.ID != first.ID {
		t.Fatalf("same moment = %#v (created %t), want %s: %v", second, created, first.ID, err)
	}
	found, ok, err := database.FindClipThumbnail(ctx, source, 5_000)
	if err != nil || !ok || found.ID != first.ID {
		t.Fatalf("find = %#v, %t, %v", found, ok, err)
	}
	other, _, created, err := database.RequestThumbnail(ctx, source.LibraryID, source.BlobID,
		"clip-thumbnail-c", ClipThumbnailParameters(5_001))
	if err != nil || !created || other.ID == first.ID {
		t.Fatalf("another moment = %#v (created %t): %v", other, created, err)
	}

	cover, err = database.GetGeneratedAsset(ctx, source.LibraryID, cover.ID)
	if err != nil || cover.Status != string(GeneratedAssetPending) {
		t.Fatalf("background cover after clip thumbnails = %#v, %v", cover, err)
	}
	coverJob, err = database.GetJob(ctx, source.LibraryID, coverJob.ID)
	if err != nil || coverJob.Status != JobQueued {
		t.Fatalf("background cover job after clip thumbnails = %#v, %v", coverJob, err)
	}
}

// A clip thumbnail made again (its file lost, say) is still only another
// frame of the file: the repair is interactive and, like the first request,
// leaves the file's queued background cover in its queue, because making an
// asset again queues only its own job.
func TestClipThumbnailRepairKeepsBackgroundWork(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ranking := newRankingFixture(t, ctx)
	database := ranking.database
	sceneID := createCoverFixtureScene(t, ctx, database, ranking.library.ID)
	source, err := database.ResolveClipThumbnailSource(ctx, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	clip, clipJob, _, err := database.RequestThumbnail(ctx, source.LibraryID, source.BlobID, "clip-thumbnail-a",
		ClipThumbnailParameters(5_000))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, clip.ID, clipJob.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, clip.ID, clipJob.ID, "software",
		"software:default:thumbnail:unprobed"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, clip.ID, clipJob.ID, clip.ID+".jpg",
		"0000000000000000000000000000000000000000000000000000000000000000", 10); err != nil {
		t.Fatal(err)
	}
	cover, coverJob, _, err := database.RequestThumbnail(ctx, source.LibraryID, source.BlobID, "walk-cover",
		ThumbnailParameters{Width: 1280, Height: 720, TimestampMS: 12_000, RecipeVersion: "scene-cover-v1"})
	if err != nil || coverJob.Status != JobQueued {
		t.Fatalf("background cover = %#v, %#v, %v", cover, coverJob, err)
	}

	repaired, repairJob, created, err := database.RegenerateClipThumbnail(ctx, source.LibraryID, clip.ID, "repair-1")
	if err != nil || !created || repaired.ID != clip.ID || repairJob.ID == clipJob.ID ||
		!JobRequestInteractive(string(repairJob.RequestJSON)) {
		t.Fatalf("repair = %#v, %#v, %t, %v; want a new interactive job", repaired, repairJob, created, err)
	}
	cover, err = database.GetGeneratedAsset(ctx, source.LibraryID, cover.ID)
	if err != nil || cover.Status != string(GeneratedAssetPending) {
		t.Fatalf("background cover after the repair = %#v, %v", cover, err)
	}
	coverJob, err = database.GetJob(ctx, source.LibraryID, coverJob.ID)
	if err != nil || coverJob.Status != JobQueued {
		t.Fatalf("background cover job after the repair = %#v, %v", coverJob, err)
	}
}
