package storage_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestScanWithoutMissingFilesSkipsAssetSweep(t *testing.T) {
	t.Parallel()
	f := newScanTransitionFixture(t)
	scan := f.startScan(t)
	if err := f.database.MarkScanJobRunning(f.ctx, scan.ID); err != nil {
		t.Fatal(err)
	}
	// A statement trigger fires even when the asset table is empty.
	f.rawExec(t, `CREATE FUNCTION reject_asset_sweep() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'unexpected generated asset sweep'; END $$`)
	f.rawExec(t, `CREATE TRIGGER reject_asset_sweep BEFORE UPDATE ON generated_assets
		FOR EACH STATEMENT EXECUTE FUNCTION reject_asset_sweep()`)
	if _, err := f.database.CompleteScanJob(f.ctx, scan.ID, f.libraryID, []string{f.sourceID}, storage.ScanCounters{}); err != nil {
		t.Fatal(err)
	}
}

func TestScanInvalidatesOnlyLastCopyIncludingArchiveMembers(t *testing.T) {
	t.Parallel()
	f := newScanTransitionFixture(t)
	now := time.Now().UTC()
	archive := storage.ObservedFile{LibraryID: f.libraryID, SourceID: f.sourceID, RelativePath: "gallery.zip",
		SHA256: strings.Repeat("a", 64), Size: 120, ObservedAt: now, ModifiedAt: now, SkipInspection: true,
		ArchiveMembers: []storage.ObservedArchiveMember{{RelativePath: "one.jpg", SHA256: strings.Repeat("b", 64), Size: 10}}}
	copyFile := storage.ObservedFile{LibraryID: f.libraryID, SourceID: f.sourceID, RelativePath: "one.jpg",
		SHA256: strings.Repeat("b", 64), Size: 10, ObservedAt: now, ModifiedAt: now, SkipInspection: true}
	if err := f.database.CommitObservedFiles(f.ctx, []storage.ObservedFile{archive, copyFile}); err != nil {
		t.Fatal(err)
	}
	images, err := f.database.ListCatalogImages(f.ctx, f.libraryID, time.Time{}, "", 10)
	if err != nil || len(images.Items) != 1 {
		t.Fatalf("list images: %v, %v", images, err)
	}
	asset, job, _, err := f.database.RequestThumbnail(f.ctx, f.libraryID, images.Items[0].BlobID, "photo", storage.ThumbnailParameters{Width: 320, Height: 180})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.database.ClaimGeneratedAsset(f.ctx, asset.ID, job.ID); err != nil {
		t.Fatal(err)
	}
	if err = f.database.StartGeneratedAssetAttempt(f.ctx, asset.ID, job.ID, "software", "software:default:thumbnail:unprobed"); err != nil {
		t.Fatal(err)
	}
	if _, err = f.database.CompleteGeneratedAsset(f.ctx, asset.ID, job.ID, asset.ID+".jpg", strings.Repeat("c", 64), 10); err != nil {
		t.Fatal(err)
	}
	for _, keepArchive := range []bool{true, false} {
		scan := f.startScan(t)
		if err := f.database.MarkScanJobRunning(f.ctx, scan.ID); err != nil {
			t.Fatal(err)
		}
		if keepArchive {
			archive.ScanID = scan.ID
			archive.SHA256 = strings.Repeat("d", 64)
			if err := f.database.CommitObservedFiles(f.ctx, []storage.ObservedFile{archive}); err != nil {
				t.Fatal(err)
			}
		}
		counters, err := f.database.CompleteScanJob(f.ctx, scan.ID, f.libraryID, []string{f.sourceID}, storage.ScanCounters{})
		if err != nil || counters.MissingFiles != 1 {
			t.Fatalf("reconcile: %+v, %v", counters, err)
		}
		got, err := f.database.GetGeneratedAsset(f.ctx, f.libraryID, asset.ID)
		want := storage.GeneratedAssetReady
		if !keepArchive {
			want = storage.GeneratedAssetStale
		}
		if err != nil || got.Status != string(want) {
			t.Fatalf("keep archive %v: asset status %s, want %s, %v", keepArchive, got.Status, want, err)
		}
	}
}
