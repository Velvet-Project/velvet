package storage

import (
	"context"
	"os"
	"testing"
)

// TestDirectoryAliasSearchEvidence measures directory search with aliases at a large library's scale:
// 26,000 performers, 163,000 scenes, two in three performers with an alias claim
// (about 35,000 alias keys). Evidence, not a contract: it runs only with VELVET_PERFORMER_ALIAS_EVIDENCE set,
// and logs medians and EXPLAIN ANALYZE.
func TestDirectoryAliasSearchEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_PERFORMER_ALIAS_EVIDENCE") == "" {
		t.Skip("set VELVET_PERFORMER_ALIAS_EVIDENCE to measure directory search with aliases")
	}
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if _, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
		Key: "profiles", Name: "Profiles", Version: "1", AllowedFields: []string{"aliases"}}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		 SELECT 'p-'||i, ?, 'performer', 'Performer '||i, 'performer '||i, 'performer '||i, '', '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z'
		 FROM generate_series(1, 26000) i`,
		`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		 SELECT 'sc-'||i, ?, 'Scene '||i, '2025-01-01T00:00:00Z', '2025-01-01T00:00:00Z' FROM generate_series(1, 163000) i`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		 SELECT 'sc-'||i, 'p-'||(1 + (i*7) % 26000), 0 FROM generate_series(1, 163000) i`,
		`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
		 SELECT 'c-'||i, 'p-'||i, 'aliases', '["Alias '||i||'", "Nick '||(i % 4000)||'"]', 'profiles', '1', '{}', 1, 100,
		   '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM generate_series(1, 26000) i WHERE i % 3 <> 0`,
		`INSERT INTO metadata_claim_match_keys (claim_id, match_key)
		 SELECT 'c-'||i, 'alias '||i FROM generate_series(1, 26000) i WHERE i % 3 <> 0
		 UNION ALL SELECT 'c-'||i, 'nick '||(i % 4000) FROM generate_series(1, 26000) i WHERE i % 3 <> 0`,
	} {
		args := []any{}
		if contains(statement, "?") {
			args = append(args, defaultLibraryID)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(statement), args...); err != nil {
			t.Fatalf("%.60s: %v", statement, err)
		}
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ label, query string }{
		{"a common substring (names and aliases)", "12"},
		{"a full name", "performer 25999"},
		{"an alias only", "nick 3999"},
		{"nothing", "zzz"},
		{"no search (the directory's first page)", ""},
	} {
		filters := EntityDirectoryFilters{Sort: "name", Direction: "asc", Limit: 60, Query: item.query}
		var page CatalogEntityDirectoryPage
		median := medianDuration(t, 7, func() (err error) {
			page, err = database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
			return err
		})
		t.Logf("search %s (%q): median %s, %d items of %d", item.label, item.query, median, len(page.Items), page.Total)
		query, _, arguments, _, err := database.entityDirectorySQL(defaultLibraryID, CatalogEntityPerformer, filters.withDefaults())
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("plan (%q):\n%s", item.query, explainDirectoryRead(t, ctx, database, query, arguments...))
	}
}
