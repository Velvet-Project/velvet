package storage_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestAutomaticArtworkKeepsReadyCoverUntilPreferredCandidateCompletes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := storage.Config{DSN: storagetest.DSN(t)}
	database, err := storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Artwork"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Fixture", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Studio"})
	if err != nil {
		t.Fatal(err)
	}
	makeAsset := func(index int) storage.GeneratedAsset {
		t.Helper()
		blob := addImageBlob(t, database, library.ID, source.ID, index)
		asset, _, _, err := database.RequestThumbnail(ctx, library.ID, blob, "candidate-"+blob, storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-studio-logo-v1"})
		if err != nil {
			t.Fatal(err)
		}
		return asset
	}
	complete := func(asset storage.GeneratedAsset) {
		t.Helper()
		if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
			t.Fatal(err)
		}
		if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software", "software:default:thumbnail:unprobed"); err != nil {
			t.Fatal(err)
		}
		if _, err := database.CompleteGeneratedAsset(ctx, asset.ID, asset.JobID, asset.ID+".jpg", strings.Repeat("a", 64), 10); err != nil {
			t.Fatal(err)
		}
	}
	first, preferred := makeAsset(0), makeAsset(1)
	recipe := storage.ArtworkRecipe{LibraryID: library.ID, TargetKind: storage.ArtworkTargetStudio, TargetID: entity.ID, Role: "logo", Version: "provider-studio-logo-v1"}
	complete(first)
	if _, err := database.BindAutomaticArtwork(ctx, recipe, first.ID, "z-provider"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindAutomaticArtwork(ctx, recipe, preferred.ID, "a-provider"); err != nil {
		t.Fatal(err)
	}
	current, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if err != nil || current.AssetID != first.ID || current.Status != "ready" {
		t.Fatalf("pending cover replaced usable artwork: %#v, %v", current, err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	complete(preferred)
	current, err = database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if err != nil || current.AssetID != preferred.ID {
		t.Fatalf("ready candidate was not promoted: %#v, %v", current, err)
	}
	if _, err := database.BindAutomaticArtwork(ctx, recipe, first.ID, "z-provider"); err != nil {
		t.Fatal(err)
	}
	current, _ = database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if current.AssetID != preferred.ID {
		t.Fatal("refresh order changed the preferred cover")
	}
	if _, err := database.SelectArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo", first.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindAutomaticArtwork(ctx, recipe, preferred.ID, "a-provider"); err != nil {
		t.Fatal(err)
	}
	current, _ = database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if current.AssetID != first.ID {
		t.Fatal("automatic refresh replaced a manual choice")
	}
	if err := database.ResetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo"); err != nil {
		t.Fatal(err)
	}
	current, _ = database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if current.AssetID != preferred.ID {
		t.Fatal("reset did not restore the preferred provider candidate")
	}
	if len(current.Candidates) != 2 {
		t.Fatalf("restart or refresh duplicated candidates: %#v", current.Candidates)
	}
}

func TestOperatorArtworkCandidateKeepsReadyCoverUntilReplacementCompletes(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Operator replacement",
	})
	if err != nil {
		t.Fatal(err)
	}
	makeAsset := func(index int) storage.GeneratedAsset {
		t.Helper()
		blob := addImageBlob(t, database, library.ID, source.ID, index)
		asset, _, _, requestErr := database.RequestThumbnail(ctx, library.ID, blob, "operator-candidate-"+blob,
			storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "studio-generated-logo-v1"})
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		return asset
	}
	complete := func(asset storage.GeneratedAsset) {
		t.Helper()
		if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
			t.Fatal(err)
		}
		if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software", "software:thumbnail"); err != nil {
			t.Fatal(err)
		}
		if _, err := database.CompleteGeneratedAsset(ctx, asset.ID, asset.JobID, asset.ID+".jpg", strings.Repeat("c", 64), 10); err != nil {
			t.Fatal(err)
		}
	}
	current, replacement := makeAsset(20), makeAsset(21)
	complete(current)
	recipe := storage.ArtworkRecipe{LibraryID: library.ID, TargetKind: storage.ArtworkTargetStudio,
		TargetID: entity.ID, Role: "logo", Version: "studio-generated-logo-v1"}
	if _, err := database.BindArtwork(ctx, recipe, current.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.RetainArtworkCandidate(ctx, recipe, replacement.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	artwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if err != nil || artwork.AssetID != current.ID || artwork.Status != "ready" {
		t.Fatalf("pending operator replacement discarded ready cover: %#v %v", artwork, err)
	}
	complete(replacement)
	artwork, err = database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if err != nil || artwork.AssetID != replacement.ID || artwork.Status != "ready" {
		t.Fatalf("completed operator replacement was not promoted: %#v %v", artwork, err)
	}
	superseded := makeAsset(22)
	if _, err := database.RetainArtworkCandidate(ctx, recipe, superseded.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindArtwork(ctx, recipe, current.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	complete(superseded)
	artwork, err = database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if err != nil || artwork.AssetID != current.ID {
		t.Fatalf("completed candidate replaced a newer manual selection: %#v %v", artwork, err)
	}
}

func TestDefaultSceneArtworkSkipsOfflineRenditions(t *testing.T) {
	t.Parallel()
	database, library, onlineSource := createImageCatalogFixture(t)
	ctx := context.Background()
	offlineSource, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Offline", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	offlineBlob := addImageBlob(t, database, library.ID, offlineSource.ID, 30)
	onlineBlob := addImageBlob(t, database, library.ID, onlineSource.ID, 31)
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID,
		Title:     "Availability order",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", FlatViewMode: "native", StereoLayout: "mono",
			EyeOrder: "not_applicable", Renditions: []storage.CreateRenditionParams{
				{BlobID: offlineBlob, Label: "offline", Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720},
				{BlobID: onlineBlob, Label: "online", Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720},
			},
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := database.ResolveArtworkRecipe(ctx, library.ID, storage.ArtworkTargetScene,
		graph.Scene.ID, string(storage.ArtworkRoleCover))
	if err != nil || recipe.BlobID != onlineBlob {
		t.Fatalf("default artwork did not choose the available rendition: %#v %v", recipe, err)
	}
}

func TestArtworkResetRetainsManualCoverUntilAutomaticCandidateIsReady(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Reset fixture"})
	if err != nil {
		t.Fatal(err)
	}
	assets := make([]storage.GeneratedAsset, 2)
	for index := range assets {
		blob := addImageBlob(t, database, library.ID, source.ID, index)
		assets[index], _, _, err = database.RequestThumbnail(ctx, library.ID, blob, "reset-"+blob, storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-studio-logo-v1"})
		if err != nil {
			t.Fatal(err)
		}
	}
	complete := func(asset storage.GeneratedAsset) {
		t.Helper()
		if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
			t.Fatal(err)
		}
		if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software", "software:default:thumbnail:unprobed"); err != nil {
			t.Fatal(err)
		}
		if _, err := database.CompleteGeneratedAsset(ctx, asset.ID, asset.JobID, asset.ID+".jpg", strings.Repeat("b", 64), 10); err != nil {
			t.Fatal(err)
		}
	}
	complete(assets[0])
	if _, err := database.SelectArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo", assets[0].ID, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindAutomaticArtwork(ctx, storage.ArtworkRecipe{LibraryID: library.ID, TargetKind: storage.ArtworkTargetStudio, TargetID: entity.ID, Role: "logo", Version: "provider-studio-logo-v1"}, assets[1].ID, "provider"); err != nil {
		t.Fatal(err)
	}
	if err := database.ResetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo"); err != nil {
		t.Fatal(err)
	}
	current, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if err != nil || current.AssetID != assets[0].ID || current.Status != "ready" {
		t.Fatalf("reset removed usable cover: %#v %v", current, err)
	}
	complete(assets[1])
	current, err = database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if err != nil || current.AssetID != assets[1].ID {
		t.Fatalf("reset failed to release manual lock on completion: %#v %v", current, err)
	}
}

func TestAutomaticArtworkDoesNotReplaceExplicitlyGeneratedCover(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID,
		Kind:      storage.CatalogEntityStudio,
		Name:      "Generated cover fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	makeAsset := func(index int, recipeVersion string) storage.GeneratedAsset {
		t.Helper()
		blob := addImageBlob(t, database, library.ID, source.ID, index)
		asset, _, _, err := database.RequestThumbnail(ctx, library.ID, blob, "explicit-"+blob,
			storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: recipeVersion})
		if err != nil {
			t.Fatal(err)
		}
		return asset
	}
	explicit := makeAsset(0, "studio-generated-logo-v1")
	provider := makeAsset(1, "provider-studio-logo-v1")
	if _, err := database.BindArtwork(ctx, storage.ArtworkRecipe{
		LibraryID:  library.ID,
		TargetKind: storage.ArtworkTargetStudio,
		TargetID:   entity.ID,
		Role:       "logo",
		Version:    "studio-generated-logo-v1",
	}, explicit.ID, "admin-subject"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindAutomaticArtwork(ctx, storage.ArtworkRecipe{
		LibraryID:  library.ID,
		TargetKind: storage.ArtworkTargetStudio,
		TargetID:   entity.ID,
		Role:       "logo",
		Version:    "provider-studio-logo-v1",
	}, provider.ID, "provider"); err != nil {
		t.Fatal(err)
	}
	current, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, entity.ID, "logo")
	if err != nil {
		t.Fatal(err)
	}
	if current.AssetID != explicit.ID {
		t.Fatal("automatic refresh replaced an explicitly generated cover")
	}
}

func TestProviderCoverReplacesGeneratedSceneCoverEveryTime(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	blob := addImageBlob(t, database, library.ID, source.ID, 40)
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Generated cover",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", FlatViewMode: "native", StereoLayout: "mono",
			EyeOrder: "not_applicable", Renditions: []storage.CreateRenditionParams{
				{BlobID: blob, Label: "source", Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720},
			},
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	makeAsset := func(index int, version string) storage.GeneratedAsset {
		t.Helper()
		imageBlob := addImageBlob(t, database, library.ID, source.ID, index)
		asset, _, _, requestErr := database.RequestThumbnail(ctx, library.ID, imageBlob, "cover-"+imageBlob,
			storage.ThumbnailParameters{Width: 1280, Height: 720, RecipeVersion: version})
		if requestErr != nil {
			t.Fatal(requestErr)
		}
		if _, claimErr := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); claimErr != nil {
			t.Fatal(claimErr)
		}
		if startErr := database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software", "software:thumbnail"); startErr != nil {
			t.Fatal(startErr)
		}
		if _, completeErr := database.CompleteGeneratedAsset(ctx, asset.ID, asset.JobID, asset.ID+".jpg", strings.Repeat("d", 64), 10); completeErr != nil {
			t.Fatal(completeErr)
		}
		return asset
	}
	generated := makeAsset(41, "scene-current-frame-v1")
	provider := makeAsset(42, "provider-scene-cover-v1")
	generatedRecipe := storage.ArtworkRecipe{LibraryID: library.ID, TargetKind: storage.ArtworkTargetScene,
		TargetID: graph.Scene.ID, Role: "cover", Version: "scene-current-frame-v1"}
	if _, err := database.RetainArtworkCandidate(ctx, generatedRecipe, generated.ID, "automatic"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindArtwork(ctx, generatedRecipe, generated.ID, "automatic"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindAutomaticArtwork(ctx, storage.ArtworkRecipe{
		LibraryID: library.ID, TargetKind: storage.ArtworkTargetScene, TargetID: graph.Scene.ID,
		Role: "cover", Version: "provider-scene-cover-v1", PriorityKey: "stashdb/image-1",
	}, provider.ID, "system:metadata-provider"); err != nil {
		t.Fatal(err)
	}
	current, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetScene, graph.Scene.ID, "cover")
	if err != nil || current.AssetID != provider.ID || current.RecipeVersion != "provider-scene-cover-v1" {
		t.Fatalf("provider cover did not replace the generated cover: %#v %v", current, err)
	}
	if _, err := database.BindArtwork(ctx, generatedRecipe, generated.ID, "automatic"); err != nil {
		t.Fatal(err)
	}
	current, err = database.GetArtwork(ctx, library.ID, storage.ArtworkTargetScene, graph.Scene.ID, "cover")
	if err != nil || current.AssetID != provider.ID {
		t.Fatalf("generated cover replaced the provider cover: %#v %v", current, err)
	}
	replacement := makeAsset(43, "provider-scene-cover-v1")
	if _, err := database.BindAutomaticArtwork(ctx, storage.ArtworkRecipe{
		LibraryID: library.ID, TargetKind: storage.ArtworkTargetScene, TargetID: graph.Scene.ID,
		Role: "cover", Version: "provider-scene-cover-v1", PriorityKey: "stashdb/image-0",
	}, replacement.ID, "system:metadata-provider"); err != nil {
		t.Fatal(err)
	}
	current, err = database.GetArtwork(ctx, library.ID, storage.ArtworkTargetScene, graph.Scene.ID, "cover")
	if err != nil || current.AssetID != replacement.ID {
		t.Fatalf("later provider cover did not replace the previous provider cover: %#v %v", current, err)
	}
}

// A person's cover request whose frame is still being made when they
// ask ("Use current frame", or the automatic frame) replaces a metadata agent's
// cover once it is ready: a person's choice comes before an agent's.
// Until then the agent's ready cover stays. Catches the promotion ranking a ready
// agent candidate ahead of the person's completed one, which dropped the request.
// About 0.1 s on the reference machine (PostgreSQL fixture, no jobs run).
func TestAPersonsPendingSceneCoverReplacesAnAgentCoverWhenReady(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	blob := addImageBlob(t, database, library.ID, source.ID, 50)
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Agent cover",
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", FlatViewMode: "native", StereoLayout: "mono",
			EyeOrder: "not_applicable", Renditions: []storage.CreateRenditionParams{
				{BlobID: blob, Label: "source", Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720},
			},
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	request := func(index int, version string) storage.GeneratedAsset {
		t.Helper()
		imageBlob := addImageBlob(t, database, library.ID, source.ID, index)
		asset, _, _, err := database.RequestThumbnail(ctx, library.ID, imageBlob, "dth1-"+imageBlob,
			storage.ThumbnailParameters{Width: 1280, Height: 720, RecipeVersion: version})
		if err != nil {
			t.Fatal(err)
		}
		return asset
	}
	complete := func(asset storage.GeneratedAsset) {
		t.Helper()
		if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID); err != nil {
			t.Fatal(err)
		}
		if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software", "software:thumbnail"); err != nil {
			t.Fatal(err)
		}
		if _, err := database.CompleteGeneratedAsset(ctx, asset.ID, asset.JobID, asset.ID+".jpg", strings.Repeat("e", 64), 10); err != nil {
			t.Fatal(err)
		}
	}
	cover := func() storage.CatalogArtwork {
		t.Helper()
		artwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetScene, graph.Scene.ID, "cover")
		if err != nil {
			t.Fatal(err)
		}
		return artwork
	}
	agent := request(51, "provider-scene-cover-v1")
	complete(agent)
	if _, err := database.BindAutomaticArtwork(ctx, storage.ArtworkRecipe{LibraryID: library.ID,
		TargetKind: storage.ArtworkTargetScene, TargetID: graph.Scene.ID, Role: "cover",
		Version: "provider-scene-cover-v1", PriorityKey: "stashdb/image-1"}, agent.ID, "system:metadata-provider"); err != nil {
		t.Fatal(err)
	}
	frame := request(52, "scene-current-frame-v1")
	if _, err := database.RetainArtworkCandidate(ctx, storage.ArtworkRecipe{LibraryID: library.ID,
		TargetKind: storage.ArtworkTargetScene, TargetID: graph.Scene.ID, Role: "cover",
		Version: "scene-current-frame-v1"}, frame.ID, "person"); err != nil {
		t.Fatal(err)
	}
	if current := cover(); current.AssetID != agent.ID || current.Status != "ready" {
		t.Fatalf("pending frame replaced the agent's ready cover: %+v", current)
	}
	complete(frame)
	if current := cover(); current.AssetID != frame.ID || current.RecipeVersion != "scene-current-frame-v1" ||
		current.SelectedBy != "person" {
		t.Fatalf("completed frame = %+v; want the person's frame %s", current, frame.ID)
	}
}
