package storage_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestThumbnailRequestsAreIdempotentAndParameterVersioned(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	databasePath := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: databasePath})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Generated assets"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Media", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	digest := sha256.Sum256([]byte("thumbnail source"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: library.ID, SourceID: source.ID, RelativePath: "scene.mp4",
		SHA256: hex.EncodeToString(digest[:]), Size: 16, ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("record source: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list source location: %#v, %v", locations, err)
	}

	params := storage.ThumbnailParameters{Width: 640, Height: 360, TimestampMS: 1250}
	first, firstJob, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "thumb-1", params)
	if err != nil || !created {
		t.Fatalf("request thumbnail: %#v, %#v, %v, %v", first, firstJob, created, err)
	}
	listedJobs, err := database.ListJobs(ctx, storage.ListJobsParams{LibraryID: library.ID, Limit: 20})
	if err != nil || len(listedJobs) != 1 || listedJobs[0].AssetType != "thumbnail" {
		t.Fatalf("queued job lacks workload: %+v %v", listedJobs, err)
	}
	read, err := database.GetJob(ctx, library.ID, firstJob.ID)
	if err != nil || read.AssetType != "thumbnail" {
		t.Fatalf("job detail lacks workload: %+v %v", read, err)
	}
	again, againJob, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "thumb-2", params)
	if err != nil || created || again.ID != first.ID || againJob.ID != firstJob.ID {
		t.Fatalf("identical identity was not idempotent: %#v, %#v, %v, %v", again, againJob, created, err)
	}
	changed, changedJob, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "thumb-3", storage.ThumbnailParameters{
		Width: 1280, Height: 720, TimestampMS: 1250,
	})
	if err != nil || !created || changed.ID == first.ID || changed.IdentityDigest == first.IdentityDigest {
		t.Fatalf("changed parameters did not create a new identity: %#v, %v, %v", changed, created, err)
	}
	versioned, _, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "thumb-recipe-v2",
		storage.ThumbnailParameters{Width: 640, Height: 360, TimestampMS: 1250, RecipeVersion: "scene-cover-v2"})
	if err != nil || !created || versioned.ID == first.ID || versioned.IdentityDigest == first.IdentityDigest {
		t.Fatalf("changed artwork recipe version did not create a new identity: %#v, %v, %v", versioned, created, err)
	}
	longKeyAsset, _, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID,
		strings.Repeat("k", 128), storage.ThumbnailParameters{Width: 1920, Height: 1080, TimestampMS: 1250})
	if err != nil || !created || longKeyAsset.ID == "" {
		t.Fatalf("public 128-character idempotency key was rejected: %#v, %v, %v", longKeyAsset, created, err)
	}
	clip, clipJob, created, err := database.RequestClip(ctx, library.ID, locations[0].BlobID, "clip-1",
		storage.ClipParameters{Width: 640, Height: 360, StartMS: 0, DurationMS: 2000})
	if err != nil || !created || clip.Type != "clip" || clip.JobID != clipJob.ID {
		t.Fatalf("request clip: %#v, %#v, %v, %v", clip, clipJob, created, err)
	}
	if _, _, _, err := database.RequestClip(ctx, library.ID, locations[0].BlobID, "clip-too-small",
		storage.ClipParameters{Width: 1, Height: 1, DurationMS: 2000}); !errors.Is(err, storage.ErrGeneratedAssetInvalid) {
		t.Fatalf("unencodable clip dimensions were accepted: %v", err)
	}
	againClip, againClipJob, created, err := database.RequestClip(ctx, library.ID, locations[0].BlobID,
		"clip-2", storage.ClipParameters{Width: 640, Height: 360, StartMS: 0, DurationMS: 2000})
	if err != nil || created || againClip.ID != clip.ID || againClipJob.ID != clipJob.ID {
		t.Fatalf("clip identity was not idempotent: %#v, %#v, %v, %v", againClip, againClipJob, created, err)
	}

	listed, err := database.ListGeneratedAssets(ctx, library.ID, storage.GeneratedAssetPending, 10)
	if err != nil || len(listed) != 5 {
		t.Fatalf("list pending generated assets: %#v, %v", listed, err)
	}
	cancelledJob, err := database.RequestJobCancellation(ctx, library.ID, changedJob.ID)
	if err != nil || cancelledJob.Status != storage.JobCancelled {
		t.Fatalf("cancel queued generated asset job: %#v, %v", cancelledJob, err)
	}
	cancelledBeforeClaim, err := database.GetGeneratedAsset(ctx, library.ID, changed.ID)
	if err != nil || cancelledBeforeClaim.Status != string(storage.GeneratedAssetFailed) || cancelledBeforeClaim.Error.Code != "cancelled" {
		t.Fatalf("queued cancellation stranded generated asset: %#v, %v", cancelledBeforeClaim, err)
	}
	if regenerated, _, created, err := database.RegenerateThumbnail(ctx, library.ID, changed.ID, "queued-cancel-retry", false); err != nil || !created || regenerated.Status != string(storage.GeneratedAssetPending) {
		t.Fatalf("queued-canceled asset was not retryable: %#v, %v, %v", regenerated, created, err)
	}

	type requestResult struct {
		asset storage.GeneratedAsset
		job   storage.Job
		made  bool
		err   error
	}
	results := make(chan requestResult, 8)
	secondDatabase, err := storage.Open(ctx, storage.Config{DSN: databasePath})
	if err != nil {
		t.Fatalf("open concurrent database connection: %v", err)
	}
	t.Cleanup(func() { _ = secondDatabase.Close() })
	databases := []*storage.Database{database, secondDatabase}
	var group sync.WaitGroup
	for index := 0; index < 8; index++ {
		group.Add(1)
		go func(index int) {
			defer group.Done()
			asset, job, made, requestErr := databases[index%len(databases)].RequestThumbnail(ctx, library.ID, locations[0].BlobID,
				fmt.Sprintf("concurrent-%d", index), storage.ThumbnailParameters{Width: 800, Height: 450, TimestampMS: 1250})
			results <- requestResult{asset: asset, job: job, made: made, err: requestErr}
		}(index)
	}
	group.Wait()
	close(results)
	var concurrentAssetID, concurrentJobID string
	createdCount := 0
	for result := range results {
		if result.err != nil {
			t.Fatalf("concurrent idempotent request failed: %v", result.err)
		}
		if result.made {
			createdCount++
		}
		if concurrentAssetID == "" {
			concurrentAssetID, concurrentJobID = result.asset.ID, result.job.ID
		}
		if result.asset.ID != concurrentAssetID || result.job.ID != concurrentJobID {
			t.Fatalf("concurrent requests diverged: %#v", result)
		}
	}
	if createdCount != 1 {
		t.Fatalf("concurrent requests created %d identities", createdCount)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, first.ID, firstJob.ID); err != nil {
		t.Fatalf("claim cancelable thumbnail: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, first.ID, firstJob.ID, "nvidia", "nvidia:gpu-0:thumbnail:test"); err != nil {
		t.Fatalf("start cancelable hardware attempt: %v", err)
	}
	if err := database.CancelGeneratedAsset(ctx, first.ID, firstJob.ID); err != nil {
		t.Fatalf("cancel thumbnail: %v", err)
	}
	cancelled, err := database.GetGeneratedAsset(ctx, library.ID, first.ID)
	if err != nil || cancelled.Status != string(storage.GeneratedAssetFailed) || cancelled.Error.Code != "cancelled" {
		t.Fatalf("canceled thumbnail was not left retryable: %#v, %v", cancelled, err)
	}
	retrying, retryJob, created, err := database.RegenerateThumbnail(ctx, library.ID, first.ID, strings.Repeat("r", 128), false)
	if err != nil || !created || retrying.Status != string(storage.GeneratedAssetPending) {
		t.Fatalf("canceled thumbnail could not be regenerated: %#v, %#v, %v, %v", retrying, retryJob, created, err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, first.ID, retryJob.ID); err != nil {
		t.Fatalf("claim retried thumbnail: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, first.ID, retryJob.ID, "software", "software:default:thumbnail:unprobed"); err != nil {
		t.Fatalf("start software retry: %v", err)
	}
	if err := database.FailGeneratedAsset(ctx, first.ID, retryJob.ID, "software_generation_failed", "Generation failed."); err != nil {
		t.Fatalf("fail software retry: %v", err)
	}
	attempts, err := database.ListGeneratedAssetAttempts(ctx, library.ID, first.ID)
	if err != nil || len(attempts) != 2 || attempts[0].Status != "cancelled" || attempts[0].Executor != "nvidia" ||
		attempts[1].Status != string(storage.GeneratedAssetFailed) || attempts[1].Executor != "software" {
		t.Fatalf("failure/retry history was not retained: %#v, %v", attempts, err)
	}
}

func TestRunnableGeneratedAssetJobsCanBeAdmittedByWorkerLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Asset lanes"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	digest := sha256.Sum256([]byte("lane source"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 11,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatalf("record source: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list source location: %#v, %v", locations, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID,
		Title: "Lane fixture", Editions: []storage.CreateEditionParams{{Name: "Default",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Main",
					Container: "mp4", VideoCodec: "h264", Width: 640, Height: 360, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatalf("create scene graph: %v", err)
	}
	renditionID := graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	_, fingerprintJob, created, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID,
		"fingerprint-first", storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
			RenditionID: renditionID, IntervalMS: 10_000})
	if err != nil || !created {
		t.Fatalf("request fingerprint: %#v, %v, %v", fingerprintJob, created, err)
	}
	obsoleteAsset, obsoleteJob, created, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID,
		"older-fingerprint", storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
			RenditionID: renditionID, IntervalMS: 20_000})
	if err != nil || !created {
		t.Fatalf("request older fingerprint identity: %#v, %v, %v", obsoleteJob, created, err)
	}
	_, interactiveJob, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID,
		"interactive-second", storage.ThumbnailParameters{Width: 320, Height: 180})
	if err != nil || !created {
		t.Fatalf("request interactive thumbnail: %#v, %v, %v", interactiveJob, created, err)
	}
	_, spriteJob, created, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID,
		"sprite-before-artwork", storage.SeekAssetParameters{Kind: storage.SeekAssetSprite,
			RenditionID: renditionID, Width: 160, Height: 90, IntervalMS: 10_000, Columns: 3, Rows: 2})
	if err != nil || !created {
		t.Fatalf("request sprite: %#v, %v, %v", spriteJob, created, err)
	}
	artworkAsset, artworkJob, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID,
		"artwork-second", storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-studio-logo-v1"})
	if err != nil || !created {
		t.Fatalf("request artwork: %#v, %v, %v", artworkJob, created, err)
	}

	background, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneArtwork, 10)
	// The sprite decodes a whole video, so it waits in its own lane instead.
	if err != nil || len(background) != 1 || background[0].ID != artworkJob.ID {
		t.Fatalf("background admission included the wrong jobs: %#v, %v", background, err)
	}
	_, unselectedPortraitJob, _, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID,
		"unselected-portrait", storage.ThumbnailParameters{Width: 320, Height: 320, RecipeVersion: "provider-portrait-v1"})
	if err != nil {
		t.Fatal(err)
	}
	portraitAsset, portraitJob, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID,
		"performer-portrait", storage.ThumbnailParameters{Width: 640, Height: 640, RecipeVersion: "provider-portrait-v1"})
	if err != nil || !created {
		t.Fatalf("request performer portrait: %#v %v %v", portraitJob, created, err)
	}
	person, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Portrait priority",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindArtwork(ctx, storage.ArtworkRecipe{LibraryID: library.ID,
		TargetKind: storage.ArtworkTargetPerformer, TargetID: person.ID, Role: "portrait", Version: "provider-portrait-v1"},
		portraitAsset.ID, "automatic"); err != nil {
		t.Fatal(err)
	}
	if others, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 10); err != nil || len(others) != 0 {
		t.Fatalf("provider artwork duplicated in video backlog: %#v %v", others, err)
	}
	first, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneArtwork, 1)
	if err != nil || len(first) != 1 || first[0].ID != portraitJob.ID {
		t.Fatalf("portrait was buried behind older background artwork: %#v %v", first, err)
	}
	if _, err := database.ClaimJob(ctx, portraitJob.ID, "portrait-worker", time.Minute); err != nil {
		t.Fatal(err)
	}
	remaining, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneArtwork, 10)
	if err != nil || len(remaining) != 2 || remaining[0].ID != artworkJob.ID || remaining[1].ID != unselectedPortraitJob.ID {
		t.Fatalf("unselected portraits did not retain normal background ordering: %#v %v", remaining, err)
	}
	cover, coverJob, _, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "selected-cover", storage.ThumbnailParameters{Width: 640, Height: 360, RecipeVersion: "provider-scene-cover-v1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.BindArtwork(ctx, storage.ArtworkRecipe{LibraryID: library.ID, TargetKind: storage.ArtworkTargetScene, TargetID: graph.Scene.ID, Role: "cover", Version: "provider-scene-cover-v1"}, cover.ID, "automatic"); err != nil {
		t.Fatal(err)
	}
	next, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneArtwork, 1)
	if err != nil || len(next) != 1 || next[0].ID != coverJob.ID {
		t.Fatalf("selected cover behind unselected artwork: %v %v", next, err)
	}
	sprites, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneSprite, 10)
	if err != nil || len(sprites) != 1 || sprites[0].ID != spriteJob.ID {
		t.Fatalf("sprite admission included the wrong jobs: %#v, %v", sprites, err)
	}
	fingerprints, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneFingerprint, 10)
	if err != nil || len(fingerprints) != 2 || fingerprints[0].ID != fingerprintJob.ID || fingerprints[1].ID != obsoleteJob.ID {
		t.Fatalf("fingerprint admission included the wrong jobs: %#v, %v", fingerprints, err)
	}
	interactive, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneInteractive, 10)
	if err != nil || len(interactive) != 1 || interactive[0].ID != interactiveJob.ID {
		t.Fatalf("interactive admission included the wrong jobs: %#v, %v", interactive, err)
	}

	promotedAsset, promotedJob, created, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID,
		"force-scene-fingerprint:scene-1", storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
			RenditionID: renditionID, IntervalMS: 10_000, Interactive: true})
	if err != nil || !created || promotedAsset.JobID == fingerprintJob.ID || promotedJob.ID == fingerprintJob.ID ||
		!strings.Contains(string(promotedJob.RequestJSON), `"interactive":true`) {
		t.Fatalf("interactive request did not replace queued fingerprint: asset=%#v job=%#v created=%v err=%v",
			promotedAsset, promotedJob, created, err)
	}
	replacedJob, err := database.GetJob(ctx, library.ID, fingerprintJob.ID)
	if err != nil || replacedJob.Status != storage.JobCancelled || replacedJob.Error.Code != "reprioritized" {
		t.Fatalf("background fingerprint was not superseded safely: %#v, %v", replacedJob, err)
	}
	replacedEvents, err := database.ListJobEvents(ctx, library.ID, fingerprintJob.ID, 0, 10)
	if err != nil || len(replacedEvents) == 0 || replacedEvents[len(replacedEvents)-1].Type != "cancelled" ||
		replacedEvents[len(replacedEvents)-1].Status != storage.JobCancelled {
		t.Fatalf("reprioritized fingerprint did not emit a terminal event: %#v, %v", replacedEvents, err)
	}
	obsoleteJob, err = database.GetJob(ctx, library.ID, obsoleteJob.ID)
	obsoleteAsset, assetErr := database.GetGeneratedAsset(ctx, library.ID, obsoleteAsset.ID)
	if err != nil || assetErr != nil || obsoleteJob.Status != storage.JobCancelled ||
		obsoleteAsset.Status != string(storage.GeneratedAssetStale) {
		t.Fatalf("obsolete fingerprint work was not superseded: asset=%#v job=%#v errors=%v/%v",
			obsoleteAsset, obsoleteJob, assetErr, err)
	}
	obsoleteEvents, err := database.ListJobEvents(ctx, library.ID, obsoleteJob.ID, 0, 10)
	if err != nil || len(obsoleteEvents) == 0 || obsoleteEvents[len(obsoleteEvents)-1].Type != "cancelled" ||
		obsoleteEvents[len(obsoleteEvents)-1].Status != storage.JobCancelled {
		t.Fatalf("superseded fingerprint did not emit a terminal event: %#v, %v", obsoleteEvents, err)
	}
	fingerprints, err = database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneFingerprint, 10)
	if err != nil || len(fingerprints) != 0 {
		t.Fatalf("promoted fingerprint remained in fingerprint lane: %#v, %v", fingerprints, err)
	}
	interactive, err = database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneInteractive, 10)
	if err != nil || len(interactive) != 2 || interactive[0].ID != interactiveJob.ID || interactive[1].ID != promotedJob.ID {
		t.Fatalf("promoted fingerprint was not admitted first in interactive lane: %#v, %v", interactive, err)
	}

	promotedArtwork, promotedArtworkJob, created, err := database.RequestThumbnail(ctx, library.ID,
		locations[0].BlobID, "artwork-second", storage.ThumbnailParameters{Width: 640, Height: 640,
			RecipeVersion: "provider-studio-logo-v1", Interactive: true})
	if err != nil || !created || promotedArtwork.ID != artworkAsset.ID || promotedArtworkJob.ID == artworkJob.ID ||
		!strings.Contains(string(promotedArtworkJob.RequestJSON), `"interactive":true`) {
		t.Fatalf("interactive artwork request did not promote the existing candidate: asset=%#v job=%#v created=%v err=%v",
			promotedArtwork, promotedArtworkJob, created, err)
	}
	replacedArtworkJob, err := database.GetJob(ctx, library.ID, artworkJob.ID)
	if err != nil || replacedArtworkJob.Status != storage.JobCancelled || replacedArtworkJob.Error.Code != "reprioritized" {
		t.Fatalf("background artwork job was not safely replaced: %#v, %v", replacedArtworkJob, err)
	}
	background, err = database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneArtwork, 10)
	if err != nil || len(background) != 0 {
		t.Fatalf("promoted artwork remained in the background lane: %#v, %v", background, err)
	}
	interactive, err = database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneInteractive, 10)
	if err != nil || len(interactive) != 2 {
		t.Fatalf("artwork shared the interactive fingerprint queue: %#v %v", interactive, err)
	}
	interactive, err = database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneInteractiveArtwork, 1)
	if err != nil || len(interactive) != 1 || interactive[0].ID != promotedArtworkJob.ID {
		t.Fatalf("promoted artwork was not admitted in the interactive lane: %#v, %v", interactive, err)
	}
}

func TestSeekAssetsUseVersionedRenditionAndTimelineIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open seek asset database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Seek assets"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	digest := sha256.Sum256([]byte("seek source"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "seek.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 11,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatalf("record seek source: %v", err)
	}
	locations, _ := database.ListFileLocations(ctx, library.ID)
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID,
		Title: "Seek fixture", Editions: []storage.CreateEditionParams{{Name: "Default",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Main",
					Container: "mp4", VideoCodec: "h264", Width: 640, Height: 360, DurationMS: 60_000}}}}},
			{Name: "Alternate cut", Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Alternate timeline",
					Container: "mp4", VideoCodec: "h264", Width: 640, Height: 360, DurationMS: 55_000}}}}}}})
	if err != nil {
		t.Fatalf("create seek graph: %v", err)
	}
	rendition := graph.Editions[0].Presentations[0].Renditions[0]
	request := func(key string, params storage.SeekAssetParameters) storage.GeneratedAsset {
		t.Helper()
		asset, _, created, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID, key, params)
		if err != nil || !created {
			t.Fatalf("request %s: %#v, %v, %v", params.Kind, asset, created, err)
		}
		return asset
	}
	preview := request("preview", storage.SeekAssetParameters{Kind: storage.SeekAssetPreview,
		RenditionID: rendition.Rendition.ID, Width: 320, Height: 180, StartMS: 1_000, DurationMS: 5_000})
	sprite := request("sprite", storage.SeekAssetParameters{Kind: storage.SeekAssetSprite,
		RenditionID: rendition.Rendition.ID, Width: 160, Height: 90, IntervalMS: 10_000, Columns: 3, Rows: 2})
	if _, err := database.ClaimGeneratedAsset(ctx, sprite.ID, sprite.JobID); err != nil {
		t.Fatalf("claim sprite: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, sprite.ID, sprite.JobID, "software", "software:sprite"); err != nil {
		t.Fatalf("start sprite: %v", err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, sprite.ID, sprite.JobID, sprite.ID+".jpg", strings.Repeat("b", 64), 10); err != nil {
		t.Fatalf("complete sprite: %v", err)
	}
	vtt := request("vtt", storage.SeekAssetParameters{Kind: storage.SeekAssetVTT, RenditionID: rendition.Rendition.ID,
		SpriteAssetID: sprite.ID})
	first, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 1)
	if err != nil || len(first) != 1 || first[0].ID != vtt.JobID {
		t.Fatalf("ready sprite manifest should precede the older clip: %v, %v", first, err)
	}
	var vttParameters map[string]any
	if err := json.Unmarshal(vtt.Parameters, &vttParameters); err != nil {
		t.Fatalf("decode VTT parameters: %v", err)
	}
	if vttParameters["width"] != float64(160) || vttParameters["height"] != float64(90) ||
		vttParameters["intervalMs"] != float64(10_000) || vttParameters["columns"] != float64(3) ||
		vttParameters["rows"] != float64(2) {
		t.Fatalf("VTT timeline did not inherit its sprite geometry: %#v", vttParameters)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, vtt.ID, vtt.JobID); err != nil {
		t.Fatalf("claim VTT: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, vtt.ID, vtt.JobID, "software", "software:vtt"); err != nil {
		t.Fatalf("start VTT: %v", err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, vtt.ID, vtt.JobID, vtt.ID+".vtt", strings.Repeat("d", 64), 10); err != nil {
		t.Fatalf("complete VTT: %v", err)
	}
	_, spriteRegenerationJob, created, err := database.RegenerateThumbnail(ctx, library.ID, sprite.ID, "sprite-regenerate", false)
	if err != nil || !created {
		t.Fatalf("regenerate sprite: %v, %v", created, err)
	}
	staleVTT, err := database.GetGeneratedAsset(ctx, library.ID, vtt.ID)
	if err != nil || staleVTT.Status != string(storage.GeneratedAssetStale) {
		t.Fatalf("sprite regeneration did not stale its VTT manifest: %#v, %v", staleVTT, err)
	}
	if _, _, _, err := database.RegenerateThumbnail(ctx, library.ID, vtt.ID, "vtt-while-sprite-pending", false); !errors.Is(err, storage.ErrGeneratedAssetInvalid) {
		t.Fatalf("VTT regeneration accepted a pending sprite: %v", err)
	}
	if err := database.FailGeneratedAsset(ctx, sprite.ID, spriteRegenerationJob.ID, "generation_failed", "failed"); err != nil {
		t.Fatalf("fail regenerated sprite: %v", err)
	}
	if _, _, _, err := database.RegenerateThumbnail(ctx, library.ID, vtt.ID, "vtt-while-sprite-failed", false); !errors.Is(err, storage.ErrGeneratedAssetInvalid) {
		t.Fatalf("VTT regeneration accepted a failed sprite: %v", err)
	}
	fingerprint := request("fingerprint", storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
		RenditionID: rendition.Rendition.ID, IntervalMS: 10_000})
	heatmap := request("heatmap-one", storage.SeekAssetParameters{Kind: storage.SeekAssetHeatmap,
		RenditionID: rendition.Rendition.ID})
	alternateHeatmap := request("heatmap-alternate", storage.SeekAssetParameters{Kind: storage.SeekAssetHeatmap,
		RenditionID: graph.Editions[1].Presentations[0].Renditions[0].Rendition.ID})
	if alternateHeatmap.IdentityDigest == heatmap.IdentityDigest {
		t.Fatalf("different edition timelines shared a heatmap identity: %#v %#v", heatmap, alternateHeatmap)
	}
	if preview.GeneratorVersion != "preview-video-v2" || vtt.GeneratorVersion != "seek-vtt-v1" ||
		fingerprint.GeneratorVersion != "stash-video-phash-v2" || heatmap.GeneratorVersion != "seek-heatmap-v1" {
		t.Fatalf("seek recipes are not versioned: %#v %#v %#v %#v", preview, vtt, fingerprint, heatmap)
	}
	same, _, created, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID, "heatmap-two",
		storage.SeekAssetParameters{Kind: storage.SeekAssetHeatmap, RenditionID: rendition.Rendition.ID})
	if err != nil || created || same.IdentityDigest != heatmap.IdentityDigest {
		t.Fatalf("unchanged rendition timeline did not reuse heatmap identity: %#v, %v, %v", same, created, err)
	}
	for index := int64(0); index < 21; index++ {
		request(fmt.Sprintf("preview-history-%d", index), storage.SeekAssetParameters{Kind: storage.SeekAssetPreview,
			RenditionID: rendition.Rendition.ID, Width: 320, Height: 180, StartMS: index, DurationMS: 1_000})
	}
	manifest, err := database.ListRenditionSeekAssets(ctx, library.ID, rendition.Rendition.ID)
	if err != nil || len(manifest) != 5 {
		t.Fatalf("latest seek manifest was crowded out by preview history: %#v, %v", manifest, err)
	}
	boundaryIDs := make([]string, 500)
	for index := range boundaryIDs {
		boundaryIDs[index] = rendition.Rendition.ID
	}
	if boundary, err := database.ListRenditionsSeekAssets(ctx, library.ID, boundaryIDs); err != nil ||
		len(boundary[rendition.Rendition.ID]) != 5 {
		t.Fatalf("portable 500-rendition manifest boundary failed: %#v, %v", boundary, err)
	}
	for name, params := range map[string]storage.SeekAssetParameters{
		"oversized sprite": {Kind: storage.SeekAssetSprite, RenditionID: rendition.Rendition.ID,
			Width: 1920, Height: 1080, IntervalMS: 1_000, Columns: 20, Rows: 20},
		"preview past end": {Kind: storage.SeekAssetPreview, RenditionID: rendition.Rendition.ID,
			Width: 320, Height: 180, StartMS: 59_000, DurationMS: 5_000},
		"truncated fingerprint": {Kind: storage.SeekAssetFingerprint, RenditionID: rendition.Rendition.ID,
			IntervalMS: 1},
		"sprite duration override": {Kind: storage.SeekAssetSprite, RenditionID: rendition.Rendition.ID,
			Width: 160, Height: 90, IntervalMS: 10_000, Columns: 3, Rows: 2, DurationMS: 1_000},
		"heatmap duration override": {Kind: storage.SeekAssetHeatmap, RenditionID: rendition.Rendition.ID,
			DurationMS: 1},
	} {
		if _, _, _, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID, name, params); !errors.Is(err, storage.ErrGeneratedAssetInvalid) {
			t.Fatalf("%s was not rejected: %v", name, err)
		}
	}
}

func TestZIPMemberCanBeClaimedAsGeneratedAssetSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "ZIP assets"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	root := t.TempDir()
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Archive", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	now := time.Now().UTC()
	archiveDigest := sha256.Sum256([]byte("archive"))
	memberDigest := sha256.Sum256([]byte("member"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "gallery.zip", SHA256: hex.EncodeToString(archiveDigest[:]), Size: 100,
		ModifiedAt: now, ObservedAt: now, SkipInspection: true,
		ArchiveMembers: []storage.ObservedArchiveMember{{RelativePath: "001.jpg",
			SHA256: hex.EncodeToString(memberDigest[:]), Size: 6, Position: 0}}}}); err != nil {
		t.Fatalf("record archive: %v", err)
	}
	images, err := database.ListCatalogImages(ctx, library.ID, time.Time{}, "", 10)
	if err != nil || len(images.Items) != 1 || !images.Items[0].OriginalAvailable {
		t.Fatalf("list archive image: %#v, %v", images, err)
	}
	asset, job, created, err := database.RequestThumbnail(ctx, library.ID, images.Items[0].BlobID,
		"zip-thumbnail", storage.ThumbnailParameters{Width: 640, Height: 360})
	if err != nil || !created {
		t.Fatalf("request archive thumbnail: %#v, %#v, %v", asset, job, err)
	}
	work, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID)
	if err != nil || len(work.Locations) != 1 || work.Locations[0].ArchiveMemberPath != "001.jpg" ||
		work.Locations[0].RelativePath != "gallery.zip" {
		t.Fatalf("claim archive thumbnail: %#v, %v", work, err)
	}
	if _, err := database.UpdateLibrarySource(ctx, source.ID, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: source.Name, Kind: source.Kind, Locator: source.Locator, Enabled: false}); err != nil {
		t.Fatalf("disable archive source: %v", err)
	}
	images, err = database.ListCatalogImages(ctx, library.ID, time.Time{}, "", 10)
	if err != nil || len(images.Items) != 1 || images.Items[0].OriginalAvailable {
		t.Fatalf("disabled archive source remained available: %#v, %v", images, err)
	}
	if _, err := database.ResolveImageOriginal(ctx, library.ID, images.Items[0].ID); !errors.Is(err, storage.ErrImageOriginalNotFound) {
		t.Fatalf("disabled archive original remained resolvable: %v", err)
	}
	if _, _, _, err := database.RequestClip(ctx, library.ID, images.Items[0].BlobID, "disabled-clip",
		storage.ClipParameters{Width: 640, Height: 360, DurationMS: 2000}); !errors.Is(err, storage.ErrGeneratedAssetNotFound) {
		t.Fatalf("disabled archive source accepted a derivative: %v", err)
	}
}

func TestThumbnailIdentityIsScopedToItsLibrary(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	digest := sha256.Sum256([]byte("shared exact bytes"))
	var assetIDs []string
	for _, name := range []string{"Library A", "Library B"} {
		library, createErr := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: name})
		if createErr != nil {
			t.Fatalf("create %s: %v", name, createErr)
		}
		source, createErr := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
			LibraryID: library.ID, Name: name + " media", Kind: storage.LibrarySourceKindFilesystem,
			Locator: t.TempDir(), Enabled: true,
		})
		if createErr != nil {
			t.Fatalf("create source for %s: %v", name, createErr)
		}
		now := time.Now().UTC()
		if commitErr := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID,
			SourceID: source.ID, RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 18,
			ModifiedAt: now, ObservedAt: now}}); commitErr != nil {
			t.Fatalf("record source for %s: %v", name, commitErr)
		}
		locations, listErr := database.ListFileLocations(ctx, library.ID)
		if listErr != nil || len(locations) != 1 {
			t.Fatalf("list source for %s: %#v, %v", name, locations, listErr)
		}
		asset, job, created, requestErr := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID,
			"shared-request", storage.ThumbnailParameters{Width: 640, Height: 360})
		if requestErr != nil || !created || asset.LibraryID != library.ID || job.LibraryID != library.ID {
			t.Fatalf("request thumbnail for %s: %#v, %#v, %v, %v", name, asset, job, created, requestErr)
		}
		assetIDs = append(assetIDs, asset.ID)
	}
	if assetIDs[0] == assetIDs[1] {
		t.Fatal("two libraries shared one generated asset record")
	}
}

func TestGeneratedAssetBecomesStaleWhenItsLastSourceLocationChangesBytes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Stale generated assets"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Media", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	now := time.Now().UTC()
	oldDigest := sha256.Sum256([]byte("old bytes"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(oldDigest[:]), Size: 9, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("record old source bytes: %v", err)
	}
	locations, _ := database.ListFileLocations(ctx, library.ID)
	asset, job, _, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "stale-1",
		storage.ThumbnailParameters{Width: 320, Height: 180})
	if err != nil {
		t.Fatalf("request thumbnail: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatalf("claim thumbnail: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, job.ID, "software", "software:default:thumbnail:unprobed"); err != nil {
		t.Fatalf("start thumbnail attempt: %v", err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, asset.ID, job.ID, asset.ID+".jpg", strings.Repeat("a", 64), 10); err != nil {
		t.Fatalf("complete thumbnail: %v", err)
	}
	newDigest := sha256.Sum256([]byte("new bytes"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(newDigest[:]), Size: 9,
		ModifiedAt: now.Add(time.Second), ObservedAt: now.Add(time.Second)}}); err != nil {
		t.Fatalf("record replacement source bytes: %v", err)
	}
	stale, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	if err != nil || stale.Status != string(storage.GeneratedAssetStale) || stale.StaleAt == nil {
		t.Fatalf("source-byte replacement did not stale generated asset: %#v, %v", stale, err)
	}
}

func TestAbandonedGeneratedAssetJobReturnsAssetToPendingWithAttemptHistory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Recover generated assets"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Media", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	now := time.Now().UTC()
	digest := sha256.Sum256([]byte("recover bytes"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 13, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("record source bytes: %v", err)
	}
	locations, _ := database.ListFileLocations(ctx, library.ID)
	asset, queued, _, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "recover-1",
		storage.ThumbnailParameters{Width: 320, Height: 180})
	if err != nil {
		t.Fatalf("request thumbnail: %v", err)
	}
	claimed, err := database.ClaimJob(ctx, queued.ID, "worker-before-restart", time.Second)
	if err != nil {
		t.Fatalf("claim generated asset job: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, claimed.ID); err != nil {
		t.Fatalf("claim generated asset: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, asset.ID, claimed.ID, "software", "software:default:thumbnail:unprobed"); err != nil {
		t.Fatalf("start generated asset attempt: %v", err)
	}
	recovered, err := database.RecoverAbandonedJobs(ctx, now.Add(time.Minute), 10)
	if err != nil || len(recovered) != 1 || recovered[0].Status != storage.JobQueued {
		t.Fatalf("recover abandoned generated asset job: %#v, %v", recovered, err)
	}
	pending, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	if err != nil || pending.Status != string(storage.GeneratedAssetPending) {
		t.Fatalf("asset was not made retryable: %#v, %v", pending, err)
	}
	attempts, err := database.ListGeneratedAssetAttempts(ctx, library.ID, asset.ID)
	if err != nil || len(attempts) != 1 || attempts[0].Status != "failed" || attempts[0].CompletedAt == nil {
		t.Fatalf("interrupted attempt history was not preserved: %#v, %v", attempts, err)
	}
	// A terminal job transition must settle its still-running asset atomically.
	claimed, err = database.ClaimJob(ctx, queued.ID, "worker-after-restart", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, claimed.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.FinishJob(ctx, claimed.ID, storage.FinishJobParams{WorkerID: "worker-after-restart", Status: storage.JobFailed,
		Error: storage.JobError{Code: "media_damaged", Message: "The source is damaged."}}); err != nil {
		t.Fatal(err)
	}
	settled, err := database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	if err != nil || settled.Status != string(storage.GeneratedAssetFailed) || settled.Error.Code != "media_damaged" {
		t.Fatalf("terminal job left stale running asset: %#v %v", settled, err)
	}

	// Simulate a row written by an older worker that finished the job without
	// settling its asset. Recovery must repair it without rerunning the job.
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.ExecContext(ctx, `UPDATE generated_assets SET status='running',error_code='',error_message='' WHERE id=$1`, asset.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.RecoverAbandonedJobs(ctx, now.Add(2*time.Minute), 10); err != nil {
		t.Fatal(err)
	}
	settled, err = database.GetGeneratedAsset(ctx, library.ID, asset.ID)
	if err != nil || settled.Status != string(storage.GeneratedAssetFailed) || settled.Error.Code != "media_damaged" {
		t.Fatalf("legacy terminal job left stale asset: %#v %v", settled, err)
	}

}

func TestOperatorGenerateAndRegenerateLeaveTheBackgroundLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Operator lane"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("operator lane source"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 18,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("locations: %#v, %v", locations, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID,
		Title: "Operator lane", Editions: []storage.CreateEditionParams{{Name: "Default",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Main",
					Container: "mp4", VideoCodec: "h264", Width: 640, Height: 360, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	renditionID := graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	preview, previewJob, created, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID,
		"background-preview", storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: renditionID,
			Width: 320, Height: 180, DurationMS: 10_000})
	if err != nil || !created {
		t.Fatalf("queue background preview: %#v %v %v", previewJob, created, err)
	}
	background, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 10)
	if err != nil || len(background) != 1 || background[0].ID != previewJob.ID {
		t.Fatalf("preview started outside the background lane: %#v, %v", background, err)
	}
	promoted, promotedJob, created, err := database.RegenerateThumbnail(ctx, library.ID, preview.ID, "operator-preview", true)
	if err != nil || !created || promoted.ID != preview.ID || promotedJob.ID == previewJob.ID ||
		!strings.Contains(string(promotedJob.RequestJSON), `"interactive":true`) {
		t.Fatalf("operator regenerate did not take the interactive lane: %#v %#v %v %v", promoted, promotedJob, created, err)
	}
	replaced, err := database.GetJob(ctx, library.ID, previewJob.ID)
	if err != nil || replaced.Status != storage.JobCancelled || replaced.Error.Code != "reprioritized" {
		t.Fatalf("queued preview was not reprioritized: %#v, %v", replaced, err)
	}
	background, err = database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 10)
	if err != nil || len(background) != 0 {
		t.Fatalf("reprioritized preview remained in the background lane: %#v, %v", background, err)
	}
	interactive, err := database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneInteractive, 10)
	if err != nil || len(interactive) != 1 || interactive[0].ID != promotedJob.ID {
		t.Fatalf("reprioritized preview was not runnable on the interactive lane: %#v, %v", interactive, err)
	}
	_, coverJob, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "operator-cover",
		storage.ThumbnailParameters{Width: 640, Height: 360, RecipeVersion: "scene-current-frame-v1", Interactive: true})
	if err != nil || !created || !strings.Contains(string(coverJob.RequestJSON), `"interactive":true`) {
		t.Fatalf("operator cover stayed on the background lane: %#v %v %v", coverJob, created, err)
	}
	interactive, err = database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneInteractive, 10)
	if err != nil || len(interactive) != 2 {
		t.Fatalf("operator cover was not admitted interactively: %#v, %v", interactive, err)
	}
	background, err = database.ListRunnableGeneratedAssetJobs(ctx, storage.GeneratedAssetJobLaneBackground, 10)
	if err != nil || len(background) != 0 {
		t.Fatalf("operator cover was admitted as background work: %#v, %v", background, err)
	}
}
