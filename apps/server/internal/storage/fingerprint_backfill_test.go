package storage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestLibraryFingerprintStatusCountsCoverageAndWork(t *testing.T) {
	t.Parallel()
	assertLibraryFingerprintStatus(t, openReconciliationDatabase(t))
}

func TestPostgresLibraryFingerprintStatus(t *testing.T) {
	t.Parallel()
	assertLibraryFingerprintStatus(t, openPostgresTestDatabase(t))
}

func assertLibraryFingerprintStatus(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Fingerprint status "+time.Now().UTC().Format(time.RFC3339Nano))
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	type video struct{ blobID, renditionID string }
	videos := make([]video, 0, 5)
	for index := range 5 {
		now := time.Now().UTC()
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID,
			SourceID: source.ID, RelativePath: "Movie " + string(rune('A'+index)) + ".mp4",
			SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
			t.Fatalf("observe fixture: %v", err)
		}
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
			Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 60_000}); err != nil {
			t.Fatalf("complete inspection: %v", err)
		}
		videos = append(videos, video{blobID: work.BlobID})
	}
	targets, _, err := database.ListFingerprintGenerationTargetPage(ctx, storage.FingerprintTargetPage{
		LibraryID: library.ID, Limit: 10})
	if err != nil || len(targets) != len(videos) {
		t.Fatalf("targets = %#v, %v", targets, err)
	}
	for index := range videos {
		for _, target := range targets {
			if target.BlobID == videos[index].blobID {
				videos[index].renditionID = target.RenditionID
			}
		}
	}
	request := func(index int) (storage.GeneratedAsset, storage.Job) {
		t.Helper()
		asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, videos[index].blobID,
			"status-"+videos[index].blobID, storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
				RenditionID: videos[index].renditionID, IntervalMS: 10_000})
		if err != nil {
			t.Fatalf("request fingerprint: %v", err)
		}
		return asset, job
	}
	// Video 0 is fingerprinted now; video 1 is queued; video 2 is running;
	// video 3 failed to decode; video 4 is untouched.
	asset, job := request(0)
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompleteGeneratedAssetWithFingerprints(ctx, asset.ID, job.ID, asset.ID+".json",
		strings.Repeat("f", 64), 10, videos[0].blobID, []storage.MediaFingerprintInput{{
			Algorithm: storage.FingerprintStashVideoPHash, AlgorithmVersion: storage.FingerprintPHashVersion,
			Value: "0123456789abcdef", DurationMS: 60_000}}); err != nil {
		t.Fatalf("complete fingerprint: %v", err)
	}
	request(1)
	asset, job = request(2)
	if _, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	failedAsset, job := request(3)
	if _, err := database.ClaimGeneratedAsset(ctx, failedAsset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, failedAsset.ID, job.ID, "software", "software:default"); err != nil {
		t.Fatal(err)
	}
	if err := database.FailGeneratedAsset(ctx, failedAsset.ID, job.ID, "media_undecodable",
		"The media file could not be decoded."); err != nil {
		t.Fatal(err)
	}

	status, err := database.GetLibraryFingerprintStatus(ctx, library.ID, time.Now().UTC())
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if status.Videos != 5 || status.WithFingerprint != 1 || status.Missing != 4 || status.Queueable != 1 ||
		status.Queued != 1 || status.Running != 1 || status.Failed != 1 || status.CompletedLast24Hours != 1 ||
		len(status.FailedByReason) != 1 || status.FailedByReason[0] != (storage.FingerprintFailureCount{
		Reason: "media_undecodable", Count: 1}) {
		t.Fatalf("status = %#v", status)
	}
	later, err := database.GetLibraryFingerprintStatus(ctx, library.ID, time.Now().UTC().Add(25*time.Hour))
	if err != nil || later.CompletedLast24Hours != 0 {
		t.Fatalf("completed window = %#v, %v", later, err)
	}
	failed, err := database.ListFailedFingerprintAssetPage(ctx, library.ID, "", 10, time.Now().UTC())
	if err != nil || len(failed) != 1 || failed[0].ID != failedAsset.ID || failed[0].Deferred {
		t.Fatalf("failed page = %#v, %v", failed, err)
	}
	if after, err := database.ListFailedFingerprintAssetPage(ctx, library.ID, failedAsset.ID, 10, time.Now().UTC()); err != nil ||
		len(after) != 0 {
		t.Fatalf("page after the last failure = %#v, %v", after, err)
	}
	if _, err := database.GetLibraryFingerprintStatus(ctx, "00000000-0000-0000-0000-000000000000",
		time.Now().UTC()); err == nil {
		t.Fatal("an unknown library returned fingerprint status")
	}
}
