package storage_test

import (
	"context"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestInstallationDatabaseSnapshotRestoresFreshDatabaseAndResumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	library, err := source.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Restored Library"})
	if err != nil {
		t.Fatal(err)
	}
	sourceRow, err := source.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Restored Source", Kind: storage.LibrarySourceKindFilesystem, Locator: "/media/scenes", ContentType: "scene", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	parent, err := source.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Parent"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = source.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Child", ParentID: parent.ID}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := source.ExportInstallationDatabase(ctx)
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	if err = storage.VerifyInstallationDatabase(snapshot); err != nil {
		t.Fatalf("verify: %v", err)
	}
	target, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	plan, err := target.PlanInstallationDatabase(ctx, snapshot)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if len(plan.Conflicts) != 0 || plan.InsertRows == 0 {
		t.Fatalf("unexpected plan: %#v", plan)
	}
	applied, err := target.ApplyInstallationDatabase(ctx, snapshot)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if applied.InsertRows == 0 {
		t.Fatal("expected inserted rows")
	}
	restored, err := target.GetLibrarySource(ctx, sourceRow.ID)
	if err != nil || restored.Locator != "/media/scenes" || restored.ContentType != "scene" {
		t.Fatalf("stable source was not restored: %#v %v", restored, err)
	}
	resumed, err := target.ApplyInstallationDatabase(ctx, snapshot)
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if resumed.InsertRows != 0 || len(resumed.Conflicts) != 0 {
		t.Fatalf("restore was not idempotent: %#v", resumed)
	}
	targetSnapshot, err := target.ExportInstallationDatabase(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if targetSnapshot.Checksum != snapshot.Checksum {
		t.Fatalf("driver snapshot changed: %s != %s", targetSnapshot.Checksum, snapshot.Checksum)
	}
}

func TestInstallationDatabaseSnapshotRefusesDifferentCurrentRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source, _ := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	defer source.Close()
	_, _ = source.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Source Only"})
	snapshot, _ := source.ExportInstallationDatabase(ctx)
	target, _ := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	defer target.Close()
	_, _ = target.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Target Only"})
	plan, err := target.PlanInstallationDatabase(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Conflicts) == 0 {
		t.Fatalf("expected conflict: %#v", plan)
	}
}
