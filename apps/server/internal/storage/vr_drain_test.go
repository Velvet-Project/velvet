package storage_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Drain passes and decision sources, on PostgreSQL: they need
// VELVET_TEST_POSTGRES_DSN or VELVET_TEST_POSTGRES_ADMIN_DSN.

// A second drain pass that runs while the first is deciding never removes a
// request committed after the first read the scene: the tag removal it
// queued is decided on a later pass, so the scene ends flat.
func TestVRConcurrentDrainNeverDropsARequest(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR two drains"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	tag := createVRTag(t, database, library.ID, "Virtual Reality")
	queueSceneTags(t, database, scanned.sceneID, tag.ID)
	fired := false
	var secondTook int
	var secondErr error
	restore := storage.SetVRChangeBeforeLockForTest(func(string) {
		if fired {
			return
		}
		fired = true
		// The tag goes away after the first pass read it.
		queueSceneTags(t, database, scanned.sceneID)
		secondTook, secondErr = database.ReevaluateQueuedVRScenes(ctx, 1)
	})
	if _, err := database.ReevaluateQueuedVRScenes(ctx, 1); err != nil {
		t.Fatal(err)
	}
	restore()
	if !fired || secondErr != nil || secondTook != 0 {
		t.Fatalf("second pass took %d: %v (fired %t)", secondTook, secondErr, fired)
	}
	if queued, err := database.CountQueuedVRReevaluations(ctx); err != nil || queued != 1 {
		t.Fatalf("the tag removal's request was lost: %d %v", queued, err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "tag removed", scanned, "flat", "rectilinear", "mono", "technical_default")
}

// replaceBytes moves a scanned file to new flat bytes.
func replaceBytes(t *testing.T, database *storage.Database, libraryID, sourceID, path string) {
	t.Helper()
	transferToNewBytes(t, database, libraryID, sourceID, path, strings.Repeat("9", 64), 3840, 2160)
}

// A decision records the bytes it was made from: when the file moves to new
// bytes between the drain's read and its write, the old decision keeps the
// old bytes, so the request the move queued decides the new bytes and the
// probed VR of the old bytes does not stay on a flat file.
func TestVRDecisionKeepsTheBytesItWasMadeFrom(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR decision bytes"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
	if err := reinspect(t, database, scanned.blobID, 5760, 2880, "equirectangular_180"); err != nil {
		t.Fatal(err)
	}
	fired := false
	restore := storage.SetVRChangeBeforeLockForTest(func(string) {
		if fired {
			return
		}
		fired = true
		replaceBytes(t, database, library.ID, source.ID, "scene.mp4")
	})
	if _, err := database.ReevaluateQueuedVRScenes(ctx, 1); err != nil {
		t.Fatal(err)
	}
	restore()
	if !fired {
		t.Fatal("the drain decided nothing")
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "after the new bytes", scanned, "flat", "rectilinear", "mono", "technical_default")
}

// A correction holds while the rendition the rules read keeps its bytes,
// whatever other renditions of the presentation come and go, and is dropped
// when that rendition's bytes change even with another rendition left as
// it was.
func TestVRDecisionSourceIgnoresRenditionsTheRulesDoNotRead(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"add a lower sibling", "remove a lower sibling", "replace the primary"} {
		t.Run(mode, func(t *testing.T) {
			database := openVRDatabase(t)
			ctx := context.Background()
			library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR siblings"})
			if err != nil {
				t.Fatal(err)
			}
			source := createVRSource(t, database, library.ID, "scenes", false)
			scanned := scanVRFixtures(t, database, library.ID, source.ID,
				vrFixture{path: "scene.mp4", width: 5760, height: 2880})["scene.mp4"]
			const lowBlob = "00000000-0000-4000-8000-000000000000"
			const siblingID = "00000000-0000-4000-8000-000000000001"
			if err := database.ExecForTest(ctx, `INSERT INTO media_blobs SELECT (jsonb_populate_record(NULL::media_blobs,
				to_jsonb(b) || jsonb_build_object('id', ?::text, 'sha256', repeat('1', 64)))).* FROM media_blobs b
				WHERE id = ?`, lowBlob, scanned.blobID); err != nil {
				t.Fatal(err)
			}
			addSibling := func() {
				if err := database.ExecForTest(ctx, `INSERT INTO renditions SELECT (jsonb_populate_record(NULL::renditions,
					to_jsonb(r) || jsonb_build_object('id', ?::text, 'blob_id', ?::text, 'position', 1))).* FROM renditions r
					WHERE id = ?`, siblingID, lowBlob, scanned.renditionID); err != nil {
					t.Fatal(err)
				}
			}
			if mode != "add a lower sibling" {
				addSibling()
			}
			if _, err := database.SetPresentationProjection(ctx, library.ID, scanned.presentationID,
				storage.PresentationProjectionOverride{Kind: "vr", Projection: "fisheye_200", StereoLayout: "side_by_side",
					LensProfile: "MKX200"}, expectationFor(t, database, scanned.presentationID)); err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "add a lower sibling":
				addSibling()
			case "remove a lower sibling":
				if err := database.ExecForTest(ctx, `DELETE FROM renditions WHERE id = ?`, siblingID); err != nil {
					t.Fatal(err)
				}
			case "replace the primary":
				replaceBytes(t, database, library.ID, source.ID, "scene.mp4")
			}
			if err := database.QueueVRReevaluationForTest(ctx, scanned.sceneID); err != nil {
				t.Fatal(err)
			}
			drainVRQueue(t, database)
			state := readVRState(t, database, scanned)
			if mode == "replace the primary" {
				if state.origin == "manual" {
					t.Fatalf("new bytes of the rendition the rules read kept the old correction: %#v", state)
				}
			} else if state.origin != "manual" {
				t.Fatalf("a rendition the rules do not read dropped the correction: %#v", state)
			}
		})
	}
}
