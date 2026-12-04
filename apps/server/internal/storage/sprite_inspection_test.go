package storage_test

import (
	"context"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// TestASpriteClaimCarriesItsSourcesInspection: a sprite's claim carries the
// container and video codec its blob's completed inspection recorded, so its
// single-pass gate need not probe the file again; another
// asset type's claim does not read them.
func TestASpriteClaimCarriesItsSourcesInspection(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Sprite inspection")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	observeReconciliationFile(t, database, library.ID, source.ID, "Movie.mp4", strings.Repeat("f", 64), 100)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mov,mp4,m4a,3gp,3g2,mj2", VideoCodec: "h264", Width: 3840, Height: 2160,
		DurationMS: 60_000}); err != nil {
		t.Fatalf("complete inspection: %v", err)
	}
	targets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
	if err != nil || len(targets) != 1 {
		t.Fatalf("rendition target = %#v, %v", targets, err)
	}
	claim := func(name string, parameters storage.SeekAssetParameters) storage.GeneratedAssetWork {
		t.Helper()
		asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, work.BlobID, name, parameters)
		if err != nil {
			t.Fatalf("request %s: %v", name, err)
		}
		claimed, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID)
		if err != nil {
			t.Fatalf("claim %s: %v", name, err)
		}
		return claimed
	}
	sprite := claim("sprite", storage.SeekAssetParameters{Kind: storage.SeekAssetSprite,
		RenditionID: targets[0].RenditionID, Width: 160, Height: 90, IntervalMS: 10_000, Columns: 6, Rows: 1})
	if want := (storage.InspectedVideo{Container: "mov,mp4,m4a,3gp,3g2,mj2", Codec: "h264"}); sprite.Inspected != want {
		t.Fatalf("sprite claim inspection = %#v, want %#v", sprite.Inspected, want)
	}
	fingerprint := claim("fingerprint", storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint,
		RenditionID: targets[0].RenditionID, IntervalMS: 10_000})
	if fingerprint.Inspected != (storage.InspectedVideo{}) {
		t.Fatalf("fingerprint claim inspection = %#v, want none", fingerprint.Inspected)
	}
}

// TestASpriteClaimReadsOnlyItsOwnBlobsInspection: with two inspected files,
// each sprite's claim carries its own blob's codec, never the other's.
func TestASpriteClaimReadsOnlyItsOwnBlobsInspection(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Sprite inspection per blob")
	type inspectedBlob struct{ blobID, renditionID, codec string }
	var blobs []inspectedBlob
	for index, codec := range []string{"hevc", "h264"} {
		source := createReconciliationSource(t, database, library.ID, "Media "+codec, t.TempDir())
		observeReconciliationFile(t, database, library.ID, source.ID, codec+".mkv",
			strings.Repeat(string(rune('a'+index)), 64), int64(100+index))
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
			Container: "matroska,webm", VideoCodec: codec, Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
			t.Fatalf("complete inspection: %v", err)
		}
		targets, err := database.ListMissingFingerprintGenerationTargets(ctx, 10)
		if err != nil {
			t.Fatalf("rendition targets: %v", err)
		}
		for _, target := range targets {
			if target.BlobID == work.BlobID {
				blobs = append(blobs, inspectedBlob{work.BlobID, target.RenditionID, codec})
			}
		}
	}
	if len(blobs) != 2 {
		t.Fatalf("inspected blobs = %#v, want two", blobs)
	}
	for _, blob := range blobs {
		asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, blob.blobID, "sprite",
			storage.SeekAssetParameters{Kind: storage.SeekAssetSprite, RenditionID: blob.renditionID,
				Width: 160, Height: 90, IntervalMS: 10_000, Columns: 6, Rows: 1})
		if err != nil {
			t.Fatalf("request sprite: %v", err)
		}
		claimed, err := database.ClaimGeneratedAsset(ctx, asset.ID, job.ID)
		if err != nil {
			t.Fatalf("claim sprite: %v", err)
		}
		if claimed.Inspected.Codec != blob.codec {
			t.Fatalf("sprite of blob %s carries codec %q, want its own %q", blob.blobID, claimed.Inspected.Codec, blob.codec)
		}
	}
}
