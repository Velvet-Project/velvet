package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// scrubberFixture is a library whose scenes each have one video, for the
// scrubber priority tests.
type scrubberFixture struct {
	database *storage.Database
	library  storage.Library
	source   storage.LibrarySource
	next     int
}

type scrubberScene struct {
	sceneID, blobID, renditionID string
}

func newScrubberFixture(t *testing.T, database *storage.Database, name string) *scrubberFixture {
	t.Helper()
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: name})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: name + " media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return &scrubberFixture{database: database, library: library, source: source}
}

func (fixture *scrubberFixture) scene(t *testing.T) scrubberScene {
	t.Helper()
	ctx := context.Background()
	fixture.next++
	path := fmt.Sprintf("scene-%d.mp4", fixture.next)
	sum := sha256.Sum256([]byte(fixture.library.ID + path))
	digest := hex.EncodeToString(sum[:])
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: fixture.library.ID,
		SourceID: fixture.source.ID, RelativePath: path, SHA256: digest, Size: 100,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := fixture.database.ListFileLocations(ctx, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	var blobID string
	for _, location := range locations {
		if location.RelativePath == path {
			blobID = location.BlobID
		}
	}
	if blobID == "" {
		t.Fatalf("no location for %s", path)
	}
	graph, err := fixture.database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: fixture.library.ID, Title: path, Editions: []storage.CreateEditionParams{{Name: "Default",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: blobID, Label: "Main", Container: "mp4",
					VideoCodec: "h264", Width: 640, Height: 360, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	return scrubberScene{sceneID: graph.Scene.ID, blobID: blobID,
		renditionID: graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID}
}

// sprite queues the scene's background sprite, as the presentation walk does.
func (fixture *scrubberFixture) sprite(t *testing.T, scene scrubberScene, interactive bool) (storage.GeneratedAsset, storage.Job) {
	t.Helper()
	asset, job, created, err := fixture.database.RequestSeekAsset(context.Background(), fixture.library.ID,
		scene.blobID, "presentation-sprite-"+scene.renditionID, storage.SeekAssetParameters{
			Kind: storage.SeekAssetSprite, RenditionID: scene.renditionID, Width: 160, Height: 90,
			IntervalMS: 10_000, Columns: 6, Rows: 1, Interactive: interactive})
	if err != nil || !created {
		t.Fatalf("queue sprite: %+v %t %v", job, created, err)
	}
	return asset, job
}

func jobIDs(jobs []storage.Job) []string {
	ids := make([]string, 0, len(jobs))
	for _, job := range jobs {
		ids = append(ids, job.ID)
	}
	return ids
}

func TestScrubberPriorityMarksOnlyQueuedScrubberWorkOfTheLibrary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storagetest.Open(t)
	fixture := newScrubberFixture(t, database, "Scrubber priority")
	other := newScrubberFixture(t, database, "Another library")

	backlog := fixture.scene(t)
	_, backlogJob := fixture.sprite(t, backlog, false)
	wanted := fixture.scene(t)
	_, wantedJob := fixture.sprite(t, wanted, false)
	failed := fixture.scene(t)
	failedAsset, failedJob := fixture.sprite(t, failed, false)
	if _, err := database.ClaimJob(ctx, failedJob.ID, "test-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, failedAsset.ID, failedJob.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.FailGeneratedAsset(ctx, failedAsset.ID, failedJob.ID, "software_generation_failed",
		"Generation failed."); err != nil {
		t.Fatal(err)
	}
	requested := fixture.scene(t)
	fixture.sprite(t, requested, true)
	quarantined := fixture.scene(t)
	_, quarantinedJob := fixture.sprite(t, quarantined, false)
	if _, err := database.RecordGPUFileStall(ctx, hardwarestall.FileStall{BlobID: quarantined.blobID,
		Operation: "sprite", Device: "test-gpu", Trigger: "watchdog", Source: "test"}); err != nil {
		t.Fatal(err)
	}
	foreign := other.scene(t)
	_, foreignJob := other.sprite(t, foreign, false)
	unqueued := fixture.scene(t)
	before, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 50)
	if err != nil {
		t.Fatal(err)
	}

	// The other library's scene is named through this library, and the wanted scene twice.
	marked, err := database.PrioritizeSceneScrubbers(ctx, fixture.library.ID, []string{wanted.sceneID,
		failed.sceneID, requested.sceneID, quarantined.sceneID, foreign.sceneID, unqueued.sceneID, wanted.sceneID},
		time.Now())
	// A file kept off the GPU is marked too: it runs in software, on demand.
	if err != nil || marked != 2 {
		t.Fatalf("marked = %d, %v; want the queued background sprites of this library", marked, err)
	}
	first, err := database.ListViewPriorityGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 10, false)
	if err != nil || len(first) != 2 || !slices.Contains(jobIDs(first), wantedJob.ID) ||
		!slices.Contains(jobIDs(first), quarantinedJob.ID) {
		t.Fatalf("marked sprite jobs = %v, %v; want %s and %s", jobIDs(first), err, wantedJob.ID, quarantinedJob.ID)
	}
	if priority, err := database.GeneratedAssetJobViewPriority(ctx, quarantinedJob.ID); err != nil ||
		priority != (storage.GeneratedAssetJobPriority{Marked: true, GPUExcluded: true}) {
		t.Fatalf("quarantined sprite priority = %+v, %v", priority, err)
	}
	if priority, err := database.GeneratedAssetJobViewPriority(ctx, wantedJob.ID); err != nil ||
		priority != (storage.GeneratedAssetJobPriority{Marked: true}) {
		t.Fatalf("wanted sprite priority = %+v, %v", priority, err)
	}
	// Marking creates no job and changes none: the failed sprite stays failed, and the lane's
	// backlog lists the same jobs, oldest first, as before.
	after, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 50)
	if err != nil || strings.Join(jobIDs(after), ",") != strings.Join(jobIDs(before), ",") ||
		after[0].ID != backlogJob.ID {
		t.Fatalf("backlog changed: before %v after %v, %v", jobIDs(before), jobIDs(after), err)
	}
	if asset, err := database.GetGeneratedAsset(ctx, fixture.library.ID, failedAsset.ID); err != nil ||
		asset.Status != string(storage.GeneratedAssetFailed) {
		t.Fatalf("failed sprite = %+v, %v", asset, err)
	}
	// The other library's own request reaches its own sprite.
	if marked, err := database.PrioritizeSceneScrubbers(ctx, other.library.ID, []string{foreign.sceneID},
		time.Now()); err != nil || marked != 1 {
		t.Fatalf("other library marked = %d, %v", marked, err)
	}
	all, err := database.ListViewPriorityGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 10, false)
	if err != nil || len(all) != 3 || all[0].ID != foreignJob.ID {
		t.Fatalf("marked sprite jobs = %v, %v", jobIDs(all), err)
	}
	// Other lanes hold no marked work.
	if fingerprints, err := database.ListViewPriorityGeneratedAssetJobs(ctx,
		storage.GeneratedAssetJobLaneFingerprint, 10, false); err != nil || len(fingerprints) != 0 {
		t.Fatalf("fingerprint lane listed marks: %v, %v", jobIDs(fingerprints), err)
	}
}

func TestScrubberPriorityListsTheMostRecentAskFirstAndExpires(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storagetest.Open(t)
	fixture := newScrubberFixture(t, database, "Scrubber order")
	first, second, stale := fixture.scene(t), fixture.scene(t), fixture.scene(t)
	_, firstJob := fixture.sprite(t, first, false)
	_, secondJob := fixture.sprite(t, second, false)
	fixture.sprite(t, stale, false)
	now := time.Now()
	for _, ask := range []struct {
		scene scrubberScene
		at    time.Time
	}{{stale, now.Add(-25 * time.Hour)}, {first, now.Add(-2 * time.Minute)}, {second, now.Add(-time.Minute)}} {
		if _, err := database.PrioritizeSceneScrubbers(ctx, fixture.library.ID, []string{ask.scene.sceneID},
			ask.at); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := database.ListViewPriorityGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 10, false)
	if err != nil || strings.Join(jobIDs(listed), ",") != secondJob.ID+","+firstJob.ID {
		t.Fatalf("marked order = %v, %v; want the latest ask first and the expired one gone", jobIDs(listed), err)
	}
	if _, err := database.PrioritizeSceneScrubbers(ctx, fixture.library.ID, []string{first.sceneID}, now); err != nil {
		t.Fatal(err)
	}
	listed, err = database.ListViewPriorityGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 10, false)
	if err != nil || strings.Join(jobIDs(listed), ",") != firstJob.ID+","+secondJob.ID {
		t.Fatalf("asked again, marked order = %v, %v", jobIDs(listed), err)
	}
}

func TestScrubberPriorityFollowsTheSpriteToItsSeekManifest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storagetest.Open(t)
	fixture := newScrubberFixture(t, database, "Scrubber manifest")
	scene := fixture.scene(t)
	sprite, spriteJob := fixture.sprite(t, scene, false)
	if marked, err := database.PrioritizeSceneScrubbers(ctx, fixture.library.ID, []string{scene.sceneID},
		time.Now()); err != nil || marked != 1 {
		t.Fatalf("marked = %d, %v", marked, err)
	}
	if _, err := database.ClaimJob(ctx, spriteJob.ID, "test-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, sprite.ID, spriteJob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, sprite.ID, spriteJob.ID, sprite.ID+".jpg",
		strings.Repeat("a", 64), 10); err != nil {
		t.Fatal(err)
	}
	_, manifestJob, created, err := database.RequestSeekAsset(ctx, fixture.library.ID, scene.blobID,
		"presentation-vtt-"+scene.renditionID, storage.SeekAssetParameters{Kind: storage.SeekAssetVTT,
			RenditionID: scene.renditionID, SpriteAssetID: sprite.ID})
	if err != nil || !created {
		t.Fatalf("queue manifest: %+v %t %v", manifestJob, created, err)
	}
	if err := database.CarryScrubberPriority(ctx, spriteJob.ID, manifestJob.ID); err != nil {
		t.Fatal(err)
	}
	background, err := database.ListViewPriorityGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground,
		10, false)
	if err != nil || strings.Join(jobIDs(background), ",") != manifestJob.ID {
		t.Fatalf("marked background jobs = %v, %v; want the manifest", jobIDs(background), err)
	}
	// A manifest still pending behind the backlog can be asked for by its scene too.
	if marked, err := database.PrioritizeSceneScrubbers(ctx, fixture.library.ID, []string{scene.sceneID},
		time.Now()); err != nil || marked != 1 {
		t.Fatalf("manifest marked = %d, %v", marked, err)
	}
	// A sprite job without a mark carries nothing.
	other := fixture.scene(t)
	_, otherJob := fixture.sprite(t, other, false)
	if err := database.CarryScrubberPriority(ctx, otherJob.ID, manifestJob.ID); err != nil {
		t.Fatal(err)
	}
	if sprites, err := database.ListViewPriorityGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 10,
		false); err != nil || len(sprites) != 0 {
		t.Fatalf("marked sprite jobs = %v, %v", jobIDs(sprites), err)
	}
}

func TestScrubberPriorityRejectsEmptyAndOversizedRequests(t *testing.T) {
	t.Parallel()
	database := storagetest.Open(t)
	fixture := newScrubberFixture(t, database, "Scrubber bounds")
	tooMany := make([]string, storage.ScrubberPriorityScenesPerRequest+1)
	for index := range tooMany {
		tooMany[index] = fmt.Sprintf("00000000-0000-4000-8000-%012d", index)
	}
	for _, ids := range [][]string{nil, {""}, tooMany} {
		if _, err := database.PrioritizeSceneScrubbers(context.Background(), fixture.library.ID, ids,
			time.Now()); !errors.Is(err, storage.ErrScrubberPriorityInvalid) {
			t.Fatalf("%d ids: %v", len(ids), err)
		}
	}
}

func TestRecentSpriteJobsPreferNewTitlesWithoutCreatingViewMarks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := storagetest.Open(t)
	a := newScrubberFixture(t, db, "First library")
	b := newScrubberFixture(t, db, "Second library")
	oldest := a.scene(t)
	middle := a.scene(t)
	newest := b.scene(t)
	// An old title repaired last must not gain priority over newly added titles.
	_, mid := a.sprite(t, middle, false)
	_, latest := b.sprite(t, newest, false)
	_, old := a.sprite(t, oldest, false)
	a.sprite(t, a.scene(t), true)
	got, err := db.ListRecentSpriteJobs(ctx, 2, false)
	if err != nil || !slices.Equal(jobIDs(got), []string{latest.ID, mid.ID}) {
		t.Fatalf("recent sprites %v, %v", jobIDs(got), err)
	}
	if _, err := db.ClaimJob(ctx, latest.ID, "worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	got, err = db.ListRecentSpriteJobs(ctx, 10, true)
	if err != nil || !slices.Equal(jobIDs(got), []string{mid.ID, old.ID}) {
		t.Fatalf("queued sprites %v, %v", jobIDs(got), err)
	}
	marks, err := db.ListViewPriorityGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 10, false)
	if err != nil || len(marks) != 0 {
		t.Fatalf("view marks %v, %v", jobIDs(marks), err)
	}
}
