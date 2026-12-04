package storage_test

import (
	"context"
	"encoding/json"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"testing"
	"time"
)

func TestProviderStudioHierarchyIsLinkedWithoutReplacingManualChoices(t *testing.T) {
	t.Parallel()
	db, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	child, err := db.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Child", Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "child"}}})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := db.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataStashBoxPluginID, Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "studio"}})
	if err != nil {
		t.Fatal(err)
	}
	claim := storage.ProviderMetadataClaim{Field: "studio", ValueJSON: json.RawMessage(`{"id":"child","name":"Child","parent":{"id":"parent","name":"Parent"}}`), EvidenceJSON: json.RawMessage(`{"matchedByProviderId":true}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}
	if _, err = db.AccumulateMetadataClaims(ctx, provider.ID, child.ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatal(err)
	}
	graph, err := db.GetCatalogEntityGraph(ctx, child.ID)
	if err != nil || graph.Parent == nil || graph.Parent.Name != "Parent" {
		t.Fatalf("parent missing: %#v %v", graph.Parent, err)
	}
	parentID := graph.Parent.ID
	parent, err := db.GetCatalogEntityGraph(ctx, parentID)
	if err != nil || len(parent.Children) != 1 || parent.Children[0].ID != child.ID {
		t.Fatalf("children missing: %#v %v", parent.Children, err)
	}
	// Repeated refreshes use the same provider identity.
	if _, err = db.AccumulateMetadataClaims(ctx, provider.ID, child.ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatal(err)
	}
	// A provider cannot link a studio to itself or create a cycle.
	claim.ValueJSON = json.RawMessage(`{"id":"parent","name":"Parent","parent":{"id":"child","name":"Child"}}`)
	if _, err = db.AccumulateMetadataClaims(ctx, provider.ID, parentID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatal(err)
	}
	graph, err = db.GetCatalogEntityGraph(ctx, parentID)
	if err != nil || graph.Parent != nil {
		t.Fatalf("cyclic hierarchy applied: %#v %v", graph.Parent, err)
	}
	claim.ValueJSON = json.RawMessage(`{"id":"child","name":"Child","parent":{"id":"parent","name":"Parent"}}`)
	empty := ""
	if _, err = db.UpdateCatalogEntity(ctx, child.ID, storage.UpdateCatalogEntityParams{ParentID: &empty}); err != nil {
		t.Fatal(err)
	}
	if _, err = db.AccumulateMetadataClaims(ctx, provider.ID, child.ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatal(err)
	}
	graph, err = db.GetCatalogEntityGraph(ctx, child.ID)
	if err != nil || graph.Parent != nil {
		t.Fatalf("manual clear replaced: %#v %v", graph.Parent, err)
	}

}
