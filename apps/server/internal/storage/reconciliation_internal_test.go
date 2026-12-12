package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestProjectionInferenceDoesNotTurnExplicitFlatOrUnknownValuesIntoVR(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		projection string
		path       string
		want       string
		origin     string
	}{
		{name: "explicit flat beats filename", projection: "rectilinear", path: "Movie_VR180_SBS.mp4", want: "rectilinear", origin: "ffprobe"},
		{name: "cubemap beats filename", projection: "cubemap", path: "Movie_VR180_SBS.mp4", want: "cubemap_360", origin: "ffprobe"},
		{name: "unknown stays safe", projection: "vendor_custom", path: "Movie.mp4", want: "rectilinear", origin: "ffprobe_unknown"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			inference := inferPresentation(InspectionResult{Projection: test.projection}, test.path)
			if inference.Projection != test.want || inference.EvidenceOrigin != test.origin {
				t.Fatalf("unsafe inference: %#v", inference)
			}
		})
	}
}

func TestVRCanvasDimensionsStayDistinctFromBroadcast16x9(t *testing.T) {
	t.Parallel()
	broadcast := [][2]int64{{1280, 720}, {1920, 1080}, {2560, 1440}, {3840, 2160}, {5120, 2880}, {7680, 4320}}
	for _, size := range broadcast {
		if _, ok := vrCanvasProjection(size[0], size[1], "mono"); ok {
			t.Fatalf("16:9 %dx%d was classified as VR", size[0], size[1])
		}
	}
	vr := [][2]int64{{3840, 1920}, {5400, 2700}, {5760, 2880}, {7260, 3630}, {7680, 3840}}
	for _, size := range vr {
		projection, ok := vrCanvasProjection(size[0], size[1], "mono")
		if !ok || projection != "equirectangular_360" {
			t.Fatalf("2:1 %dx%d was not classified as 360 VR: %s %v", size[0], size[1], projection, ok)
		}
	}
	projection, ok := vrCanvasProjection(5400, 2700, "side_by_side")
	if !ok || projection != "equirectangular_180" {
		t.Fatalf("side-by-side 5400x2700 was not classified as VR180: %s %v", projection, ok)
	}
	if vrCanvasLabel(5400, 2700) != "5K" || vrCanvasLabel(7260, 3630) != "7K" {
		t.Fatalf("VR canvas labels drifted: %s %s", vrCanvasLabel(5400, 2700), vrCanvasLabel(7260, 3630))
	}
	if derivedBitrate(0, 8_820_000_000, 60_000) <= 0 {
		t.Fatal("bitrate was not derived from size and duration")
	}
	wide := InspectionResult{Width: 4320, Height: 2160}
	inference := inferPresentation(wide, "Marsh Runner - Episode 1 - WEBDL-2160p.mp4")
	if inference.Kind != "flat" || inference.Projection != "rectilinear" || renditionLabel(wide, inference) != "4K" {
		t.Fatalf("ordinary 2:1 video became VR: %#v", inference)
	}
}

func TestProjectionInferenceChoosesStrongestReplicaFilename(t *testing.T) {
	t.Parallel()
	selected := strongestCatalogLocation(InspectionResult{}, []catalogLocation{
		{LibraryID: "library", RelativePath: "plain-copy.mp4"},
		{LibraryID: "library", RelativePath: "Movie_VR180_SBS.mp4"},
	})
	if selected.EvidencePath != "Movie_VR180_SBS.mp4" {
		t.Fatalf("stronger filename evidence was ignored: %#v", selected)
	}
}

func TestProjectionInferenceRecognizesVR180StereoFilename(t *testing.T) {
	t.Parallel()
	inspection := InspectionResult{Width: 7200, Height: 3600}
	inference := inferPresentation(inspection,
		"MixVR/2025/mixvr-bouncy-bridesmaids-180_180x180_3dh_LR.mp4")
	if inference.Kind != "vr" || inference.Projection != "equirectangular_180" ||
		inference.StereoLayout != "side_by_side" {
		t.Fatalf("VR180 stereo filename was classified incorrectly: %#v", inference)
	}
	if label := renditionLabel(inspection, inference); label != "VR 180" {
		t.Fatalf("VR180 media should not be labeled flat 4K: %q", label)
	}
	packed := inferPresentation(InspectionResult{Width: 5400, Height: 2700}, "VirtualTulip/clip.vr180.3630p.mp4")
	if packed.Projection != "equirectangular_180" || packed.StereoLayout != "side_by_side" {
		t.Fatalf("2:1 VR180 filename was not treated as side-by-side: %#v", packed)
	}
}

func TestOrdinaryScanRepairsOnlyCanvasesWithVREvidence(t *testing.T) {
	t.Parallel()
	database := openCanvasRepairDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Canvas"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Primary", Kind: LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}

	mono := stageFlatCanvas(t, database, library.ID, source.ID, "Virtual Real Film/work-load-5K.mp4", strings.Repeat("a", 64))
	stereo := stageFlatCanvas(t, database, library.ID, source.ID, "MixVR/scene-180_180x180_3dh_LR.mp4", strings.Repeat("b", 64))
	probed := stageFlatCanvas(t, database, library.ID, source.ID, "Broadcast/flat-2to1.mp4", strings.Repeat("c", 64))
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE media_inspections SET projection = 'rectilinear' WHERE blob_id = ?`), probed.blobID); err != nil {
		t.Fatalf("mark probed flat canvas: %v", err)
	}

	for _, staged := range []stagedCanvas{mono, stereo, probed} {
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE media_inspections SET width = 5400, height = 2700 WHERE blob_id = ?`), staged.blobID); err != nil {
			t.Fatalf("store canvas dimensions: %v", err)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE renditions SET width = 5400, height = 2700 WHERE blob_id = ?`), staged.blobID); err != nil {
			t.Fatalf("store rendition canvas: %v", err)
		}
		observeCanvasFile(t, database, library.ID, source.ID, staged.path, staged.digest)
	}

	assertStoredCanvas(t, database, mono.presentationID, "flat", "rectilinear", "mono", "Media", "technical_default", 0.3)
	assertStoredCanvas(t, database, stereo.presentationID, "vr", "equirectangular_180", "side_by_side", "VR 180", "filename", 0.55)
	assertStoredCanvas(t, database, probed.presentationID, "flat", "rectilinear", "mono", "Media", "technical_default", 0.3)
}

func TestDimensionOnlyRepairCorrectsStoredWideVideoAndPreservesFilenameEvidence(t *testing.T) {
	t.Parallel()
	database := openCanvasRepairDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Wide video"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Primary", Kind: LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	plain := stageFlatCanvas(t, database, library.ID, source.ID, "Episodes/Marsh Runner - Episode 1 - WEBDL-2160p.mp4", strings.Repeat("d", 64))
	explicit := stageFlatCanvas(t, database, library.ID, source.ID, "VR/scene-vr360.mp4", strings.Repeat("e", 64))
	for _, staged := range []stagedCanvas{plain, explicit} {
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE media_inspections SET width = 4320, height = 2160 WHERE blob_id = ?`), staged.blobID); err != nil {
			t.Fatal(err)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE renditions SET width = 4320, height = 2160, label = 'VR 4K' WHERE presentation_id = ?`), staged.presentationID); err != nil {
			t.Fatal(err)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE presentations SET kind = 'vr', projection = 'equirectangular_360', horizontal_fov = 360, vertical_fov = 180, flat_view_mode = 'viewport' WHERE id = ?`), staged.presentationID); err != nil {
			t.Fatal(err)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE projection_evidence SET value = '4320x2160', origin = 'dimensions', confidence = 0.72, review_status = 'pending' WHERE presentation_id = ?`), staged.presentationID); err != nil {
			t.Fatal(err)
		}
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.repairDimensionOnlyPresentations(ctx, transaction); err != nil {
		_ = transaction.Rollback()
		t.Fatal(err)
	}
	if err := transaction.Commit(); err != nil {
		t.Fatal(err)
	}
	assertStoredCanvas(t, database, plain.presentationID, "flat", "rectilinear", "mono", "4K", "technical_default", 0.3)
	assertStoredCanvas(t, database, explicit.presentationID, "vr", "equirectangular_360", "mono", "VR 4K", "filename", 0.55)
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, scene := range scenes {
		graph, err := database.GetCanonicalSceneGraph(ctx, scene.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, edition := range graph.Editions {
			for _, presentation := range edition.Presentations {
				if presentation.Presentation.ID == plain.presentationID {
					found = true
					summaries, err := database.ListSceneSummaries(ctx, []string{scene.ID}, []string{library.ID})
					if err != nil || len(summaries) != 1 || summaries[0].IsVR {
						t.Fatalf("catalog summary restored dimension-only VR: %#v %v", summaries, err)
					}
					if presentation.Presentation.Kind != "flat" || presentation.Presentation.Projection != "rectilinear" || presentation.Renditions[0].Rendition.Label != "4K" {
						t.Fatalf("catalog read restored dimension-only VR: %#v", presentation)
					}
				}
			}
		}
	}
	if !found {
		t.Fatal("repaired presentation is missing from the catalog read")
	}
}

type stagedCanvas struct {
	blobID, presentationID, path, digest string
}

func stageFlatCanvas(t *testing.T, database *Database, libraryID, sourceID, path, digest string) stagedCanvas {
	t.Helper()
	observeCanvasFile(t, database, libraryID, sourceID, path, digest)
	work, err := database.ClaimPendingInspection(context.Background())
	if err != nil {
		t.Fatalf("claim inspection: %v", err)
	}
	if err := database.CompleteInspection(context.Background(), InspectionResult{
		BlobID: work.BlobID, Container: "mp4", DurationMS: 60_000, VideoCodec: "h264",
		Width: 0, Height: 0, Audio: []AudioStream{{Codec: "aac"}},
	}); err != nil {
		t.Fatalf("complete inspection: %v", err)
	}
	var presentationID string
	if err := database.sql.QueryRowContext(context.Background(), database.bind(`SELECT presentation_id FROM renditions WHERE blob_id = ?`), work.BlobID).Scan(&presentationID); err != nil {
		t.Fatalf("read staged presentation: %v", err)
	}
	return stagedCanvas{blobID: work.BlobID, presentationID: presentationID, path: path, digest: digest}
}

func assertStoredCanvas(t *testing.T, database *Database, presentationID, kind, projection, stereo, label, origin string, confidence float64) {
	t.Helper()
	var gotKind, gotProjection, gotStereo, gotLabel, gotOrigin string
	var gotConfidence float64
	err := database.sql.QueryRowContext(context.Background(), database.bind(`SELECT presentation.kind, presentation.projection,
		presentation.stereo_layout, rendition.label, evidence.origin, evidence.confidence
		FROM presentations presentation
		JOIN renditions rendition ON rendition.presentation_id = presentation.id
		JOIN projection_evidence evidence ON evidence.presentation_id = presentation.id
		WHERE presentation.id = ?`), presentationID).Scan(&gotKind, &gotProjection, &gotStereo, &gotLabel, &gotOrigin, &gotConfidence)
	if err != nil {
		t.Fatalf("read stored canvas: %v", err)
	}
	if gotKind != kind || gotProjection != projection || gotStereo != stereo || gotLabel != label ||
		gotOrigin != origin || gotConfidence != confidence {
		t.Fatalf("stored canvas = %s %s %s %s %s %.2f, want %s %s %s %s %s %.2f",
			gotKind, gotProjection, gotStereo, gotLabel, gotOrigin, gotConfidence,
			kind, projection, stereo, label, origin, confidence)
	}
}

func openCanvasRepairDatabase(t *testing.T) *Database {
	t.Helper()
	database, err := Open(context.Background(), Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func observeCanvasFile(t *testing.T, database *Database, libraryID, sourceID, relativePath, digest string) {
	t.Helper()
	ctx := context.Background()
	job, created, err := database.StartScanJob(ctx, libraryID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v %v", job, err)
	}
	if err := database.MarkScanJobRunning(ctx, job.ID); err != nil {
		t.Fatalf("mark scan running: %v", err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{
		ScanID: job.ID, LibraryID: libraryID, SourceID: sourceID, RelativePath: relativePath,
		SHA256: digest, Size: 42, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("observe file: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, libraryID, []string{sourceID}, ScanCounters{ObservedFiles: 1}); err != nil {
		t.Fatalf("complete scan: %v", err)
	}
}
