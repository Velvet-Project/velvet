package storage_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPluginBackedMetadataProviderNamesItsPluginAndBuiltInsCannot(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	params := storage.CreateMetadataProviderParams{LibraryID: library.ID, Key: "fixture", Name: "Fixture", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: "app.velvetproject.metadata.fixture",
		Endpoint: "https://provider.example", AllowedFields: []string{"marker_set"}}
	created, err := database.CreateMetadataProvider(ctx, params)
	if err != nil || created.Adapter != storage.MetadataProviderAdapterPlugin || created.PluginID != "app.velvetproject.metadata.fixture" {
		t.Fatalf("create plugin-backed provider: %#v %v", created, err)
	}
	stored, err := database.GetMetadataProvider(ctx, created.ID)
	if err != nil || stored.PluginID != "app.velvetproject.metadata.fixture" {
		t.Fatalf("plugin did not round-trip: %#v %v", stored, err)
	}
	listed, err := database.ListMetadataProviders(ctx, library.ID)
	if err != nil || len(listed) != 1 || listed[0].PluginID != "app.velvetproject.metadata.fixture" {
		t.Fatalf("plugin was not listed: %#v %v", listed, err)
	}
	for name, invalid := range map[string]storage.CreateMetadataProviderParams{
		"plugin without id":  {Adapter: storage.MetadataProviderAdapterPlugin},
		"built-in with id":   {Adapter: storage.MetadataProviderAdapterMarkerFeed, PluginID: "app.velvetproject.metadata.fixture"},
		"malformed id":       {Adapter: storage.MetadataProviderAdapterPlugin, PluginID: "App.Velvet/fixture"},
		"default with an id": {PluginID: "app.velvetproject.metadata.fixture"},
	} {
		invalid.LibraryID, invalid.Key, invalid.Name, invalid.Version = library.ID, "other", "Other", "1"
		invalid.AllowedFields = []string{"marker_set"}
		if _, err := database.CreateMetadataProvider(ctx, invalid); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
			t.Fatalf("%s was accepted: %v", name, err)
		}
	}
}

func TestTimestampTradeConnectsForEveryLibraryThroughItsPlugin(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	first, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "First"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Second"}); err != nil {
		t.Fatal(err)
	}
	provider, err := database.UpsertMetadataProviderConnection(ctx, storage.CreateMetadataProviderParams{
		LibraryID: first.ID, Key: "timestamp_trade", Name: "timestamp.trade", Version: "timestamp-trade-v1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTimestampTradePluginID,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://timestamp.trade",
		AllowedFields: []string{"marker_set"}, RequestBudget: 25,
	}, func(string, string) (string, string, error) { return "nonce", "ciphertext", nil }, "metadata-admin")
	if err != nil || provider.PluginID != storage.MetadataTimestampTradePluginID {
		t.Fatalf("connect timestamp.trade: %#v %v", provider, err)
	}
	third, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Third"})
	if err != nil {
		t.Fatal(err)
	}
	for _, library := range []string{first.ID, third.ID} {
		providers, err := database.ListMetadataProviders(ctx, library)
		if err != nil || len(providers) != 1 || providers[0].Adapter != storage.MetadataProviderAdapterPlugin ||
			providers[0].PluginID != storage.MetadataTimestampTradePluginID {
			t.Fatalf("library %s lacks the plugin-backed connection: %#v %v", library, providers, err)
		}
	}
}

func TestRetiredAdapterNamesCreateTheirPluginBackedProviders(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	for adapter, pluginID := range map[string]string{
		"timestamp_trade": storage.MetadataTimestampTradePluginID,
		"tpdb_markers":    storage.MetadataThePornDBPluginID,
	} {
		provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: library.ID,
			Key: adapter, Name: adapter, Version: "1", Adapter: adapter, Endpoint: "https://provider.example",
			AllowedFields: []string{"marker_set"}})
		if err != nil || provider.Adapter != storage.MetadataProviderAdapterPlugin || provider.PluginID != pluginID {
			t.Fatalf("retired adapter %s was not mapped to its plugin: %#v %v", adapter, provider, err)
		}
		if _, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: library.ID,
			Key: adapter + "-other", Name: "Other", Version: "1", Adapter: adapter, PluginID: "app.velvetproject.metadata.other",
			AllowedFields: []string{"marker_set"}}); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
			t.Fatalf("retired adapter %s accepted a different plugin: %v", adapter, err)
		}
		if _, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: library.ID,
			Key: adapter + "-urls", Name: "No markers", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: pluginID, AllowedFields: []string{"urls"}}); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
			t.Fatalf("%s provider without marker_set was accepted: %v", pluginID, err)
		}
	}
}

func TestGenericPluginInheritance(t *testing.T) {
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	first, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "First"})
	if err != nil {
		t.Fatal(err)
	}
	params := storage.CreateMetadataProviderParams{LibraryID: first.ID, Key: "plugin-fixture", Name: "Fixture", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: "app.velvetproject.metadata.fixture", Endpoint: "https://provider.example",
		AllowedFields: []string{"marker_set"}, Connection: storage.MetadataProviderConnectionSettings{Options: []string{"titles"}}}
	libraries, err := database.ListLibraries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, library := range libraries {
		params.LibraryID = library.ID
		if _, err := database.CreateSealedMetadataProvider(ctx, params, nil, "admin"); err != nil {
			t.Fatal(err)
		}
	}
	params.LibraryID = first.ID
	second, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Second"})
	if err != nil {
		t.Fatal(err)
	}
	params.Key = "plugin-private"
	if _, err := database.CreateSealedMetadataProvider(ctx, params, nil, "admin"); err != nil {
		t.Fatal(err)
	}
	third, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Third"})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{second.ID, third.ID} {
		providers, err := database.ListMetadataProviders(ctx, id)
		if err != nil || len(providers) != 1 || providers[0].Key != "plugin-fixture" || len(providers[0].Connection.Options) != 1 || providers[0].Connection.Options[0] != "titles" {
			t.Fatalf("inherited providers in %s = %#v, %v", id, providers, err)
		}
	}
}
