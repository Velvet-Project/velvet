package storage_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// One writer for VR layout, on PostgreSQL: they need
// VELVET_TEST_POSTGRES_DSN or VELVET_TEST_POSTGRES_ADMIN_DSN. Only the drain,
// an apply, and an administrator change a presentation's layout; everything
// else queues the scene and never waits on them.

// fixtureDigest is the digest scanVRFixtures gives the index-th fixture of a
// source.
func fixtureDigest(sourceID string, index int) string {
	return fmt.Sprintf("%s%056x", sourceID[:8], index+1)
}

// rescanUnchanged observes files again in one batch, in the order given, and
// asks the batch to refresh their managed renditions, as a targeted scan does.
func rescanUnchanged(ctx context.Context, database *storage.Database, libraryID, sourceID string,
	files []storage.ObservedFile) error {
	job, _, err := database.StartSourceScanJob(ctx, libraryID, sourceID)
	if err != nil {
		return err
	}
	if err := database.MarkScanJobRunning(ctx, job.ID); err != nil {
		return err
	}
	for index := range files {
		files[index].ScanID = job.ID
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		return err
	}
	_, err = database.CompleteScanJob(ctx, job.ID, libraryID, []string{sourceID},
		storage.ScanCounters{ObservedFiles: int64(len(files))})
	return err
}

// unchangedFiles describes fixtures of scanVRFixtures as an unchanged rescan
// observes them, in the order given.
func unchangedFiles(libraryID, sourceID string, indexes map[string]int, paths ...string) []storage.ObservedFile {
	now := time.Now().UTC()
	files := []storage.ObservedFile{}
	for _, path := range paths {
		files = append(files, storage.ObservedFile{LibraryID: libraryID, SourceID: sourceID, RelativePath: path,
			SHA256: fixtureDigest(sourceID, indexes[path]), Size: int64(1000 + indexes[path]), ModifiedAt: now,
			ObservedAt: now, RefreshManaged: true})
	}
	return files
}

// background runs work on its own goroutine.
func background(work func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- work() }()
	return done
}

// within waits up to limit for done and reports whether it finished.
func within(done <-chan error, limit time.Duration) (error, bool) {
	select {
	case err := <-done:
		return err, true
	case <-time.After(limit):
		return nil, false
	}
}

// A scan batch that refreshes two presentations, in descending id order,
// while an apply holds the first of them, finishes without waiting for the
// apply, and the two never deadlock. The scan queues its scenes, and the
// drain relabels them after both committed.
func TestVRScanBatchDuringAnApplyNeitherWaitsNorDeadlocks(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR scan and apply"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "first.mp4", width: 7680, height: 3840}, vrFixture{path: "second.mp4", width: 7680, height: 3840})
	indexes := map[string]int{"first.mp4": 0, "second.mp4": 1}
	for _, item := range scanned {
		resetToLegacyFlat(t, database, item)
	}
	dryRunID, dryRun := dryRunVR(t, database, library.ID)
	if dryRun.Changed != 2 {
		t.Fatalf("dry run = %#v", dryRun)
	}
	descending := []string{"first.mp4", "second.mp4"}
	if scanned["first.mp4"].presentationID < scanned["second.mp4"].presentationID {
		descending = []string{"second.mp4", "first.mp4"}
	}
	var scanErr error
	scanFinished := false
	var once sync.Once
	restore := storage.SetVRChangeAfterPresentationLockForTest(func(string) {
		once.Do(func() {
			scanErr, scanFinished = within(background(func() error {
				return rescanUnchanged(ctx, database, library.ID, source.ID,
					unchangedFiles(library.ID, source.ID, indexes, descending...))
			}), 10*time.Second)
		})
	})
	defer restore()
	jobID := startVRRun(t, database, library.ID, "apply", dryRunID)
	applied, err := database.ApplyVRReclassificationBatch(ctx, jobID, dryRunID, 10)
	if err != nil || applied.Changed != 2 {
		t.Fatalf("apply batch = %#v %v", applied, err)
	}
	if !scanFinished || scanErr != nil {
		t.Fatalf("the scan waited for the apply (finished %t): %v", scanFinished, scanErr)
	}
	drainVRQueue(t, database)
	for path, item := range scanned {
		assertVRState(t, database, path, item, "vr", "equirectangular_180", "side_by_side", "library")
		if state := readVRState(t, database, item); state.label != "VR 180" {
			t.Fatalf("%s label = %q", path, state.label)
		}
	}
}

// A scan batch and inspections of the same files, in opposite orders, never
// deadlock: neither locks presentations, and queuing takes no shared lock.
func TestVRScannerAndInspectionDoNotDeadlock(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR scan and inspection"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "a.mp4", width: 7680, height: 3840}, vrFixture{path: "b.mp4", width: 7680, height: 3840})
	indexes := map[string]int{"a.mp4": 0, "b.mp4": 1}
	for round := range 5 {
		scan := background(func() error {
			return rescanUnchanged(ctx, database, library.ID, source.ID,
				unchangedFiles(library.ID, source.ID, indexes, "b.mp4", "a.mp4"))
		})
		inspect := background(func() error {
			for _, path := range []string{"a.mp4", "b.mp4"} {
				if err := reinspect(t, database, scanned[path].blobID, 7680, 3840, ""); err != nil {
					return err
				}
			}
			return nil
		})
		for name, done := range map[string]<-chan error{"scan": scan, "inspection": inspect} {
			err, finished := within(done, 30*time.Second)
			if !finished || err != nil {
				t.Fatalf("round %d: %s finished %t: %v", round, name, finished, err)
			}
		}
	}
	drainVRQueue(t, database)
	for path, item := range scanned {
		assertVRState(t, database, path, item, "vr", "equirectangular_180", "side_by_side", "library")
	}
}

// An Auto Tag apply that links a VR tag to several scenes, in one
// transaction, while the drain holds those scenes, finishes without waiting
// for the drain; the drain's next pass applies the tag rule.
func TestVRAutoTagAcrossScenesDuringADrain(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR Auto Tag"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "flat", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "one.mp4", width: 5760, height: 2880}, vrFixture{path: "two.mp4", width: 5760, height: 2880})
	tag := createVRTag(t, database, library.ID, "Virtual Reality")
	scenes := []string{scanned["one.mp4"].sceneID, scanned["two.mp4"].sceneID}
	if scenes[0] < scenes[1] {
		scenes[0], scenes[1] = scenes[1], scenes[0]
	}
	proposals := []storage.AssistedProposal{}
	for _, sceneID := range scenes {
		proposals = append(proposals, storage.AssistedProposal{SceneID: sceneID, Kind: "relationship",
			TargetEntityID: tag.ID, TargetKind: "tag", TargetName: tag.Name, ValueJSON: json.RawMessage("null"),
			Confidence: 0.9, Evidence: storage.AssistedProposalEvidence{Origin: "auto_tag", Version: "1.0.0",
				InputDigest: strings.Repeat("d", 64), Filename: "Virtual Reality.mp4", MatchedValue: tag.Name}})
	}
	preview, err := database.CreateAssistedPreview(ctx, storage.CreateAssistedPreviewParams{
		LibraryID: library.ID, Type: "auto_tag", Parser: "velvet-path-match", ParserVersion: "1.0.0",
		ScopeJSON: json.RawMessage(`{"dryRun":true}`), EvidenceDigest: strings.Repeat("c", 64),
		Counts: storage.AssistedPreviewCounts{Scenes: 2, Proposals: 2, Relations: 2}, Proposals: proposals})
	if err != nil {
		t.Fatal(err)
	}
	job, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeAssistedApply, IdempotencyKey: "vr-auto-tag", MaxAttempts: 2, ProgressTotal: 1,
		ProgressUnit: "preview", RequestJSON: json.RawMessage(`{"previewId":"fixture","actor":"operator"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimJob(ctx, job.ID, "vr-test", time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := database.QueueVRReevaluationForTest(ctx, scenes...); err != nil {
		t.Fatal(err)
	}
	var tagErr error
	tagged := false
	var once sync.Once
	restore := storage.SetVRReevaluationAfterLockForTest(func() {
		once.Do(func() {
			tagErr, tagged = within(background(func() error {
				_, err := database.ApplyAssistedPreview(ctx, job.ID, preview.ID, "operator")
				return err
			}), 10*time.Second)
		})
	})
	if taken, err := database.ReevaluateQueuedVRScenes(ctx, storage.MaxVRReevaluationBatch); err != nil || taken != 2 {
		t.Fatalf("drain = %d %v", taken, err)
	}
	restore()
	if !tagged || tagErr != nil {
		t.Fatalf("Auto Tag waited for the drain (finished %t): %v", tagged, tagErr)
	}
	if queued, err := database.CountQueuedVRReevaluations(ctx); err != nil || queued != 2 {
		t.Fatalf("Auto Tag queued %d scenes: %v", queued, err)
	}
	drainVRQueue(t, database)
	for path, item := range scanned {
		assertVRState(t, database, path, item, "vr", "equirectangular_180", "side_by_side", "tag")
	}
}

// An operator's tag edit of a scene the drain holds finishes without waiting
// for it, and is applied on the drain's next pass.
func TestVRTagEditDuringADrain(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR tag edit and drain"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "flat", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	tag := createVRTag(t, database, library.ID, "Virtual Reality")
	if err := database.QueueVRReevaluationForTest(ctx, scanned.sceneID); err != nil {
		t.Fatal(err)
	}
	var editErr error
	edited := false
	var once sync.Once
	restore := storage.SetVRReevaluationAfterLockForTest(func() {
		once.Do(func() {
			editErr, edited = within(background(func() error {
				return database.SetSceneCatalogEntities(ctx, scanned.sceneID, storage.CatalogEntityTag,
					[]string{tag.ID})
			}), 10*time.Second)
		})
	})
	if _, err := database.ReevaluateQueuedVRScenes(ctx, storage.MaxVRReevaluationBatch); err != nil {
		t.Fatal(err)
	}
	restore()
	if !edited || editErr != nil {
		t.Fatalf("the tag edit waited for the drain (finished %t): %v", edited, editErr)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "tag edited during a drain", scanned, "vr", "equirectangular_180", "side_by_side", "tag")
}

// A drain that finds an apply holding the VR layout lock yields at once,
// deciding nothing and failing nothing, and the next drain decides the
// scene after the apply committed.
func TestVRDrainYieldsToAnApply(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR apply and drain"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 7680, height: 3840})["scene.mp4"]
	resetToLegacyFlat(t, database, scanned)
	dryRunID, _ := dryRunVR(t, database, library.ID)
	if err := database.QueueVRReevaluationForTest(ctx, scanned.sceneID); err != nil {
		t.Fatal(err)
	}
	var drainErr error
	taken, finished := -1, false
	var once sync.Once
	restore := storage.SetVRChangeAfterPresentationLockForTest(func(string) {
		once.Do(func() {
			drainErr, finished = within(background(func() error {
				var err error
				taken, err = database.ReevaluateQueuedVRScenes(ctx, storage.MaxVRReevaluationBatch)
				return err
			}), 1500*time.Millisecond)
		})
	})
	defer restore()
	if applied := applyVR(t, database, library.ID, dryRunID); applied.Changed != 1 {
		t.Fatalf("apply = %#v", applied)
	}
	if !finished || drainErr != nil || taken != 0 {
		t.Fatalf("the drain during the apply finished %t, took %d: %v", finished, taken, drainErr)
	}
	if queued, err := database.CountQueuedVRReevaluations(ctx); err != nil || queued != 1 {
		t.Fatalf("the yielded drain dropped its scene: %d %v", queued, err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "after apply and drain", scanned, "vr", "equirectangular_180", "side_by_side", "library")
}

// Linking a VR tag only queues the scene; the drain changes the layout and
// the label.
func TestVRTagApplyQueuesAndTheDrainChangesTheLayout(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR tag queue"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "flat", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	tag := createVRTag(t, database, library.ID, "Virtual Reality")
	queueSceneTags(t, database, scanned.sceneID, tag.ID)
	assertVRState(t, database, "tagged, not yet drained", scanned, "flat", "rectilinear", "mono", "technical_default")
	if queued, err := database.CountQueuedVRReevaluations(ctx); err != nil || queued != 1 {
		t.Fatalf("queued = %d %v", queued, err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "drained", scanned, "vr", "equirectangular_180", "side_by_side", "tag")
	if state := readVRState(t, database, scanned); state.label != "VR 180" {
		t.Fatalf("label = %q", state.label)
	}
}

// createSessionFor creates a playback session of a scanned file, bounded by
// limit.
func createSessionFor(database *storage.Database, libraryID string, scanned vrScanned, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	_, err := database.CreatePlaybackSession(ctx, storage.CreatePlaybackSessionParams{LibraryID: libraryID,
		SceneID: scanned.sceneID, EditionID: scanned.editionID, PresentationID: scanned.presentationID,
		RenditionID: scanned.renditionID, BlobID: scanned.blobID, SelectedLocationID: scanned.locationID,
		Intent: "direct", ViewMode: "flat", Projection: "rectilinear", StereoLayout: "mono", Executor: "direct",
		CapabilityKey: "test", OwnerSubjectDigest: strings.Repeat("a", 64), Lifetime: time.Hour})
	return err
}

// A scan of unchanged files, holding its batch open after it refreshed a
// rendition, never blocks creating a playback session for it; neither does a
// drain that holds the presentation.
func TestVRScanAndDrainDoNotBlockPlaybackSessions(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR playback locks"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "a.mp4", width: 7680, height: 3840}, vrFixture{path: "b.mp4", width: 7680, height: 3840})
	indexes := map[string]int{"a.mp4": 0, "b.mp4": 1}
	var sessionErr error
	held := false
	restore := storage.SetVRQueueAfterInsertForTest(func(sceneIDs []string) {
		if held || len(sceneIDs) != 1 || sceneIDs[0] != scanned["b.mp4"].sceneID {
			return
		}
		// The batch already refreshed a.mp4 and holds its rendition.
		held = true
		sessionErr = createSessionFor(database, library.ID, scanned["a.mp4"], 3*time.Second)
	})
	err = rescanUnchanged(ctx, database, library.ID, source.ID,
		unchangedFiles(library.ID, source.ID, indexes, "a.mp4", "b.mp4"))
	restore()
	if err != nil || !held {
		t.Fatalf("rescan = %v (held %t)", err, held)
	}
	if sessionErr != nil {
		t.Fatalf("a playback session waited for the scan: %v", sessionErr)
	}
	sessionErr = errors.New("not run")
	var once sync.Once
	restore = storage.SetVRReevaluationAfterLockForTest(func() {
		once.Do(func() { sessionErr = createSessionFor(database, library.ID, scanned["b.mp4"], 3*time.Second) })
	})
	drainVRQueue(t, database)
	restore()
	if sessionErr != nil {
		t.Fatalf("a playback session waited for the drain: %v", sessionErr)
	}
}

// A queued request that commits while a drain is open is kept for the next
// pass, and queuing it never waits for the drain.
func TestVRQueueKeepsARequestThatArrivesDuringADrain(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR queue race"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "flat", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	if err := database.QueueVRReevaluationForTest(ctx, scanned.sceneID); err != nil {
		t.Fatal(err)
	}
	var queueErr error
	queued := false
	var once sync.Once
	restore := storage.SetVRDrainAfterSelectForTest(func() {
		once.Do(func() {
			queueErr, queued = within(background(func() error {
				return database.QueueVRReevaluationForTest(ctx, scanned.sceneID)
			}), 10*time.Second)
		})
	})
	defer restore()
	if taken, err := database.ReevaluateQueuedVRScenes(ctx, storage.MaxVRReevaluationBatch); err != nil || taken != 1 {
		t.Fatalf("drain = %d %v", taken, err)
	}
	if !queued || queueErr != nil {
		t.Fatalf("queuing waited for the drain (finished %t): %v", queued, queueErr)
	}
	if count, err := database.CountQueuedVRReevaluations(ctx); err != nil || count != 1 {
		t.Fatalf("a request that arrived during the drain was lost: %d %v", count, err)
	}
}

// A reinspection that turns the frame 16:9 while a drain decides finishes
// without waiting for it and queues the scene again, so the tag rule is
// derived again from the new frame and VR180 never stays on a 16:9 frame.
func TestVRReinspectionDuringADrainIsDecidedAgain(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR drain media race"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "flat", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	tag := createVRTag(t, database, library.ID, "VR")
	setSceneTags(t, database, scanned.sceneID, tag.ID)
	database.SetVRTagNames([]string{"VR"})
	if err := database.QueueVRReevaluationForTest(ctx, scanned.sceneID); err != nil {
		t.Fatal(err)
	}
	var inspectErr error
	inspected := false
	var once sync.Once
	restore := storage.SetVRReevaluationAfterLockForTest(func() {
		once.Do(func() {
			inspectErr, inspected = within(background(func() error {
				return reinspect(t, database, scanned.blobID, 3840, 2160, "")
			}), 10*time.Second)
		})
	})
	defer restore()
	drainVRQueue(t, database)
	if !inspected || inspectErr != nil {
		t.Fatalf("the reinspection waited for the drain (finished %t): %v", inspected, inspectErr)
	}
	assertVRState(t, database, "16:9 after the drain", scanned, "flat", "rectilinear", "mono", "technical_default")
}

func expectationFor(t *testing.T, database *storage.Database, presentationID string) storage.ProjectionEvidenceExpectation {
	t.Helper()
	expected, err := database.CurrentProjectionExpectationForTest(context.Background(), presentationID)
	if err != nil {
		t.Fatal(err)
	}
	return expected
}

// An administrator corrects a wrong filename marker, the correction outranks
// the filename for the same bytes, a stale request is refused, a reset after
// renaming the file runs detection again, and new bytes drop the correction.
func TestVRAdministratorProjectionCorrection(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR correction"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene_vr180.mp4", width: 5760, height: 2880})["scene_vr180.mp4"]
	assertVRState(t, database, "wrong marker", scanned, "vr", "equirectangular_180", "side_by_side", "filename")
	seen := expectationFor(t, database, scanned.presentationID)
	state, err := database.SetPresentationProjection(ctx, library.ID, scanned.presentationID,
		storage.PresentationProjectionOverride{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}, seen)
	if err != nil || state.Kind != "flat" || state.Evidence == nil || state.Evidence.Origin != "manual" ||
		state.Evidence.ReviewStatus != "accepted" || state.Revision == "" || state.Revision == seen.Revision {
		t.Fatalf("override = %#v %v", state, err)
	}
	if _, err := database.SetPresentationProjection(ctx, library.ID, scanned.presentationID,
		storage.PresentationProjectionOverride{Kind: "vr", Projection: "equirectangular_180", StereoLayout: "mono"},
		seen); !errors.Is(err, storage.ErrProjectionEvidenceChanged) {
		t.Fatalf("stale override = %v", err)
	}
	if _, err := database.SetPresentationProjection(ctx, library.ID, scanned.presentationID,
		storage.PresentationProjectionOverride{Kind: "flat", Projection: "equirectangular_180", StereoLayout: "mono"},
		expectationFor(t, database, scanned.presentationID)); !errors.Is(err, storage.ErrPresentationProjectionInvalid) {
		t.Fatalf("inconsistent override = %v", err)
	}
	// The correction holds against the filename for the same bytes.
	if err := reinspect(t, database, scanned.blobID, 5760, 2880, ""); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "reprobed after correction", scanned, "flat", "rectilinear", "mono", "manual")
	if _, dryRun := dryRunVR(t, database, library.ID); dryRun.Changed != 0 || dryRun.Skipped["reviewed"] != 1 {
		t.Fatalf("a reclassification touched the correction: %#v", dryRun)
	}
	// Renaming the file and resetting runs detection again.
	if err := database.ExecForTest(ctx, `UPDATE file_locations SET relative_path = 'scene.mp4' WHERE blob_id = ?`,
		scanned.blobID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ResetPresentationProjection(ctx, library.ID, scanned.presentationID, seen); !errors.Is(err,
		storage.ErrProjectionEvidenceChanged) {
		t.Fatalf("stale reset = %v", err)
	}
	reset, err := database.ResetPresentationProjection(ctx, library.ID, scanned.presentationID,
		expectationFor(t, database, scanned.presentationID))
	if err != nil || reset.Kind != "flat" || reset.Evidence == nil || reset.Evidence.Origin != "technical_default" ||
		reset.Evidence.ReviewStatus != "pending" {
		t.Fatalf("reset after rename = %#v %v", reset, err)
	}
	// A correction is dropped when the file's bytes change. (The location
	// keeps the key of its first path, which the rename above did not touch,
	// so new bytes are observed there.)
	if _, err := database.SetPresentationProjection(ctx, library.ID, scanned.presentationID,
		storage.PresentationProjectionOverride{Kind: "vr", Projection: "fisheye_200", StereoLayout: "side_by_side",
			LensProfile: "MKX200"}, expectationFor(t, database, scanned.presentationID)); err != nil {
		t.Fatalf("fisheye override: %v", err)
	}
	assertVRState(t, database, "fisheye correction", scanned, "vr", "fisheye_200", "side_by_side", "manual")
	job, _, err := database.StartSourceScanJob(ctx, library.ID, source.ID)
	if err != nil || database.MarkScanJobRunning(ctx, job.ID) != nil {
		t.Fatalf("start scan: %v", err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{ScanID: job.ID, LibraryID: library.ID,
		SourceID: source.ID, RelativePath: "scene_vr180.mp4", SHA256: strings.Repeat("9", 64), Size: 77, ModifiedAt: now,
		ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, library.ID, []string{source.ID},
		storage.ScanCounters{ObservedFiles: 1}); err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 600_000, VideoCodec: "hevc", Width: 3840, Height: 2160}); err != nil {
		t.Fatal(err)
	}
	if evidence, err := database.GetProjectionEvidence(ctx, scanned.presentationID); err != nil ||
		evidence.Origin != "manual" {
		t.Fatalf("the inspection changed the correction itself: %#v %v", evidence, err)
	}
	drainVRQueue(t, database)
	evidence, err := database.GetProjectionEvidence(ctx, scanned.presentationID)
	if err != nil || evidence.Origin == "manual" || evidence.ReviewStatus != "pending" {
		t.Fatalf("new bytes kept the correction: %#v %v", evidence, err)
	}
	if _, err := database.SetPresentationProjection(ctx, library.ID, "00000000-0000-4000-8000-000000000000",
		storage.PresentationProjectionOverride{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"},
		seen); !errors.Is(err, storage.ErrPresentationProjectionNotFound) {
		t.Fatalf("unknown presentation = %v", err)
	}
}

// Every change to what an administrator sees of a projection (the layout,
// the evidence, its confidence, the review) changes the revision, and a set,
// reset, or review naming an older revision is refused.
func TestVRStaleRevisionIsRefused(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR revision"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 7680, height: 3840})["scene.mp4"]
	read, err := database.GetPresentationProjection(ctx, library.ID, scanned.presentationID)
	if err != nil || read.Revision == "" {
		t.Fatalf("read = %#v %v", read, err)
	}
	if expected := expectationFor(t, database, scanned.presentationID); expected.Revision != read.Revision {
		t.Fatalf("revision %q, reviewers see %q", read.Revision, expected.Revision)
	}
	revisions := map[string]bool{read.Revision: true}
	for _, change := range []string{
		`UPDATE projection_evidence SET confidence = 0.5 WHERE presentation_id = ?`,
		`UPDATE presentations SET eye_order = 'right_first' WHERE id = ?`,
		`UPDATE presentations SET horizontal_fov = 190 WHERE id = ?`,
		`UPDATE projection_evidence SET review_status = 'accepted' WHERE presentation_id = ?`,
	} {
		stale := expectationFor(t, database, scanned.presentationID)
		if err := database.ExecForTest(ctx, change, scanned.presentationID); err != nil {
			t.Fatal(err)
		}
		current := expectationFor(t, database, scanned.presentationID)
		if revisions[current.Revision] {
			t.Fatalf("%s kept a revision seen before", change)
		}
		revisions[current.Revision] = true
		if _, err := database.SetPresentationProjection(ctx, library.ID, scanned.presentationID,
			storage.PresentationProjectionOverride{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"},
			stale); !errors.Is(err, storage.ErrProjectionEvidenceChanged) {
			t.Fatalf("set after %s = %v", change, err)
		}
		if _, err := database.ResetPresentationProjection(ctx, library.ID, scanned.presentationID,
			stale); !errors.Is(err, storage.ErrProjectionEvidenceChanged) {
			t.Fatalf("reset after %s = %v", change, err)
		}
		if err := database.ReviewProjectionEvidence(ctx, scanned.presentationID, "rejected",
			stale); !errors.Is(err, storage.ErrProjectionEvidenceChanged) {
			t.Fatalf("review after %s = %v", change, err)
		}
	}
	// A reset with no available file has nothing to detect from.
	if err := database.ExecForTest(ctx, `UPDATE file_locations SET available = ? WHERE blob_id = ?`, false,
		scanned.blobID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ResetPresentationProjection(ctx, library.ID, scanned.presentationID,
		expectationFor(t, database, scanned.presentationID)); !errors.Is(err, storage.ErrPresentationOffline) {
		t.Fatalf("offline reset = %v", err)
	}
}

// graphPresentation reads a presentation through the scene graph, which
// validates its rendering metadata against its layout.
func graphPresentation(t *testing.T, database *storage.Database, sceneID, presentationID string) storage.Presentation {
	t.Helper()
	graph, err := database.GetCanonicalSceneGraph(context.Background(), sceneID)
	if err != nil {
		t.Fatalf("read graph: %v", err)
	}
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			if presentation.Presentation.ID == presentationID {
				return presentation.Presentation
			}
		}
	}
	t.Fatalf("presentation %s is missing", presentationID)
	return storage.Presentation{}
}

// assertDefaultRendering checks a presentation carries the rendering defaults
// of its own layout: its eye regions and lens.
func assertDefaultRendering(t *testing.T, name string, presentation storage.Presentation) {
	t.Helper()
	bare := presentation
	bare.Rendering = storage.PresentationRenderingMetadata{}
	if want := storage.NormalizePresentationRendering(bare); !reflect.DeepEqual(presentation.Rendering, want) {
		t.Fatalf("%s rendering = %#v, want %#v", name, presentation.Rendering, want)
	}
}

// After every kind of override, the scene graph reads back valid rendering
// metadata for the new layout (eye regions, lens), also when the
// presentation came from an operator's graph with its own rendering.
func TestVROverrideThenGraphReadIsValid(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR override rendering"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	overrides := []storage.PresentationProjectionOverride{
		{Kind: "vr", Projection: "fisheye_200", StereoLayout: "side_by_side", EyeOrder: "right_first", LensProfile: "MKX200"},
		{Kind: "vr", Projection: "equirectangular_180", StereoLayout: "side_by_side", EyeOrder: "left_first"},
		{Kind: "vr", Projection: "equirectangular_360", StereoLayout: "top_bottom"},
		{Kind: "vr", Projection: "cubemap_360", StereoLayout: "mono", EyeOrder: "not_applicable"},
		{Kind: "vr", Projection: "fisheye_190", StereoLayout: "side_by_side", LensProfile: "FISHEYE190"},
		{Kind: "vr", Projection: "fisheye_220", StereoLayout: "side_by_side", LensProfile: "MKX220"},
		{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"},
	}
	for _, override := range overrides {
		name := override.Projection + "/" + override.StereoLayout
		state, err := database.SetPresentationProjection(ctx, library.ID, scanned.presentationID, override,
			expectationFor(t, database, scanned.presentationID))
		if err != nil {
			t.Fatalf("%s override: %v", name, err)
		}
		presentation := graphPresentation(t, database, scanned.sceneID, scanned.presentationID)
		if presentation.Projection != override.Projection || presentation.StereoLayout != override.StereoLayout ||
			presentation.HorizontalFOV != state.HorizontalFOV {
			t.Fatalf("%s graph = %#v", name, presentation)
		}
		assertDefaultRendering(t, name, presentation)
	}

	// An operator's fisheye graph with its own lens calibration, corrected
	// to equirectangular, drops the fisheye calibration.
	job, _, err := database.StartSourceScanJob(ctx, library.ID, source.ID)
	if err != nil || database.MarkScanJobRunning(ctx, job.ID) != nil {
		t.Fatalf("start scan: %v", err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{ScanID: job.ID, LibraryID: library.ID,
		SourceID: source.ID, RelativePath: "curated.mp4", SHA256: strings.Repeat("8", 64), Size: 80,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, library.ID, []string{source.ID},
		storage.ScanCounters{ObservedFiles: 1}); err != nil {
		t.Fatal(err)
	}
	var blobID string
	files, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.RelativePath == "curated.mp4" {
			blobID = file.BlobID
		}
	}
	lens := storage.PresentationLensCalibration{Model: "equidistant_v1", Version: "mkx200-v1", FocalScale: 0.55,
		CenterX: 0.48, CenterY: 0.52, RadiusX: 0.47, RadiusY: 0.47, Coefficients: []float64{}}
	curated, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Curated fisheye",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "vr", Projection: "fisheye_200", HorizontalFOV: 200, VerticalFOV: 200, StereoLayout: "side_by_side",
			EyeOrder: "left_first", LensProfile: "MKX200", FlatViewMode: "viewport",
			Rendering: storage.PresentationRenderingMetadata{
				ProjectionBounds: storage.PresentationTextureRegion{Width: 1, Height: 1},
				LeftEyeRegion:    storage.PresentationTextureRegion{Width: 0.5, Height: 1},
				RightEyeRegion:   storage.PresentationTextureRegion{U: 0.5, Width: 0.5, Height: 1},
				LeftLens:         lens, RightLens: lens},
			Renditions: []storage.CreateRenditionParams{{BlobID: blobID, Label: "Curated"}},
		}}}},
	})
	if err != nil {
		t.Fatalf("create curated graph: %v", err)
	}
	presentationID := curated.Editions[0].Presentations[0].Presentation.ID
	before, err := database.GetPresentationProjection(ctx, library.ID, presentationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.SetPresentationProjection(ctx, library.ID, presentationID,
		storage.PresentationProjectionOverride{Kind: "vr", Projection: "equirectangular_180", StereoLayout: "side_by_side"},
		storage.ProjectionEvidenceExpectation{Revision: before.Revision}); err != nil {
		t.Fatalf("correct the curated graph: %v", err)
	}
	presentation := graphPresentation(t, database, curated.Scene.ID, presentationID)
	if presentation.Projection != "equirectangular_180" {
		t.Fatalf("curated graph = %#v", presentation)
	}
	assertDefaultRendering(t, "curated", presentation)
}

// Adopting a file into an operator-authored flat graph never stores VR
// evidence the flat layout does not have.
func TestVRAdoptionNeverStoresEvidenceForAnotherLayout(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR adoption"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	job, _, err := database.StartSourceScanJob(ctx, library.ID, source.ID)
	if err != nil || database.MarkScanJobRunning(ctx, job.ID) != nil {
		t.Fatalf("start scan: %v", err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{ScanID: job.ID, LibraryID: library.ID,
		SourceID: source.ID, RelativePath: "Scene_vr180.mp4", SHA256: strings.Repeat("7", 64), Size: 70,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, library.ID, []string{source.ID},
		storage.ScanCounters{ObservedFiles: 1}); err != nil {
		t.Fatal(err)
	}
	files, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(files) != 1 {
		t.Fatalf("list files: %#v %v", files, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Curated",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: files[0].BlobID, Label: "Curated"}},
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 600_000, VideoCodec: "hevc", Width: 5760, Height: 2880}); err != nil {
		t.Fatal(err)
	}
	presentationID := graph.Editions[0].Presentations[0].Presentation.ID
	if evidence, err := database.GetProjectionEvidence(ctx, presentationID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("adoption stored evidence for another layout: %#v %v", evidence, err)
	}
}
