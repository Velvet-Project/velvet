package storage

import (
	"context"
	"fmt"
	"maps"
	"os"
	"testing"
	"time"
)

// identityBackfillShape is a production-shaped performer population: two providers' records,
// some of them one person twice. Counts are pairs (singletons are single records).
type identityBackfillShape struct {
	auto, common, contradictedShared, contradicted, sameProvider, sameProviderBare, singletons int
}

func (shape identityBackfillShape) performers() int {
	return 2*(shape.auto+shape.common+shape.contradictedShared+shape.contradicted+shape.sameProvider+shape.sameProviderBare) +
		shape.singletons
}

// loadIdentityBackfillFixture writes the population in bulk, as provider applies would leave it:
// each record holds its provider's ID, an alias claim with its AKA key where it has one, gender
// claims where they differ, and scene links where two records share a scene.
//
//   - auto: StashDB "Hollis N" with the alias "Hollie N", ThePornDB "Hollie N", on one scene;
//   - common: the same name from both providers and nothing else (a common name);
//   - contradictedShared: the same name, a shared scene, and different genders;
//   - contradicted: the same name and different genders, nothing shared;
//   - sameProvider: two StashDB IDs with one name on one scene: StashDB lists two performers, so a
//     proposal, never a merge;
//   - sameProviderBare: two StashDB IDs with one name and nothing else: skipped;
//   - singletons: a name nobody else has.
func loadIdentityBackfillFixture(t *testing.T, ctx context.Context, database *Database, libraryID string, shape identityBackfillShape) {
	t.Helper()
	for _, key := range []string{"stashdb", "theporndb"} {
		if _, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: libraryID, Key: key,
			Name: key, Version: "1", AllowedFields: []string{"name", "aliases", "gender", "external_alias"}}); err != nil {
			t.Fatal(err)
		}
	}
	type group struct {
		prefix, firstName, secondName, secondNamespace string
		count                                          int
		alias, shareScene, genders                     bool
	}
	groups := []group{
		{"auto", "Hollis", "Hollie", "theporndb", shape.auto, true, true, false},
		{"common", "Common", "Common", "theporndb", shape.common, false, false, false},
		{"contrashared", "Contra Shared", "Contra Shared", "theporndb", shape.contradictedShared, false, true, true},
		{"contra", "Contra", "Contra", "theporndb", shape.contradicted, false, false, true},
		{"same", "Twin", "Twin", "stashdb", shape.sameProvider, false, true, false},
		{"bare", "Bare Twin", "Bare Twin", "stashdb", shape.sameProviderBare, false, false, false},
	}
	now := formatTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	insert := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.sql.ExecContext(ctx, database.bind(statement), args...); err != nil {
			t.Fatalf("%.70s: %v", statement, err)
		}
	}
	entity := `INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
		SELECT ?||'-'||side||'-'||i, ?, 'performer', ?||' '||i, LOWER(?||' '||i), LOWER(?||' '||i), '', ?, ?
		FROM generate_series(1, ?) i, (VALUES (?)) sides(side)`
	alias := `INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at)
		SELECT ?, ?, ?||'-'||?||'-'||i, ?||'-'||?||'-'||i, ? FROM generate_series(1, ?) i`
	claim := `INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
		SELECT 'c-'||?||'-'||?||'-'||i, ?||'-'||?||'-'||i, ?, ?, ?, '1', '{}', 1, 100, ?, ? FROM generate_series(1, ?) i`
	for _, item := range groups {
		if item.count == 0 {
			continue
		}
		for _, side := range []struct{ side, name, namespace string }{{"a", item.firstName, "stashdb"}, {"b", item.secondName, item.secondNamespace}} {
			insert(entity, item.prefix, libraryID, side.name, side.name, side.name, now, now, item.count, side.side)
			insert(alias, libraryID, side.namespace, item.prefix, side.side, item.prefix, side.side, now, item.count)
		}
		if item.alias {
			insert(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
				SELECT 'c-'||?||'-alias-'||i, ?||'-a-'||i, 'aliases', '["'||?||' '||i||'"]', 'stashdb', '1', '{}', 1, 100, ?, ?
				FROM generate_series(1, ?) i`, item.prefix, item.prefix, item.secondName, now, now, item.count)
			insert(`INSERT INTO metadata_claim_match_keys (claim_id, match_key) SELECT 'c-'||?||'-alias-'||i, LOWER(?||' '||i)
				FROM generate_series(1, ?) i`, item.prefix, item.secondName, item.count)
		}
		if item.genders {
			insert(claim, item.prefix, "a", item.prefix, "a", "gender", `"FEMALE"`, "stashdb", now, now, item.count)
			insert(claim, item.prefix, "b", item.prefix, "b", "gender", `"MALE"`, item.secondNamespace, now, now, item.count)
		}
		if item.shareScene {
			insert(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) SELECT 'sc-'||?||'-'||i, ?, 'Scene', ?, ?
				FROM generate_series(1, ?) i`, item.prefix, libraryID, now, now, item.count)
			for _, side := range []string{"a", "b"} {
				insert(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) SELECT 'sc-'||?||'-'||i, ?||'-'||?||'-'||i, 0
					FROM generate_series(1, ?) i`, item.prefix, item.prefix, side, item.count)
			}
		}
	}
	if shape.singletons > 0 {
		insert(entity, "solo", libraryID, "Solo", "Solo", "Solo", now, now, shape.singletons, "a")
		insert(alias, libraryID, "stashdb", "solo", "a", "solo", "a", now, shape.singletons)
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
}

func identityBackfillJob(t *testing.T, ctx context.Context, database *Database, libraryID, key string) string {
	t.Helper()
	job, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: libraryID, Type: JobTypePerformerIdentityBackfill,
		IdempotencyKey: key, MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	return job.ID
}

// runIdentityBackfill walks a run to its end in batches of size: a dry run in one call, an apply
// a batch at a time.
func runIdentityBackfill(t *testing.T, ctx context.Context, database *Database, jobID, libraryID string, apply bool,
	size int) PerformerIdentityBackfillProgress {
	t.Helper()
	if !apply {
		progress, err := database.PerformerIdentityBackfillDryRun(ctx, jobID, libraryID, size, nil)
		if err != nil {
			t.Fatal(err)
		}
		return progress
	}
	for {
		progress, err := database.PerformerIdentityBackfillBatch(ctx, jobID, libraryID, size)
		if err != nil {
			t.Fatal(err)
		}
		if progress.Done {
			return progress
		}
	}
}

// The backfill's dry run counts each pair once, by outcome and reason; the apply merges exactly
// the dry run's automatic pairs; a second dry run then finds none; and a walk interrupted between
// batches resumes from its checkpoint with the same totals.
func TestThePerformerIdentityBackfillCountsPairsAndResumes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	shape := identityBackfillShape{auto: 6, common: 4, contradictedShared: 3, contradicted: 2, sameProvider: 2, sameProviderBare: 2,
		singletons: 9}
	loadIdentityBackfillFixture(t, ctx, database, defaultLibraryID, shape)
	want := PerformerIdentityBackfillProgress{Examined: int64(shape.performers()), Done: true, Merged: int64(shape.auto),
		Proposed: int64(shape.common + shape.contradictedShared + shape.sameProvider),
		Skipped: map[string]int64{PerformerIdentityContradicted: int64(shape.contradicted),
			PerformerIdentitySameProvider: int64(shape.sameProviderBare)}}

	dry := runIdentityBackfill(t, ctx, database, identityBackfillJob(t, ctx, database, defaultLibraryID, "dry"), defaultLibraryID, false, 5)
	if dry.Examined != want.Examined || dry.Merged != want.Merged || dry.Proposed != want.Proposed || !maps.Equal(dry.Skipped, want.Skipped) {
		t.Fatalf("dry run %+v, want %+v", dry, want)
	}
	if count, _ := database.CountLibraryPerformers(ctx, defaultLibraryID); count != int64(shape.performers()) {
		t.Fatalf("a dry run changed the library: %d performers", count)
	}

	// An apply interrupted after two batches resumes from its checkpoint.
	applyJob := identityBackfillJob(t, ctx, database, defaultLibraryID, "apply")
	for range 2 {
		if _, err := database.PerformerIdentityBackfillBatch(ctx, applyJob, defaultLibraryID, 5); err != nil {
			t.Fatal(err)
		}
	}
	applied := runIdentityBackfill(t, ctx, database, applyJob, defaultLibraryID, true, 5)
	if applied.Merged != want.Merged {
		t.Fatalf("apply merged %d pairs, want %d", applied.Merged, want.Merged)
	}
	if count, _ := database.CountLibraryPerformers(ctx, defaultLibraryID); count != int64(shape.performers()-shape.auto) {
		t.Fatalf("after the apply: %d performers, want %d", count, shape.performers()-shape.auto)
	}
	again := runIdentityBackfill(t, ctx, database, identityBackfillJob(t, ctx, database, defaultLibraryID, "again"), defaultLibraryID, false, 50)
	// The name-only pairs the apply proposed wait for an administrator, untouched; the
	// others are proposed again.
	if again.Merged != 0 || again.Proposed != want.Proposed-int64(shape.common) ||
		again.Skipped[PerformerIdentityAwaitingReview] != int64(shape.common) {
		t.Fatalf("a dry run after the apply: %+v", again)
	}
}

// TestPerformerIdentityBackfillEvidence measures the dry run at a large library's scale (about 26k
// performers), for the runtime estimate. Evidence, not a contract: it runs only with
// VELVET_PERFORMER_BACKFILL_EVIDENCE set.
func TestPerformerIdentityBackfillEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_PERFORMER_BACKFILL_EVIDENCE") == "" {
		t.Skip("set VELVET_PERFORMER_BACKFILL_EVIDENCE to measure the backfill at a large library's scale")
	}
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	shape := identityBackfillShape{auto: 1000, common: 300, contradictedShared: 100, contradicted: 100, sameProvider: 100, singletons: 22800}
	loadIdentityBackfillFixture(t, ctx, database, defaultLibraryID, shape)
	started := time.Now()
	progress := runIdentityBackfill(t, ctx, database, identityBackfillJob(t, ctx, database, defaultLibraryID, "evidence"),
		defaultLibraryID, false, MaxPerformerIdentityBackfillBatch)
	elapsed := time.Since(started)
	t.Logf("dry run over %d performers: %s (%.2f ms a performer); merged %d, proposed %d, skipped %v",
		progress.Examined, elapsed.Round(time.Millisecond), float64(elapsed.Microseconds())/1000/float64(progress.Examined),
		progress.Merged, progress.Proposed, progress.Skipped)
}

// A full page of a run's actions is read with its lookahead row: asked for a page
// plus one, the store cut it to a page, so at limit=1000 the API said a run of 1,001 actions had
// no more.
func TestAFullPageOfBackfillActionsReadsItsLookahead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	job := identityBackfillJob(t, ctx, database, defaultLibraryID, "lookahead")
	actions := make([]string, PerformerIdentityBackfillActionPage+1)
	for index := range actions {
		actions[index] = fmt.Sprintf("merge a-%d into b-%d", index, index)
	}
	if err := database.writePerformerIdentityBackfillActions(ctx, database.sql, job, 0, actions); err != nil {
		t.Fatal(err)
	}
	page, err := database.PerformerIdentityBackfillActions(ctx, job, 0, PerformerIdentityBackfillActionPage+1)
	if err != nil || len(page) != PerformerIdentityBackfillActionPage+1 {
		t.Fatalf("read %d actions (%v); want a page and its lookahead", len(page), err)
	}
}
