package storage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestCreateMetadataProviderWithCredentialIsAtomicAndOpaque(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Credential library"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	provider, err := database.CreateMetadataProviderWithCredential(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"name", "external_alias"},
		RequestBudget: 25,
	}, "nonce-value", "ciphertext-value", "metadata-admin", true)
	if err != nil {
		t.Fatalf("create provider with credential: %v", err)
	}
	if provider.SecretReference != "stored:"+provider.ID || !provider.OutboundEnabled {
		t.Fatalf("unexpected configured provider: %#v", provider)
	}
	nonce, ciphertext, host, err := database.GetMetadataProviderCredential(ctx, provider.SecretReference)
	if err != nil || nonce != "nonce-value" || ciphertext != "ciphertext-value" || host != "stashdb.org" {
		t.Fatalf("read stored credential: %q %q %q %v", nonce, ciphertext, host, err)
	}
	events, err := database.ListMetadataProviderEvents(ctx, provider.ID, 10)
	if err != nil || len(events) != 1 || events[0].Actor != "metadata-admin" || events[0].Action != storage.MetadataProviderCreated {
		t.Fatalf("provider setup audit event = %#v, %v", events, err)
	}
}

func TestUpgradeMetadataProviderCredentialsRewrapsLegacyRowsOnce(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Legacy credential library"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	vault, err := metadata.NewCredentialVault(database, []byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("create vault: %v", err)
	}
	nonce, ciphertext, err := vault.Seal("legacy-provider-key")
	if err != nil {
		t.Fatalf("seal legacy credential: %v", err)
	}
	provider, err := database.CreateMetadataProviderWithCredential(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"name", "external_alias"}, RequestBudget: 25,
	}, nonce, ciphertext, "metadata-admin", true)
	if err != nil {
		t.Fatalf("create legacy provider: %v", err)
	}
	upgraded, err := database.UpgradeMetadataProviderCredentials(ctx, vault.ReencryptLegacyCredential)
	if err != nil || upgraded != 1 {
		t.Fatalf("upgrade credentials = %d, %v", upgraded, err)
	}
	gotNonce, gotCiphertext, host, err := database.GetMetadataProviderCredential(ctx, provider.SecretReference)
	if err != nil || gotNonce == nonce || !strings.HasPrefix(gotCiphertext, "v2:") || host != "stashdb.org" {
		t.Fatalf("upgraded credential = %q %q %q, %v", gotNonce, gotCiphertext, host, err)
	}
	if resolved, resolveErr := vault.ResolveForProvider(ctx, provider.SecretReference, provider.Endpoint); resolveErr != nil || resolved != "legacy-provider-key" {
		t.Fatalf("resolve upgraded credential = %q, %v", resolved, resolveErr)
	}
	upgraded, err = database.UpgradeMetadataProviderCredentials(ctx, vault.ReencryptLegacyCredential)
	if err != nil || upgraded != 0 {
		t.Fatalf("second upgrade = %d, %v", upgraded, err)
	}
}

func TestUpsertMetadataProviderConnectionAppliesToEveryLibrary(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	first, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "First library"})
	if err != nil {
		t.Fatalf("create first library: %v", err)
	}
	second, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Second library"})
	if err != nil {
		t.Fatalf("create second library: %v", err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: first.ID, Kind: storage.CatalogEntityPerformer, Name: "Unresolved performer",
	})
	if err != nil {
		t.Fatalf("create resolved performer: %v", err)
	}
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: first.ID, Kind: storage.CatalogEntityStudio, Name: "Unresolved studio",
	})
	if err != nil {
		t.Fatalf("create resolved studio: %v", err)
	}

	provider, err := database.UpsertMetadataProviderConnection(ctx, storage.CreateMetadataProviderParams{
		LibraryID: first.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "name", "performer_image_set", "studio_image_set"},
		ImageHosts: []string{"images.stashdb.org"}, RequestBudget: 25, AutoGalleryPull: false,
	}, func(_ string, _ string) (string, string, error) { return "nonce-one", "ciphertext-one", nil }, "metadata-admin")
	if err != nil {
		t.Fatalf("connect provider: %v", err)
	}
	if provider.LibraryID != first.ID {
		t.Fatalf("returned provider library = %q, want %q", provider.LibraryID, first.ID)
	}
	for _, library := range []storage.Library{first, second} {
		providers, listErr := database.ListMetadataProviders(ctx, library.ID)
		if listErr != nil || len(providers) != 1 || providers[0].Key != "stashdb" || providers[0].AutoGalleryPull {
			t.Fatalf("providers for %s = %#v, %v", library.Name, providers, listErr)
		}
		nonce, ciphertext, host, credentialErr := database.GetMetadataProviderCredential(ctx, providers[0].SecretReference)
		if credentialErr != nil || nonce != "nonce-one" || ciphertext != "ciphertext-one" || host != "stashdb.org" {
			t.Fatalf("credential for %s = %q %q %q, %v", library.Name, nonce, ciphertext, host, credentialErr)
		}
	}
	foundPerformer, foundStudio := false, false
	var targets []storage.MetadataProviderRefreshTarget
	for attempt := 0; attempt < 4 && (!foundPerformer || !foundStudio); attempt++ {
		targets, err = database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Minute), 100)
		if err != nil {
			t.Fatalf("list due provider enrichments: %v", err)
		}
		for _, target := range targets {
			foundPerformer = foundPerformer || target.EntityID == performer.ID
			foundStudio = foundStudio || target.EntityID == studio.ID
		}
	}
	if !foundPerformer || !foundStudio {
		t.Fatalf("metadata-only provider setup did not enroll unresolved performer and studio: %#v", targets)
	}

	third, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Third library"})
	if err != nil {
		t.Fatalf("create third library: %v", err)
	}
	providers, err := database.ListMetadataProviders(ctx, third.ID)
	if err != nil || len(providers) != 1 || providers[0].Key != "stashdb" {
		t.Fatalf("new library did not inherit global connection: %#v, %v", providers, err)
	}
}

// A plugin ID reinstalled from another origin must not inherit the provider
// keys stored for the previous plugin with that ID.
func TestDeleteExtensionDataRemovesOnlyThatPluginsProviderCredentials(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Plugin credential library"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	create := func(key, pluginID, endpoint string) storage.MetadataProvider {
		t.Helper()
		provider, err := database.CreateMetadataProviderWithCredential(ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: key, Name: key, Version: "1", Adapter: storage.MetadataProviderAdapterPlugin,
			PluginID: pluginID, ContentProfile: storage.MetadataContentProfileAdult, Endpoint: endpoint,
			AllowedFields: []string{"name"}, RequestBudget: 25,
		}, "nonce-"+key, "ciphertext-"+key, "metadata-admin", true)
		if err != nil {
			t.Fatalf("create provider %s: %v", key, err)
		}
		return provider
	}
	removed := create("removed", "org.example.metadata", "https://metadata.example.org/api")
	kept := create("kept", "org.example.other", "https://other.example.org/api")
	if err := database.DeleteExtensionData(ctx, "org.example.metadata"); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := database.GetMetadataProviderCredential(ctx, removed.SecretReference); err == nil {
		t.Fatal("the plugin's provider credential survived")
	}
	if _, ciphertext, _, err := database.GetMetadataProviderCredential(ctx, kept.SecretReference); err != nil ||
		ciphertext != "ciphertext-kept" {
		t.Fatalf("another plugin's credential = %q, %v", ciphertext, err)
	}
}

func TestEditLibraryTMDBConnection(t *testing.T) {
	t.Parallel()
	db := openReconciliationDatabase(t)
	ctx := context.Background()
	lib, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := db.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	p := storage.CreateMetadataProviderParams{LibraryID: lib.ID, Key: "plugin-tmdb", Name: "TMDB Metadata", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTMDBPluginID, ContentProfile: storage.MetadataContentProfileGeneral, Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"name", "external_alias", "poster_path"}, RequestBudget: 4, TermsAcceptedAt: &now}
	saved, err := db.CreateMetadataProviderWithCredential(ctx, p, "old", "old-key", "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	p.Key = "tmdb"
	p.EditProviderID = saved.ID
	seal := func(string, string) (string, string, error) { return "new", "new-key", nil }
	p.LibraryID = other.ID
	if _, err := db.UpsertMetadataProviderConnection(ctx, p, seal, "admin"); err == nil {
		t.Fatal("accepted cross-library edit")
	}
	p.LibraryID = lib.ID
	edited, err := db.UpsertMetadataProviderConnection(ctx, p, seal, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if edited.ID != saved.ID || edited.Key != saved.Key || edited.OutboundEnabled || edited.Name != saved.Name {
		t.Fatal("changed identity or enabled outbound requests")
	}
	_, cipher, _, err := db.GetMetadataProviderCredential(ctx, saved.SecretReference)
	if err != nil || cipher != "new-key" {
		t.Fatal("credential was not replaced")
	}
	for id, want := range map[string]int{lib.ID: 1, other.ID: 0} {
		rows, err := db.ListMetadataProviders(ctx, id)
		if err != nil || len(rows) != want {
			t.Fatal("unexpected provider created")
		}
	}
}
