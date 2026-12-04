package storage_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestCreateAndListLibrarySources(t *testing.T) {
	t.Parallel()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	created, err := database.CreateLibrarySource(context.Background(), storage.CreateLibrarySourceParams{
		Name:    "Main Library",
		Kind:    storage.LibrarySourceKindFilesystem,
		Locator: "/media/main",
		Enabled: true,
	})
	if err != nil {
		t.Fatalf("create library source: %v", err)
	}
	if created.ID == "" || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("expected generated identity and timestamps, got %#v", created)
	}

	sources, err := database.ListLibrarySources(context.Background())
	if err != nil {
		t.Fatalf("list library sources: %v", err)
	}
	if len(sources) != 1 || sources[0].ID != created.ID {
		t.Fatalf("expected persisted source %q, got %#v", created.ID, sources)
	}
}

func TestCreateLibrarySourceRejectsDuplicateLocator(t *testing.T) {
	t.Parallel()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	params := storage.CreateLibrarySourceParams{
		Name:    "Main Library",
		Kind:    storage.LibrarySourceKindFilesystem,
		Locator: "/media/main",
		Enabled: true,
	}
	if _, err := database.CreateLibrarySource(context.Background(), params); err != nil {
		t.Fatalf("create first library source: %v", err)
	}
	params.Name = "Duplicate Path"
	_, err = database.CreateLibrarySource(context.Background(), params)
	if !errors.Is(err, storage.ErrLibrarySourceConflict) {
		t.Fatalf("expected conflict error, got %v", err)
	}
}

func TestLibrarySourceLifecyclePreservesIdentityUntilExplicitDelete(t *testing.T) {
	t.Parallel()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	created, err := database.CreateLibrarySource(context.Background(), storage.CreateLibrarySourceParams{
		Name: "Main Library", Kind: storage.LibrarySourceKindFilesystem, Locator: "/media/main", Enabled: true,
	})
	if err != nil {
		t.Fatalf("create library source: %v", err)
	}
	found, err := database.GetLibrarySource(context.Background(), created.ID)
	if err != nil || found.ID != created.ID {
		t.Fatalf("get created library source: %#v, %v", found, err)
	}

	updated, err := database.UpdateLibrarySource(context.Background(), created.ID, storage.CreateLibrarySourceParams{
		Name: "Renamed Library", Kind: storage.LibrarySourceKindNetwork, Locator: "smb://media/main", Enabled: false,
	})
	if err != nil {
		t.Fatalf("update library source: %v", err)
	}
	if updated.ID != created.ID || updated.Enabled || updated.Name != "Renamed Library" || !updated.UpdatedAt.After(created.UpdatedAt) {
		t.Fatalf("update should preserve identity, disable, and advance timestamp: %#v", updated)
	}

	if err := database.DeleteLibrarySource(context.Background(), created.ID); err != nil {
		t.Fatalf("delete library source: %v", err)
	}
	_, err = database.GetLibrarySource(context.Background(), created.ID)
	if !errors.Is(err, storage.ErrLibrarySourceNotFound) {
		t.Fatalf("expected deleted source to be missing, got %v", err)
	}
	if err := database.DeleteLibrarySource(context.Background(), created.ID); !errors.Is(err, storage.ErrLibrarySourceNotFound) {
		t.Fatalf("expected repeat delete to report missing source, got %v", err)
	}
}

func TestSystemManagedLibrarySourceCannotBeUpdatedOrDeleted(t *testing.T) {
	t.Parallel()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	created, err := database.CreateLibrarySource(context.Background(), storage.CreateLibrarySourceParams{
		Name: "Metadata images provider-id", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/custom/provider-images/provider-id", Enabled: true, SystemManaged: true,
	})
	if err != nil {
		t.Fatalf("create system-managed source: %v", err)
	}

	_, err = database.UpdateLibrarySource(context.Background(), created.ID, storage.CreateLibrarySourceParams{
		Name: "Changed", Kind: storage.LibrarySourceKindFilesystem, Locator: "/changed", Enabled: true,
	})
	if !errors.Is(err, storage.ErrLibrarySourceManaged) {
		t.Fatalf("expected managed update rejection, got %v", err)
	}
	if err := database.DeleteLibrarySource(context.Background(), created.ID); !errors.Is(err, storage.ErrLibrarySourceManaged) {
		t.Fatalf("expected managed delete rejection, got %v", err)
	}
}
