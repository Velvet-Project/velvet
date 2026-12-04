package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/stereopreview"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestStereoPreviews(t *testing.T) {
	t.Parallel()
	runStereoPreviewContract(t, storagetest.Open(t))
}

// runStereoPreviewContract checks the stereo preview of VR scenes:
// only stereo VR renditions are repair targets for
// it, its identity records the crop plan and packed frame, mono VR and flat
// renditions refuse it, the walk's backlog count sees it, and browse reports
// it with its layout next to the preview and the preview's source layout.
func runStereoPreviewContract(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Stereo previews"})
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
	for index, name := range []string{"sbs.mp4", "ou.mp4", "mono.mp4", "flat.mp4", "film.mp4", "rf52.mp4",
		"mystery.mp4"} {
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
	type scene struct{ sceneID, renditionID, blobID string }
	create := func(file string, presentation storage.CreatePresentationParams) scene {
		t.Helper()
		presentation.Renditions = []storage.CreateRenditionParams{{BlobID: blobs[file], Label: file, Container: "mp4",
			VideoCodec: "hevc", Width: presentation.Renditions[0].Width, Height: presentation.Renditions[0].Height,
			DurationMS: 600_000}}
		graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: library.ID, Title: file,
			Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{presentation}}}})
		if err != nil {
			t.Fatalf("create %s: %v", file, err)
		}
		rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
		return scene{sceneID: graph.Scene.ID, renditionID: rendition.ID, blobID: rendition.BlobID}
	}
	size := func(width, height int64) []storage.CreateRenditionParams {
		return []storage.CreateRenditionParams{{Width: width, Height: height}}
	}
	sbs := create("sbs.mp4", storage.CreatePresentationParams{Kind: "vr180", Projection: "equirectangular_180",
		HorizontalFOV: 180, VerticalFOV: 180, StereoLayout: "side_by_side", EyeOrder: "left_first",
		FlatViewMode: "viewport", Renditions: size(8192, 4096)})
	ou := create("ou.mp4", storage.CreatePresentationParams{Kind: "vr360", Projection: "equirectangular_360",
		HorizontalFOV: 360, VerticalFOV: 180, StereoLayout: "top_bottom", EyeOrder: "right_first",
		FlatViewMode: "viewport", Renditions: size(4096, 4096)})
	mono := create("mono.mp4", storage.CreatePresentationParams{Kind: "vr360", Projection: "equirectangular_360",
		HorizontalFOV: 360, VerticalFOV: 180, StereoLayout: "mono", EyeOrder: "not_applicable",
		FlatViewMode: "viewport", Renditions: size(4096, 2048)})
	flat := create("flat.mp4", storage.CreatePresentationParams{Kind: "flat", Projection: "rectilinear",
		StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native", Renditions: size(1920, 1080)})
	// A stereo 3D film keeps whole eyes.
	film := create("film.mp4", storage.CreatePresentationParams{Kind: "flat", Projection: "rectilinear",
		StereoLayout: "side_by_side", EyeOrder: "left_first", FlatViewMode: "native", Renditions: size(3840, 1080)})
	// Fisheye lenses with an explicit equidistant calibration: one known
	// lens profile, one the plan does not know.
	fisheye := func(lens string) storage.CreatePresentationParams {
		calibration := storage.PresentationLensCalibration{Model: "equidistant_v1", Version: "1",
			FocalScale: 1 / (95 * math.Pi / 180), CenterX: .5, CenterY: .5, RadiusX: .5, RadiusY: .5, Coefficients: []float64{}}
		full := storage.PresentationTextureRegion{Width: 1, Height: 1}
		return storage.CreatePresentationParams{Kind: "vr180", Projection: "fisheye", HorizontalFOV: 190,
			VerticalFOV: 190, StereoLayout: "side_by_side", EyeOrder: "left_first", LensProfile: lens,
			FlatViewMode: "viewport", Renditions: size(8192, 4096),
			Rendering: storage.PresentationRenderingMetadata{ProjectionBounds: full,
				LeftEyeRegion:  storage.PresentationTextureRegion{Width: .5, Height: 1},
				RightEyeRegion: storage.PresentationTextureRegion{U: .5, Width: .5, Height: 1},
				LeftLens:       calibration, RightLens: calibration}}
	}
	rf52 := create("rf52.mp4", fisheye("RF52"))
	mystery := create("mystery.mp4", fisheye("Mystery190"))

	needs := func() map[string]bool {
		t.Helper()
		targets, _, err := database.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
			Limit: 100, MaxTargets: 100})
		if err != nil {
			t.Fatal(err)
		}
		result := map[string]bool{}
		for _, target := range targets {
			result[target.RenditionID] = target.NeedsStereoPreview
		}
		return result
	}
	if got := needs(); !got[sbs.renditionID] || !got[ou.renditionID] || !got[film.renditionID] || !got[rf52.renditionID] ||
		got[mono.renditionID] || got[flat.renditionID] || got[mystery.renditionID] {
		t.Fatalf("stereo preview targets = %v; want the side-by-side, over-under, film and RF52 renditions only", got)
	}

	request := func(target scene, key string) (storage.GeneratedAsset, storage.Job, error) {
		asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, target.blobID, key, storage.SeekAssetParameters{
			Kind: storage.SeekAssetStereoPreview, RenditionID: target.renditionID, Width: 480, Height: 480,
			DurationMS: 10_000})
		return asset, job, err
	}
	for _, refused := range []scene{mono, flat, mystery} {
		if _, _, err := request(refused, "refused-"+refused.renditionID); !errors.Is(err, storage.ErrStereoPreviewUnavailable) {
			t.Fatalf("stereo preview of a mono, flat or unknown-lens rendition = %v, want ErrStereoPreviewUnavailable", err)
		}
	}
	layoutOf := func(asset storage.GeneratedAsset) stereopreview.Layout {
		t.Helper()
		var identity struct {
			Stereo stereopreview.Layout `json:"stereo"`
		}
		if err := json.Unmarshal(asset.Parameters, &identity); err != nil {
			t.Fatal(err)
		}
		return identity.Stereo
	}
	filmAsset, filmJob, err := request(film, "stereo-film")
	if err != nil {
		t.Fatal(err)
	}
	if layout := layoutOf(filmAsset); layout.Crop != "full_eye" || layout.CropDegrees != 0 ||
		layout.Left != (stereopreview.Crop{Width: 1920, Height: 1080}) || layout.EyeWidth != 480 || layout.EyeHeight != 270 {
		t.Fatalf("film stereo preview layout = %+v", layout)
	}
	rf52Asset, _, err := request(rf52, "stereo-rf52")
	if err != nil {
		t.Fatal(err)
	}
	// RF52 is a 190 degree lens: 90 degrees of a 4096 px eye is 1940 px.
	if layout := layoutOf(rf52Asset); layout.Crop != "centre" || layout.SourceLens != "rf52" ||
		layout.SourceFieldOfView != 190 || layout.Left.Width != 1940 || layout.Left.X != 1078 {
		t.Fatalf("RF52 stereo preview layout = %+v", layout)
	}
	stereo, stereoJob, err := request(sbs, "stereo-sbs")
	if err != nil {
		t.Fatal(err)
	}
	var identity struct {
		Width, Height int64
		SegmentStarts []int64              `json:"segmentStarts"`
		PreviewWindow string               `json:"previewWindow"`
		Stereo        stereopreview.Layout `json:"stereo"`
	}
	if err := json.Unmarshal(stereo.Parameters, &identity); err != nil {
		t.Fatal(err)
	}
	if stereo.Type != "preview_stereo" || stereo.GeneratorVersion != "preview-stereo-v1" ||
		identity.Width != 960 || identity.Height != 480 || len(identity.SegmentStarts) != 12 ||
		identity.PreviewWindow != "seconds:10/seconds:10" || identity.SegmentStarts[0] != 10_000 ||
		identity.SegmentStarts[11]+750 != 590_000 ||
		identity.Stereo.Left != (stereopreview.Crop{X: 1024, Y: 1024, Width: 2048, Height: 2048}) ||
		identity.Stereo.Right != (stereopreview.Crop{X: 5120, Y: 1024, Width: 2048, Height: 2048}) ||
		identity.Stereo.SourceProjection != "equirectangular_180" || identity.Stereo.CropDegrees != 90 {
		t.Fatalf("stereo preview asset = %s %s %s", stereo.Type, stereo.GeneratorVersion, stereo.Parameters)
	}
	ouAsset, _, err := request(ou, "stereo-ou")
	if err != nil {
		t.Fatal(err)
	}
	var ouIdentity struct {
		Stereo stereopreview.Layout `json:"stereo"`
	}
	_ = json.Unmarshal(ouAsset.Parameters, &ouIdentity)
	// Right eye first: the left eye is the lower half.
	if ouIdentity.Stereo.Left != (stereopreview.Crop{X: 1536, Y: 2560, Width: 1024, Height: 1024}) ||
		ouIdentity.Stereo.Right != (stereopreview.Crop{X: 1536, Y: 512, Width: 1024, Height: 1024}) {
		t.Fatalf("over-under stereo preview layout = %+v", ouIdentity.Stereo)
	}
	if got := needs(); got[sbs.renditionID] || got[ou.renditionID] {
		t.Fatalf("requested stereo previews are still targets: %v", got)
	}
	if active, err := database.CountActiveStereoPreviewJobs(ctx, 8); err != nil || active != 4 {
		t.Fatalf("active stereo preview jobs = %d, %v; want 4", active, err)
	}
	// Stereo previews have their own runnable lane; the background lane
	// never lists them.
	lane, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneStereoPreview, 10)
	if err != nil || len(lane) != 4 || lane[0].ID != filmJob.ID {
		t.Fatalf("stereo preview lane = %d jobs, %v", len(lane), err)
	}
	background, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range background {
		for _, stereoJob := range lane {
			if job.ID == stereoJob.ID {
				t.Fatalf("background lane lists stereo preview job %s", job.ID)
			}
		}
	}
	if active, err := database.CountActiveStereoPreviewJobs(ctx, 1); err != nil || active != 1 {
		t.Fatalf("bounded active stereo preview count = %d, %v; want 1", active, err)
	}

	ordinary, ordinaryJob, _, err := database.RequestSeekAsset(ctx, library.ID, sbs.blobID, "preview-sbs", storage.SeekAssetParameters{
		Kind: storage.SeekAssetPreview, RenditionID: sbs.renditionID, Width: 320, Height: 180, DurationMS: 10_000})
	if err != nil {
		t.Fatal(err)
	}
	browse := func() map[string]storage.Scene {
		t.Helper()
		page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		result := map[string]storage.Scene{}
		for _, item := range page.Items {
			result[item.ID] = item
		}
		return result
	}
	scenes := browse()
	if item := scenes[sbs.sceneID]; item.StereoPreviewState != "pending" || item.StereoPreviewAssetID != stereo.ID ||
		item.StereoPreview == nil || item.StereoPreview.EyeWidth != 480 || item.PreviewState != "pending" ||
		item.PreviewSource == nil || item.PreviewSource.StereoLayout != "side_by_side" ||
		item.PreviewSource.EyeOrder != "left_first" || item.PreviewSource.Projection != "equirectangular_180" {
		t.Fatalf("browse of a stereo VR scene = %+v", item)
	}
	for _, other := range []scene{mono, flat} {
		if item := scenes[other.sceneID]; item.StereoPreviewState != "" || item.StereoPreview != nil {
			t.Fatalf("browse of a mono or flat scene reports a stereo preview: %+v", item)
		}
	}
	if _, err := database.ClaimGeneratedAsset(ctx, stereo.ID, stereoJob.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, stereo.ID, stereoJob.ID, "software", "software:default:preview_stereo:ffmpeg"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, stereo.ID, stereoJob.ID, stereo.ID+".mp4",
		strings.Repeat("c", 64), 1024); err != nil {
		t.Fatal(err)
	}
	if item := browse()[sbs.sceneID]; item.StereoPreviewState != "ready" || item.StereoPreviewAssetID != stereo.ID {
		t.Fatalf("browse of a ready stereo preview = %+v", item)
	}
	if active, err := database.CountActiveStereoPreviewJobs(ctx, 8); err != nil || active != 3 {
		t.Fatalf("active stereo preview jobs after one finished = %d, %v; want 3", active, err)
	}

	if _, err := database.ClaimGeneratedAsset(ctx, ordinary.ID, ordinaryJob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, ordinary.ID, ordinaryJob.ID, ordinary.ID+".mp4",
		strings.Repeat("d", 64), 1024); err != nil {
		t.Fatal(err)
	}
	sampling := storage.PreviewSampling{Start: storage.PreviewSkip{Unit: storage.PreviewSkipPercent, Value: 20},
		End: storage.PreviewSkip{Unit: storage.PreviewSkipSeconds, Value: 4}}
	if err := database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "standard", PreviewSampling: &sampling}); err != nil {
		t.Fatal(err)
	}
	replacement, job, created, err := database.RequestSeekAsset(ctx, library.ID, sbs.blobID, "stereo-sbs",
		storage.SeekAssetParameters{Kind: storage.SeekAssetStereoPreview, RenditionID: sbs.renditionID, Width: 480, Height: 480,
			DurationMS: 10_000, PreviewRefresh: true, SceneOpen: true})
	if err != nil || !created || replacement.ID == stereo.ID || !storage.JobRequestSceneOpen(string(job.RequestJSON)) {
		t.Fatalf("stereo replacement = %+v, %t, %v", replacement, created, err)
	}
	if item := browse()[sbs.sceneID]; item.StereoPreviewState != "ready" || item.StereoPreviewAssetID != stereo.ID {
		t.Fatalf("pending stereo replacement hid the ready clip: %+v", item)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, replacement.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, replacement.ID, job.ID, replacement.ID+".mp4",
		strings.Repeat("e", 64), 1024); err != nil {
		t.Fatal(err)
	}
	if item := browse()[sbs.sceneID]; item.StereoPreviewState != "ready" || item.StereoPreviewAssetID != replacement.ID {
		t.Fatalf("browse did not switch to the current stereo preview: %+v", item)
	}
	if err := database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "standard"}); err != nil {
		t.Fatal(err)
	}
	if item := browse()[sbs.sceneID]; item.StereoPreviewState != "ready" || item.StereoPreviewAssetID != stereo.ID {
		t.Fatalf("restoring the settings did not reuse the earlier stereo preview: %+v", item)
	}
}
