package storage_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestGetCatalogEntityReadsOnlyCurrentIdentities(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ids := map[string]string{}
	for _, name := range []string{"Kept", "Merged"} {
		entity, err := database.CreateCatalogEntity(t.Context(), storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = entity.ID
	}
	if _, err := database.MergeCatalogEntities(t.Context(), ids["Kept"], ids["Merged"], "duplicate"); err != nil {
		t.Fatal(err)
	}
	kept, err := database.GetCatalogEntity(t.Context(), ids["Kept"])
	if err != nil || kept.LibraryID != library.ID || kept.Kind != storage.CatalogEntityPerformer || kept.Name != "Kept" {
		t.Fatalf("kept performer = %#v, %v", kept, err)
	}
	for _, id := range []string{ids["Merged"], "unknown"} {
		_, err := database.GetCatalogEntity(t.Context(), id)
		_, graphErr := database.GetCatalogEntityGraph(t.Context(), id)
		if !errors.Is(err, storage.ErrCatalogEntityNotFound) || !errors.Is(graphErr, storage.ErrCatalogEntityNotFound) {
			t.Fatalf("performer %s: %v, its graph %v; want both not found", id, err, graphErr)
		}
	}
}

func TestGetCatalogEntityWithAliasesMatchesTheGraph(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	created, err := database.CreateCatalogEntity(t.Context(), storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Linked",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "b"}, {Namespace: "stashdb", ExternalID: "a"}, {Namespace: "another", ExternalID: "c"}}})
	if err != nil {
		t.Fatal(err)
	}
	graph, err := database.GetCatalogEntityGraph(t.Context(), created.ID)
	if err != nil {
		t.Fatal(err)
	}
	entity, aliases, err := database.GetCatalogEntityWithAliases(t.Context(), created.ID)
	if err != nil || entity.ID != graph.Entity.ID || entity.Kind != graph.Entity.Kind || entity.Name != graph.Entity.Name ||
		entity.LibraryID != graph.Entity.LibraryID || len(aliases) != 3 || !reflect.DeepEqual(aliases, graph.Aliases) {
		t.Fatalf("entity %#v with %#v, %v; its graph has %#v", entity, aliases, err, graph)
	}
	if _, _, err := database.GetCatalogEntityWithAliases(t.Context(), "unknown"); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
		t.Fatalf("an unknown entity was read: %v", err)
	}
}
