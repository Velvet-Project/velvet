package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"
)

// Source-wait recovery queues a
// held automatic frame cover again in the background; while an agent cover
// may still come, that job is held at its launch like any automatic frame.
func TestASourceWaitFrameCoverIsHeldByTheGate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: emptyTestDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: defaultLibraryID,
		Name: "Media", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("source wait cover"))
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: defaultLibraryID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 11, ModifiedAt: time.Now().UTC(),
		ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, defaultLibraryID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations = %+v, %v", locations, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, CreateCanonicalSceneGraphParams{LibraryID: defaultLibraryID,
		Title: "Source wait", Editions: []CreateEditionParams{{Name: "Default",
			Presentations: []CreatePresentationParams{{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono",
				EyeOrder: "not_applicable", FlatViewMode: "viewport", Renditions: []CreateRenditionParams{{
					BlobID: locations[0].BlobID, Label: "Main", Container: "mp4", VideoCodec: "h264", Width: 1920,
					Height: 1080, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	sceneID := graph.Scene.ID
	recipe, err := database.ResolveArtworkRecipe(ctx, defaultLibraryID, ArtworkTargetScene, sceneID,
		string(ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	cover, job, _, err := database.RequestThumbnail(ctx, defaultLibraryID, recipe.BlobID, "presentation-artwork-"+sceneID,
		ThumbnailParameters{Width: recipe.Width, Height: recipe.Height, TimestampMS: recipe.TimestampMS,
			RecipeVersion: recipe.Version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindArtwork(ctx, recipe, cover.ID, "automatic"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, cover.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.FailGeneratedAsset(ctx, cover.ID, job.ID, "source_disabled", "The source was disabled."); err != nil {
		t.Fatal(err)
	}
	// An agent that can supply a cover is searching the library's scenes.
	created, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
		Key: "stashdb", Name: "StashDB", Version: "stash-box-v1", Adapter: MetadataProviderAdapterPlugin,
		PluginID: MetadataStashBoxPluginID, ContentProfile: MetadataContentProfileAdult,
		Endpoint: "https://stashdb.example/graphql", HostApprovals: []string{"stashdb.example"},
		ImageHosts: []string{"images.stashdb.example"}, AllowedFields: []string{"external_alias", "scene_image_set"},
		RequestBudget: 25})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, created.ID, UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, SearchExisting: true,
		ContentProfile: MetadataContentProfileAdult}, "admin"); err != nil {
		t.Fatal(err)
	}
	if queued, err := database.requeueSourceWait(ctx, cover.ID); err != nil || !queued {
		t.Fatalf("source wait requeue = %t, %v", queued, err)
	}
	requeued, err := database.GetGeneratedAsset(ctx, defaultLibraryID, cover.ID)
	if err != nil || requeued.Status != string(GeneratedAssetPending) {
		t.Fatalf("requeued cover = %+v, %v", requeued, err)
	}
	held, err := database.HoldAwaitedSceneCover(ctx, requeued.JobID)
	if err != nil || !held {
		t.Fatalf("source-wait frame cover hold = %t, %v; want it held while an agent cover may come", held, err)
	}
}
