package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

// identitySeed is one performer of a concurrency fixture: a name and one provider ID.
type identitySeed struct{ id, name, namespace, externalID string }

// seedIdentityFixture opens a database holding the performers, and scenes linking them
// (scene ID to performer IDs), for the identity check's concurrency tests.
func seedIdentityFixture(t *testing.T, performers []identitySeed, scenes map[string][]string) *Database {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	now := formatTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := database.sql.ExecContext(ctx, database.bind(query), args...); err != nil {
			t.Fatalf("%.60s: %v", query, err)
		}
	}
	for _, performer := range performers {
		key := strings.ToLower(performer.name)
		run(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
			VALUES (?,?,'performer',?,?,?,'',?,?)`, performer.id, defaultLibraryID, performer.name, key, key, now, now)
		run(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,?,?,?,?)`,
			defaultLibraryID, performer.namespace, performer.externalID, performer.id, now)
	}
	for scene, linked := range scenes {
		run(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,'Scene',?,?)`, scene, defaultLibraryID, now, now)
		for position, performer := range linked {
			run(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?)`, scene, performer, position)
		}
	}
	if err := database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatal(err)
	}
	return database
}

// waitForALockWaiter returns once a session of this database waits on a lock.
func waitForALockWaiter(t *testing.T, database *Database) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		var waiters int
		if err := database.sql.QueryRow(`SELECT COUNT(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'`).Scan(&waiters); err != nil {
			t.Fatal(err)
		}
		if waiters > 0 {
			return
		}
	}
	t.Fatal("no session waits on a lock")
}

// Successive merges of one check do not hold one merge's locks while the next waits (review
// finding): A and B merge, then the survivor and C, whose content category key a refresh holds
// while it waits for a scene the first merge wrote. With both merges in one transaction the two
// deadlocked and the merge lost; each merge now commits before the next asks for a key.
func TestSuccessiveMergesOfOneCheckDoNotDeadlockARefresh(t *testing.T) {
	ctx := context.Background()
	database := seedIdentityFixture(t, []identitySeed{
		{"p-a", "Eve Echo", "stashdb", "s-a"}, {"p-b", "Eve Echo", "theporndb", "t-b"}, {"p-c", "Eve Echo", "fansdb", "f-c"},
	}, map[string][]string{"sc-ab": {"p-a", "p-b"}, "sc-bc": {"p-b", "p-c"}})
	refresh, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = refresh.Rollback() }()
	// A refresh holding C's gender key, as the gender refresh holds the rows it takes.
	if _, err := refresh.ExecContext(ctx, database.bind(`INSERT INTO content_category_dirty_genders (entity_id) VALUES (?)
		ON CONFLICT (entity_id) DO UPDATE SET entity_id = EXCLUDED.entity_id`), "p-c"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		outcome PerformerIdentityOutcome
		err     error
	}
	done := make(chan result, 1)
	go func() {
		outcome, err := database.ReconcilePerformerIdentity(ctx, "p-a", true)
		done <- result{outcome, err}
	}()
	waitForALockWaiter(t, database)
	// The refresh then reads the scene the first merge rewrote.
	if _, err := refresh.ExecContext(ctx, `SET LOCAL lock_timeout = '20s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := refresh.ExecContext(ctx, `SELECT 1 FROM scene_entity_relationships WHERE scene_id = 'sc-ab' FOR UPDATE`); err != nil {
		t.Fatalf("the refresh lost: %v", err)
	}
	if err := refresh.Commit(); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || len(got.outcome.Merged) != 2 {
		t.Fatalf("outcome %+v, %v; want both merges", got.outcome, got.err)
	}
}

// The check takes the library's identity lock before it reads the performer it starts from:
// a merge committed while it waited for the lock removed that performer, and the
// check failed with "catalog entity not found". A performer merged away is followed to its
// survivor.
func TestACheckWaitingForTheLockFollowsAPerformerMergedMeanwhile(t *testing.T) {
	ctx := context.Background()
	database := seedIdentityFixture(t, []identitySeed{
		{"p-a", "Ida Lock", "stashdb", "s-a"}, {"p-c", "Ida Lock", "theporndb", "t-c"},
	}, map[string][]string{"sc-1": {"p-a"}})
	merger, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = merger.Rollback() }()
	if err := database.lockLibraryIdentitiesTx(ctx, merger, defaultLibraryID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := database.ReconcilePerformerIdentity(ctx, "p-a", true)
		done <- err
	}()
	waitForALockWaiter(t, database)
	if err := database.mergeCatalogEntitiesWithEvidenceTx(ctx, merger, "p-c", "p-a", "operator", "{}"); err != nil {
		t.Fatal(err)
	}
	if err := merger.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("a check of a performer merged meanwhile: %v", err)
	}
	var exists int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM catalog_entities WHERE id = 'p-c'`).Scan(&exists); err != nil || exists != 1 {
		t.Fatalf("survivor %d %v", exists, err)
	}
}

// A redirect merge ends its step whichever record survives: A absorbed B through
// one redirect and, keeping its ID, absorbed C through another in the same transaction. Each merge
// now commits on its own.
func TestRedirectMergesCommitOneAtATimeWhenTheSurvivorKeepsItsID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := seedIdentityFixture(t, []identitySeed{
		{"p-a", "Ada Arrow", "theporndb", "a-1"}, {"p-b", "Bea Bow", "theporndb", "b-1"}, {"p-c", "Cy Crane", "theporndb", "c-1"},
	}, map[string][]string{"sc-1": {"p-a"}, "sc-2": {"p-a"}})
	now := formatTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for _, statement := range []struct {
		query string
		args  []any
	}{
		{`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,'theporndb','a-2','p-a',?)`,
			[]any{defaultLibraryID, now}},
		{`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
			VALUES ('c-r1','p-a','gender','"FEMALE"','theporndb','1','{"externalId":"a-1","deleted":true,"mergedIntoId":"b-1"}',1,100,?,?),
			('c-r2','p-a','country','"US"','theporndb','1','{"externalId":"a-2","deleted":true,"mergedIntoId":"c-1"}',1,100,?,?)`,
			[]any{now, now, now, now}},
	} {
		if _, err := database.sql.ExecContext(ctx, database.bind(statement.query), statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	outcome, err := database.ReconcilePerformerIdentity(ctx, "p-a", true)
	if err != nil || len(outcome.Merged) != 2 {
		t.Fatalf("outcome %+v %v; want both redirects merged", outcome, err)
	}
	for _, merge := range outcome.Merged {
		if merge.SurvivorID != "p-a" {
			t.Fatalf("merge %+v; want A to survive", merge)
		}
	}
	var transactions int
	if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(DISTINCT xmin::text) FROM catalog_entity_merge_events
		WHERE destination_id = 'p-a'`).Scan(&transactions); err != nil || transactions != 2 {
		t.Fatalf("the two merges ran in %d transactions (%v), want 2", transactions, err)
	}
}
