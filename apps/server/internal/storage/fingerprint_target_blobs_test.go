package storage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestFingerprintTargetPageNamesInspectedBlobs(t *testing.T) {
	t.Parallel()
	assertFingerprintTargetPageNamesInspectedBlobs(t, openReconciliationDatabase(t))
}

func TestPostgresFingerprintTargetPageNamesInspectedBlobs(t *testing.T) {
	t.Parallel()
	assertFingerprintTargetPageNamesInspectedBlobs(t, openPostgresTestDatabase(t))
}

// A page that names blobs returns only those blobs, under the same rules as
// the recovery walk: a blob that already has queued work is not a target.
func assertFingerprintTargetPageNamesInspectedBlobs(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Named targets "+time.Now().UTC().Format(time.RFC3339Nano))
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	blobs := make([]string, 0, 4)
	for index := range 4 {
		now := time.Now().UTC()
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID,
			SourceID: source.ID, RelativePath: "Named " + string(rune('A'+index)) + ".mp4",
			SHA256: strings.Repeat(string(rune('k'+index)), 64), Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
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
		blobs = append(blobs, work.BlobID)
	}

	named, next, err := database.ListFingerprintGenerationTargetPage(ctx, storage.FingerprintTargetPage{
		BlobIDs: []string{blobs[1], blobs[3], "00000000-0000-0000-0000-000000000000"}, Limit: 10})
	if err != nil {
		t.Fatalf("named page: %v", err)
	}
	if next != "" || len(named) != 2 {
		t.Fatalf("named page = %#v next=%q", named, next)
	}
	got := map[string]storage.FingerprintGenerationTarget{}
	for _, target := range named {
		got[target.BlobID] = target
	}
	if _, ok := got[blobs[1]]; !ok {
		t.Fatalf("named page missed %s: %#v", blobs[1], named)
	}
	if _, ok := got[blobs[3]]; !ok {
		t.Fatalf("named page missed %s: %#v", blobs[3], named)
	}

	queued := got[blobs[1]]
	if _, _, created, err := database.RequestSeekAsset(ctx, library.ID, queued.BlobID,
		"stash-compatible-video-phash-"+queued.BlobID, storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
			RenditionID: queued.RenditionID, IntervalMS: storage.FingerprintIntervalMS(queued.DurationMS)}); err != nil ||
		!created {
		t.Fatalf("queue fingerprint: created=%t err=%v", created, err)
	}
	named, _, err = database.ListFingerprintGenerationTargetPage(ctx, storage.FingerprintTargetPage{
		BlobIDs: []string{blobs[1], blobs[3]}, Limit: 10})
	if err != nil || len(named) != 1 || named[0].BlobID != blobs[3] {
		t.Fatalf("named page after queueing = %#v, %v", named, err)
	}
	if _, _, err := database.ListFingerprintGenerationTargetPage(ctx, storage.FingerprintTargetPage{
		BlobIDs: make([]string, 501), Limit: 10}); err == nil {
		t.Fatal("a page naming more blobs than the page bound was accepted")
	}
}
