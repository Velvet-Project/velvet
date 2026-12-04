package storage

import (
	"context"
	"testing"
)

func TestRetiredAdapterProvidersMoveToTheirPluginsAndKeepTheirCredentials(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	retired := map[string]string{"timestamp_trade": MetadataTimestampTradePluginID, "tpdb_markers": MetadataThePornDBPluginID}
	providers := map[string]MetadataProvider{}
	for adapter := range retired {
		provider, err := database.CreateMetadataProviderWithCredential(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
			Key: adapter, Name: adapter, Version: adapter + "-v1", Adapter: MetadataProviderAdapterMarkerFeed,
			Endpoint: "https://provider.example", AllowedFields: []string{"marker_set"}}, "nonce-"+adapter, "ciphertext-"+adapter,
			"operator", true)
		if err != nil {
			t.Fatal(err)
		}
		// Recreate the row as an install before the plugin existed wrote it.
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET adapter_kind=? WHERE id=?`), adapter, provider.ID); err != nil {
			t.Fatal(err)
		}
		providers[adapter] = provider
	}
	other, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "feed", Name: "Feed", Version: "1", Adapter: MetadataProviderAdapterMarkerFeed, AllowedFields: []string{"marker_set"}})
	if err != nil {
		t.Fatal(err)
	}
	removeCatalogEventAncestryForUpgrade(t, database)
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM schema_migrations WHERE version>=?`), migrationTimestampTradePlugin); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	for adapter, pluginID := range retired {
		provider := providers[adapter]
		migrated, err := database.GetMetadataProvider(ctx, provider.ID)
		if err != nil || migrated.Adapter != MetadataProviderAdapterPlugin || migrated.PluginID != pluginID ||
			migrated.Key != provider.Key || migrated.Version != provider.Version || !migrated.OutboundEnabled ||
			migrated.SecretReference != provider.SecretReference {
			t.Fatalf("%s provider did not move to its plugin intact: %#v %v", adapter, migrated, err)
		}
		nonce, ciphertext, _, err := database.GetMetadataProviderCredential(ctx, migrated.SecretReference)
		if err != nil || nonce != "nonce-"+adapter || ciphertext != "ciphertext-"+adapter {
			t.Fatalf("%s credential did not stay in Core's vault: %q %q %v", adapter, nonce, ciphertext, err)
		}
	}
	untouched, err := database.GetMetadataProvider(ctx, other.ID)
	if err != nil || untouched.Adapter != MetadataProviderAdapterMarkerFeed || untouched.PluginID != "" {
		t.Fatalf("another provider changed: %#v %v", untouched, err)
	}
}
