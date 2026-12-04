package storage

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

func TestIdentityURLExternalID(t *testing.T) {
	t.Parallel()
	pattern := "https://www.babepedia.com/babe/{id}"
	for raw, want := range map[string]string{
		"https://www.babepedia.com/babe/Riley_Reid":   "Riley_Reid",
		"https://babepedia.com/babe/Riley_Reid/":      "Riley_Reid",
		"https://www.babepedia.com/babe/Riley%20Reid": "Riley_Reid",
		"https://www.babepedia.com/Babe/Riley_Reid":   "Riley_Reid",
	} {
		if got, ok := IdentityURLExternalID(pattern, raw); !ok || got != want {
			t.Fatalf("%s = %q %v", raw, got, ok)
		}
	}
	for _, raw := range []string{
		"http://www.babepedia.com/babe/Riley_Reid",
		"https://www.babepedia.com/babe/Riley_Reid?x=1",
		"https://www.babepedia.com/babe/Riley_Reid/extra",
		"https://evil.example/babe/Riley_Reid",
		"https://www.babepedia.com/gallery/Riley_Reid",
		"https://www.babepedia.com/babe/",
		"https://user@www.babepedia.com/babe/Riley_Reid",
	} {
		if got, ok := IdentityURLExternalID(pattern, raw); ok {
			t.Fatalf("%s matched %q", raw, got)
		}
	}
}

func TestSetupLinksPerformersWhoseURLsNameTheSite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, libraryID := openIdentityAliasTestDatabase(t)
	performer := createIdentityAliasTestPerformer(t, database, libraryID, "Rilla Rook")
	other := createIdentityAliasTestPerformer(t, database, libraryID, "Someone Else")
	stashdb, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: libraryID, Key: "stashdb", Name: "StashDB", Version: "1", Adapter: MetadataProviderAdapterStashBox,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "urls"},
	})
	if err != nil {
		t.Fatal(err)
	}
	accumulateIdentityAliasTestURLs(t, database, stashdb.ID, performer.ID, "https://www.babepedia.com/babe/Riley_Reid")
	accumulateIdentityAliasTestURLs(t, database, stashdb.ID, other.ID, "https://www.iafd.com/person.rme/id=1")
	provider, err := database.UpsertMetadataProviderConnection(ctx, CreateMetadataProviderParams{
		LibraryID: libraryID, Key: "babepedia", Name: "Babepedia", Version: "1", Endpoint: "https://www.babepedia.com",
		Adapter: MetadataProviderAdapterPlugin, PluginID: MetadataBabepediaPluginID, AllowedFields: []string{"external_alias"},
		RefreshPolicy: MetadataRefreshPolicyOnInterest, IdentityURLs: []string{"https://www.babepedia.com/babe/{id}"},
		SecretReference: "public"}, func(string, string) (string, string, error) { return "nonce", "ciphertext", nil }, "admin")
	if err != nil {
		t.Fatal(err)
	}
	graph, err := database.GetCatalogEntityGraph(ctx, performer.ID)
	if err != nil || !hasIdentityAliasTestAlias(graph, "babepedia", "Riley_Reid") {
		t.Fatalf("alias missing: %+v %v", graph.Aliases, err)
	}
	graph, _ = database.GetCatalogEntityGraph(ctx, other.ID)
	if hasIdentityAliasTestAlias(graph, "babepedia", "") {
		t.Fatal("performer without a Babepedia URL linked")
	}
	var targets int
	_ = database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM metadata_provider_refresh_targets WHERE provider_id=?`,
		provider.ID).Scan(&targets)
	if targets != 0 {
		t.Fatalf("setup queued %d fetches", targets)
	}
}

func TestLinkSkipsRejectedMatchesAndExistingAliases(t *testing.T) {
	t.Parallel()
	for _, decision := range []string{MetadataMatchUnmatched, MetadataMatchKeepSeparate} {
		t.Run(decision, func(t *testing.T) {
			ctx := context.Background()
			database, libraryID := openIdentityAliasTestDatabase(t)
			performer := createIdentityAliasTestPerformer(t, database, libraryID, "Rilla Rook")
			provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
				LibraryID: libraryID, Key: "babepedia", Name: "Babepedia", Version: "1", Adapter: MetadataProviderAdapterPlugin,
				PluginID: MetadataBabepediaPluginID, Endpoint: "https://www.babepedia.com", AllowedFields: []string{"external_alias"},
			})
			if err != nil {
				t.Fatal(err)
			}
			input := MetadataMatchCandidateInput{ExternalID: "Riley_Reid", DisplayName: "Rilla Rook", EvidenceJSON: []byte(`{}`)}
			candidates, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
				[]MetadataMatchCandidateInput{input}, time.Now().UTC())
			if err != nil || len(candidates) != 1 {
				t.Fatalf("create candidate: %v %v", candidates, err)
			}
			reviewed, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID, decision, "admin")
			if err != nil {
				t.Fatal(err)
			}
			for _, unavailable := range []bool{false, true} {
				input.Unavailable = unavailable
				refreshed, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
					[]MetadataMatchCandidateInput{input}, time.Now().UTC())
				if err != nil || len(refreshed) != 1 {
					t.Fatalf("refresh candidate: %v %v", refreshed, err)
				}
				candidate := refreshed[0]
				if candidate.Status != decision || candidate.Available != !unavailable ||
					candidate.ReviewedBy != reviewed.ReviewedBy || candidate.ReviewedAt == nil ||
					reviewed.ReviewedAt == nil || !candidate.ReviewedAt.Equal(*reviewed.ReviewedAt) {
					t.Fatalf("refresh changed review or availability: %+v", candidate)
				}
				if added, err := database.LinkMetadataIdentityAlias(ctx, provider.ID, performer.ID, input.ExternalID); err != nil || added {
					t.Errorf("rejected match relinked (unavailable=%v): added=%v err=%v", unavailable, added, err)
				}
				graph, err := database.GetCatalogEntityGraph(ctx, performer.ID)
				if err != nil {
					t.Fatal(err)
				}
				if hasIdentityAliasTestAlias(graph, provider.Key, "") {
					t.Errorf("rejected namespace alias persisted (unavailable=%v): %+v", unavailable, graph.Aliases)
				}
				if got, err := database.GetMetadataMatchDecision(ctx, provider.ID, performer.ID, input.ExternalID); err != nil || got != decision {
					t.Errorf("rejection hidden (unavailable=%v): decision=%q err=%v", unavailable, got, err)
				}
			}
			if t.Failed() {
				return
			}
			if added, err := database.LinkMetadataIdentityAlias(ctx, provider.ID, performer.ID, "Riley_Reid_2"); err != nil || !added {
				t.Fatalf("different identity not linked: %v %v", added, err)
			}
			graph, err := database.GetCatalogEntityGraph(ctx, performer.ID)
			if err != nil || !hasIdentityAliasTestAlias(graph, provider.Key, "Riley_Reid_2") {
				t.Fatalf("different identity alias missing: %+v %v", graph.Aliases, err)
			}
			if added, err := database.LinkMetadataIdentityAlias(ctx, provider.ID, performer.ID, "Riley_Reid_3"); err != nil || added {
				t.Fatalf("second alias in the same namespace: %v %v", added, err)
			}
		})
	}
}

func openIdentityAliasTestDatabase(t *testing.T) (*Database, string) {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open identity alias database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Identity aliases"})
	if err != nil {
		t.Fatalf("create identity alias library: %v", err)
	}
	return database, library.ID
}

func createIdentityAliasTestPerformer(t *testing.T, database *Database, libraryID, name string) CatalogEntity {
	t.Helper()
	entity, err := database.CreateCatalogEntity(context.Background(), CreateCatalogEntityParams{LibraryID: libraryID,
		Kind: CatalogEntityPerformer, Name: name})
	if err != nil {
		t.Fatalf("create performer %q: %v", name, err)
	}
	return entity
}

func accumulateIdentityAliasTestURLs(t *testing.T, database *Database, providerID, entityID string, urls ...string) {
	t.Helper()
	values := make([]map[string]string, 0, len(urls))
	for _, raw := range urls {
		values = append(values, map[string]string{"url": raw})
	}
	encoded, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.AccumulateMetadataClaims(context.Background(), providerID, entityID, []ProviderMetadataClaim{{
		Field: "urls", ValueJSON: encoded, EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 50,
		ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatalf("accumulate urls: %v", err)
	}
}

// hasIdentityAliasTestAlias reports an alias in namespace, with externalID
// unless externalID is empty.
func hasIdentityAliasTestAlias(graph CatalogEntityGraph, namespace, externalID string) bool {
	for _, alias := range graph.Aliases {
		if alias.Namespace == namespace && (externalID == "" || alias.ExternalID == externalID) {
			return true
		}
	}
	return false
}
