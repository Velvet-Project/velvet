package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// coverScene is a library with one scene (its rendition and blob) and no
// cover, and needsCover reports whether the presentation walk would make it
// a frame-grab cover.
type coverScene struct {
	database                              *storage.Database
	libraryID, sceneID, blobID, rendition string
}

func newCoverScene(t *testing.T) coverScene {
	t.Helper()
	database, libraryID, blobID, renditionID := sceneOpenFixture(t)
	targets, _, err := database.ListPresentationAssetTargetPage(context.Background(),
		storage.PresentationAssetTargetPage{BlobIDs: []string{blobID}, Limit: 10, MaxTargets: 10, IncludeCovered: true})
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets = %+v, %v", targets, err)
	}
	return coverScene{database: database, libraryID: libraryID, sceneID: targets[0].SceneID, blobID: blobID,
		rendition: renditionID}
}

func (scene coverScene) needsCover(t *testing.T) bool {
	t.Helper()
	targets, _, err := scene.database.ListPresentationAssetTargetPage(context.Background(),
		storage.PresentationAssetTargetPage{BlobIDs: []string{scene.blobID}, Limit: 10, MaxTargets: 10,
			IncludeCovered: true})
	if err != nil || len(targets) != 1 {
		t.Fatalf("targets = %+v, %v", targets, err)
	}
	return targets[0].NeedsArtwork
}

// provider adds a stash-box provider to the scene's library that can supply
// a scene cover: outbound, matching scenes, importing images automatically.
func (scene coverScene) provider(t *testing.T, key string, fingerprints bool) storage.MetadataProvider {
	t.Helper()
	ctx := context.Background()
	created, err := scene.database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: scene.libraryID, Key: key, Name: key, Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataStashBoxPluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://" + key + ".example/graphql",
		HostApprovals: []string{key + ".example"}, ImageHosts: []string{"images." + key + ".example"},
		AllowedFields: []string{"external_alias", "scene_image_set"}, RequestBudget: 25})
	if err != nil {
		t.Fatal(err)
	}
	// Outbound access and automatic image pulls are an administrator's
	// policy change, as in the API.
	provider, err := scene.database.UpdateMetadataProviderPolicy(ctx, created.ID,
		storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, AutoGalleryPull: true,
			IncludeFingerprints: fingerprints, ContentProfile: storage.MetadataContentProfileAdult}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if !provider.Enabled || !provider.OutboundEnabled || !provider.AutoGalleryPull {
		t.Fatalf("provider = %+v; want enabled, outbound, pulling images", provider)
	}
	return provider
}

// run dispatches provider's discovery of the scene as the scheduler does (its
// job, the run's record, the target gone) and returns the job.
func (scene coverScene) run(t *testing.T, provider storage.MetadataProvider) storage.Job {
	t.Helper()
	ctx := context.Background()
	request, _ := json.Marshal(map[string]string{"providerId": provider.ID, "entityId": scene.sceneID})
	job, _, err := scene.database.CreateJob(ctx, storage.CreateJobParams{LibraryID: scene.libraryID,
		Type: storage.JobTypeMetadataProvider, IdempotencyKey: "discovery-" + provider.ID + "-" + scene.sceneID,
		MaxAttempts: 3, ProgressTotal: 1, ProgressUnit: "entity", RequestJSON: request})
	if err != nil {
		t.Fatal(err)
	}
	if err := scene.database.RecordSceneMetadataDiscoveryRun(ctx, provider.ID, scene.sceneID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := storage.RemoveSceneDiscoveryForTest(scene.database, provider.ID, scene.sceneID); err != nil {
		t.Fatal(err)
	}
	return job
}

// finish ends job with status, as the metadata worker does.
func (scene coverScene) finish(t *testing.T, job storage.Job, status storage.JobStatus) {
	t.Helper()
	ctx := context.Background()
	if _, err := scene.database.ClaimJob(ctx, job.ID, "metadata-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	params := storage.FinishJobParams{WorkerID: "metadata-worker", Status: status, Result: json.RawMessage(`{}`)}
	if status == storage.JobFailed {
		params.Error = storage.JobError{Code: "provider_unavailable", Message: "gave up"}
	} else {
		params.Result = json.RawMessage(`{"outcome":"no_match"}`)
	}
	if _, err := scene.database.FinishJob(ctx, job.ID, params); err != nil {
		t.Fatal(err)
	}
}

// A scene a provider that can supply a cover has not tried yet
// gets no frame-grab cover: not while its discovery waits, not while the run
// is queued or running. Once every such provider has tried (one found no
// match, one gave up after its retries), it gets one.
func TestAFrameCoverWaitsUntilEveryCoverProviderTried(t *testing.T) {
	t.Parallel()
	scene := newCoverScene(t)
	first, second := scene.provider(t, "stashdb", false), scene.provider(t, "theporndb", false)
	for _, provider := range []storage.MetadataProvider{first, second} {
		if err := storage.EnrollSceneDiscoveryForTest(scene.database, provider.ID, scene.libraryID, scene.sceneID); err != nil {
			t.Fatal(err)
		}
	}
	if scene.needsCover(t) {
		t.Fatal("an unmatched scene got a frame cover while its providers' discovery waits")
	}
	firstRun, secondRun := scene.run(t, first), scene.run(t, second)
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover while its providers' discovery runs are queued")
	}
	scene.finish(t, firstRun, storage.JobSucceeded)
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover while one provider has not tried it")
	}
	scene.finish(t, secondRun, storage.JobFailed)
	if !scene.needsCover(t) {
		t.Fatal("a scene every provider tried (no match, gave up) got no frame cover")
	}
}

// An agent cover on its way (a provider image pull queued for
// the scene) holds the frame cover back; once the pull is gone it is not.
func TestAPendingProviderCoverHoldsTheFrameCover(t *testing.T) {
	t.Parallel()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", false)
	if !scene.needsCover(t) {
		t.Fatal("a scene its provider never enrolled waits for it")
	}
	if err := storage.QueueSceneImagePullForTest(scene.database, provider.ID, scene.sceneID, false); err != nil {
		t.Fatal(err)
	}
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover while its provider cover is being pulled")
	}
	if err := storage.QueueSceneImagePullForTest(scene.database, provider.ID, scene.sceneID, true); err != nil {
		t.Fatal(err)
	}
	if !scene.needsCover(t) {
		t.Fatal("a scene whose pull is gone, with no cover, got no frame cover")
	}
}

// A library with no provider that can supply a cover gives a
// scene its frame cover at once, as before.
func TestALibraryWithoutProvidersGetsAFrameCoverAtOnce(t *testing.T) {
	t.Parallel()
	scene := newCoverScene(t)
	if !scene.needsCover(t) {
		t.Fatal("a scene in a library without providers got no frame cover")
	}
	// A scene-matching provider that cannot supply a cover is not waited for.
	accepted := time.Now().UTC()
	tmdb, err := scene.database.CreateMetadataProvider(context.Background(), storage.CreateMetadataProviderParams{
		LibraryID: scene.libraryID, Key: "tmdb", Name: "TMDB", Version: "tmdb-v3",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTMDBPluginID,
		ContentProfile: storage.MetadataContentProfileGeneral, Endpoint: "https://api.themoviedb.org/3",
		HostApprovals: []string{"api.themoviedb.org"}, AllowedFields: []string{"external_alias"}, RequestBudget: 25,
		TermsAcceptedAt: &accepted})
	if err != nil {
		t.Fatal(err)
	}
	if tmdb, err = scene.database.UpdateMetadataProviderPolicy(context.Background(), tmdb.ID,
		storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true,
			ContentProfile: storage.MetadataContentProfileGeneral}, "admin"); err != nil || !tmdb.OutboundEnabled {
		t.Fatalf("tmdb = %+v, %v", tmdb, err)
	}
	if err := storage.EnrollSceneDiscoveryForTest(scene.database, tmdb.ID, scene.libraryID, scene.sceneID); err != nil {
		t.Fatal(err)
	}
	if !scene.needsCover(t) {
		t.Fatal("a scene waits for a provider that can never supply a cover")
	}
}

// A provider made inbound-only stops holding the scene back, so
// no scene waits for it forever.
func TestDisablingTheProviderReleasesTheScene(t *testing.T) {
	t.Parallel()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", false)
	if err := storage.EnrollSceneDiscoveryForTest(scene.database, provider.ID, scene.libraryID, scene.sceneID); err != nil {
		t.Fatal(err)
	}
	if scene.needsCover(t) {
		t.Fatal("an unmatched scene got a frame cover while its provider's discovery waits")
	}
	if _, err := scene.database.UpdateMetadataProviderPolicy(context.Background(), provider.ID,
		storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: false,
			ContentProfile: storage.MetadataContentProfileAdult}, "admin"); err != nil {
		t.Fatal(err)
	}
	if !scene.needsCover(t) {
		t.Fatal("a scene still waits for a provider made inbound-only")
	}
}

// A provider's search of existing scenes (its discovery
// backfill) holds back the scenes it has not reached yet.
func TestADiscoveryBackfillHoldsTheScenesItHasNotReached(t *testing.T) {
	t.Parallel()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", false)
	if !scene.needsCover(t) {
		t.Fatal("a scene its provider never enrolled waits for it")
	}
	if _, err := scene.database.UpdateMetadataProviderPolicy(context.Background(), provider.ID,
		storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, AutoGalleryPull: true, SearchExisting: true,
			ContentProfile: storage.MetadataContentProfileAdult},
		"admin"); err != nil {
		t.Fatal(err)
	}
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover before the provider's search of existing scenes reached it")
	}
}

// A provider that matches fingerprints tries a scene again with
// its first pHash, so the frame cover waits while the pHash is being made;
// a pHash that failed for good no longer holds it back.
func TestAFingerprintProviderWaitsForThePHash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	scene.provider(t, "stashdb", true)
	asset, job, _, err := scene.database.RequestSeekAsset(ctx, scene.libraryID, scene.blobID, "phash",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: scene.rendition,
			IntervalMS: 10_000})
	if err != nil {
		t.Fatal(err)
	}
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover while the pHash its provider matches with is being made")
	}
	failFingerprint(t, scene.database, asset.ID, job.ID)
	if !scene.needsCover(t) {
		t.Fatal("a scene whose pHash failed for good still waits for it")
	}
}

// A person's explicit cover request is never held back: on an
// unmatched scene, a requested frame is made and bound at once.
func TestAnExplicitCoverRequestWorksOnAnUnmatchedScene(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", false)
	if err := storage.EnrollSceneDiscoveryForTest(scene.database, provider.ID, scene.libraryID, scene.sceneID); err != nil {
		t.Fatal(err)
	}
	recipe, err := scene.database.ResolveArtworkRecipe(ctx, scene.libraryID, storage.ArtworkTargetScene,
		scene.sceneID, string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	cover, job, created, err := scene.database.RequestThumbnail(ctx, scene.libraryID, recipe.BlobID, "person-cover",
		storage.ThumbnailParameters{Width: recipe.Width, Height: recipe.Height, TimestampMS: recipe.TimestampMS,
			RecipeVersion: recipe.Version, Interactive: true})
	if err != nil || !created || !storage.JobRequestInteractive(string(job.RequestJSON)) {
		t.Fatalf("explicit cover request = %+v created=%t, %v", job, created, err)
	}
	if _, err := scene.database.BindArtwork(ctx, recipe, cover.ID, "user"); err != nil {
		t.Fatalf("bind the requested cover: %v", err)
	}
}

// Each discovery run is its own
// record, by job. A later run of the same provider and scene does not hide an
// earlier one still running: the scene waits until both have ended.
func TestEveryActiveDiscoveryRunHoldsTheScene(t *testing.T) {
	t.Parallel()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", false)
	first := scene.run(t, provider)
	ctx := context.Background()
	request, _ := json.Marshal(map[string]string{"providerId": provider.ID, "entityId": scene.sceneID})
	second, _, err := scene.database.CreateJob(ctx, storage.CreateJobParams{LibraryID: scene.libraryID,
		Type: storage.JobTypeMetadataProvider, IdempotencyKey: "discovery-again-" + scene.sceneID, MaxAttempts: 3,
		ProgressTotal: 1, ProgressUnit: "entity", RequestJSON: request})
	if err != nil {
		t.Fatal(err)
	}
	if err := scene.database.RecordSceneMetadataDiscoveryRun(ctx, provider.ID, scene.sceneID, second.ID); err != nil {
		t.Fatal(err)
	}
	scene.finish(t, second, storage.JobSucceeded)
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover while an earlier discovery run is still queued")
	}
	scene.finish(t, first, storage.JobSucceeded)
	if !scene.needsCover(t) {
		t.Fatal("a scene whose discovery runs all ended got no frame cover")
	}
}

// failFingerprint fails assetID's fingerprint job for good, with a code
// recovery never repairs.
func failFingerprint(t *testing.T, database *storage.Database, assetID, jobID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.ClaimGeneratedAsset(ctx, assetID, jobID); err != nil {
		t.Fatal(err)
	}
	if err := database.FailGeneratedAsset(ctx, assetID, jobID, "media_damaged", "damaged"); err != nil {
		t.Fatal(err)
	}
}

// With a provider that matches
// fingerprints, a scene waits for its first pHash even before any fingerprint
// asset exists, as on the backlog: the pHash walk will request it. A pHash
// that failed for good releases it.
func TestAFingerprintProviderWaitsForAPHashNotYetRequested(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	scene.provider(t, "stashdb", true)
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover before its pHash was even requested")
	}
	asset, job, _, err := scene.database.RequestSeekAsset(ctx, scene.libraryID, scene.blobID, "phash",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: scene.rendition,
			IntervalMS: 10_000})
	if err != nil {
		t.Fatal(err)
	}
	failFingerprint(t, scene.database, asset.ID, job.ID)
	if !scene.needsCover(t) {
		t.Fatal("a scene whose pHash failed for good still waits for it")
	}
}

// The pHash hold is the
// scene's, not the listed rendition's. A scene with two renditions waits while
// either one's first pHash is still coming, though the other already has one.
func TestThePHashHoldCoversEveryRenditionOfTheScene(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, libraryID, blobs := twoRenditionScene(t)
	// The second blob backs only this scene, so its page row is the scene's.
	scene := coverScene{database: database, libraryID: libraryID, blobID: blobs[1]}
	scene.provider(t, "stashdb", true)
	if err := storage.StorePHashForTest(database, blobs[1]); err != nil {
		t.Fatal(err)
	}
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover while its other rendition's pHash is still coming")
	}
	if err := storage.StorePHashForTest(database, blobs[0]); err != nil {
		t.Fatal(err)
	}
	if !scene.needsCover(t) {
		t.Fatal("a scene whose renditions all have a pHash got no frame cover")
	}
	_ = ctx
}

// twoRenditionScene is a library with one scene of two renditions, each on an
// available blob of its own, and returns the blobs.
func twoRenditionScene(t *testing.T) (*storage.Database, string, []string) {
	t.Helper()
	ctx := context.Background()
	database, libraryID, firstBlob, _ := sceneOpenFixture(t)
	existing, err := database.ListFileLocations(ctx, libraryID)
	if err != nil || len(existing) != 1 {
		t.Fatalf("locations = %+v, %v", existing, err)
	}
	digest := sha256.Sum256([]byte("second rendition"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: libraryID, SourceID: existing[0].SourceID,
		RelativePath: "second.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 12,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, libraryID)
	if err != nil || len(locations) != 2 {
		t.Fatalf("locations = %+v, %v", locations, err)
	}
	secondBlob := locations[0].BlobID
	if secondBlob == firstBlob {
		secondBlob = locations[1].BlobID
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: libraryID,
		Title: "Two renditions", Editions: []storage.CreateEditionParams{{Name: "Default",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{
					{BlobID: firstBlob, Label: "Main", Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080,
						DurationMS: 60_000},
					{BlobID: secondBlob, Label: "Second", Container: "mp4", VideoCodec: "h264", Width: 1280,
						Height: 720, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	_ = graph
	return database, libraryID, []string{firstBlob, secondBlob}
}

// bindProviderCover binds a provider cover to the scene as an agent's image
// import does, and returns its asset and job.
func (scene coverScene) bindProviderCover(t *testing.T) (storage.GeneratedAsset, storage.Job) {
	t.Helper()
	ctx := context.Background()
	asset, job, _, err := scene.database.RequestThumbnail(ctx, scene.libraryID, scene.blobID, "provider-cover",
		storage.ThumbnailParameters{Width: 1280, Height: 720, RecipeVersion: "provider-scene-cover-v1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scene.database.BindAutomaticArtwork(ctx, storage.ArtworkRecipe{LibraryID: scene.libraryID,
		TargetKind: storage.ArtworkTargetScene, TargetID: scene.sceneID, Role: string(storage.ArtworkRoleCover),
		Version: "provider-scene-cover-v1", PriorityKey: "stashdb/image-1"}, asset.ID, "system:metadata-provider"); err != nil {
		t.Fatal(err)
	}
	return asset, job
}

// An agent's cover whose asset
// failed for good, with nothing re-pulling it, is no cover: the scene gets the
// frame fallback through the gate, and the automatic frame replaces the failed
// binding. While the agent's cover is being made, it still counts.
func TestAFailedProviderCoverFallsBackToTheFrame(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	asset, job := scene.bindProviderCover(t)
	if scene.needsCover(t) {
		t.Fatal("a scene whose agent cover is being made got a frame cover")
	}
	if _, err := scene.database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := scene.database.FailGeneratedAsset(ctx, asset.ID, job.ID, "media_undecodable", "broken"); err != nil {
		t.Fatal(err)
	}
	if !scene.needsCover(t) {
		t.Fatal("a scene whose agent cover failed for good got no frame fallback")
	}
	recipe, err := scene.database.ResolveArtworkRecipe(ctx, scene.libraryID, storage.ArtworkTargetScene,
		scene.sceneID, string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	frame, _, _, err := scene.database.RequestThumbnail(ctx, scene.libraryID, recipe.BlobID,
		"presentation-artwork-"+scene.sceneID, storage.ThumbnailParameters{Width: recipe.Width, Height: recipe.Height,
			TimestampMS: recipe.TimestampMS, RecipeVersion: recipe.Version})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := scene.database.BindArtwork(ctx, recipe, frame.ID, "automatic")
	if err != nil || bound.AssetID != frame.ID {
		t.Fatalf("automatic frame over a failed agent cover = %+v, %v; want the frame bound", bound, err)
	}
}

// readyCover binds a ready cover made under recipe and params to the scene,
// selected by selectedBy, and returns its asset.
func (scene coverScene) readyCover(t *testing.T, key string, params storage.ThumbnailParameters,
	recipe storage.ArtworkRecipe, selectedBy string) storage.GeneratedAsset {
	t.Helper()
	ctx := context.Background()
	asset, job, _, err := scene.database.RequestThumbnail(ctx, scene.libraryID, scene.blobID, key, params)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scene.database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := scene.database.CompleteGeneratedAsset(ctx, asset.ID, job.ID, asset.ID+".jpg", strings.Repeat("a", 64), 1); err != nil {
		t.Fatal(err)
	}
	if selectedBy == "system:metadata-provider" || strings.HasPrefix(selectedBy, "provider:") {
		_, err = scene.database.BindAutomaticArtwork(ctx, recipe, asset.ID, selectedBy)
	} else {
		_, err = scene.database.BindArtwork(ctx, recipe, asset.ID, selectedBy)
	}
	if err != nil {
		t.Fatal(err)
	}
	return asset
}

// A scene cover whose file is lost is
// recovered from where it came. The automatic frame grab goes back through
// the precedence (left stale for the walk and its gate); an agent's cover is
// re-pulled from that agent (failed, and its discovery due now, which holds
// the frame fallback); a frame a person picked is extracted again.
func TestALostSceneCoverIsRecoveredFromWhereItCame(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	frameScene := newCoverScene(t)
	recipe, err := frameScene.database.ResolveArtworkRecipe(ctx, frameScene.libraryID, storage.ArtworkTargetScene,
		frameScene.sceneID, string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	frameParams := storage.ThumbnailParameters{Width: recipe.Width, Height: recipe.Height,
		TimestampMS: recipe.TimestampMS, RecipeVersion: recipe.Version}
	frame := frameScene.readyCover(t, "presentation-artwork-"+frameScene.sceneID, frameParams, recipe, "automatic")
	lost, err := frameScene.database.RecoverLostSceneCover(ctx, frameScene.libraryID, frame.ID)
	if err != nil || lost.Kind != "automatic" || len(lost.BlobIDs) != 1 || lost.BlobIDs[0] != frameScene.blobID {
		t.Fatalf("lost automatic frame = %+v, %v", lost, err)
	}
	if asset, err := frameScene.database.GetGeneratedAsset(ctx, frameScene.libraryID, frame.ID); err != nil ||
		asset.Status != string(storage.GeneratedAssetStale) {
		t.Fatalf("lost automatic frame asset = %+v, %v; want stale for the walk", asset, err)
	}

	agentScene := newCoverScene(t)
	provider := agentScene.provider(t, "stashdb", false)
	providerRecipe := storage.ArtworkRecipe{LibraryID: agentScene.libraryID, TargetKind: storage.ArtworkTargetScene,
		TargetID: agentScene.sceneID, Role: string(storage.ArtworkRoleCover), Version: "provider-scene-cover-v1",
		PriorityKey: "stashdb/image-1"}
	agent := agentScene.readyCover(t, "provider-cover", storage.ThumbnailParameters{Width: 1280, Height: 720,
		RecipeVersion: "provider-scene-cover-v1"}, providerRecipe, "system:metadata-provider")
	lost, err = agentScene.database.RecoverLostSceneCover(ctx, agentScene.libraryID, agent.ID)
	if err != nil || lost.Kind != "agent" {
		t.Fatalf("lost agent cover = %+v, %v", lost, err)
	}
	if asset, err := agentScene.database.GetGeneratedAsset(ctx, agentScene.libraryID, agent.ID); err != nil ||
		asset.Status != string(storage.GeneratedAssetFailed) {
		t.Fatalf("lost agent cover asset = %+v, %v; want failed", asset, err)
	}
	if agentScene.needsCover(t) {
		t.Fatalf("a scene whose agent %s is re-pulling its lost cover got a frame cover", provider.Key)
	}

	chosenScene := newCoverScene(t)
	chosenRecipe, err := chosenScene.database.ResolveArtworkRecipe(ctx, chosenScene.libraryID,
		storage.ArtworkTargetScene, chosenScene.sceneID, string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	chosen := chosenScene.readyCover(t, "person-frame", storage.ThumbnailParameters{Width: chosenRecipe.Width,
		Height: chosenRecipe.Height, TimestampMS: 1234, RecipeVersion: chosenRecipe.Version}, chosenRecipe, "person")
	if lost, err := chosenScene.database.RecoverLostSceneCover(ctx, chosenScene.libraryID, chosen.ID); err != nil ||
		lost.Kind != "chosen" {
		t.Fatalf("lost chosen frame = %+v, %v; want it extracted again", lost, err)
	}
}

// A lost agent cover is re-pulled even
// when its provider already has a recurring refresh target for the scene,
// and even when that provider refreshes only on interest. The re-pull is kept
// as an intent on the target: the scene waits for it, and the target is due
// now, without losing the recurring refresh.
func TestARecurringTargetKeepsALostAgentCoversRepull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	created, err := scene.database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: scene.libraryID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataStashBoxPluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://stashdb.example/graphql",
		HostApprovals: []string{"stashdb.example"}, ImageHosts: []string{"images.stashdb.example"},
		AllowedFields: []string{"external_alias", "scene_image_set"}, RequestBudget: 25,
		RefreshPolicy: storage.MetadataRefreshPolicyOnInterest})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := scene.database.UpdateMetadataProviderPolicy(ctx, created.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	later := time.Now().UTC().Add(48 * time.Hour)
	if err := storage.EnrollRefreshTargetForTest(scene.database, provider.ID, scene.libraryID, scene.sceneID,
		"recurring", later); err != nil {
		t.Fatal(err)
	}
	agent := scene.readyCover(t, "provider-cover", storage.ThumbnailParameters{Width: 1280, Height: 720,
		RecipeVersion: "provider-scene-cover-v1"}, storage.ArtworkRecipe{LibraryID: scene.libraryID,
		TargetKind: storage.ArtworkTargetScene, TargetID: scene.sceneID, Role: string(storage.ArtworkRoleCover),
		Version: "provider-scene-cover-v1", PriorityKey: "stashdb/image-1"}, "system:metadata-provider")
	if lost, err := scene.database.RecoverLostSceneCover(ctx, scene.libraryID, agent.ID); err != nil || lost.Kind != "agent" {
		t.Fatalf("lost agent cover = %+v, %v", lost, err)
	}
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover while its agent's re-pull waits on a recurring target")
	}
	due, err := scene.database.ListDueMetadataProviderRefreshTargetsFor(ctx, time.Now().UTC().Add(time.Second), 10, false)
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, target := range due {
		listed = listed || (target.ProviderID == provider.ID && target.EntityID == scene.sceneID)
	}
	if !listed {
		t.Fatalf("due targets = %+v; want the on-interest provider's re-pull due now", due)
	}
}

// A lost local-NFO cover is re-read
// from the NFO's poster, its source file, keeping its provenance: the same
// asset and binding. Only once that source is gone does the cover drop back
// through the precedence and the gate.
func TestALostNFOCoverIsReadAgainFromItsPoster(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	nfoRecipe := storage.ArtworkRecipe{LibraryID: scene.libraryID, TargetKind: storage.ArtworkTargetScene,
		TargetID: scene.sceneID, Role: string(storage.ArtworkRoleCover), Version: "provider-scene-cover-v1",
		PriorityKey: "local-nfo/" + scene.blobID}
	nfo := scene.readyCover(t, "local-nfo-poster", storage.ThumbnailParameters{Width: 1280, Height: 720,
		RecipeVersion: "provider-scene-cover-v1"}, nfoRecipe, "provider:local-nfo")
	lost, err := scene.database.RecoverLostSceneCover(ctx, scene.libraryID, nfo.ID)
	if err != nil || lost.Kind != "nfo" {
		t.Fatalf("lost NFO cover = %+v, %v; want it read again from its poster", lost, err)
	}
	if artwork, err := scene.database.GetArtwork(ctx, scene.libraryID, storage.ArtworkTargetScene, scene.sceneID,
		string(storage.ArtworkRoleCover)); err != nil || artwork.AssetID != nfo.ID {
		t.Fatalf("cover after the NFO recovery = %+v, %v; want the NFO's binding kept", artwork, err)
	}
	// The NFO's binding stays the scene's cover while it is re-read,
	// never failed in between, so no frame takes its place.
	if asset, err := scene.database.GetGeneratedAsset(ctx, scene.libraryID, nfo.ID); err != nil ||
		asset.Status == string(storage.GeneratedAssetFailed) {
		t.Fatalf("NFO cover being re-read = %+v, %v; want it kept, not failed", asset, err)
	}
	if scene.needsCover(t) {
		t.Fatal("a scene whose NFO cover is being re-read got a frame cover")
	}

	gone := newCoverScene(t)
	goneRecipe := nfoRecipe
	goneRecipe.LibraryID, goneRecipe.TargetID, goneRecipe.PriorityKey = gone.libraryID, gone.sceneID, "local-nfo/"+gone.blobID
	poster := gone.readyCover(t, "local-nfo-poster", storage.ThumbnailParameters{Width: 1280, Height: 720,
		RecipeVersion: "provider-scene-cover-v1"}, goneRecipe, "provider:local-nfo")
	locations, err := gone.database.ListFileLocations(ctx, gone.libraryID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations = %+v, %v", locations, err)
	}
	source, err := gone.database.GetLibrarySource(ctx, locations[0].SourceID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gone.database.UpdateLibrarySource(ctx, source.ID, storage.CreateLibrarySourceParams{
		LibraryID: gone.libraryID, Name: source.Name, Kind: source.Kind, Locator: source.Locator, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if lost, err := gone.database.RecoverLostSceneCover(ctx, gone.libraryID, poster.ID); err != nil || lost.Kind != "agent" {
		t.Fatalf("lost NFO cover with its poster gone = %+v, %v; want it failed for the precedence", lost, err)
	}
	if asset, err := gone.database.GetGeneratedAsset(ctx, gone.libraryID, poster.ID); err != nil ||
		asset.Status != string(storage.GeneratedAssetFailed) {
		t.Fatalf("NFO cover with its poster gone = %+v, %v; want failed", asset, err)
	}
}

// The pHash hold follows fingerprint
// recovery's own policy. A failure recovery still repairs (an operational
// one, past six attempts) keeps the scene waiting; only one recovery never
// repairs ends the wait.
func TestThePHashHoldEndsOnlyWhereFingerprintRecoveryGivesUp(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	scene.provider(t, "stashdb", true)
	asset, job, _, err := scene.database.RequestSeekAsset(ctx, scene.libraryID, scene.blobID, "phash",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: scene.rendition,
			IntervalMS: 10_000})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scene.database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := scene.database.FailGeneratedAsset(ctx, asset.ID, job.ID, "generation_timeout", "timed out"); err != nil {
		t.Fatal(err)
	}
	if !storage.FingerprintFailureRepairable("generation_timeout") {
		t.Fatal("the fixture's failure must be one recovery repairs")
	}
	if err := storage.SetAssetAttemptCountForTest(scene.database, asset.ID, 7); err != nil {
		t.Fatal(err)
	}
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover while fingerprint recovery still repairs its pHash")
	}
}

// The pHash hold ends at any usable
// pHash, the one discovery and refresh already match with, not only the
// preferred recipe's: a library hashed under an older recipe is not held
// until its slowest upgrade lane reaches each blob.
func TestAnOlderUsablePHashEndsThePHashHold(t *testing.T) {
	t.Parallel()
	scene := newCoverScene(t)
	scene.provider(t, "stashdb", true)
	if err := storage.StorePHashVersionForTest(scene.database, scene.blobID, storage.FingerprintPHashVersionStashV0311); err != nil {
		t.Fatal(err)
	}
	if !scene.needsCover(t) {
		t.Fatal("a scene with a usable older pHash still waits for the preferred recipe's")
	}
}

// A first pHash enrolls one more
// discovery only for a scene the provider has not matched; a matched scene
// (the provider's alias) waits for no pHash.
func TestAMatchedSceneDoesNotWaitForAPHash(t *testing.T) {
	t.Parallel()
	scene := newCoverScene(t)
	scene.provider(t, "stashdb", true)
	if err := storage.AliasSceneForTest(scene.database, scene.sceneID, "stash-box:stashdb.org:scene", "remote-1"); err != nil {
		t.Fatal(err)
	}
	if !scene.needsCover(t) {
		t.Fatal("a scene the provider already matched waits for a pHash that enrolls no search")
	}
}

// The walk queues a frame cover
// before it binds it, so the claim must recognize the frame by its recipe
// and its blob's scene, not only by a binding: claimed while an agent cover
// may still come, an unbound scene-cover-v1 job is held.
func TestTheClaimHoldsAnUnboundFrameCover(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", false)
	if err := storage.EnrollSceneDiscoveryForTest(scene.database, provider.ID, scene.libraryID, scene.sceneID); err != nil {
		t.Fatal(err)
	}
	recipe, err := scene.database.ResolveArtworkRecipe(ctx, scene.libraryID, storage.ArtworkTargetScene, scene.sceneID,
		string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	frame, job, _, err := scene.database.RequestThumbnail(ctx, scene.libraryID, recipe.BlobID,
		"presentation-artwork-"+scene.sceneID, storage.ThumbnailParameters{Width: recipe.Width, Height: recipe.Height,
			TimestampMS: recipe.TimestampMS, RecipeVersion: recipe.Version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scene.database.ClaimJob(ctx, job.ID, "worker", time.Minute); !errors.Is(err, storage.ErrSceneCoverAwaited) {
		t.Fatalf("claim of an unbound frame cover = %v; want it held", err)
	}
	if asset, err := scene.database.GetGeneratedAsset(ctx, scene.libraryID, frame.ID); err != nil ||
		asset.Status != string(storage.GeneratedAssetStale) {
		t.Fatalf("held unbound frame = %+v, %v; want stale", asset, err)
	}
}

// One active metadata job whose request is
// not a JSON document never aborts the reconcile (or its migration): it is
// skipped and counted, and every valid discovery job still gets its run.
func TestReconcileSkipsAnInvalidJobRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", false)
	create := func(key, request string) storage.Job {
		t.Helper()
		job, _, err := scene.database.CreateJob(ctx, storage.CreateJobParams{LibraryID: scene.libraryID,
			Type: storage.JobTypeMetadataProvider, IdempotencyKey: key, MaxAttempts: 3, ProgressTotal: 1,
			ProgressUnit: "entity", RequestJSON: []byte(`{}`)})
		if err != nil {
			t.Fatal(err)
		}
		if err := storage.BreakJobRequestForTest(scene.database, job.ID, request); err != nil {
			t.Fatal(err)
		}
		return job
	}
	create("broken", `{"providerId": not json`)
	create("discovery", `{"providerId":"`+provider.ID+`","entityId":"`+scene.sceneID+
		`","actor":"system:stash-migration-discovery","purpose":"discovery"}`)
	recorded, skipped, err := scene.database.ReconcileSceneDiscoveryRuns(ctx)
	if err != nil || recorded != 1 || skipped != 1 {
		t.Fatalf("reconcile = %d recorded, %d skipped, %v; want the valid run recorded and the broken request skipped",
			recorded, skipped, err)
	}
	if scene.needsCover(t) {
		t.Fatal("a scene got a frame cover while its reconciled discovery run is queued")
	}
}

// With a provider that matches
// fingerprints, a recurring refresh waits for a usable pHash, but a lost
// agent cover's re-pull on that target does not: it is due at once, so the
// re-pull never waits while the frame would not.
func TestARepullIsDueWithoutWaitingForAPHash(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", true)
	if err := storage.EnrollRefreshTargetForTest(scene.database, provider.ID, scene.libraryID, scene.sceneID,
		"recurring", time.Now().UTC().Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	agent := scene.readyCover(t, "provider-cover", storage.ThumbnailParameters{Width: 1280, Height: 720,
		RecipeVersion: "provider-scene-cover-v1"}, storage.ArtworkRecipe{LibraryID: scene.libraryID,
		TargetKind: storage.ArtworkTargetScene, TargetID: scene.sceneID, Role: string(storage.ArtworkRoleCover),
		Version: "provider-scene-cover-v1", PriorityKey: "stashdb/image-1"}, "system:metadata-provider")
	if _, err := scene.database.RecoverLostSceneCover(ctx, scene.libraryID, agent.ID); err != nil {
		t.Fatal(err)
	}
	due, err := scene.database.ListDueMetadataProviderRefreshTargetsFor(ctx, time.Now().UTC().Add(time.Second), 10, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range due {
		if target.ProviderID == provider.ID && target.EntityID == scene.sceneID && target.CoverRepull {
			return
		}
	}
	t.Fatalf("due targets = %+v; want the fingerprint provider's re-pull due without a pHash", due)
}

// A frame-cover gate that cannot be read
// never fails a job. A job that is no scene-cover-v1 frame never depends on
// the gate and is claimed; a frame-cover job is not claimed yet and stays
// queued, to be tried again, never made while the gate is unknown.
func TestAGateErrorNeverFailsAJob(t *testing.T) {
	ctx := context.Background()
	scene := newCoverScene(t)
	_, preview, _, err := scene.database.RequestSeekAsset(ctx, scene.libraryID, scene.blobID, "preview",
		storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: scene.rendition, Width: 320,
			Height: 180, DurationMS: 10_000})
	if err != nil {
		t.Fatal(err)
	}
	recipe, err := scene.database.ResolveArtworkRecipe(ctx, scene.libraryID, storage.ArtworkTargetScene, scene.sceneID,
		string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	_, frame, _, err := scene.database.RequestThumbnail(ctx, scene.libraryID, recipe.BlobID, "presentation-artwork-"+scene.sceneID,
		storage.ThumbnailParameters{Width: recipe.Width, Height: recipe.Height, TimestampMS: recipe.TimestampMS,
			RecipeVersion: recipe.Version})
	if err != nil {
		t.Fatal(err)
	}
	reset := storage.SetSceneCoverGateFaultForTest(errors.New("gate unavailable"))
	defer reset()
	if claimed, err := scene.database.ClaimJob(ctx, preview.ID, "worker", time.Minute); err != nil ||
		claimed.Status != storage.JobRunning {
		t.Fatalf("preview claim with the gate unreadable = %+v, %v; want it claimed", claimed, err)
	}
	if _, err := scene.database.ClaimJob(ctx, frame.ID, "worker", time.Minute); !errors.Is(err, storage.ErrClaimDeferred) {
		t.Fatalf("frame claim with the gate unreadable = %v; want it deferred", err)
	}
	if queued, err := scene.database.GetJob(ctx, scene.libraryID, frame.ID); err != nil || queued.Status != storage.JobQueued {
		t.Fatalf("frame job after a deferred claim = %+v, %v; want it still queued", queued, err)
	}
}

// An older server can queue a scene's
// discovery and clear its target after a walk pass reconciled runs. The
// claim reads active discovery jobs itself, so it holds the frame without a
// recorded run.
func TestTheClaimHoldsAFrameForAnUnrecordedDiscoveryJob(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	scene := newCoverScene(t)
	provider := scene.provider(t, "stashdb", false)
	request := `{"providerId":"` + provider.ID + `","entityId":"` + scene.sceneID +
		`","actor":"system:stash-migration-discovery","purpose":"discovery","kind":"scene"}`
	if _, _, err := scene.database.CreateJob(ctx, storage.CreateJobParams{LibraryID: scene.libraryID,
		Type: storage.JobTypeMetadataProvider, IdempotencyKey: "older-server-discovery", MaxAttempts: 3,
		ProgressTotal: 1, ProgressUnit: "entity", RequestJSON: []byte(request)}); err != nil {
		t.Fatal(err)
	}
	recipe, err := scene.database.ResolveArtworkRecipe(ctx, scene.libraryID, storage.ArtworkTargetScene, scene.sceneID,
		string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	frame, job, _, err := scene.database.RequestThumbnail(ctx, scene.libraryID, recipe.BlobID,
		"presentation-artwork-"+scene.sceneID, storage.ThumbnailParameters{Width: recipe.Width, Height: recipe.Height,
			TimestampMS: recipe.TimestampMS, RecipeVersion: recipe.Version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := scene.database.BindArtwork(ctx, recipe, frame.ID, "automatic"); err != nil {
		t.Fatal(err)
	}
	if _, err := scene.database.ClaimJob(ctx, job.ID, "worker", time.Minute); !errors.Is(err, storage.ErrSceneCoverAwaited) {
		t.Fatalf("claim of a frame while an unrecorded discovery job is queued = %v; want it held", err)
	}
}
