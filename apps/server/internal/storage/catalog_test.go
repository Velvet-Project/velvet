package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPresentationRenderingDefaultsMKX200AndDoesNotErasePartialMetadata(t *testing.T) {
	t.Parallel()
	mkx := storage.NormalizePresentationRendering(storage.Presentation{
		Projection: "fisheye_200", StereoLayout: "mono", EyeOrder: "not_applicable", LensProfile: "MKX200",
	})
	if mkx.LeftLens.Model != "equidistant_v1" || mkx.RightLens.Model != "equidistant_v1" ||
		mkx.LeftLens.Version != "mkx200-v1" || mkx.RightLens.Version != "mkx200-v1" {
		t.Fatalf("MKX200 was not normalized to the supported calibration contract: %#v", mkx)
	}
	partial := storage.PresentationRenderingMetadata{Orientation: storage.PresentationOrientation{Yaw: 12}}
	normalized := storage.NormalizePresentationRendering(storage.Presentation{
		Projection: "equirectangular_180", StereoLayout: "mono", EyeOrder: "not_applicable", Rendering: partial,
	})
	if normalized.Orientation.Yaw != 12 || normalized.ProjectionBounds.Width != 0 {
		t.Fatalf("partial authoritative metadata was silently replaced: %#v", normalized)
	}
}

func TestCanonicalMediaGraphPersistsIdentityPresentationsAndReplicaAvailability(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}

	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Canonical Collection"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	primary, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Primary", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/primary", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create primary source: %v", err)
	}
	archive, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Archive", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/archive", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create archive source: %v", err)
	}

	now := time.Now().UTC()
	sha := func(value string) string {
		digest := sha256.Sum256([]byte(value))
		return hex.EncodeToString(digest[:])
	}
	observed := []storage.ObservedFile{
		{LibraryID: library.ID, SourceID: primary.ID, RelativePath: "scene-1080.mp4", SHA256: sha("1080"), Size: 1080, ModifiedAt: now, ObservedAt: now},
		{LibraryID: library.ID, SourceID: archive.ID, RelativePath: "replica-1080.mp4", SHA256: sha("1080"), Size: 1080, ModifiedAt: now, ObservedAt: now},
		{LibraryID: library.ID, SourceID: primary.ID, RelativePath: "scene-4k.mp4", SHA256: sha("4k"), Size: 4000, ModifiedAt: now, ObservedAt: now},
		{LibraryID: library.ID, SourceID: primary.ID, RelativePath: "scene-vr.mp4", SHA256: sha("vr"), Size: 8000, ModifiedAt: now, ObservedAt: now},
	}
	if err := database.CommitObservedFiles(ctx, observed); err != nil {
		t.Fatalf("commit observed files: %v", err)
	}
	privateLibrary, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Separate Collection"})
	if err != nil {
		t.Fatalf("create separate library: %v", err)
	}
	privateSource, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: privateLibrary.ID, Name: "Private", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/private/media", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create separate source: %v", err)
	}
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: privateLibrary.ID, SourceID: privateSource.ID, RelativePath: "same-bytes.mp4",
		SHA256: sha("1080"), Size: 1080, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("commit cross-library exact copy: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatalf("list locations: %v", err)
	}
	byPath := make(map[string]storage.FileLocation, len(locations))
	for _, location := range locations {
		byPath[location.RelativePath] = location
	}
	if byPath["scene-1080.mp4"].BlobID == "" || byPath["scene-1080.mp4"].BlobID != byPath["replica-1080.mp4"].BlobID {
		t.Fatalf("exact replicas did not converge: %#v", byPath)
	}

	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID,
		Title:     "A Recognizable Scene",
		Aliases: []storage.CreateExternalAliasParams{
			{Namespace: "stash:fixture", ExternalID: "scene-42"},
		},
		Editions: []storage.CreateEditionParams{
			{
				Name: "Original cut",
				Presentations: []storage.CreatePresentationParams{
					{
						Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
						Renditions: []storage.CreateRenditionParams{
							{BlobID: byPath["scene-1080.mp4"].BlobID, Label: "1080p", Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080},
							{BlobID: byPath["scene-4k.mp4"].BlobID, Label: "4K", Container: "mp4", VideoCodec: "hevc", Width: 3840, Height: 2160},
						},
					},
					{
						Kind: "vr180", Projection: "equirectangular_180", HorizontalFOV: 180, VerticalFOV: 180,
						StereoLayout: "side_by_side", EyeOrder: "left_first", LensProfile: "MKX200", FlatViewMode: "viewport",
						Rendering: storage.PresentationRenderingMetadata{
							Orientation:      storage.PresentationOrientation{Yaw: 12, Pitch: -3, Roll: 5},
							ProjectionBounds: storage.PresentationTextureRegion{U: .01, V: .02, Width: .98, Height: .96},
							LeftEyeRegion:    storage.PresentationTextureRegion{U: 0, V: 0, Width: .49, Height: 1},
							RightEyeRegion:   storage.PresentationTextureRegion{U: .51, V: 0, Width: .49, Height: 1},
							LeftLens: storage.PresentationLensCalibration{Model: "equidistant_v1", Version: "1", FocalScale: 180 / (100 * math.Pi), CenterX: .49,
								CenterY: .51, RadiusX: .48, RadiusY: .47, Coefficients: []float64{.01, -.002}},
							RightLens: storage.PresentationLensCalibration{Model: "equidistant_v1", Version: "1", FocalScale: 180 / (100 * math.Pi), CenterX: .51,
								CenterY: .5, RadiusX: .46, RadiusY: .48, Coefficients: []float64{-.01}},
							Cubemap: storage.PresentationCubemapMetadata{},
						},
						Renditions: []storage.CreateRenditionParams{
							{BlobID: byPath["scene-vr.mp4"].BlobID, Label: "VR", Container: "mp4", VideoCodec: "hevc", Width: 7680, Height: 3840},
						},
					},
				},
			},
		},
	})
	if err != nil {
		t.Fatalf("create canonical scene graph: %v", err)
	}
	if len(graph.Scene.ID) != 36 || graph.Scene.ID[14] != '7' {
		t.Fatalf("scene does not have a UUIDv7 identity: %q", graph.Scene.ID)
	}
	if len(graph.Editions) != 1 || len(graph.Editions[0].Presentations) != 2 ||
		len(graph.Editions[0].Presentations[0].Renditions) != 2 {
		t.Fatalf("unexpected canonical graph: %#v", graph)
	}
	vrRendering := graph.Editions[0].Presentations[1].Presentation.Rendering
	if graph.Editions[0].Presentations[1].Presentation.Projection != "fisheye_200" ||
		graph.Editions[0].Presentations[1].Presentation.HorizontalFOV != 200 ||
		graph.Editions[0].Presentations[1].Presentation.VerticalFOV != 200 {
		t.Fatalf("legacy MKX200 presentation was not normalized end to end: %#v", graph.Editions[0].Presentations[1].Presentation)
	}
	if vrRendering.Orientation.Yaw != 12 || vrRendering.LeftEyeRegion.Width != .49 ||
		vrRendering.LeftLens.CenterX != .49 || len(vrRendering.LeftLens.Coefficients) != 2 ||
		vrRendering.RightLens.CenterX != .51 || len(vrRendering.RightLens.Coefficients) != 1 {
		t.Fatalf("rendering metadata did not round-trip: %#v", vrRendering)
	}
	scenesBeforeConflict, err := database.ListScenes(ctx, library.ID)
	if err != nil {
		t.Fatalf("list scenes before alias conflict: %v", err)
	}
	_, err = database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Rolled back scene",
		Aliases: []storage.CreateExternalAliasParams{{Namespace: "stash:fixture", ExternalID: "scene-42"}},
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
			Renditions: []storage.CreateRenditionParams{{BlobID: byPath["scene-1080.mp4"].BlobID, Label: "1080p"}},
		}}}},
	})
	if err == nil {
		t.Fatal("expected duplicate alias to reject the graph transaction")
	}
	scenesAfterConflict, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenesAfterConflict) != len(scenesBeforeConflict) {
		t.Fatalf("alias conflict left a partial graph: before=%d after=%d err=%v",
			len(scenesBeforeConflict), len(scenesAfterConflict), err)
	}
	invalid := storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Invalid FOV",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", HorizontalFOV: -1, StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "viewport", Renditions: []storage.CreateRenditionParams{{BlobID: byPath["scene-1080.mp4"].BlobID, Label: "1080p"}},
		}}}},
	}
	if _, err := database.CreateCanonicalSceneGraph(ctx, invalid); !errors.Is(err, storage.ErrInvalidCanonicalGraph) {
		t.Fatalf("accepted graph outside public numeric contract: %v", err)
	}

	manualDescription, manualDate := "Persisted manual description", "2022-09-05"
	updated, err := database.UpdateScene(ctx, graph.Scene.ID, storage.UpdateSceneParams{Title: "Updated canonical title",
		SceneMetadataPatch: storage.SceneMetadataPatch{Description: &manualDescription, ReleaseDate: &manualDate}})
	if err != nil {
		t.Fatalf("update canonical scene: %v", err)
	}
	if updated.Scene.ID != graph.Scene.ID || len(updated.Aliases) != 1 {
		t.Fatalf("scene identity or alias changed during update: %#v", updated)
	}
	job, _, err := database.StartScanJob(ctx, library.ID)
	if err != nil {
		t.Fatalf("start availability scan: %v", err)
	}
	if err := database.MarkScanJobRunning(ctx, job.ID); err != nil {
		t.Fatalf("mark availability scan running: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, library.ID, []string{archive.ID}, storage.ScanCounters{}); err != nil {
		t.Fatalf("mark archive replica unavailable: %v", err)
	}

	if err := database.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	// Reopening preserves the canonical graph and its complete migration history.
	database, err = storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("reopen database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	restored, err := database.GetCanonicalSceneGraph(ctx, graph.Scene.ID)
	if err != nil {
		t.Fatalf("get restored canonical graph: %v", err)
	}
	if restored.Scene.Description != manualDescription || restored.Scene.ReleaseDate != manualDate || len(restored.Scene.MetadataOverrides) != 2 {
		t.Fatalf("restart or scan lost manual metadata: %#v", restored.Scene)
	}
	resolvedID, err := database.ResolveExternalAlias(ctx, "stash:fixture", "scene-42")
	if err != nil || resolvedID != graph.Scene.ID {
		t.Fatalf("resolve external alias: %q, %v", resolvedID, err)
	}
	replicaAvailability := restored.Editions[0].Presentations[0].Renditions[0].Availability
	if len(replicaAvailability.AvailableLocations) != 2 || countAvailableLocations(replicaAvailability.AvailableLocations) != 1 {
		t.Fatalf("unavailable replica hid the available copy: %#v", replicaAvailability)
	}
	for _, location := range replicaAvailability.AvailableLocations {
		if location.LibraryID != library.ID || location.SourceID == privateSource.ID {
			t.Fatalf("canonical graph leaked cross-library availability: %#v", replicaAvailability)
		}
	}
	encoded, err := json.Marshal(restored)
	if err != nil {
		t.Fatalf("encode public graph: %v", err)
	}
	if strings.Contains(string(encoded), "scene-1080.mp4") || strings.Contains(string(encoded), "/media/") {
		t.Fatalf("canonical graph leaked a storage path: %s", encoded)
	}

	if err := database.DeleteLibrarySource(ctx, primary.ID); err != nil {
		t.Fatalf("delete primary source: %v", err)
	}
	if err := database.DeleteLibrarySource(ctx, archive.ID); err != nil {
		t.Fatalf("delete archive source: %v", err)
	}
	// The catalog outlives its sources, so removing it is an explicit cascade.
	if _, err := database.DeleteLibrary(ctx, library.ID, storage.DeleteLibraryOptions{Cascade: true}); err != nil {
		t.Fatalf("delete canonical library: %v", err)
	}
	if _, err := database.ResolveExternalAlias(ctx, "stash:fixture", "scene-42"); !errors.Is(err, storage.ErrExternalAliasNotFound) {
		t.Fatalf("deleted library left an external alias behind: %v", err)
	}
	if err := database.DeleteLibrarySource(ctx, privateSource.ID); err != nil {
		t.Fatalf("delete separate source: %v", err)
	}
	if _, err := database.DeleteLibrary(ctx, privateLibrary.ID, storage.DeleteLibraryOptions{}); err != nil {
		t.Fatalf("delete separate library: %v", err)
	}
}

func TestListScenesPageFiltersByEachVideoPresentation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Video filter"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Primary", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	now := time.Now().UTC()
	sha := func(value string) string {
		digest := sha256.Sum256([]byte(value))
		return hex.EncodeToString(digest[:])
	}
	files := []string{"flat.mp4", "vr.mp4", "mixed-flat.mp4", "mixed-vr.mp4", "ultrawide.mp4", "portrait.mp4", "qhd.mp4"}
	observed := make([]storage.ObservedFile, 0, len(files))
	for _, name := range files {
		observed = append(observed, storage.ObservedFile{
			LibraryID: library.ID, SourceID: source.ID, RelativePath: name, SHA256: sha(name),
			Size: 100, ModifiedAt: now, ObservedAt: now,
		})
	}
	if err := database.CommitObservedFiles(ctx, observed); err != nil {
		t.Fatalf("commit files: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatalf("list locations: %v", err)
	}
	blobByPath := map[string]string{}
	for _, location := range locations {
		blobByPath[location.RelativePath] = location.BlobID
	}
	flatPresentation := func(blobID, label string) storage.CreatePresentationParams {
		return storage.CreatePresentationParams{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono",
			EyeOrder: "not_applicable", FlatViewMode: "native",
			Renditions: []storage.CreateRenditionParams{{BlobID: blobID, Label: label, Width: 1920, Height: 1080}}}
	}
	vrPresentation := func(blobID string) storage.CreatePresentationParams {
		return storage.CreatePresentationParams{Kind: "vr180", Projection: "equirectangular_180", HorizontalFOV: 180,
			VerticalFOV: 180, StereoLayout: "side_by_side", EyeOrder: "left_first", FlatViewMode: "viewport",
			Renditions: []storage.CreateRenditionParams{{BlobID: blobID, Label: "VR 180", Width: 7680, Height: 3840}}}
	}
	create := func(title string, presentations ...storage.CreatePresentationParams) string {
		t.Helper()
		graph, createErr := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: library.ID, Title: title,
			Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: presentations}},
		})
		if createErr != nil {
			t.Fatalf("create %s: %v", title, createErr)
		}
		return graph.Scene.ID
	}
	wideFlat := flatPresentation(blobByPath["flat.mp4"], "Wide 4K")
	wideFlat.Renditions[0].Width, wideFlat.Renditions[0].Height = 4320, 2160
	flatID := create("Flat only", wideFlat)
	vrID := create("VR only", vrPresentation(blobByPath["vr.mp4"]))
	mixedID := create("Mixed", flatPresentation(blobByPath["mixed-flat.mp4"], "4K"), vrPresentation(blobByPath["mixed-vr.mp4"]))
	// The stored video formats the filter reads follow the presentations once the content
	// category refresh drains (2: it is their one writer).
	if err := database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatal(err)
	}

	ids := func(video string) map[string]bool {
		t.Helper()
		page, listErr := database.ListScenesPage(ctx, storage.ListScenesPageParams{
			LibraryID: library.ID, Limit: 10, Video: video,
		})
		if listErr != nil {
			t.Fatalf("list %q: %v", video, listErr)
		}
		found := map[string]bool{}
		for _, scene := range page.Items {
			found[scene.ID] = true
		}
		if int(page.Total) != len(found) {
			t.Fatalf("list %q total %d did not match %d items", video, page.Total, len(found))
		}
		return found
	}
	all := ids("")
	if len(all) != 3 || !all[flatID] || !all[vrID] || !all[mixedID] {
		t.Fatalf("unfiltered page = %#v", all)
	}
	vr := ids("vr")
	if len(vr) != 2 || vr[flatID] || !vr[vrID] || !vr[mixedID] {
		t.Fatalf("vr page = %#v", vr)
	}
	flat := ids("flat")
	if len(flat) != 2 || !flat[flatID] || flat[vrID] || !flat[mixedID] {
		t.Fatalf("flat page = %#v", flat)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Hidden performer",
	})
	if err != nil || database.SetSceneCatalogEntities(ctx, flatID, storage.CatalogEntityPerformer, []string{performer.ID}) != nil {
		t.Fatalf("attach performer: %v", err)
	}
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Hidden studio",
	})
	if err != nil || database.SetSceneCatalogEntities(ctx, vrID, storage.CatalogEntityStudio, []string{studio.ID}) != nil {
		t.Fatalf("attach studio: %v", err)
	}
	tag, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Hidden tag",
	})
	if err != nil || database.SetSceneCatalogEntities(ctx, mixedID, storage.CatalogEntityTag, []string{tag.ID}) != nil {
		t.Fatalf("attach tag: %v", err)
	}
	for _, exclusion := range []struct {
		name   string
		params storage.ListScenesPageParams
		wantID string
	}{{"scene", storage.ListScenesPageParams{ExcludeSceneIDs: []string{flatID, vrID}}, mixedID},
		{"performer", storage.ListScenesPageParams{ExcludePerformerIDs: []string{performer.ID}, ExcludeStudioIDs: []string{studio.ID}}, mixedID},
		{"tag", storage.ListScenesPageParams{ExcludeTagIDs: []string{tag.ID}, ExcludeSceneIDs: []string{flatID}}, vrID}} {
		exclusion.params.LibraryID, exclusion.params.Limit = library.ID, 10
		page, listErr := database.ListScenesPage(ctx, exclusion.params)
		if listErr != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != exclusion.wantID {
			t.Fatalf("%s exclusion returned %#v, %v", exclusion.name, page, listErr)
		}
	}
	t.Run("summary ranks whole rendition dimensions", func(t *testing.T) {
		presentation := flatPresentation(blobByPath["ultrawide.mp4"], "Wide")
		presentation.Renditions[0].Width, presentation.Renditions[0].Height = 3840, 1080
		presentation.Renditions = append(presentation.Renditions,
			storage.CreateRenditionParams{BlobID: blobByPath["portrait.mp4"], Label: "Portrait", Width: 1920, Height: 2160},
			storage.CreateRenditionParams{BlobID: blobByPath["qhd.mp4"], Label: "QHD", Width: 2560, Height: 1440},
		)
		sizedID := create("Multiple sizes", presentation)
		page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{
			LibraryID: library.ID, Limit: 10, SceneIDs: []string{sizedID},
		})
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("list scene with multiple sizes: %+v, %v", page, err)
		}
		if size := [2]int64{page.Items[0].Width, page.Items[0].Height}; size != [2]int64{1920, 2160} {
			t.Errorf("browse dimensions = %v, want 1920 × 2160", size)
		}
	})
}
