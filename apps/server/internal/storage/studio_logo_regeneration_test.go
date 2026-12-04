package storage_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// TestRegenerateStudioLogosSwapsJPEGsForPNGsAndKeepsManualChoices covers
// Every system-chosen provider studio logo JPEG is
// remade as a PNG from its stored image, the JPEG stays bound until its PNG is
// ready, a logo a person chose is left alone, the pass resumes from its
// cursor, and a pass with nothing left to do changes nothing.
func TestRegenerateStudioLogosSwapsJPEGsForPNGsAndKeepsManualChoices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Logos"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Provider images", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	complete := func(asset storage.GeneratedAsset) storage.GeneratedAssetWork {
		t.Helper()
		work, err := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software",
			"software:default:thumbnail:unprobed"); err != nil {
			t.Fatal(err)
		}
		if _, err := database.CompleteGeneratedAsset(ctx, asset.ID, asset.JobID, work.StorageKey,
			strings.Repeat("a", 64), 10); err != nil {
			t.Fatal(err)
		}
		return work
	}
	blobIndex := 0
	// legacyLogo imports a studio's provider logo as the JPEG recipe did
	// as older servers made them, ready and bound by the metadata provider.
	legacyLogo := func(studio storage.CatalogEntity, providerKey string) storage.GeneratedAsset {
		t.Helper()
		blobIndex++
		blob := addImageBlob(t, database, library.ID, source.ID, blobIndex)
		asset, _, _, err := database.RequestThumbnail(ctx, library.ID, blob, "legacy-logo-"+blob,
			storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-studio-logo-v1"})
		if err != nil {
			t.Fatal(err)
		}
		if work := complete(asset); !strings.HasSuffix(work.StorageKey, ".jpg") {
			t.Fatalf("legacy logo stored as %q, want a JPEG", work.StorageKey)
		}
		if _, err := database.BindAutomaticArtwork(ctx, storage.ArtworkRecipe{LibraryID: library.ID,
			TargetKind: storage.ArtworkTargetStudio, TargetID: studio.ID, Role: "logo",
			Version: "provider-studio-logo-v1", PriorityKey: providerKey + "/" + blob}, asset.ID,
			"system:metadata-provider"); err != nil {
			t.Fatal(err)
		}
		return asset
	}
	newStudio := func(name string) storage.CatalogEntity {
		t.Helper()
		studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
			Kind: storage.CatalogEntityStudio, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return studio
	}
	logo := func(studio storage.CatalogEntity) storage.CatalogArtwork {
		t.Helper()
		artwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, studio.ID, "logo")
		if err != nil {
			t.Fatal(err)
		}
		return artwork
	}
	countJobs := func() int {
		t.Helper()
		jobs, err := database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		return len(jobs)
	}

	single := newStudio("Single provider")
	singleJPEG := legacyLogo(single, "stashdb")
	both := newStudio("Two providers")
	bothStash := legacyLogo(both, "stashdb")
	legacyLogo(both, "theporndb")
	manual := newStudio("Chosen by a person")
	manualJPEG := legacyLogo(manual, "stashdb")
	if _, err := database.SelectArtwork(ctx, library.ID, storage.ArtworkTargetStudio, manual.ID, "logo",
		manualJPEG.ID, "operator-subject"); err != nil {
		t.Fatal(err)
	}
	if got := logo(both); got.AssetID != bothStash.ID {
		t.Fatalf("two-provider studio bound %s, want the first provider's logo %s", got.AssetID, bothStash.ID)
	}

	// A pass of one candidate stops after it and resumes from its cursor.
	first, err := database.RegenerateStudioLogos(ctx, 1)
	if err != nil || first.Requested != 1 || first.Finished {
		t.Fatalf("first bounded pass = %+v, %v; want one candidate and an unfinished pass", first, err)
	}
	rest, err := database.RegenerateStudioLogos(ctx, 0)
	if err != nil || rest.Requested != 2 || !rest.Finished {
		t.Fatalf("resumed pass = %+v, %v; want the two remaining candidates and a finished pass", rest, err)
	}

	// The JPEGs stay bound while their PNGs are pending.
	for _, studio := range []storage.CatalogEntity{single, both} {
		got := logo(studio)
		if got.RecipeVersion != "provider-studio-logo-v1" || got.Status != "ready" {
			t.Fatalf("%s logo = %+v while its PNG is pending; want the ready JPEG kept", studio.Name, got)
		}
		for _, candidate := range got.Candidates {
			if candidate.Status != "pending" {
				t.Fatalf("%s candidate %+v; want every candidate moved to a pending PNG", studio.Name, candidate)
			}
		}
	}
	// The person's choice is untouched, candidates included.
	if got := logo(manual); got.AssetID != manualJPEG.ID || got.RecipeVersion != storage.ManualArtworkRecipeVersion ||
		got.SelectedBy != "operator-subject" || len(got.Candidates) != 1 || got.Candidates[0].AssetID != manualJPEG.ID {
		t.Fatalf("manual logo = %+v; want the person's JPEG and its candidate unchanged", got)
	}

	// The PNG is requested from the stored image, fitted and never enlarged.
	pending := logo(single).Candidates[0]
	png, err := database.GetGeneratedAsset(ctx, library.ID, pending.AssetID)
	if err != nil {
		t.Fatal(err)
	}
	var parameters map[string]any
	if err := json.Unmarshal(png.Parameters, &parameters); err != nil {
		t.Fatal(err)
	}
	if png.BlobID != singleJPEG.BlobID || parameters["format"] != "png" || parameters["noUpscale"] != true ||
		parameters["recipeVersion"] != storage.ProviderStudioLogoRecipeVersion {
		t.Fatalf("PNG logo asset = %+v %v; want the stored image as a non-enlarged PNG", png, parameters)
	}
	if work := complete(png); !strings.HasSuffix(work.StorageKey, ".png") {
		t.Fatalf("PNG logo stored as %q, want .png", work.StorageKey)
	}
	if got := logo(single); got.AssetID != png.ID || got.RecipeVersion != storage.ProviderStudioLogoRecipeVersion ||
		got.SelectedBy != "system:metadata-provider" || got.Status != "ready" {
		t.Fatalf("logo after its PNG completed = %+v; want the PNG bound", got)
	}

	// The two-provider studio keeps the same provider's logo once both PNGs
	// are ready.
	for _, candidate := range logo(both).Candidates {
		asset, err := database.GetGeneratedAsset(ctx, library.ID, candidate.AssetID)
		if err != nil {
			t.Fatal(err)
		}
		complete(asset)
	}
	if got := logo(both); got.RecipeVersion != storage.ProviderStudioLogoRecipeVersion ||
		got.Candidates[0].AssetID != got.AssetID || !strings.HasPrefix(got.Candidates[0].Source, "stashdb") {
		t.Fatalf("two-provider logo = %+v; want the first provider's PNG", got)
	}

	// Running again is a no-op: no job, no binding change.
	jobs, before := countJobs(), logo(both)
	again, err := database.RegenerateStudioLogos(ctx, 0)
	if err != nil || again != (storage.StudioLogoRegeneration{Finished: true}) {
		t.Fatalf("repeated pass = %+v, %v; want nothing to do", again, err)
	}
	if after := countJobs(); after != jobs {
		t.Fatalf("repeated pass queued %d jobs", after-jobs)
	}
	if after := logo(both); after.AssetID != before.AssetID || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("repeated pass changed the binding: %+v -> %+v", before, after)
	}
	if got := logo(manual); got.AssetID != manualJPEG.ID {
		t.Fatalf("repeated pass changed the manual logo: %+v", got)
	}
}

// TestProviderStudioLogoThumbnailIsAnAlphaPNG pins the recipe new imports and
// the repair request, and that a PNG cannot carry a video-frame option.
func TestProviderStudioLogoThumbnailIsAnAlphaPNG(t *testing.T) {
	t.Parallel()
	params := storage.ProviderStudioLogoThumbnail(false)
	if params.Format != storage.ThumbnailFormatPNG || !params.NoUpscale || params.Width != 640 || params.Height != 640 ||
		params.RecipeVersion != "provider-studio-logo-v2" {
		t.Fatalf("provider studio logo thumbnail = %+v", params)
	}
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Formats"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Images", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	blob := addImageBlob(t, database, library.ID, source.ID, 1)
	for name, invalid := range map[string]storage.ThumbnailParameters{
		"unknown format": {Width: 640, Height: 640, Format: "webp"},
		"frame time":     {Width: 640, Height: 640, Format: storage.ThumbnailFormatPNG, TimestampMS: 1000},
	} {
		if _, _, _, err := database.RequestThumbnail(ctx, library.ID, blob, "invalid-"+name, invalid); err == nil {
			t.Fatalf("%s thumbnail was accepted", name)
		}
	}
	jpeg, _, _, err := database.RequestThumbnail(ctx, library.ID, blob, "jpeg", storage.ThumbnailParameters{Width: 640,
		Height: 640, RecipeVersion: "provider-studio-logo-v1"})
	if err != nil {
		t.Fatal(err)
	}
	if storage.ThumbnailFormat(jpeg.Parameters) != "" || strings.Contains(string(jpeg.Parameters), "format") {
		t.Fatalf("JPEG thumbnail parameters = %s, want them unchanged", jpeg.Parameters)
	}
}

// TestStudioLogoToneReadsThroughArtworkAndEntities covers the
// storage path: a PNG logo completed with its tone reports it on the studio's
// artwork, its candidates, its entity graph and the studio directory, and a
// regenerated logo gets the tone its PNG job measured.
func TestStudioLogoToneReadsThroughArtworkAndEntities(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Tones"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Provider images", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: storage.CatalogEntityStudio, Name: "Dark lettering"})
	if err != nil {
		t.Fatal(err)
	}
	blob := addImageBlob(t, database, library.ID, source.ID, 1)
	legacy, _, _, err := database.RequestThumbnail(ctx, library.ID, blob, "legacy-"+blob,
		storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-studio-logo-v1"})
	if err != nil {
		t.Fatal(err)
	}
	claim := func(asset storage.GeneratedAsset) storage.GeneratedAssetWork {
		t.Helper()
		work, err := database.ClaimGeneratedAsset(ctx, asset.ID, asset.JobID)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, asset.JobID, "software",
			"software:default:thumbnail:unprobed"); err != nil {
			t.Fatal(err)
		}
		return work
	}
	work := claim(legacy)
	if _, err := database.CompleteGeneratedAsset(ctx, legacy.ID, legacy.JobID, work.StorageKey,
		strings.Repeat("a", 64), 10); err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindAutomaticArtwork(ctx, storage.ArtworkRecipe{LibraryID: library.ID,
		TargetKind: storage.ArtworkTargetStudio, TargetID: studio.ID, Role: "logo",
		Version: "provider-studio-logo-v1", PriorityKey: "stashdb/" + blob}, legacy.ID,
		"system:metadata-provider"); err != nil {
		t.Fatal(err)
	}
	tones := func() (artwork, candidate, graph, directory string) {
		t.Helper()
		got, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, studio.ID, "logo")
		if err != nil || len(got.Candidates) != 1 {
			t.Fatalf("artwork = %+v, %v", got, err)
		}
		entityGraph, err := database.GetCatalogEntityGraph(ctx, studio.ID)
		if err != nil {
			t.Fatal(err)
		}
		entries, err := database.ListCatalogEntityDirectory(ctx, library.ID, storage.CatalogEntityStudio)
		if err != nil || len(entries) != 1 {
			t.Fatalf("studio directory = %+v, %v", entries, err)
		}
		return got.Tone, got.Candidates[0].Tone, entityGraph.Entity.ArtworkTone, entries[0].ArtworkTone
	}
	// A JPEG logo has no tone.
	if a, c, g, d := tones(); a+c+g+d != "" {
		t.Fatalf("JPEG logo tones = %q %q %q %q; want none", a, c, g, d)
	}
	if result, err := database.RegenerateStudioLogos(ctx, 0); err != nil || result.Requested != 1 {
		t.Fatalf("regeneration = %+v, %v", result, err)
	}
	pending, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetStudio, studio.ID, "logo")
	if err != nil {
		t.Fatal(err)
	}
	png, err := database.GetGeneratedAsset(ctx, library.ID, pending.Candidates[0].AssetID)
	if err != nil {
		t.Fatal(err)
	}
	work = claim(png)
	if _, err := database.CompleteGeneratedAssetWithImageTone(ctx, png.ID, png.JobID, work.StorageKey,
		strings.Repeat("b", 64), 10, "sepia"); err == nil {
		t.Fatal("an unknown image tone was recorded")
	}
	if _, err := database.CompleteGeneratedAssetWithImageTone(ctx, png.ID, png.JobID, work.StorageKey,
		strings.Repeat("b", 64), 10, storage.ImageToneDark); err != nil {
		t.Fatal(err)
	}
	if a, c, g, d := tones(); a != "dark" || c != "dark" || g != "dark" || d != "dark" {
		t.Fatalf("regenerated PNG logo tones = %q %q %q %q; want dark everywhere", a, c, g, d)
	}
}
