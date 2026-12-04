package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// sceneOpenFixture is a library with one available 60 s H.264 rendition, on
// a PostgreSQL database of the test's own (storagetest).
func sceneOpenFixture(t *testing.T) (*storage.Database, string, string, string) {
	t.Helper()
	ctx := context.Background()
	database := storagetest.Open(t)
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Scene open"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("scene open source"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 11,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations: %#v, %v", locations, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID,
		Title: "Scene open fixture", Editions: []storage.CreateEditionParams{{Name: "Default",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Main",
					Container: "mp4", VideoCodec: "h264", Width: 3840, Height: 2160, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return database, library.ID, locations[0].BlobID, graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
}

// A scene open promotes a queued background preview to the
// interactive lane at scene-open priority (resource admission, no pause); a
// second scene open changes nothing; a person's request then promotes it
// further; and a scene open never demotes what a person asked for. The asset
// keeps its identity throughout, so nothing is computed differently.
func TestSceneOpenPriorityPromotesQueuedWorkOnlyUpward(t *testing.T) {
	t.Parallel()
	database, libraryID, blobID, renditionID := sceneOpenFixture(t)
	ctx := context.Background()
	preview := func(key string, interactive, sceneOpen bool) (storage.GeneratedAsset, storage.Job, bool) {
		t.Helper()
		asset, job, created, err := database.RequestSeekAsset(ctx, libraryID, blobID, key, storage.SeekAssetParameters{
			Kind: storage.SeekAssetPreview, RenditionID: renditionID, Width: 320, Height: 180, DurationMS: 10_000,
			Interactive: interactive, SceneOpen: sceneOpen})
		if err != nil {
			t.Fatalf("request preview %s: %v", key, err)
		}
		return asset, job, created
	}
	background, backgroundJob, created := preview("presentation-preview-"+renditionID, false, false)
	if !created || storage.JobRequestInteractive(string(backgroundJob.RequestJSON)) {
		t.Fatalf("background preview = %+v created=%t", backgroundJob, created)
	}

	opened, openJob, created := preview("scene-open-preview", false, true)
	if !created || opened.ID != background.ID || openJob.ID == backgroundJob.ID ||
		!storage.JobRequestInteractive(string(openJob.RequestJSON)) || !storage.JobRequestSceneOpen(string(openJob.RequestJSON)) {
		t.Fatalf("scene open did not promote the queued preview: asset %s job %+v created=%t", opened.ID, openJob, created)
	}
	if replaced, err := database.GetJob(ctx, libraryID, backgroundJob.ID); err != nil || replaced.Status != storage.JobCancelled {
		t.Fatalf("the background job was not replaced: %+v, %v", replaced, err)
	}
	if active, err := database.CountActiveSceneOpenAssetJobs(ctx, 10); err != nil || active != 1 {
		t.Fatalf("active scene-open jobs = %d, %v; want 1", active, err)
	}
	// Scene-open jobs are listed in a lane of their own.
	sceneOpen, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSceneOpen, 10)
	if err != nil || len(sceneOpen) != 1 || sceneOpen[0].ID != openJob.ID {
		t.Fatalf("scene-open lane = %+v, %v; want the scene-open job", sceneOpen, err)
	}

	if _, again, created := preview("scene-open-preview-again", false, true); created || again.ID != openJob.ID {
		t.Fatalf("a repeated scene open created %+v (created=%t); want the same job", again, created)
	}

	_, userJob, created := preview("user-preview", true, false)
	if !created || userJob.ID == openJob.ID || storage.JobRequestSceneOpen(string(userJob.RequestJSON)) ||
		!storage.JobRequestInteractive(string(userJob.RequestJSON)) {
		t.Fatalf("a person's request did not lift the scene-open job: %+v created=%t", userJob, created)
	}
	if _, after, created := preview("scene-open-after-user", false, true); created || after.ID != userJob.ID {
		t.Fatalf("a scene open demoted a person's job: %+v created=%t", after, created)
	}
	if regenerated, job, created, err := database.RegenerateSceneOpenAsset(ctx, libraryID, opened.ID,
		"scene-open-retry", "viewer"); err != nil || created || job.ID != userJob.ID || regenerated.ID != opened.ID {
		t.Fatalf("scene-open regenerate of a person's queued job = %+v %t %v; want it untouched", job, created, err)
	}
	if active, err := database.CountActiveSceneOpenAssetJobs(ctx, 10); err != nil || active != 0 {
		t.Fatalf("active scene-open jobs = %d, %v; want 0 after the person's request", active, err)
	}
}

// A scene open reads its rendition even when nothing is missing
// (its preview queued), which the background walk's page skips.
func TestPresentationTargetPageIncludesCoveredRenditionsOnRequest(t *testing.T) {
	t.Parallel()
	database, libraryID, blobID, renditionID := sceneOpenFixture(t)
	ctx := context.Background()
	for _, kind := range []storage.SeekAssetParameters{
		{Kind: storage.SeekAssetPreview, RenditionID: renditionID, Width: 320, Height: 180, DurationMS: 10_000},
		{Kind: storage.SeekAssetSprite, RenditionID: renditionID, Width: 160, Height: 90, IntervalMS: 10_000,
			Columns: 6, Rows: 1},
	} {
		if _, _, _, err := database.RequestSeekAsset(ctx, libraryID, blobID, "walk-"+string(kind.Kind), kind); err != nil {
			t.Fatal(err)
		}
	}
	page := storage.PresentationAssetTargetPage{BlobIDs: []string{blobID}, Limit: 10, MaxTargets: 10}
	missing, _, err := database.ListPresentationAssetTargetPage(ctx, page)
	if err != nil {
		t.Fatal(err)
	}
	page.IncludeCovered = true
	covered, _, err := database.ListPresentationAssetTargetPage(ctx, page)
	if err != nil || len(covered) != 1 || covered[0].RenditionID != renditionID || covered[0].DurationMS != 60_000 {
		t.Fatalf("covered page = %+v, %v; want the rendition", covered, err)
	}
	// The walk's own page still lists it only for what it misses (the cover).
	if len(missing) != 1 || !missing[0].NeedsArtwork {
		t.Fatalf("walk page = %+v; want only the missing cover to list it", missing)
	}
}

// A scene-open job carries its account, so both bounds
// count in SQL and survive a restart: the server's active scene-open jobs,
// and one account's.
func TestSceneOpenJobsCountPerAccountInStorage(t *testing.T) {
	t.Parallel()
	database, libraryID, blobID, renditionID := sceneOpenFixture(t)
	ctx := context.Background()
	request := func(key string, params storage.SeekAssetParameters) {
		t.Helper()
		params.RenditionID = renditionID
		if _, _, _, err := database.RequestSeekAsset(ctx, libraryID, blobID, key, params); err != nil {
			t.Fatal(err)
		}
	}
	request("preview", storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, Width: 320, Height: 180,
		DurationMS: 10_000, SceneOpen: true, SceneOpenAccount: "alice"})
	request("sprite", storage.SeekAssetParameters{Kind: storage.SeekAssetSprite, Width: 160, Height: 90,
		IntervalMS: 10_000, Columns: 6, Rows: 1, SceneOpen: true, SceneOpenAccount: "bob"})
	for account, want := range map[string]int{"alice": 1, "bob": 1, "carol": 0} {
		if got, err := database.CountActiveSceneOpenAssetJobsForAccount(ctx, account, 10); err != nil || got != want {
			t.Fatalf("%s's scene-open jobs = %d, %v; want %d", account, got, err, want)
		}
	}
	if total, err := database.CountActiveSceneOpenAssetJobs(ctx, 10); err != nil || total != 2 {
		t.Fatalf("server scene-open jobs = %d, %v; want 2", total, err)
	}
}

// Recovery lists a person's interactive jobs and scene
// opens' jobs in lanes of their own, each oldest first within its own limit,
// so a window full of older scene-open jobs never hides a person's request.
func TestRecoveryListsEachPriorityInItsOwnLane(t *testing.T) {
	database, libraryID, blobID, renditionID := sceneOpenFixture(t)
	ctx := context.Background()
	var sceneOpenJobs []string
	for index, kind := range []storage.SeekAssetParameters{
		{Kind: storage.SeekAssetPreview, Width: 320, Height: 180, DurationMS: 10_000},
		{Kind: storage.SeekAssetSprite, Width: 160, Height: 90, IntervalMS: 10_000, Columns: 6, Rows: 1},
	} {
		kind.RenditionID, kind.SceneOpen, kind.SceneOpenAccount = renditionID, true, "viewer"
		_, job, _, err := database.RequestSeekAsset(ctx, libraryID, blobID, fmt.Sprintf("open-%d", index), kind)
		if err != nil {
			t.Fatal(err)
		}
		sceneOpenJobs = append(sceneOpenJobs, job.ID)
		time.Sleep(5 * time.Millisecond)
	}
	_, personJob, _, err := database.RequestThumbnail(ctx, libraryID, blobID, "person",
		storage.ThumbnailParameters{Width: 320, Height: 180, RecipeVersion: "scene-current-frame-v1", Interactive: true})
	if err != nil {
		t.Fatal(err)
	}
	interactive, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneInteractive, 2)
	if err != nil || len(interactive) != 1 || interactive[0].ID != personJob.ID {
		t.Fatalf("interactive lane = %+v, %v; want the person's job alone", interactive, err)
	}
	sceneOpen, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSceneOpen, 2)
	if err != nil || len(sceneOpen) != 2 || sceneOpen[0].ID != sceneOpenJobs[0] || sceneOpen[1].ID != sceneOpenJobs[1] {
		t.Fatalf("scene-open lane = %+v, %v; want both scene-open jobs, oldest first", sceneOpen, err)
	}
}
