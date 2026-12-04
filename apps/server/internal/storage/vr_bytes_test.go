package storage_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Byte-specific corrections, the projection read's revision, and a bounded
// drain, on PostgreSQL: they need VELVET_TEST_POSTGRES_DSN or
// VELVET_TEST_POSTGRES_ADMIN_DSN.

// transferToNewBytes observes new bytes at a scanned file's path and
// completes their inspection, which moves the managed rendition to them and
// queues the scene. The scan also observes unchanged, so they stay
// available. It returns the new blob.
func transferToNewBytes(t *testing.T, database *storage.Database, libraryID, sourceID, path, digest string,
	width, height int64, unchanged ...storage.ObservedFile) string {
	t.Helper()
	ctx := context.Background()
	job, _, err := database.StartSourceScanJob(ctx, libraryID, sourceID)
	if err != nil || database.MarkScanJobRunning(ctx, job.ID) != nil {
		t.Fatalf("start scan: %v", err)
	}
	now := time.Now().UTC()
	observed := []storage.ObservedFile{{ScanID: job.ID, LibraryID: libraryID, SourceID: sourceID,
		RelativePath: path, SHA256: digest, Size: 77, ModifiedAt: now, ObservedAt: now}}
	for _, file := range unchanged {
		file.ScanID = job.ID
		observed = append(observed, file)
	}
	if err := database.CommitObservedFiles(ctx, observed); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, libraryID, []string{sourceID},
		storage.ScanCounters{ObservedFiles: int64(len(observed))}); err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 600_000, VideoCodec: "hevc", Width: width, Height: height}); err != nil {
		t.Fatal(err)
	}
	return work.BlobID
}

// correctToFlat sets a presentation's projection to flat by hand, from the
// revision an administrator reads now.
func correctToFlat(t *testing.T, database *storage.Database, libraryID, presentationID string) {
	t.Helper()
	read, err := database.GetPresentationProjection(context.Background(), libraryID, presentationID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.SetPresentationProjection(context.Background(), libraryID, presentationID,
		storage.PresentationProjectionOverride{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"},
		storage.ProjectionEvidenceExpectation{Revision: read.Revision}); err != nil {
		t.Fatalf("correct to flat: %v", err)
	}
}

// A projection read returns the revision of exactly the body it returns: an
// administrator's change that commits right after the read makes that
// revision stale, so a write naming it is refused instead of overwriting the
// change with the layout the reader saw.
func TestVRProjectionReadRevisionDescribesItsBody(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR read snapshot"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 7680, height: 3840})["scene.mp4"]
	fired := false
	restore := storage.SetVRProjectionAfterReadForTest(func() {
		if fired {
			return
		}
		fired = true
		// Another administrator commits a correction after the read.
		correctToFlat(t, database, library.ID, scanned.presentationID)
	})
	read, err := database.GetPresentationProjection(ctx, library.ID, scanned.presentationID)
	restore()
	if err != nil || !fired || read.Kind != "vr" {
		t.Fatalf("read = %#v %v (fired %t)", read, err, fired)
	}
	if _, err := database.SetPresentationProjection(ctx, library.ID, scanned.presentationID,
		storage.PresentationProjectionOverride{Kind: "vr", Projection: "equirectangular_180", StereoLayout: "mono"},
		storage.ProjectionEvidenceExpectation{Revision: read.Revision}); !errors.Is(err, storage.ErrProjectionEvidenceChanged) {
		t.Fatalf("a write from the stale read = %v", err)
	}
	assertVRState(t, database, "the other correction", scanned, "flat", "rectilinear", "mono", "manual")
}

// A correction made for new bytes survives a drain that runs late for the
// transfer to them: the correction was made for the bytes the presentation
// has.
func TestVRCorrectionOfNewBytesSurvivesALateDrain(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR late drain"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene_vr180.mp4", width: 5760, height: 2880})["scene_vr180.mp4"]
	transferToNewBytes(t, database, library.ID, source.ID, "scene_vr180.mp4", strings.Repeat("9", 64), 5760, 2880)
	if queued, err := database.CountQueuedVRReevaluations(ctx); err != nil || queued != 1 {
		t.Fatalf("the transfer queued %d scenes: %v", queued, err)
	}
	correctToFlat(t, database, library.ID, scanned.presentationID)
	drainVRQueue(t, database)
	assertVRState(t, database, "corrected new bytes", scanned, "flat", "rectilinear", "mono", "manual")
}

// New bytes for one presentation of a scene never drop a correction of
// another presentation of that scene.
func TestVRNewBytesKeepAnotherPresentationsCorrection(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR combined scene"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	files := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "a.mp4", width: 5760, height: 2880}, vrFixture{path: "b_vr180.mp4", width: 5760, height: 2880})
	a, b := files["a.mp4"], files["b_vr180.mp4"]
	// Combine the scenes, as a scene identity merge moves editions.
	if err := database.ExecForTest(ctx, `UPDATE editions SET scene_id = ?, position = 1 WHERE scene_id = ?`,
		a.sceneID, b.sceneID); err != nil {
		t.Fatal(err)
	}
	if err := database.ExecForTest(ctx, `UPDATE scanner_renditions SET scene_id = ? WHERE scene_id = ?`,
		a.sceneID, b.sceneID); err != nil {
		t.Fatal(err)
	}
	b.sceneID = a.sceneID
	correctToFlat(t, database, library.ID, b.presentationID)
	transferToNewBytes(t, database, library.ID, source.ID, "a.mp4", strings.Repeat("8", 64), 5760, 2880,
		unchangedFiles(library.ID, source.ID, map[string]int{"b_vr180.mp4": 1}, "b_vr180.mp4")...)
	if available, err := database.ListFileLocations(ctx, library.ID); err != nil {
		t.Fatal(err)
	} else {
		for _, file := range available {
			if file.RelativePath == "b_vr180.mp4" && !file.Available {
				t.Fatal("b_vr180.mp4 went missing")
			}
		}
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "the other presentation's correction", b, "flat", "rectilinear", "mono", "manual")
	assertVRState(t, database, "the presentation with new bytes", a, "flat", "rectilinear", "mono", "technical_default")
}

// A correction for old bytes that a drain could not decide (no file was
// available) is still dropped on a later decision once the new file is
// back: the presentation's bytes, not the request, say they changed.
func TestVRStaleCorrectionIsDroppedAfterAnOfflineDrain(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR offline drain"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene_vr180.mp4", width: 5760, height: 2880})["scene_vr180.mp4"]
	correctToFlat(t, database, library.ID, scanned.presentationID)
	newBlob := transferToNewBytes(t, database, library.ID, source.ID, "scene_vr180.mp4", strings.Repeat("9", 64),
		5760, 2880)
	if err := database.ExecForTest(ctx, `UPDATE file_locations SET available = ? WHERE blob_id = ?`, false,
		newBlob); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "offline", scanned, "flat", "rectilinear", "mono", "manual")
	if err := database.ExecForTest(ctx, `UPDATE file_locations SET available = ? WHERE blob_id = ?`, true,
		newBlob); err != nil {
		t.Fatal(err)
	}
	// A later refresh of the file queues the scene, with nothing about bytes.
	if err := database.QueueVRReevaluationForTest(ctx, scanned.sceneID); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "back online", scanned, "vr", "equirectangular_180", "side_by_side", "filename")
}

// A scene queued two hundred thousand times is drained in bounded steps
// whose progress survives the drain budget: the queue empties, and no call
// runs past its budget by more than one statement.
func TestVRDrainEmptiesHundredsOfThousandsOfDuplicates(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR duplicates"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 7680, height: 3840})["scene.mp4"]
	resetToLegacyFlat(t, database, scanned)
	if err := database.ExecForTest(ctx, `INSERT INTO vr_reevaluation_queue (scene_id, library_id, queued_at)
		SELECT ?, ?, ? FROM generate_series(1, 200000) g`,
		scanned.sceneID, library.ID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	for call := 0; ; call++ {
		if call == 20 {
			t.Fatal("the queue did not empty in 20 one-scene drains")
		}
		budget, cancel := context.WithTimeout(ctx, 5*time.Second)
		started := time.Now()
		_, err := database.ReevaluateQueuedVRScenes(budget, 1)
		cancel()
		if elapsed := time.Since(started); elapsed > 6*time.Second {
			t.Fatalf("drain %d ran %s", call, elapsed)
		}
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("drain %d: %v", call, err)
		}
		if queued, err := database.CountQueuedVRReevaluations(ctx); err != nil {
			t.Fatal(err)
		} else if queued == 0 {
			break
		}
	}
	assertVRState(t, database, "decided", scanned, "vr", "equirectangular_180", "side_by_side", "library")
}
