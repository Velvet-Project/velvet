package stashimport_test

import (
	"context"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A Stash import has no discovery state to keep, so both entry points enroll
// the imported scenes for every enabled, outbound provider that declares
// SceneDiscovery, whatever its key, unless the scene already carries that
// provider's alias.

// connectDiscoveryProviders adds, to libraryID, outbound stash-box providers
// under custom keys at a private endpoint (privatebox) and at StashDB's
// endpoint (mirrorbox), the same provider with outbound access off
// (closedbox), and an outbound provider without SceneDiscovery (custom).
func connectDiscoveryProviders(t *testing.T, database *storage.Database, libraryID string) map[string]string {
	t.Helper()
	keys := map[string]string{}
	for _, spec := range []struct {
		key, adapter, endpoint string
		outbound               bool
	}{
		{"privatebox", storage.MetadataProviderAdapterStashBox, "https://stash.example/graphql", true},
		{"mirrorbox", storage.MetadataProviderAdapterStashBox, "https://stashdb.org/graphql", true},
		{"closedbox", storage.MetadataProviderAdapterStashBox, "https://closed.example/graphql", false},
		{"custom", storage.MetadataProviderAdapterCustomJSON, "https://metadata.example/claims", true},
	} {
		params := storage.CreateMetadataProviderParams{LibraryID: libraryID, Key: spec.key, Name: spec.key,
			Version: "1", Adapter: spec.adapter, Endpoint: spec.endpoint, AllowedFields: []string{"external_alias"}}
		if spec.adapter == storage.MetadataProviderAdapterStashBox {
			params.ContentProfile = storage.MetadataContentProfileAdult
		}
		provider, err := database.CreateMetadataProviderWithCredential(context.Background(), params, "nonce",
			"ciphertext", "operator", spec.outbound)
		if err != nil {
			t.Fatalf("connect %s: %v", spec.key, err)
		}
		keys[provider.ID] = spec.key
	}
	return keys
}

// discoveryTargets lists the due discovery targets by provider key, with
// sorted scene IDs.
func discoveryTargets(t *testing.T, database *storage.Database, keys map[string]string) map[string][]string {
	t.Helper()
	due, err := database.ListDueMetadataProviderRefreshTargets(context.Background(), time.Now().UTC().Add(time.Second), 100)
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string][]string{}
	for _, target := range due {
		if target.Purpose == "discovery" {
			targets[keys[target.ProviderID]] = append(targets[keys[target.ProviderID]], target.EntityID)
		}
	}
	for key := range targets {
		sort.Strings(targets[key])
	}
	return targets
}

func sceneIDs(t *testing.T, database *storage.Database, libraryID string, except ...string) []string {
	t.Helper()
	scenes, err := database.ListScenes(context.Background(), libraryID)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, scene := range scenes {
		if !slices.Contains(except, scene.ID) {
			ids = append(ids, scene.ID)
		}
	}
	sort.Strings(ids)
	return ids
}
