package storage_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Concurrency and precedence edges of VR detection, on
// PostgreSQL: they need VELVET_TEST_POSTGRES_DSN or
// VELVET_TEST_POSTGRES_ADMIN_DSN.

// reinspect completes a blob's inspection again, as a path scan of an
// unchanged file does, which refreshes its managed rendition and queues its
// scene.
func reinspect(t *testing.T, database *storage.Database, blobID string, width, height int64, projection string) error {
	t.Helper()
	ctx := context.Background()
	// Each round deliberately starts a fresh inspection cycle. Inspection refuses
	// pending rows whose attempts were already spent by earlier cycles.
	if err := database.ExecForTest(ctx, `UPDATE media_inspections SET status = 'pending',
		attempt_count = 0, retry_after = NULL, deferral_count = NULL WHERE blob_id = ?`,
		blobID); err != nil {
		return err
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		return err
	}
	return database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 600_000, VideoCodec: "hevc", Width: width, Height: height, Projection: projection,
		Audio: []storage.AudioStream{{Codec: "aac", Channels: 2}}})
}

// A scanner refresh of a presentation an apply holds neither waits for the
// apply nor deadlocks with it: the refresh writes technical fields and queues
// the scene, and the drain decides after both committed.
func TestVRApplyAndScannerRefreshDoNotDeadlock(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR lock order"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "something-sweet-8K.mp4", width: 7680, height: 3840})["something-sweet-8K.mp4"]
	resetToLegacyFlat(t, database, scanned)
	dryRunID, _ := dryRunVR(t, database, library.ID)
	refreshed := make(chan error, 1)
	var once sync.Once
	restore := storage.SetVRChangeAfterPresentationLockForTest(func(string) {
		once.Do(func() {
			go func() { refreshed <- reinspect(t, database, scanned.blobID, 7680, 3840, "") }()
			// Give the refresh time to take every lock it can before the
			// apply asks for the evidence row.
			time.Sleep(700 * time.Millisecond)
		})
	})
	defer restore()
	applied := applyVR(t, database, library.ID, dryRunID)
	if applied.Changed != 1 {
		t.Fatalf("apply = %#v", applied)
	}
	select {
	case err := <-refreshed:
		if err != nil {
			t.Fatalf("refresh during the apply: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the refresh never finished")
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "after both", scanned, "vr", "equirectangular_180", "side_by_side", "library")
	if state := readVRState(t, database, scanned); state.label != "VR 180" {
		t.Fatalf("label after the refresh and the apply = %q", state.label)
	}
}

// A review carries what the reviewer saw; a review that waited behind a VR
// change is refused instead of approving the new layout.
func TestVRReviewIsRefusedWhenTheEvidenceChanged(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR stale review"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "something-sweet-8K.mp4", width: 7680, height: 3840})["something-sweet-8K.mp4"]
	resetToLegacyFlat(t, database, scanned)
	seen, err := database.CurrentProjectionExpectationForTest(ctx, scanned.presentationID)
	if err != nil {
		t.Fatal(err)
	}
	dryRunID, _ := dryRunVR(t, database, library.ID)
	applyVR(t, database, library.ID, dryRunID)
	err = database.ReviewProjectionEvidence(ctx, scanned.presentationID, "accepted", seen)
	if !errors.Is(err, storage.ErrProjectionEvidenceChanged) {
		t.Fatalf("stale review = %v", err)
	}
	if evidence, err := database.GetProjectionEvidence(ctx, scanned.presentationID); err != nil ||
		evidence.ReviewStatus != "pending" || evidence.Origin != "library" {
		t.Fatalf("the stale review was recorded: %#v %v", evidence, err)
	}
	current, err := database.CurrentProjectionExpectationForTest(ctx, scanned.presentationID)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.ReviewProjectionEvidence(ctx, scanned.presentationID, "accepted", current); err != nil {
		t.Fatalf("current review: %v", err)
	}
}

// A reprobe of the same bytes without spherical metadata keeps the stored
// probed evidence: weaker evidence never replaces stronger for one file.
func TestVRRefreshKeepsStrongerEvidence(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR precedence"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "probed.mp4", width: 7680, height: 3840, probeProjection: "equirectangular"})["probed.mp4"]
	assertVRState(t, database, "probed", scanned, "vr", "equirectangular_360", "mono", "ffprobe")
	if err := reinspect(t, database, scanned.blobID, 7680, 3840, ""); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "reprobed without metadata", scanned, "vr", "equirectangular_360", "mono", "ffprobe")
}

// An apply checks the media and the evidence each proposal was made from: a
// changed frame is media_changed, and a proposal whose reason went away (its
// tag removed behind the hook's back) is evidence_changed.
func TestVRApplySkipsChangedMediaAndEvidence(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "flat", false)
	files := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "untagged-later.mp4", width: 5760, height: 2880},
		vrFixture{path: "reencoded.mp4", width: 5760, height: 2880})
	tag := createVRTag(t, database, library.ID, "VR")
	setSceneTags(t, database, files["untagged-later.mp4"].sceneID, tag.ID)
	setSceneTags(t, database, files["reencoded.mp4"].sceneID, tag.ID)
	database.SetVRTagNames([]string{"VR"})
	dryRunID, dryRun := dryRunVR(t, database, library.ID)
	if dryRun.ByRule["tag"] != 2 {
		t.Fatalf("dry run = %#v", dryRun)
	}
	if err := database.ExecForTest(ctx, `DELETE FROM scene_entity_relationships WHERE scene_id = ?`,
		files["untagged-later.mp4"].sceneID); err != nil {
		t.Fatal(err)
	}
	if err := database.ExecForTest(ctx, `UPDATE renditions SET width = 5762 WHERE id = ?`,
		files["reencoded.mp4"].renditionID); err != nil {
		t.Fatal(err)
	}
	applied := applyVR(t, database, library.ID, dryRunID)
	if applied.Changed != 0 || applied.Skipped["evidence_changed"] != 1 || applied.Skipped["media_changed"] != 1 {
		t.Fatalf("apply over changed media and evidence = %#v", applied)
	}
	for path, scanned := range files {
		assertVRState(t, database, path, scanned, "flat", "rectilinear", "mono", "technical_default")
	}
}

// Merging a tag whose alias is a VR tag name into a plain-named tag keeps its
// scenes VR: they are re-evaluated after the merge commits, when the alias
// already moved to the surviving tag, not halfway through the merge.
func TestVRAliasMergeIsReevaluatedAfterCommit(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR alias merge"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "flat", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	plain := createVRTag(t, database, library.ID, "Headset")
	aliased := createVRTag(t, database, library.ID, "VR Goggles")
	if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{EntityID: aliased.ID,
		Field: "aliases", Actor: "admin", ValueJSON: []byte(`["Virtual Reality"]`)}); err != nil {
		t.Fatal(err)
	}
	setSceneTags(t, database, scanned.sceneID, aliased.ID)
	assertVRState(t, database, "aliased VR tag", scanned, "vr", "equirectangular_180", "side_by_side", "tag")
	if _, err := database.MergeCatalogEntities(ctx, plain.ID, aliased.ID, "same tag"); err != nil {
		t.Fatal(err)
	}
	if queued, err := database.CountQueuedVRReevaluations(ctx); err != nil || queued != 1 {
		t.Fatalf("queued after merge = %d %v", queued, err)
	}
	if taken, err := database.ReevaluateQueuedVRScenes(ctx, storage.MaxVRReevaluationBatch); err != nil || taken != 1 {
		t.Fatalf("re-evaluate = %d %v", taken, err)
	}
	assertVRState(t, database, "after the merge", scanned, "vr", "equirectangular_180", "side_by_side", "tag")
	if queued, err := database.CountQueuedVRReevaluations(ctx); err != nil || queued != 0 {
		t.Fatalf("queue after re-evaluation = %d %v", queued, err)
	}
}

// A dry run stays while an apply that names it is unfinished: its proposals
// are all the apply may change.
func TestVRRetentionKeepsTheDryRunOfAnActiveApply(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR retention"})
	if err != nil {
		t.Fatal(err)
	}
	dryRunID := startVRRun(t, database, library.ID, "dry_run", "")
	applyID := startVRRun(t, database, library.ID, "apply", dryRunID)
	old := "2020-01-01T00:00:00Z"
	if err := database.ExecForTest(ctx, `UPDATE operational_jobs SET status = 'succeeded', completed_at = ?
		WHERE id = ?`, old, dryRunID); err != nil {
		t.Fatal(err)
	}
	if pruned, err := database.PruneFinishedJobs(ctx, time.Now().UTC(), 100); err != nil || pruned != 0 {
		t.Fatalf("pruned under an active apply = %d %v", pruned, err)
	}
	if err := database.ExecForTest(ctx, `UPDATE operational_jobs SET status = 'cancelled', completed_at = ?
		WHERE id = ?`, old, applyID); err != nil {
		t.Fatal(err)
	}
	if pruned, err := database.PruneFinishedJobs(ctx, time.Now().UTC(), 100); err != nil || pruned != 2 {
		t.Fatalf("pruned after the apply ended = %d %v", pruned, err)
	}
}

// Two overlapping attempts of one dry run batch record it once: the
// checkpoint is locked before either records.
func TestVROverlappingDryRunAttemptsCountOnce(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR overlap"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "a.mp4", width: 7680, height: 3840}, vrFixture{path: "b.mp4", width: 7680, height: 3840},
		vrFixture{path: "c.mp4", width: 7680, height: 3840})
	if err := database.ExecForTest(ctx, `UPDATE presentations SET kind = 'flat', projection = 'rectilinear',
		horizontal_fov = 0, vertical_fov = 0, stereo_layout = 'mono', eye_order = 'not_applicable',
		flat_view_mode = 'native'`); err != nil {
		t.Fatal(err)
	}
	if err := database.ExecForTest(ctx, `UPDATE projection_evidence SET origin = 'technical_default',
		value = 'rectilinear', confidence = 0.3`); err != nil {
		t.Fatal(err)
	}
	for attempt := 0; attempt < 5; attempt++ {
		jobID := startVRRun(t, database, library.ID, "dry_run", "")
		var wait sync.WaitGroup
		errs := make(chan error, 2)
		for range 2 {
			wait.Add(1)
			go func() {
				defer wait.Done()
				_, err := database.ProposeVRReclassificationBatch(ctx, jobID, library.ID, 100)
				errs <- err
			}()
		}
		wait.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatalf("overlapping attempt: %v", err)
			}
		}
		progress, err := database.VRReclassificationProgress(ctx, jobID)
		if err != nil || !progress.Done || progress.Changed != 3 || progress.Examined != 3 {
			t.Fatalf("overlapping attempts counted %#v %v", progress, err)
		}
	}
}
