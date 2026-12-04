package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestRequestingAnAssetWhoseFinishedJobWasPrunedSucceeds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Pruned jobs"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("pruned job source"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 11,
		ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list source location: %#v, %v", locations, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID,
		Title: "Pruned", Editions: []storage.CreateEditionParams{{Name: "Default",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Main",
					Container: "mp4", VideoCodec: "h264", Width: 640, Height: 360, DurationMS: 60_000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	fingerprint := storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
		RenditionID: graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID, IntervalMS: 10_000}
	thumbnail := storage.ThumbnailParameters{Width: 320, Height: 180}
	_, fingerprintJob, _, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID, "fingerprint", fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	_, thumbnailJob, _, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "thumbnail", thumbnail)
	if err != nil {
		t.Fatal(err)
	}
	for _, job := range []storage.Job{fingerprintJob, thumbnailJob} {
		if _, err := database.FinishJob(ctx, job.ID, storage.FinishJobParams{Status: storage.JobFailed,
			Error: storage.JobError{Code: "fixture", Message: "fixture failure"}}); err != nil {
			t.Fatal(err)
		}
	}
	if deleted, err := database.PruneFinishedJobs(ctx, time.Now().Add(time.Hour), 100); err != nil || deleted != 2 {
		t.Fatalf("pruned %d jobs, %v", deleted, err)
	}
	if asset, job, created, err := database.RequestSeekAsset(ctx, library.ID, locations[0].BlobID, "fingerprint-again", fingerprint); err != nil ||
		created || asset.ID == "" || job.ID != "" {
		t.Fatalf("fingerprint after its job was pruned: %#v %#v %v %v", asset, job, created, err)
	}
	if asset, job, created, err := database.RequestThumbnail(ctx, library.ID, locations[0].BlobID, "thumbnail-again", thumbnail); err != nil ||
		created || asset.ID == "" || job.ID != "" {
		t.Fatalf("thumbnail after its job was pruned: %#v %#v %v %v", asset, job, created, err)
	}
}
