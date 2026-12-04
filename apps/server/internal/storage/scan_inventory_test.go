package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestScanInventoryExposesDiscoveredPathsBeforeByteVerification(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Fast inventory"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Scenes", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/scenes", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	scan, created, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v, %v", scan, err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	if err := database.CommitDiscoveredFiles(ctx, []storage.DiscoveredFile{{
		ScanID: scan.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "4k/scene.mp4",
		Size: 17, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("commit discovered file: %v", err)
	}

	lookups := []storage.FileLocationLookup{{SourceID: source.ID, RelativePath: "4k/scene.mp4"}}
	inventory, err := database.FindMigrationFileInventory(ctx, library.ID, lookups)
	if err != nil {
		t.Fatalf("list migration inventory: %v", err)
	}
	if len(inventory) != 1 || inventory[0].RelativePath != "4k/scene.mp4" || inventory[0].Verified ||
		inventory[0].BlobID != "" || !inventory[0].Available {
		t.Fatalf("discovered inventory is not visible before verification: %#v", inventory)
	}

	digest := sha256.Sum256([]byte("verified contents"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		ScanID: scan.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "4k/scene.mp4",
		SHA256: hex.EncodeToString(digest[:]), Size: 17, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("commit verified file: %v", err)
	}
	inventory, err = database.FindMigrationFileInventory(ctx, library.ID, lookups)
	if err != nil {
		t.Fatalf("list verified migration inventory: %v", err)
	}
	if len(inventory) != 1 || !inventory[0].Verified || inventory[0].BlobID == "" {
		t.Fatalf("verification did not attach exact-byte identity: %#v", inventory)
	}
}

func TestMigrationInventoryDoesNotReuseAStaleBlobAfterDiscoveryChangesTheFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, source := newScanInventoryFixture(t, ctx)
	scan, created, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v, %v", scan, err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	digest := sha256.Sum256([]byte("old contents"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		ScanID: scan.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "scene.mp4",
		SHA256: hex.EncodeToString(digest[:]), Size: 12, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("commit original file: %v", err)
	}
	if err := database.CommitDiscoveredFiles(ctx, []storage.DiscoveredFile{{
		ScanID: scan.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "scene.mp4",
		Size: 99, ModifiedAt: now.Add(time.Second), ObservedAt: now.Add(time.Second),
	}}); err != nil {
		t.Fatalf("commit changed discovery: %v", err)
	}
	inventory, err := database.FindMigrationFileInventory(ctx, library.ID,
		[]storage.FileLocationLookup{{SourceID: source.ID, RelativePath: "scene.mp4"}})
	if err != nil {
		t.Fatalf("find changed inventory: %v", err)
	}
	if len(inventory) != 1 || inventory[0].Verified || inventory[0].BlobID != "" || inventory[0].Size != 99 {
		t.Fatalf("changed discovery reused stale verified identity: %#v", inventory)
	}
}

func TestMigrationInventoryRequiresVerificationAfterMissingFileIsRediscovered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, source := newScanInventoryFixture(t, ctx)
	now := time.Now().UTC().Truncate(time.Millisecond)
	first, created, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start original scan: %#v, %v", first, err)
	}
	if err := database.MarkScanJobRunning(ctx, first.ID); err != nil {
		t.Fatalf("mark original scan running: %v", err)
	}
	digest := sha256.Sum256([]byte("contents"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{ScanID: first.ID, LibraryID: library.ID,
		SourceID: source.ID, RelativePath: "scene.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 8,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("commit original file: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, first.ID, library.ID, []string{source.ID}, storage.ScanCounters{ObservedFiles: 1}); err != nil {
		t.Fatalf("complete original scan: %v", err)
	}
	missing, created, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start missing scan: %#v, %v", missing, err)
	}
	if err := database.MarkScanJobRunning(ctx, missing.ID); err != nil {
		t.Fatalf("mark missing scan running: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, missing.ID, library.ID, []string{source.ID}, storage.ScanCounters{}); err != nil {
		t.Fatalf("complete missing scan: %v", err)
	}
	rediscovered, created, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start rediscovery scan: %#v, %v", rediscovered, err)
	}
	if err := database.CommitDiscoveredFiles(ctx, []storage.DiscoveredFile{{ScanID: rediscovered.ID,
		LibraryID: library.ID, SourceID: source.ID, RelativePath: "scene.mp4", Size: 8,
		ModifiedAt: now, ObservedAt: now.Add(2 * time.Second)}}); err != nil {
		t.Fatalf("commit rediscovery: %v", err)
	}
	inventory, err := database.FindMigrationFileInventory(ctx, library.ID,
		[]storage.FileLocationLookup{{SourceID: source.ID, RelativePath: "scene.mp4"}})
	if err != nil {
		t.Fatalf("find rediscovered inventory: %v", err)
	}
	if len(inventory) != 1 || inventory[0].Verified || inventory[0].BlobID != "" || !inventory[0].Available {
		t.Fatalf("rediscovered file reused missing verified location: %#v", inventory)
	}
}

func TestMigrationInventoryIncludesAuthoritativeLocationAfterLifecycleRename(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, source := newScanInventoryFixture(t, ctx)
	now := time.Now().UTC().Truncate(time.Millisecond)
	digest := sha256.Sum256([]byte("renamed contents"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "before.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 16,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("commit original location: %v", err)
	}
	before, err := database.FindMigrationFileInventory(ctx, library.ID,
		[]storage.FileLocationLookup{{SourceID: source.ID, RelativePath: "before.mp4"}})
	if err != nil || len(before) != 1 {
		t.Fatalf("find original location: %#v, %v", before, err)
	}
	target, err := database.GetFileLifecycleTarget(ctx, library.ID, before[0].ID)
	if err != nil {
		t.Fatalf("get lifecycle target: %v", err)
	}
	operation, err := database.BeginFileLifecycleOperation(ctx, target, "move", "after.mp4", "actor")
	if err != nil {
		t.Fatalf("begin lifecycle rename: %v", err)
	}
	if err := database.CompleteFileLifecycleMove(ctx, operation.ID, "after.mp4", true); err != nil {
		t.Fatalf("complete lifecycle rename: %v", err)
	}
	after, err := database.FindMigrationFileInventory(ctx, library.ID,
		[]storage.FileLocationLookup{{SourceID: source.ID, RelativePath: "after.mp4"}})
	if err != nil {
		t.Fatalf("find renamed location: %v", err)
	}
	if len(after) != 1 || !after[0].Verified || after[0].BlobID == "" || after[0].RelativePath != "after.mp4" {
		t.Fatalf("authoritative renamed location disappeared from migration inventory: %#v", after)
	}
}

func TestMigrationInventoryLookupBatchesHighCardinalityInput(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, source := newScanInventoryFixture(t, ctx)
	scan, created, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v, %v", scan, err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	files := make([]storage.DiscoveredFile, 1001)
	lookups := make([]storage.FileLocationLookup, len(files))
	for index := range files {
		relativePath := filepath.ToSlash(filepath.Join("bulk", fmt.Sprintf("%04d.mp4", index)))
		files[index] = storage.DiscoveredFile{ScanID: scan.ID, LibraryID: library.ID, SourceID: source.ID,
			RelativePath: relativePath, Size: int64(index + 1), ModifiedAt: now, ObservedAt: now}
		lookups[index] = storage.FileLocationLookup{SourceID: source.ID, RelativePath: relativePath}
	}
	if err := database.CommitDiscoveredFiles(ctx, files); err != nil {
		t.Fatalf("commit high-cardinality discovery: %v", err)
	}
	inventory, err := database.FindMigrationFileInventory(ctx, library.ID, lookups)
	if err != nil {
		t.Fatalf("find high-cardinality migration inventory: %v", err)
	}
	if len(inventory) != len(lookups) || inventory[0].RelativePath != "bulk/0000.mp4" ||
		inventory[len(inventory)-1].RelativePath != "bulk/1000.mp4" {
		t.Fatalf("batched lookup lost or reordered inventory: first=%#v last=%#v count=%d",
			inventory[0], inventory[len(inventory)-1], len(inventory))
	}
}

func newScanInventoryFixture(t *testing.T, ctx context.Context) (*storage.Database, storage.Library, storage.LibrarySource) {
	t.Helper()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Fast inventory"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Scenes", Kind: storage.LibrarySourceKindFilesystem, Locator: "/media/scenes", Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	return database, library, source
}

func TestResumeAfterASecondCancelStillListsUnverifiedFilesFromTheEarlierScan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, source := newScanInventoryFixture(t, ctx)
	now := time.Now().UTC().Truncate(time.Millisecond)
	first := startVerifyingScan(t, ctx, database, library.ID)
	if err := database.CommitDiscoveredFiles(ctx, []storage.DiscoveredFile{
		{ScanID: first.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "first.mp4", Size: 4, ModifiedAt: now, ObservedAt: now},
		{ScanID: first.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "second.mp4", Size: 4, ModifiedAt: now, ObservedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("first"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		ScanID: first.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "first.mp4",
		SHA256: hex.EncodeToString(digest[:]), Size: 4, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	finishCancelledScan(t, ctx, database, first.ID)

	second := startVerifyingScan(t, ctx, database, library.ID)
	resume, err := database.PrepareCancelledScanResume(ctx, library.ID, "", second.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resume.PriorScanID != first.ID || resume.VerifiedFiles != 1 {
		t.Fatalf("first resume: %#v", resume)
	}
	finishCancelledScan(t, ctx, database, second.ID)

	third := startVerifyingScan(t, ctx, database, library.ID)
	resume, err = database.PrepareCancelledScanResume(ctx, library.ID, "", third.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resume.PriorScanID != second.ID || resume.VerifiedFiles != 1 {
		t.Fatalf("second resume: %#v", resume)
	}
	var unverified []string
	for _, scanID := range resume.UnverifiedScanIDs {
		afterID := ""
		for {
			page, listErr := database.ListUnverifiedScanInventory(ctx, scanID, afterID, 100)
			if listErr != nil {
				t.Fatal(listErr)
			}
			for _, item := range page.Items {
				afterID = item.ID
				unverified = append(unverified, item.RelativePath)
			}
			if !page.HasMore {
				break
			}
		}
	}
	if len(unverified) != 1 || unverified[0] != "second.mp4" {
		t.Fatalf("leftover file was not available to the next resume: %#v", unverified)
	}
}

func startVerifyingScan(t *testing.T, ctx context.Context, database *storage.Database, libraryID string) storage.ScanJob {
	t.Helper()
	scan, created, err := database.StartScanJob(ctx, libraryID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v %v", scan, err)
	}
	if err := database.MarkScanJobRunning(ctx, scan.ID); err != nil {
		t.Fatal(err)
	}
	if err := database.UpdateScanJobPhase(ctx, scan.ID, storage.ScanPhaseVerifying); err != nil {
		t.Fatal(err)
	}
	return scan
}

func finishCancelledScan(t *testing.T, ctx context.Context, database *storage.Database, scanID string) {
	t.Helper()
	if err := database.FinishScanJob(ctx, scanID, storage.ScanJobCancelled, storage.ScanCounters{}, ""); err != nil {
		t.Fatal(err)
	}
}
