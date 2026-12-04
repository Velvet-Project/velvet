package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Plugin claims and evidence may carry their own timestamps. They are opaque
// evidence: only the observation time Core stamped on receipt orders claims
// and expires TMDB claims.
func TestPluginSuppliedTimesNeverDriveClaimRecency(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Original name"})
	if err != nil {
		t.Fatal(err)
	}
	provider := func(key, pluginID string) storage.MetadataProvider {
		t.Helper()
		created, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: library.ID,
			Key: key, Name: key, Version: "1", Adapter: storage.MetadataProviderAdapterPlugin, PluginID: pluginID,
			AllowedFields: []string{"external_alias", "name"}})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	older, newer := provider("plugin-older", "app.velvetproject.metadata.one"), provider("plugin-newer", "app.velvetproject.metadata.two")
	observed := time.Now().UTC().Add(-time.Hour)
	claim := func(value, evidence string, at time.Time) []storage.ProviderMetadataClaim {
		return []storage.ProviderMetadataClaim{{Field: "name", ValueJSON: json.RawMessage(value),
			EvidenceJSON: json.RawMessage(evidence), Confidence: 0.9, Authority: 40, ObservedAt: at}}
	}
	// The claim Core observed first says it is from the far future; the one
	// Core observed later says it is from 1970.
	if _, err := database.AccumulateMetadataClaims(ctx, older.ID, entity.ID, claim(`"Future-dated"`,
		`{"plugin":{"id":"app.velvetproject.metadata.one"},"sourceEvidence":{"observedAt":"2999-01-01T00:00:00Z","updatedAt":"2999-01-01T00:00:00Z"}}`,
		observed)); err != nil {
		t.Fatal(err)
	}
	if _, err := database.AccumulateMetadataClaims(ctx, newer.ID, entity.ID, claim(`"Past-dated"`,
		`{"plugin":{"id":"app.velvetproject.metadata.two"},"sourceEvidence":{"observedAt":"1970-01-01T00:00:00Z","updatedAt":"1970-01-01T00:00:00Z"}}`,
		observed.Add(time.Minute))); err != nil {
		t.Fatal(err)
	}
	resolution, err := database.ResolveMetadataField(ctx, entity.ID, "name")
	if err != nil || string(resolution.ValueJSON) != `"Past-dated"` ||
		resolution.Reason != "most recently observed among equal-ranked claims" {
		t.Fatalf("a plugin-supplied time changed claim ordering: %#v %v", resolution, err)
	}

	// A TMDB-plugin claim Core observed over six months ago expires, whatever
	// expiry its evidence claims.
	accepted := time.Now().UTC()
	tmdb, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "tmdb", Name: "TMDB", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: storage.MetadataTMDBPluginID, ContentProfile: storage.MetadataContentProfileGeneral,
		TermsAcceptedAt: &accepted, AllowedFields: []string{"external_alias", "overview"}})
	if err != nil {
		t.Fatal(err)
	}
	stale := []storage.ProviderMetadataClaim{{Field: "overview", ValueJSON: json.RawMessage(`"Stale overview"`),
		EvidenceJSON: json.RawMessage(`{"sourceEvidence":{"cacheExpiresAt":"2999-01-01T00:00:00Z"}}`), Confidence: 1,
		Authority: 50, ObservedAt: time.Now().UTC().AddDate(0, -7, 0)}}
	if _, err := database.AccumulateMetadataClaims(ctx, tmdb.ID, entity.ID, stale); err != nil {
		t.Fatal(err)
	}
	if resolution, err := database.ResolveMetadataField(ctx, entity.ID, "overview"); !errors.Is(err, storage.ErrMetadataResolutionNotFound) {
		t.Fatalf("an expired TMDB-plugin claim resolved because of its own evidence: %#v %v", resolution, err)
	}
}
