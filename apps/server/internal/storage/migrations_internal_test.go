package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

func TestMigrationRegistryUsesOrderedTimestampIDs(t *testing.T) {
	t.Parallel()
	if err := validateMigrationRegistry(migrations); err != nil {
		t.Fatalf("validate migration registry: %v", err)
	}

	expected := []struct {
		id   int64
		name string
	}{
		{20260809090000, "server settings foundation"},
		{20260809091000, "library sources"},
		{20260809092000, "multi-source libraries"},
		{20260809093000, "library scan inventory"},
		{20260809094000, "incremental scan reconciliation"},
		{20260809095000, "technical media inspection"},
		{20260810100000, "canonical media graph"},
		{20260810101000, "scanner catalog reconciliation"},
		{20260810102000, "relational catalog entities"},
		{20260810103000, "metadata providers and resolution"},
		{20260810104000, "dedupe evidence and decisions"},
		{20260810105000, "durable operational jobs"},
		{20260810110000, "assisted curation previews and provenance"},
		{20260811090000, "redacted authorization audit"},
		{20260811100000, "generated asset identity"},
		{20260811110000, "image and gallery catalog"},
		{20260812090000, "catalog artwork bindings"},
		{20260812091000, "edition marker timings"},
		{20260812092000, "seek asset rendition links"},
		{20260812093000, "opaque playback sessions"},
		{20260812094000, "opaque playback resources"},
		{20260812095000, "playback execution plans"},
		{20260812100000, "playback replica selection"},
		{20260812101000, "playback executor device"},
		{20260812102000, "playback session ownership"},
		{20260812103000, "playback stream plans"},
		{20260812104000, "transactional catalog event outbox"},
		{20260812105000, "metadata provider adapters"},
		{20260812110000, "metadata provider refresh governance"},
		{20260812111000, "metadata provider match review"},
		{20260812112000, "metadata provider paged sync evidence"},
		{20260812113000, "metadata provider match availability"},
		{20260812114000, "provider gallery scene relationships"},
		{20260812115000, "metadata provider refresh targets"},
		{20260812120000, "metadata gallery refresh policy"},
		{20260812121000, "timed action sidecars"},
		{20260813001000, "timed action motion summaries"},
		{20260813002000, "bounded playback activity lifecycle"},
		{20260813003000, "physical file lifecycle"},
		{20260813004000, "installation backup and restore"},
		{20260817001000, "extension relationship proposals"},
		{20260817002000, "extension job ownership"},
		{20260817002100, "manual relationship rejection authority"},
		{20260817002200, "extension proposal generations"},
		{20260817003000, "server managed client policy"},
		{20260818001000, "playback client xr mode"},
		{20260818002000, "canonical presentation rendering metadata"},
		{20260820001000, "typed media fingerprints"},
		{20260821001000, "encrypted metadata provider credentials"},
		{20260821002000, "one-shot metadata provider discovery"},
		{20260823001000, "generated asset repair lookup"},
		{20260824001000, "discovery first scan inventory"},
		{20260824002000, "backfill scan phases"},
		{20260824003000, "scan inventory pagination index"},
		{20260824004000, "metadata discovery backfill"},
		{20260824005000, "tmdb scene identity claims"},
		{20260825001000, "scoped metadata refresh"},
		{20260827001000, "system-managed library sources"},
		{20260827002000, "fingerprint backfill lookup indexes"},
		{20260904195000, "runnable job ordering index"},
		{20260904221000, "incremental scan outcome counts"},
		{20260919001000, "monorepo compatibility checkpoint"},
		{20260919002000, "scene metadata overrides"},
		{20260919002100, "scene metadata override history"},
		{20260920001000, "durable automatic artwork candidates"},
		{20260920002000, "artwork candidate request ordering"},
		{20260920003000, "gallery import policy"},
		{20260921001000, "persist single location scan scope"},
		{20260924001000, "canonical scene identity merges"},
		{20260925001000, "gallery entity lookup"},
		{20260925002000, "provider gallery location lookup"},
		{20261001001000, "catalog merge reversal"},
		{20261002040000, "unreviewed VR canvas classification"},
		{20261003001000, "metadata credential endpoint host binding"},
		{20261005001000, "performance journey samples"},
		{20261005002000, "core home rails"},
	}
	// The pinned list guards applied history; later migrations may append freely.
	if len(migrations) < len(expected) {
		t.Fatalf("expected at least %d immutable migrations, got %d", len(expected), len(migrations))
	}
	// The GPU file quarantine sorts after every migration on main and the
	// pending branches (20261119230000-230200, 20261120090000-090100, 20261121000000-000400).
	quarantineIndex := -1
	for index, item := range migrations {
		if item.version == migrationGPUFileQuarantine {
			quarantineIndex = index
		}
	}
	if quarantineIndex < 0 || quarantineIndex+1 >= len(migrations) {
		t.Fatalf("GPU file quarantine migration missing or last (index %d)", quarantineIndex)
	}
	quarantine := migrations[quarantineIndex]
	if quarantine.version != 20261122000000 || quarantine.name != "GPU file quarantine" ||
		len(quarantine.statements) != 2 || currentSchemaVersion < 20261122000000 {
		t.Fatalf("GPU file quarantine migration = (%d, %q), current schema %d",
			quarantine.version, quarantine.name, currentSchemaVersion)
	}
	// Its additive repair for development databases that applied the first
	// version follows it directly. Later
	// migrations (studio content memberships) come after both.
	repair := migrations[quarantineIndex+1]
	if repair.version != 20261122000100 || repair.name != "GPU file quarantine repair" || repair.repair == nil ||
		currentSchemaVersion < 20261122000100 {
		t.Fatalf("migration after the quarantine = (%d, %q), current schema %d", repair.version, repair.name,
			currentSchemaVersion)
	}
	for index, want := range expected {
		got := migrations[index]
		if got.version != want.id || got.name != want.name {
			t.Fatalf("migration %d identity changed: got (%d, %q), want (%d, %q)", index, got.version, got.name, want.id, want.name)
		}
	}
	var streamPlanMigration migration
	for _, item := range migrations {
		if item.version == migrationPlaybackStreamPlans {
			streamPlanMigration = item
			break
		}
	}
	if !strings.Contains(strings.Join(streamPlanMigration.statements, "\n"),
		"UPDATE media_inspections SET status = 'pending'") {
		t.Fatal("stream-plan migration must requeue completed inspections for HDR/subtitle backfill")
	}
	var managedSourceMigration migration
	for _, item := range migrations {
		if item.version == migrationSystemManagedLibrarySources {
			managedSourceMigration = item
			break
		}
	}
	managedSourceSQL := strings.Join(managedSourceMigration.statements, "\n")
	if !strings.Contains(managedSourceSQL, "WHERE name LIKE 'Metadata images %'") || strings.Contains(managedSourceSQL, "locator LIKE") {
		t.Fatal("system-managed source migration must cover custom metadata image roots by durable generated name")
	}

	const expectedCommonDigest = "895db7d1aa90c5c74d018d7a5a8bea6696505d341202adf69156e496c8ddbf75"
	// Preserve the existing history checksum when appending the runnable-index migration.
	var priorHistory []migration
	for _, item := range migrations {
		if item.version <= migrationFingerprintBackfillLookup {
			priorHistory = append(priorHistory, item)
		}
	}
	if got := migrationStatementsDigest(priorHistory, func(item migration) []string { return item.statements }); expectedCommonDigest != "" && got != expectedCommonDigest {
		t.Fatalf("embedded common migration history changed: got %s, want %s; add a new timestamp migration instead of editing applied SQL", got, expectedCommonDigest)
	}
}

func migrationStatementsDigest(registry []migration, statements func(migration) []string) string {
	digest := sha256.New()
	for _, item := range registry {
		_, _ = fmt.Fprintf(digest, "%d\x00%s\x00", item.version, item.name)
		for _, statement := range statements(item) {
			_, _ = fmt.Fprintf(digest, "%d\x00%s\x00", len(statement), statement)
		}
	}
	return fmt.Sprintf("%x", digest.Sum(nil))
}

func TestMigrationRegistryRejectsLegacySequentialIDs(t *testing.T) {
	t.Parallel()
	err := validateMigrationRegistry([]migration{{
		version:    18,
		name:       "legacy sequential migration",
		statements: []string{"SELECT 1"},
	}})
	if err == nil || !strings.Contains(err.Error(), "14-digit UTC timestamp ID") {
		t.Fatalf("expected timestamp ID validation, got %v", err)
	}
}

func TestCoreMigrationsExcludeOptionalPersonalizationStorage(t *testing.T) {
	t.Parallel()
	statements := make([]string, 0)
	for _, item := range migrations {
		statements = append(statements, item.statements...)
	}
	coreSchema := strings.ToLower(strings.Join(statements, "\n"))
	for _, table := range []string{
		"user_profiles", "personalization_events", "saved_views", "favorites", "playback_history",
		"resume_points", "playlists", "user_preferences", "user_exclusions",
	} {
		if strings.Contains(coreSchema, "create table "+table) || strings.Contains(coreSchema, "create table if not exists "+table) {
			t.Fatalf("optional personalization table %q entered the Core schema", table)
		}
	}
}

func TestGenderExpiryIndexUpgradePreservesMatchingIndexAndRebuildsOthers(t *testing.T) {
	t.Parallel()
	const indexName = "relational_metadata_claims_gender_observed_idx"
	// PostgreSQL's definition of an index a deployed server built by hand.
	const handBuiltDefinition = `CREATE INDEX relational_metadata_claims_gender_observed_idx ON public.relational_metadata_claims USING btree (observed_at COLLATE "C") WHERE ((field_name)::text = 'gender'::text)`
	ctx := context.Background()
	for _, test := range []struct {
		name       string
		definition string
		keep       bool
		through    int64
	}{
		{"hand-built", handBuiltDefinition, true, migrationPerformerIdentityActions},
		// The statement that index was built with: an expression in double parentheses,
		// which PostgreSQL stores as a column with a collation.
		{"hand-built as written", `CREATE INDEX relational_metadata_claims_gender_observed_idx ON relational_metadata_claims ((observed_at COLLATE "C")) WHERE field_name = 'gender'`, true, migrationPerformerIdentityActions},
		{"wrong key", strings.Replace(handBuiltDefinition, `observed_at COLLATE "C"`, `(lower(observed_at) COLLATE "C")`, 1), false, migrationPerformerIdentityActions},
		{"wrong predicate", strings.Replace(handBuiltDefinition, "'gender'", "'name'", 1), false, migrationPerformerIdentityActions},
		{"invalid", "", false, migrationPerformerIdentityActions},
		{"already recorded", strings.Replace(handBuiltDefinition, ` COLLATE "C"`, "", 1), false, migrationSceneLinkSourceInferenceV2},
	} {
		t.Run(test.name, func(t *testing.T) {
			dsn := emptyTestDSN(t)
			applyMigrationsThrough(t, ctx, dsn, test.through)
			raw, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			if test.definition != "" {
				if _, err := raw.ExecContext(ctx, test.definition); err != nil {
					t.Fatal(err)
				}
			} else {
				// A failed expression leaves the same index name invalid,
				// like an interrupted concurrent build can.
				if _, err := raw.ExecContext(ctx, `INSERT INTO catalog_entities
					(id, library_id, kind, name, name_key, match_key, description, created_at, updated_at)
					VALUES ('performer', $1, 'performer', 'Performer', 'performer', 'performer', '',
						'2026-11-20T00:00:00Z', '2026-11-20T00:00:00Z')`, defaultLibraryID); err != nil {
					t.Fatal(err)
				}
				if _, err := raw.ExecContext(ctx, `INSERT INTO relational_metadata_claims
					(id, entity_id, field_name, value_json, provider, provider_version, evidence_json,
						confidence, authority, observed_at, created_at)
					VALUES ('claim', 'performer', 'gender', 'null', 'fixture', '1', '{}', 1, 1,
						'2026-11-20T00:00:00Z', '2026-11-20T00:00:00Z')`); err != nil {
					t.Fatal(err)
				}
				if _, err := raw.ExecContext(ctx, `CREATE INDEX CONCURRENTLY relational_metadata_claims_gender_observed_idx
					ON relational_metadata_claims ((1 / (authority - 1))) WHERE field_name = 'gender'`); err == nil {
					t.Fatal("expected the fixture build to fail and leave an invalid index")
				}
			}
			state := func() (uint32, bool) {
				t.Helper()
				var oid uint32
				var isValid bool
				if err := raw.QueryRowContext(ctx, `SELECT indexrelid, indisvalid FROM pg_index WHERE indexrelid=to_regclass($1)`,
					indexName).Scan(&oid, &isValid); err != nil {
					t.Fatal(err)
				}
				return oid, isValid
			}
			before, startingValidity := state()
			if wantValid := test.definition != ""; startingValidity != wantValid {
				t.Fatalf("fixture index validity = %t, want %t", startingValidity, wantValid)
			}
			db, err := Open(ctx, Config{DSN: dsn})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			after, indexValid := state()
			if !indexValid || (after == before) != test.keep {
				t.Fatalf("index before %d, after %d, valid %t", before, after, indexValid)
			}
			var definition string
			if err := raw.QueryRowContext(ctx, `SELECT pg_get_indexdef(to_regclass($1))`, indexName).Scan(&definition); err != nil {
				t.Fatal(err)
			}
			if definition != handBuiltDefinition {
				t.Fatalf("index definition = %s, want %s", definition, handBuiltDefinition)
			}
			var applied bool
			if err := raw.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version=$1)`,
				migrationContentGenderExpiryIndex).Scan(&applied); err != nil || !applied {
				t.Fatalf("index migration recorded = %t, %v", applied, err)
			}
		})
	}
}

func TestPerformerProposalPriorityIndexUpgradeVerifiesTheDefinition(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	index := performerProposalPriorityIndex
	for _, matching := range []bool{true, false} {
		name := "replace different index"
		if matching {
			name = "keep matching index"
		}
		t.Run(name, func(t *testing.T) {
			dsn := emptyTestDSN(t)
			applyMigrationsThrough(t, ctx, dsn, migrationPerformerProposalPageOrder)
			raw, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer raw.Close()
			ddl := "CREATE INDEX " + index.name + " ON " + index.table
			if matching {
				ddl += " (library_id, review_status, (" + performerProposalPrioritySQL + "), id) WHERE " + performerProposalKindsSQL
			} else {
				ddl += " (library_id, review_status, id) WHERE " + performerProposalKindsSQL
			}
			if _, err := raw.ExecContext(ctx, ddl); err != nil {
				t.Fatal(err)
			}
			state := func() (oid uint32, valid bool, definition string) {
				t.Helper()
				err := raw.QueryRowContext(ctx, `SELECT indexrelid, indisvalid, pg_get_indexdef(indexrelid)
					FROM pg_index WHERE indexrelid = to_regclass($1)`, index.name).Scan(&oid, &valid, &definition)
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			before, _, _ := state()
			db, err := Open(ctx, Config{DSN: dsn})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			after, valid, definition := state()
			if !valid || (before == after) != matching || definition != "CREATE INDEX "+index.name+" ON public."+index.table+" "+index.definition {
				t.Fatalf("index before %d, after %d, valid %t, definition %s", before, after, valid, definition)
			}
			var applied bool
			if err := raw.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version=$1)`,
				migrationPerformerProposalPriority).Scan(&applied); err != nil || !applied {
				t.Fatalf("index migration recorded = %t, %v", applied, err)
			}
		})
	}
}

func TestDropPerformerProposalPageIndexPreservesQueryPlans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := emptyTestDSN(t)
	applyMigrationsThrough(t, ctx, dsn, migrationPreviewRefreshActive)
	old := "metadata_provider_match_candidates_proposal_page_idx"
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	// The historical fixture writes the transactional migrations only.
	for _, migration := range migrations {
		if migration.version == migrationPerformerProposalPageOrder || migration.version == migrationPerformerProposalPriority {
			if _, err := raw.ExecContext(ctx, migration.concurrentIndex.statement()); err != nil {
				t.Fatal(err)
			}
		}
	}
	exists := func() bool {
		t.Helper()
		var found bool
		if err := raw.QueryRowContext(ctx, "SELECT to_regclass($1) IS NOT NULL", old).Scan(&found); err != nil {
			t.Fatal(err)
		}
		return found
	}
	if !exists() {
		t.Fatal("source schema is missing the index the migration removes")
	}
	db, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if exists() {
		t.Fatal("superseded index survived upgrade")
	}
	// Open builds the search indexes in the background. A migration that alters the same table meanwhile
	// waits for that build while the build waits for its snapshot: a deadlock.
	if err := db.AwaitSearchMatching(ctx); err != nil {
		t.Fatal(err)
	}
	// A crash may land after the concurrent drop and before its history
	// write. Rewind the history to that point, before any later migration
	// could be recorded, and apply again with no index to remove.
	if _, err := raw.ExecContext(ctx, "DELETE FROM schema_migrations WHERE version >= $1", migrationDropPerformerProposalPageIndex); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db); err != nil {
		t.Fatalf("replay the completed drop: %v", err)
	}
	if version, err := db.SchemaVersion(ctx); err != nil || version != currentSchemaVersion || exists() {
		t.Fatalf("replayed schema version %d, old index remains %t, error %v", version, exists(), err)
	}

	tx, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// Test index eligibility even on the empty upgrade database. Request
	// parameters are bound exactly as on the real list and count paths.
	if _, err := tx.ExecContext(ctx, "SET LOCAL enable_seqscan=off"); err != nil {
		t.Fatal(err)
	}
	for _, params := range []PerformerProposalParams{
		{Status: MetadataMatchPending},
		{Status: MetadataMatchKeepSeparate},
		{Status: MetadataMatchPending, Reasons: []string{PerformerProposalReasonNameOnly, PerformerProposalReasonContradicted}},
		{Status: MetadataMatchKeepSeparate, Reason: PerformerProposalReasonCorroborated},
	} {
		params.LibraryID, params.Limit = defaultLibraryID, 25
		where, args, err := performerProposalFilter(params)
		if err != nil {
			t.Fatal(err)
		}
		check := func(name, query string, queryArgs []any) {
			t.Helper()
			rows, err := tx.QueryContext(ctx, "EXPLAIN "+db.bind(query), queryArgs...)
			if err != nil {
				t.Fatal(err)
			}
			defer rows.Close()
			var plan strings.Builder
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					t.Fatal(err)
				}
				fmt.Fprintln(&plan, line)
			}
			if err := rows.Err(); err != nil {
				t.Fatal(err)
			}
			output := plan.String()
			if !strings.Contains(output, performerProposalPriorityIndex.name) {
				t.Errorf("%s %s %v did not use the priority index:\n%s", name, params.Status, params.Reasons, output)
			}
		}
		check("count", "SELECT COUNT(*) FROM metadata_provider_match_candidates"+where, args)
		for _, cursor := range []string{"", "00000000-0000-4000-8000-000000000002"} {
			query, pageArgs := performerProposalPageQuery(where, args, 2, cursor, params.Limit)
			check("page", query, pageArgs)
		}
	}
}
