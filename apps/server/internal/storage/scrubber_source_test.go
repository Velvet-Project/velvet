package storage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// TestScrubberSource checks that browse reports the layout of the
// presentation the thumbnail timeline (VTT) was made from, apart from the
// preview's: the two can come from different renditions.
func TestScrubberSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storagetest.Config(t))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Scrubber sources"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Source", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	files := []storage.ObservedFile{}
	for index, name := range []string{"sbs.mp4", "flat.mp4", "ou.mp4"} {
		files = append(files, storage.ObservedFile{LibraryID: library.ID, SourceID: source.ID, RelativePath: name,
			SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: 42, ModifiedAt: now, ObservedAt: now})
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatal(err)
	}
	blobs := map[string]string{}
	for _, location := range locations {
		blobs[location.RelativePath] = location.BlobID
	}
	rendition := func(file string, width, height int64) []storage.CreateRenditionParams {
		return []storage.CreateRenditionParams{{BlobID: blobs[file], Label: file, Container: "mp4",
			VideoCodec: "hevc", Width: width, Height: height, DurationMS: 60_000}}
	}
	// One scene with a side-by-side VR version and a flat version: the
	// preview is made from the VR version, the timeline from the flat one.
	mixed, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Mixed",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{
			{Kind: "vr180", Projection: "equirectangular_180", HorizontalFOV: 180, VerticalFOV: 180,
				StereoLayout: "side_by_side", EyeOrder: "left_first", FlatViewMode: "viewport",
				Renditions: rendition("sbs.mp4", 8192, 4096)},
			{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
				FlatViewMode: "native", Renditions: rendition("flat.mp4", 1920, 1080)},
		}}}})
	if err != nil {
		t.Fatal(err)
	}
	// One over-under scene, eyes stored right first, with a timeline and no preview.
	overUnder, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Over-under",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{
			{Kind: "vr360", Projection: "equirectangular_360", HorizontalFOV: 360, VerticalFOV: 180,
				StereoLayout: "top_bottom", EyeOrder: "right_first", FlatViewMode: "viewport",
				Renditions: rendition("ou.mp4", 4096, 4096)},
		}}}})
	if err != nil {
		t.Fatal(err)
	}
	vr := mixed.Editions[0].Presentations[0].Renditions[0].Rendition
	flat := mixed.Editions[0].Presentations[1].Renditions[0].Rendition
	ou := overUnder.Editions[0].Presentations[0].Renditions[0].Rendition

	if _, _, _, err := database.RequestSeekAsset(ctx, library.ID, vr.BlobID, "preview-vr", storage.SeekAssetParameters{
		Kind: storage.SeekAssetPreview, RenditionID: vr.ID, Width: 320, Height: 180, DurationMS: 10_000}); err != nil {
		t.Fatal(err)
	}
	timeline := func(target storage.Rendition, key string) {
		sprite, _, _, err := database.RequestSeekAsset(ctx, library.ID, target.BlobID, key+"-sprite",
			storage.SeekAssetParameters{Kind: storage.SeekAssetSprite, RenditionID: target.ID, Width: 160, Height: 90,
				IntervalMS: 10_000, Columns: 3, Rows: 2})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.ClaimGeneratedAsset(ctx, sprite.ID, sprite.JobID); err != nil {
			t.Fatal(err)
		}
		if err := database.StartGeneratedAssetAttempt(ctx, sprite.ID, sprite.JobID, "software", "software:sprite"); err != nil {
			t.Fatal(err)
		}
		if _, err := database.CompleteGeneratedAsset(ctx, sprite.ID, sprite.JobID, sprite.ID+".jpg",
			strings.Repeat("b", 64), 10); err != nil {
			t.Fatal(err)
		}
		if _, _, _, err := database.RequestSeekAsset(ctx, library.ID, target.BlobID, key+"-vtt",
			storage.SeekAssetParameters{Kind: storage.SeekAssetVTT, RenditionID: target.ID, SpriteAssetID: sprite.ID}); err != nil {
			t.Fatal(err)
		}
	}
	timeline(flat, "flat")
	timeline(ou, "ou")

	page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	scenes := map[string]storage.Scene{}
	for _, item := range page.Items {
		scenes[item.ID] = item
	}
	if item := scenes[mixed.Scene.ID]; item.PreviewSource == nil || item.PreviewSource.StereoLayout != "side_by_side" ||
		item.ScrubberState != "pending" || item.ScrubberSource == nil ||
		*item.ScrubberSource != (storage.PreviewSourceLayout{Projection: "rectilinear", StereoLayout: "mono",
			EyeOrder: "not_applicable"}) {
		t.Fatalf("browse of a scene whose preview and timeline come from different versions = %+v, scrubber %+v",
			item, item.ScrubberSource)
	}
	if item := scenes[overUnder.Scene.ID]; item.PreviewSource != nil || item.ScrubberSource == nil ||
		*item.ScrubberSource != (storage.PreviewSourceLayout{Projection: "equirectangular_360",
			StereoLayout: "top_bottom", EyeOrder: "right_first"}) {
		t.Fatalf("browse of a stereo timeline without a preview = %+v, scrubber %+v", item, item.ScrubberSource)
	}

	// Summaries (Home rails, recommendations) are hydrated the same way.
	summaries, err := database.ListSceneSummaries(ctx, []string{overUnder.Scene.ID}, []string{library.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != 1 || summaries[0].ScrubberSource == nil ||
		summaries[0].ScrubberSource.StereoLayout != "top_bottom" {
		t.Fatalf("scene summary scrubber source = %+v", summaries)
	}
}
