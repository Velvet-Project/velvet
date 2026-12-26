package storage_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Decision sources of corrections and unchanged decisions, on
// PostgreSQL: they need VELVET_TEST_POSTGRES_DSN or
// VELVET_TEST_POSTGRES_ADMIN_DSN.

// twoRenditionPresentation scans a.mp4 and b.mp4 and moves b's managed
// rendition into a's presentation, so a has two scanner-managed renditions.
// It returns a, b, and the one the rules read (the lower rendition id: their
// evidence is equal).
func twoRenditionPresentation(t *testing.T, database *storage.Database, libraryID,
	sourceID string) (vrScanned, vrScanned, vrScanned) {
	t.Helper()
	ctx := context.Background()
	files := scanVRFixtures(t, database, libraryID, sourceID,
		vrFixture{path: "a.mp4", width: 5760, height: 2880}, vrFixture{path: "b.mp4", width: 5760, height: 2880})
	a, b := files["a.mp4"], files["b.mp4"]
	if err := database.ExecForTest(ctx, `UPDATE renditions SET presentation_id = ? WHERE id = ?`, a.presentationID,
		b.renditionID); err != nil {
		t.Fatal(err)
	}
	if err := database.ExecForTest(ctx, `UPDATE scanner_renditions SET presentation_id = ?, scene_id = ?
		WHERE rendition_id = ?`, a.presentationID, a.sceneID, b.renditionID); err != nil {
		t.Fatal(err)
	}
	selected := a
	if b.renditionID < a.renditionID {
		selected = b
	}
	return a, b, selected
}

func setAvailable(t *testing.T, database *storage.Database, blobID string, available bool) {
	t.Helper()
	if err := database.ExecForTest(context.Background(), `UPDATE file_locations SET available = ? WHERE blob_id = ?`,
		available, blobID); err != nil {
		t.Fatal(err)
	}
}

func correctToFisheye(t *testing.T, database *storage.Database, libraryID, presentationID string) {
	t.Helper()
	if _, err := database.SetPresentationProjection(context.Background(), libraryID, presentationID,
		storage.PresentationProjectionOverride{Kind: "vr", Projection: "fisheye_200", StereoLayout: "side_by_side",
			LensProfile: "MKX200"}, expectationFor(t, database, presentationID)); err != nil {
		t.Fatal(err)
	}
}

func evidenceSource(t *testing.T, database *storage.Database, presentationID string) string {
	t.Helper()
	var source string
	if err := database.QueryRowForTest(context.Background(), `SELECT evidence_source FROM projection_evidence
		WHERE presentation_id = ?`, []any{presentationID}, &source); err != nil {
		t.Fatal(err)
	}
	return source
}

// A correction holds while the rendition it was made for keeps its bytes,
// whichever rendition is available: the file going offline is not new bytes.
func TestVRCorrectionHoldsWhileItsFileIsOffline(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR offline correction"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	a, b, selected := twoRenditionPresentation(t, database, library.ID, source.ID)
	for cycle := range 2 {
		setAvailable(t, database, a.blobID, true)
		setAvailable(t, database, b.blobID, true)
		correctToFisheye(t, database, library.ID, a.presentationID)
		setAvailable(t, database, selected.blobID, false)
		if err := database.QueueVRReevaluationForTest(ctx, a.sceneID); err != nil {
			t.Fatal(err)
		}
		drainVRQueue(t, database)
		if state := readVRState(t, database, a); state.origin != "manual" {
			t.Fatalf("cycle %d: the other rendition winning dropped the correction: %#v", cycle, state)
		}
	}
}

// A correction saved while its file is offline is still bound to that file,
// so new bytes for it later drop the correction.
func TestVRCorrectionSavedOfflineIsBoundToItsFile(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR offline save"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	setAvailable(t, database, scanned.blobID, false)
	correctToFisheye(t, database, library.ID, scanned.presentationID)
	if got := evidenceSource(t, database, scanned.presentationID); got != scanned.renditionID+":"+scanned.blobID {
		t.Fatalf("correction saved offline is for %q", got)
	}
	setAvailable(t, database, scanned.blobID, true)
	replaceBytes(t, database, library.ID, source.ID, "scene.mp4")
	drainVRQueue(t, database)
	if state := readVRState(t, database, scanned); state.origin == "manual" {
		t.Fatalf("new bytes kept a correction saved offline: %#v", state)
	}
}

// An unknown source (evidence older than sources) is adopted on the drain's
// next pass without changing the layout, and new bytes after that drop the
// correction.
func TestVRUnknownSourceIsAdoptedByTheDrain(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR adopt source"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	correctToFisheye(t, database, library.ID, scanned.presentationID)
	if err := database.ExecForTest(ctx, `UPDATE projection_evidence SET evidence_source = '' WHERE presentation_id = ?`,
		scanned.presentationID); err != nil {
		t.Fatal(err)
	}
	if err := database.QueueVRReevaluationForTest(ctx, scanned.sceneID); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "adopted", scanned, "vr", "fisheye_200", "side_by_side", "manual")
	if got := evidenceSource(t, database, scanned.presentationID); got != scanned.renditionID+":"+scanned.blobID {
		t.Fatalf("adopted source %q", got)
	}
	replaceBytes(t, database, library.ID, source.ID, "scene.mp4")
	drainVRQueue(t, database)
	if state := readVRState(t, database, scanned); state.origin == "manual" {
		t.Fatalf("new bytes after adoption kept the correction: %#v", state)
	}
}

// The migration fills the source of a presentation with several managed
// renditions with the rendition the rules read, so new bytes for that
// rendition drop a correction made before the migration.
func TestVRBackfillBindsMultiRenditionCorrections(t *testing.T) {
	t.Parallel()
	dsn := isolatedPostgresDSN(t)
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR backfill"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	a, _, selected := twoRenditionPresentation(t, database, library.ID, source.ID)
	correctToFisheye(t, database, library.ID, a.presentationID)
	// Dropping a table that refers to scenes locks scenes, where Open still builds a search index in the
	// background: the two could deadlock.
	if err := database.AwaitSearchMatching(ctx); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`ALTER TABLE projection_evidence DROP COLUMN evidence_source`,
		`DROP TABLE vr_reevaluation_queue`,
		// An older database applied nothing after it either: later
		// migrations replay over the rebuilt schema.
		`DELETE FROM schema_migrations WHERE version >= 20261113070000`,
	} {
		if err := database.ExecForTest(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	_ = database.Close()
	database, err = storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if got := evidenceSource(t, database, a.presentationID); got != selected.renditionID+":"+selected.blobID {
		t.Fatalf("backfilled source %q, want the rendition the rules read", got)
	}
	path, other := "a.mp4", "b.mp4"
	if selected.renditionID != a.renditionID {
		path, other = "b.mp4", "a.mp4"
	}
	transferToNewBytes(t, database, library.ID, source.ID, path, strings.Repeat("9", 64), 3840, 2160,
		unchangedFiles(library.ID, source.ID, map[string]int{"a.mp4": 0, "b.mp4": 1}, other)...)
	drainVRQueue(t, database)
	if state := readVRState(t, database, a); state.origin == "manual" {
		t.Fatalf("new bytes of the backfilled rendition kept the correction: %#v", state)
	}
}

// An unchanged decision over new bytes records them: probed VR replaced by
// bytes probed the same way binds to them, so a later probe of those bytes
// without spherical metadata never replaces the stronger evidence.
func TestVRUnchangedDecisionRecordsItsNewSource(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR same layout"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	if err := reinspect(t, database, scanned.blobID, 5760, 2880, "equirectangular_180"); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	replaceBytes(t, database, library.ID, source.ID, "scene.mp4")
	var current string
	if err := database.QueryRowForTest(ctx, `SELECT blob_id FROM scanner_renditions WHERE rendition_id = ?`,
		[]any{scanned.renditionID}, &current); err != nil {
		t.Fatal(err)
	}
	if err := reinspect(t, database, current, 5760, 2880, "equirectangular_180"); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	if got := evidenceSource(t, database, scanned.presentationID); got != scanned.renditionID+":"+current {
		t.Fatalf("unchanged decision over new bytes kept source %q", got)
	}
	if err := reinspect(t, database, current, 5760, 2880, ""); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "weaker probe of the same bytes", scanned, "vr", "equirectangular_180", "side_by_side",
		"ffprobe")
}

// Removing the file of the rendition a correction is bound to, while the
// presentation keeps another rendition, queues the scene, so the drain drops
// the correction.
func TestVRRemovingTheCorrectedRenditionDropsTheCorrection(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR removed rendition"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	a, _, selected := twoRenditionPresentation(t, database, library.ID, source.ID)
	correctToFisheye(t, database, library.ID, a.presentationID)
	if got := evidenceSource(t, database, a.presentationID); got != selected.renditionID+":"+selected.blobID {
		t.Fatalf("correction bound to %q", got)
	}
	if err := database.RemoveFileCatalogMetadata(ctx, library.ID, selected.locationID); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	if state := readVRState(t, database, a); state.origin == "manual" || state.projection == "fisheye_200" {
		t.Fatalf("the correction outlived its rendition: %#v", state)
	}
}
