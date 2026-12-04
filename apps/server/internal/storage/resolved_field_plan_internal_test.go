package storage

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestResolvedEntityFieldPlanEvidence seeds a performer catalog in which each performer has
// several providers' profile claims, and prints EXPLAIN ANALYZE of every caller of
// resolvedEntityFieldSQL with a median wall time. It is evidence tooling, not a
// regression gate: it runs only when VELVET_PERF_PLANS=1. VELVET_PERF_PERFORMERS scales the
// catalog (default 40000).
func TestResolvedEntityFieldPlanEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_PERF_PLANS") != "1" {
		t.Skip("set VELVET_PERF_PLANS=1 to print resolved-field plan evidence")
	}
	performers := 40000
	if value, err := strconv.Atoi(os.Getenv("VELVET_PERF_PERFORMERS")); err == nil && value > 0 {
		performers = value
	}
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	started := time.Now()
	seedResolvedFieldCatalog(t, ctx, database, performers)
	t.Logf("seeded %d performers in %s", performers, time.Since(started).Round(time.Millisecond))
	for _, sample := range resolvedFieldCallerQueries(t, database, performers) {
		duration := medianDuration(t, 5, func() error {
			rows, err := database.sql.QueryContext(ctx, database.bind(sample.query), sample.args...)
			if err != nil {
				return err
			}
			for rows.Next() {
			}
			if err := rows.Err(); err != nil {
				return err
			}
			return rows.Close()
		})
		t.Logf("== %s: median %s\n%s", sample.name, duration.Round(10*time.Microsecond),
			explainAnalyze(t, ctx, database, sample.query, sample.args...))
	}
}

type resolvedFieldSample struct {
	name, query string
	args        []any
}

// resolvedFieldCallerQueries are the statements the callers of resolvedEntityFieldSQL send, built
// by the callers' own SQL builders where they have one.
func resolvedFieldCallerQueries(t *testing.T, database *Database, performers int) []resolvedFieldSample {
	t.Helper()
	var samples []resolvedFieldSample
	// content_category_refresh.go: one drain batch of genders.
	ids := make([]string, 0, contentCategoryBatch)
	for index := range min(contentCategoryBatch, performers) {
		ids = append(ids, fmt.Sprintf("pf-%07d", 1+index*(performers/contentCategoryBatch)))
	}
	placeholders, arguments := idPlaceholders(ids)
	resolved, resolvedArguments := database.resolvedEntityFieldSQL("entity", "gender")
	samples = append(samples, resolvedFieldSample{"content gender batch (1000 performers)", `SELECT entity.id,` + resolved +
		`,entity.content_gender, entity.content_gender_group FROM catalog_entities entity WHERE entity.kind='performer'
		AND entity.id IN (` + placeholders + `)`, append(resolvedArguments, arguments...)})
	// entities.go: the performer directory's resolved-field filters and sort.
	for _, example := range []struct {
		name    string
		filters EntityDirectoryFilters
	}{
		{"directory gender=female, name sort", EntityDirectoryFilters{Gender: []string{"female"}, Sort: "name", Direction: "asc", Limit: 50}},
		{"directory gender=male, name sort", EntityDirectoryFilters{Gender: []string{"male"}, Sort: "name", Direction: "asc", Limit: 50}},
		{"directory country=US+eye=blue", EntityDirectoryFilters{Country: []string{"US"}, EyeColor: []string{"blue"}, Sort: "name",
			Direction: "asc", Limit: 50}},
		{"directory birth_date sort", EntityDirectoryFilters{Sort: "birth_date", Direction: "desc", Limit: 50}},
		{"directory active only", EntityDirectoryFilters{ActiveOnly: true, Sort: "name", Direction: "asc", Limit: 50}},
	} {
		query, count, args, countArgs, err := database.entityDirectorySQL(defaultLibraryID, CatalogEntityPerformer,
			example.filters.withDefaults())
		if err != nil {
			t.Fatal(err)
		}
		samples = append(samples, resolvedFieldSample{example.name + " (page)", query, args},
			resolvedFieldSample{example.name + " (count)", count, countArgs})
	}
	// VELVET_PERF_EXPERIMENT=1 adds the set-based form a whole-library read could take instead
	// (each claim of the field ranked once, then hash-joined): it only has an index to start from
	// for gender (relational_metadata_claims_gender_observed_idx), so it is measured, not used.
	if os.Getenv("VELVET_PERF_EXPERIMENT") == "1" {
		unexpired, expiryArgs := unexpiredClaimSQL(entityClaimExpiry, "p", "c", database.claimResolutionNow())
		experiment := `WITH ranked AS (SELECT DISTINCT ON (c.entity_id) c.entity_id, c.value_json
			FROM relational_metadata_claims c JOIN metadata_providers p ON p.library_id=? AND p.provider_key=c.provider
			WHERE c.field_name='gender' AND ` + unexpired + ` ORDER BY c.entity_id, ` + entityClaimRankOrder + `)
			SELECT COUNT(*) FROM catalog_entities e
			LEFT JOIN metadata_overrides o ON o.entity_id=e.id AND o.field_name='gender' AND o.active_key='active'
			LEFT JOIN ranked r ON r.entity_id=e.id
			WHERE e.library_id=? AND e.kind='performer' AND LOWER(COALESCE(o.value_json, r.value_json, 'null')) IN (?)`
		samples = append(samples, resolvedFieldSample{"EXPERIMENT set-based gender=female count", experiment,
			append(append([]any{defaultLibraryID}, expiryArgs...), defaultLibraryID, `"female"`)})
	}
	// featured_categories.go: every tag's category and aliases.
	category, categoryArguments := database.resolvedEntityFieldSQL("catalog_entities", "category")
	aliases, aliasArguments := database.resolvedEntityFieldSQL("catalog_entities", "aliases")
	samples = append(samples, resolvedFieldSample{"featured tags", `SELECT id, name, name_key, ` + category + `, ` + aliases +
		` FROM catalog_entities WHERE library_id=? AND kind='tag' ORDER BY id LIMIT 500`,
		append(append(append([]any{}, categoryArguments...), aliasArguments...), defaultLibraryID)})
	// performer_proposal_evidence.go: a two-performer review item's sixteen profile fields.
	columns, args := []string{}, []any{}
	for _, field := range performerProposalProfileFields {
		column, fieldArgs := database.resolvedEntityFieldSQL("entity", field)
		columns, args = append(columns, column), append(args, fieldArgs...)
	}
	samples = append(samples, resolvedFieldSample{"review item profiles (2 performers)", `SELECT entity.id,` +
		strings.Join(columns, ",") + ` FROM catalog_entities entity WHERE entity.id IN (?,?) AND entity.library_id = ?`,
		append(args, "pf-0000001", "pf-0000002", defaultLibraryID)})
	// performer_identity.go (performerProfilesTx): the identity check's gender, birth date and
	// country of the records it compares, with their scene and claim counts.
	gender, genderArgs := database.resolvedEntityFieldSQL("catalog_entities", "gender")
	birth, birthArgs := database.resolvedEntityFieldSQL("catalog_entities", "birth_date")
	country, countryArgs := database.resolvedEntityFieldSQL("catalog_entities", "country")
	samples = append(samples, resolvedFieldSample{"identity check profiles (2 performers)", `SELECT id, ` + gender + `, ` +
		birth + `, ` + country + `,
		(SELECT COUNT(*) FROM scene_entity_relationships rel WHERE rel.entity_id = catalog_entities.id),
		(SELECT COUNT(*) FROM relational_metadata_claims claim WHERE claim.entity_id = catalog_entities.id)
		FROM catalog_entities WHERE id = ANY(CAST(? AS text[]))`,
		append(append(append(append([]any{}, genderArgs...), birthArgs...), countryArgs...), []string{"pf-0000001", "pf-0000002"})})
	// performer_identity_proposals.go: a proposal page's four resolved fields of its performers.
	columns, args = []string{}, []any{}
	for _, field := range []string{"country", "birth_date", "disambiguation", "aliases"} {
		column, fieldArgs := database.resolvedEntityFieldSQL("entity", field)
		columns, args = append(columns, column), append(args, fieldArgs...)
	}
	samples = append(samples, resolvedFieldSample{"proposal page fields (2 performers)", `SELECT entity.id,` +
		strings.Join(columns, ",") + ` FROM catalog_entities entity WHERE entity.id IN (?,?) AND entity.library_id = ?`,
		append(args, "pf-0000001", "pf-0000002", defaultLibraryID)})
	return samples
}

func explainAnalyze(t *testing.T, ctx context.Context, database *Database, query string, args ...any) string {
	t.Helper()
	rows, err := database.sql.QueryContext(ctx, database.bind(`EXPLAIN (ANALYZE, BUFFERS) `+query), args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	lines := []string{}
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	return strings.Join(lines, "\n")
}

// seedResolvedFieldCatalog seeds performers that each hold two or three providers' IDs with
// those providers' profile claims, a provider no library row names, a few active overrides, and
// tags with categories, then analyzes.
func seedResolvedFieldCatalog(t *testing.T, ctx context.Context, database *Database, performers int) {
	t.Helper()
	for _, key := range []string{"stashdb", "theporndb", "fansdb"} {
		if _, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID, Key: key,
			Name: key, Version: "1", AllowedFields: []string{"name", "gender"}}); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, database.bind(query), args...); err != nil {
			t.Fatalf("%.80s: %v", query, err)
		}
	}
	put(`SET LOCAL session_replication_role = replica`)
	put(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		SELECT 'pf-' || lpad(n::text, 7, '0'), ?, 'performer', 'Performer ' || n, 'performer ' || n, 'performer ' || n, '',
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM generate_series(1, ?) n`, defaultLibraryID, performers)
	// Provider k of 0..2 (stashdb, theporndb, fansdb) holds performer n unless n % 3 = k and n % 2 = 0, so
	// a third of performers have two providers and the rest three; "legacy" names no provider row.
	put(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,
			confidence,authority,observed_at,created_at)
		SELECT 'rc-' || n || '-' || k || '-' || f.name, 'pf-' || lpad(n::text, 7, '0'), f.name,
			CASE f.name
				WHEN 'name' THEN to_jsonb('Performer ' || n)::text
				WHEN 'gender' THEN to_jsonb(CASE WHEN n % 10 < 7 THEN 'FEMALE' WHEN n % 10 < 9 THEN 'MALE' ELSE 'TRANSGENDER_FEMALE' END)::text
				WHEN 'birth_date' THEN to_jsonb(to_char(date '1970-01-01' + ((n * 37 + k) % 12000), 'YYYY-MM-DD'))::text
				WHEN 'country' THEN to_jsonb((ARRAY['US','CZ','RU','GB','HU','FR'])[1 + (n + k) % 6])::text
				WHEN 'eye_color' THEN to_jsonb((ARRAY['blue','brown','green','hazel'])[1 + n % 4])::text
				WHEN 'hair_color' THEN to_jsonb((ARRAY['blonde','brunette','black','red'])[1 + (n + k) % 4])::text
				WHEN 'height_cm' THEN (150 + n % 40)::text
				WHEN 'aliases' THEN jsonb_build_array('Alias ' || n, 'Other ' || n)::text
				WHEN 'urls' THEN jsonb_build_array(jsonb_build_object('url', 'https://www.iafd.com/person.rme/id=' || n))::text
				WHEN 'death_date' THEN to_jsonb(CASE WHEN n % 50 = 0 THEN '2020-01-01' ELSE '' END)::text
				ELSE to_jsonb('Note ' || n)::text END,
			(ARRAY['stashdb','theporndb','fansdb','legacy'])[1 + k], '1', '{"externalId":"x-' || n || '"}', 1 - k * 0.1,
			100 - k * 10, to_char(timestamp '2026-01-01' + ((n * 13 + k * 7) % 100000) * interval '1 minute', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
			'2026-01-01T00:00:00Z'
		FROM generate_series(1, ?) n CROSS JOIN generate_series(0, 3) k
		CROSS JOIN (VALUES ('name'),('gender'),('birth_date'),('country'),('eye_color'),('hair_color'),('height_cm'),
			('aliases'),('urls'),('death_date'),('disambiguation')) f(name)
		WHERE (k < 3 AND NOT (n % 3 = k AND n % 2 = 0)) OR (k = 3 AND n % 5 = 0)`, performers)
	put(`INSERT INTO metadata_overrides (id,entity_id,field_name,value_json,actor,active_key,created_at,cleared_at,cleared_by)
		SELECT 'ov-' || n, 'pf-' || lpad(n::text, 7, '0'), 'gender', '"MALE"', 'admin', 'active', '2026-02-01T00:00:00Z', '', ''
		FROM generate_series(1, ?, 50) n`, performers)
	tags := max(performers/10, 10)
	put(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		SELECT 'tg-' || lpad(n::text, 7, '0'), ?, 'tag', 'Tag ' || n, 'tag ' || n, 'tag ' || n, '',
			'2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM generate_series(1, ?) n`, defaultLibraryID, tags)
	put(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,
			confidence,authority,observed_at,created_at)
		SELECT 'tc-' || n || '-' || f, 'tg-' || lpad(n::text, 7, '0'), f,
			CASE f WHEN 'category' THEN '{"name":"Action","group":"ACTION"}' ELSE '["tag alias ' || n || '"]' END,
			'stashdb', '1', '{}', 1, 100, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
		FROM generate_series(1, ?) n CROSS JOIN (VALUES ('category'),('aliases')) v(f)`, tags)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
}
