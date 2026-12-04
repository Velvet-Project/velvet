package storage_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestTMDBAndStashBoxPluginsKeepTheirBuiltInClaimSemantics(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	accepted := time.Now().UTC()
	tmdb := storage.CreateMetadataProviderParams{LibraryID: library.ID, Key: "tmdb-plugin", Name: "TMDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTMDBPluginID,
		Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"external_alias", "name"},
		ContentProfile: storage.MetadataContentProfileAdult, TermsAcceptedAt: &accepted}
	if _, err := database.CreateMetadataProvider(ctx, tmdb); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("a TMDB plugin provider accepted adult content: %v", err)
	}
	tmdb.ContentProfile, tmdb.TermsAcceptedAt = storage.MetadataContentProfileGeneral, nil
	if _, err := database.CreateMetadataProvider(ctx, tmdb); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("a TMDB plugin provider was created without accepted terms: %v", err)
	}
	tmdb.TermsAcceptedAt = &accepted
	created, err := database.CreateMetadataProvider(ctx, tmdb)
	if err != nil || created.ClaimAdapter() != storage.MetadataProviderAdapterTMDB {
		t.Fatalf("TMDB plugin provider did not keep TMDB semantics: %#v %v", created, err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, created.ID, storage.UpdateMetadataProviderPolicyParams{
		ContentProfile: storage.MetadataContentProfileAdult}, "admin"); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("a TMDB plugin provider was switched to adult content: %v", err)
	}
	stash := storage.CreateMetadataProviderParams{LibraryID: library.ID, Key: "stash-plugin", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataStashBoxPluginID,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"name"}}
	if _, err := database.CreateMetadataProvider(ctx, stash); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("a stash-box plugin provider without external_alias was accepted: %v", err)
	}
	stash.AllowedFields = []string{"external_alias", "name"}
	created, err = database.CreateMetadataProvider(ctx, stash)
	if err != nil || created.ClaimAdapter() != storage.MetadataProviderAdapterStashBox {
		t.Fatalf("stash-box plugin provider did not keep stash-box semantics: %#v %v", created, err)
	}
}

func TestProviderHostApprovalsAreAdministratorGrantsTiedToTheCurrentHosts(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	created, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "custom-box", Name: "Custom stash-box", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: storage.MetadataStashBoxPluginID, Endpoint: "https://box.example.org/graphql",
		ImageHosts: []string{"img.example.org", "cdn.example.org"}, AllowedFields: []string{"external_alias"}})
	if err != nil {
		t.Fatal(err)
	}
	if endpoint, images := created.ApprovedProviderHosts(); endpoint != "" || len(images) != 0 || len(created.HostApprovals) != 0 {
		t.Fatalf("a custom endpoint was approved without an administrator: %q %v %#v", endpoint, images, created.HostApprovals)
	}
	if _, err := database.SetMetadataProviderHostApprovals(ctx, created.ID, []string{"evil.example.org"}, "admin"); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("a host that is neither the endpoint nor an image host was approved: %v", err)
	}
	approved, err := database.SetMetadataProviderHostApprovals(ctx, created.ID, []string{"BOX.example.org", "img.example.org"}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	endpoint, images := approved.ApprovedProviderHosts()
	if endpoint != "box.example.org" || strings.Join(images, ",") != "img.example.org" || len(approved.HostApprovals) != 2 ||
		approved.HostApprovals[0].ApprovedBy != "admin" || approved.HostApprovals[0].ApprovedAt.IsZero() {
		t.Fatalf("approvals were not recorded as grants: %q %v %#v", endpoint, images, approved.HostApprovals)
	}
	stored, err := database.GetMetadataProvider(ctx, created.ID)
	if err != nil || len(stored.HostApprovals) != 2 {
		t.Fatalf("approvals did not round-trip with the provider row: %#v %v", stored, err)
	}
	listed, err := database.ListMetadataProviders(ctx, library.ID)
	if err != nil || len(listed) != 1 || len(listed[0].HostApprovals) != 2 {
		t.Fatalf("approvals were not listed with the provider: %#v %v", listed, err)
	}
	revoked, err := database.SetMetadataProviderHostApprovals(ctx, created.ID, []string{"img.example.org"}, "admin")
	if endpoint, _ := revoked.ApprovedProviderHosts(); err != nil || endpoint != "" {
		t.Fatalf("an omitted host stayed approved: %q %v", endpoint, err)
	}

	// An approval binds the host it names: a changed endpoint host is not
	// approved until an administrator approves it again.
	moved := stored
	moved.Endpoint = "https://other.example.org/graphql"
	if endpoint, images := moved.ApprovedProviderHosts(); endpoint != "" || strings.Join(images, ",") != "img.example.org" {
		t.Fatalf("an approval followed the endpoint to a new host: %q %v", endpoint, images)
	}
}

func TestPresetConnectionsApproveTheirPresetHostsAndReapproveOnHostChange(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "First"})
	if err != nil {
		t.Fatal(err)
	}
	seal := func(string, string) (string, string, error) { return "nonce", "ciphertext", nil }
	params := storage.CreateMetadataProviderParams{LibraryID: library.ID, Key: "stashdb", Name: "StashDB",
		Version: "stash-box-v1", Adapter: storage.MetadataProviderAdapterStashBox,
		ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://stashdb.org/graphql",
		ImageHosts: []string{"stashdb.org", "images.stashdb.org"}, AllowedFields: []string{"external_alias"}, RequestBudget: 25,
		HostApprovals: []string{"stashdb.org", "images.stashdb.org"}}
	provider, err := database.UpsertMetadataProviderConnection(ctx, params, seal, "metadata-admin")
	if err != nil {
		t.Fatal(err)
	}
	stored, _ := database.GetMetadataProvider(ctx, provider.ID)
	if endpoint, images := stored.ApprovedProviderHosts(); endpoint != "stashdb.org" ||
		strings.Join(images, ",") != "images.stashdb.org,stashdb.org" {
		t.Fatalf("preset hosts were not approved at creation: %q %v", endpoint, images)
	}
	second, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Second"})
	if err != nil {
		t.Fatal(err)
	}
	inherited, err := database.ListMetadataProviders(ctx, second.ID)
	if err != nil || len(inherited) != 1 {
		t.Fatalf("connection was not inherited: %#v %v", inherited, err)
	}
	if endpoint, _ := inherited[0].ApprovedProviderHosts(); endpoint != "stashdb.org" {
		t.Fatalf("an inherited connection lost its approvals: %#v", inherited[0].HostApprovals)
	}
	params.Endpoint = "https://mirror.example.org/graphql"
	params.HostApprovals = []string{"images.stashdb.org"}
	if _, err := database.UpsertMetadataProviderConnection(ctx, params, seal, "metadata-admin"); err != nil {
		t.Fatal(err)
	}
	stored, _ = database.GetMetadataProvider(ctx, provider.ID)
	if endpoint, images := stored.ApprovedProviderHosts(); endpoint != "" || strings.Join(images, ",") != "images.stashdb.org" {
		t.Fatalf("a changed endpoint host kept an approval: %q %v %#v", endpoint, images, stored.HostApprovals)
	}
	params.HostApprovals = []string{"elsewhere.example.org"}
	if _, err := database.UpsertMetadataProviderConnection(ctx, params, seal, "metadata-admin"); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("a preset approved a host it does not use: %v", err)
	}
}
