package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

// Lock-order and volume regressions. The
// contention tests run concurrent connections.

type provenanceFixture struct {
	ctx      context.Context
	database *Database
	library  Library
	provider MetadataProvider
}

func newProvenanceFixture(t *testing.T, config Config) provenanceFixture {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	// waitForLockWaiter must not see the search index build wait.
	if err := database.AwaitSearchMatching(ctx); err != nil {
		t.Fatal(err)
	}
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Provenance contention"})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "stashdb", Name: "StashDB", Version: "1", Adapter: MetadataProviderAdapterStashBox,
		ContentProfile: MetadataContentProfileAdult, Endpoint: "https://stash.example/graphql",
		AllowedFields: []string{"external_alias", "name", "performers", "studio", "tags"}})
	if err != nil {
		t.Fatal(err)
	}
	return provenanceFixture{ctx: ctx, database: database, library: library, provider: provider}
}

func (fixture provenanceFixture) performer(t *testing.T, name, externalID string) CatalogEntity {
	t.Helper()
	entity, err := fixture.database.CreateCatalogEntity(fixture.ctx, CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: CatalogEntityPerformer, Name: name,
		Aliases: []CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: externalID}}})
	if err != nil {
		t.Fatal(err)
	}
	return entity
}

func (fixture provenanceFixture) scene(t *testing.T) string {
	t.Helper()
	sceneID, err := SeedLibrarySceneForTest(fixture.database, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	return sceneID
}

func provenanceClaim(field, value string, observedAt time.Time) ProviderMetadataClaim {
	return ProviderMetadataClaim{Field: field, ValueJSON: json.RawMessage(value), EvidenceJSON: json.RawMessage(`{}`),
		Confidence: 1, Authority: 50, ObservedAt: observedAt}
}

// waitForLockWaiter waits until another session of this database waits on a
// lock.
func waitForLockWaiter(t *testing.T, database *Database) bool {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var waiting int
		if err := database.sql.QueryRow(`SELECT COUNT(*) FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// Re-check 1: an entity apply takes the library identity lock before it
// writes any claim, so it never holds a lock on the entity while it waits for
// the library. A Match Review merge holding the library lock can then delete
// the entity instead of deadlocking.
func TestEntityApplyTakesTheLibraryLockBeforeItsClaims(t *testing.T) {
	fixture := newProvenanceFixture(t, upgradeTestConfig(t))
	duplicate := fixture.performer(t, "Old Name", "p-old")
	fixture.performer(t, "New Name", "p-new")
	holder, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if err := fixture.database.lockLibraryIdentitiesTx(fixture.ctx, holder, fixture.library.ID); err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	go func() {
		_, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.provider.ID, duplicate.ID,
			[]ProviderMetadataClaim{provenanceClaim("name", `"Old Name"`, time.Now().UTC()),
				provenanceClaim("external_alias", `{"namespace":"stashdb","externalId":"p-new"}`, time.Now().UTC())})
		applied <- err
	}()
	if !waitForLockWaiter(t, fixture.database) {
		t.Fatal("fixture: the apply never waited for the library lock")
	}
	// What a merge decision does next under the library lock.
	if _, err := holder.ExecContext(fixture.ctx, `SET LOCAL lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.ExecContext(fixture.ctx, fixture.database.bind(`DELETE FROM catalog_entities WHERE id=?`),
		duplicate.ID); err != nil {
		t.Fatalf("the apply held the entity while it waited for the library lock: %v", err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatalf("apply after the lock was released: %v", err)
	}
}

// Re-check 5: an inference batch holds the library identity lock while it
// reads and writes, so an apply that starts meanwhile waits and then marks
// what it stopped returning, rather than being overwritten by the batch.
func TestInferenceBatchHoldsTheLibraryLockAgainstAConcurrentApply(t *testing.T) {
	fixture := newProvenanceFixture(t, upgradeTestConfig(t))
	scene := fixture.scene(t)
	if err := fixture.database.AccumulateSceneMetadataClaims(fixture.ctx, fixture.provider.ID, scene,
		[]ProviderMetadataClaim{provenanceClaim("performers", `[{"performer":{"id":"p-1","name":"Performer"}}]`,
			time.Now().UTC())}); err != nil {
		t.Fatal(err)
	}
	performer, err := fixture.database.ResolveCatalogEntityAlias(fixture.ctx, fixture.library.ID, "stashdb", "p-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := ForgetSceneLinkSourcesForTest(fixture.database); err != nil {
		t.Fatal(err)
	}
	applied := make(chan error, 1)
	started := false
	sceneLinkInferenceInsideBatch = func() {
		if started {
			return
		}
		started = true
		go func() {
			applied <- fixture.database.AccumulateSceneMetadataClaims(fixture.ctx, fixture.provider.ID, scene,
				[]ProviderMetadataClaim{provenanceClaim("performers", `[]`, time.Now().UTC().Add(time.Minute))})
		}()
		// Give the apply time to finish if nothing holds it back.
		select {
		case err := <-applied:
			applied <- err
		case <-time.After(1500 * time.Millisecond):
		}
	}
	t.Cleanup(func() { sceneLinkInferenceInsideBatch = nil })
	if err := fixture.database.RunSceneLinkSourceInference(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-applied; err != nil {
		t.Fatal(err)
	}
	sources, err := fixture.database.ListSceneLinkSources(fixture.ctx, scene, CatalogEntityPerformer)
	if err != nil {
		t.Fatal(err)
	}
	if source := sources[performer]; source.Kind != SceneLinkSourceProvider || !source.NoLongerReturned {
		t.Fatalf("a concurrent apply's mark was overwritten by the inference: %#v", source)
	}
}

// Re-check 4: a batch reads a bounded number of claim rows. Scenes with a
// long observation history make the batch smaller.
func TestInferenceBatchIsBoundedByClaimVolume(t *testing.T) {
	t.Parallel()
	withUpgradeDatabase(t, func(t *testing.T, config Config) {
		fixture := newProvenanceFixture(t, config)
		heavy, next := fixture.scene(t), fixture.scene(t)
		if heavy > next {
			heavy, next = next, heavy
		}
		performer := fixture.performer(t, "Performer", "p-1")
		history := sceneLinkInferenceClaimBudget/2 + 1
		started := time.Now().UTC().Add(-time.Hour)
		for _, sceneID := range []string{heavy, next} {
			if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, sceneID, CatalogEntityPerformer,
				[]string{performer.ID}); err != nil {
				t.Fatal(err)
			}
			seedClaimHistory(t, fixture, sceneID, history, started)
		}
		if err := ForgetSceneLinkSourcesForTest(fixture.database); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.database.InferSceneLinkSourcesBatch(fixture.ctx, sceneLinkInferenceBatch); err != nil {
			t.Fatal(err)
		}
		var after string
		if err := fixture.database.sql.QueryRow(`SELECT after_scene_id FROM scene_link_source_inference WHERE id=$1`, sceneLinkInferenceID).
			Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != heavy {
			t.Fatalf("one batch read past its claim budget: cursor %s, want %s", after, heavy)
		}
		if err := fixture.database.RunSceneLinkSourceInference(fixture.ctx); err != nil {
			t.Fatal(err)
		}
		for _, sceneID := range []string{heavy, next} {
			sources, err := fixture.database.ListSceneLinkSources(fixture.ctx, sceneID, CatalogEntityPerformer)
			if err != nil {
				t.Fatal(err)
			}
			if source := sources[performer.ID]; source.Kind != SceneLinkSourceImported {
				t.Fatalf("inferred source on a heavy scene = %#v", source)
			}
		}
	})
}

// seedClaimHistory stores count observations of one performers claim that
// names p-1, then a latest one that names no one.
func seedClaimHistory(t *testing.T, fixture provenanceFixture, sceneID string, count int, started time.Time) {
	t.Helper()
	tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	insert := func(value string, observed time.Time) {
		id, err := newUUIDv7()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(fixture.ctx, fixture.database.bind(`INSERT INTO scene_provider_metadata_claims
			(id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,
			observed_at,created_at) VALUES (?,?,?,'performers',?,'{}',?,1,50,?,?)`), id, sceneID, fixture.provider.ID,
			value, id, formatTime(observed), formatTime(observed)); err != nil {
			t.Fatal(err)
		}
	}
	for index := range count {
		insert(`[{"performer":{"id":"p-1","name":"Performer"}}]`, started.Add(time.Duration(index)*time.Second))
	}
	insert(`[]`, started.Add(time.Duration(count)*time.Second))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func heavyHistoryRequested() bool { return os.Getenv("VELVET_LINK_INFERENCE_HISTORY") != "" }

// TestInferenceBatchLockTimeWithHeavyHistory reports how long one batch
// holds the library lock on scenes with 1,000 observations per field. It runs
// only when VELVET_LINK_INFERENCE_HISTORY is set.
func TestInferenceBatchLockTimeWithHeavyHistory(t *testing.T) {
	t.Parallel()
	if testing.Short() || !heavyHistoryRequested() {
		t.Skip("VELVET_LINK_INFERENCE_HISTORY is not set")
	}
	withUpgradeDatabase(t, func(t *testing.T, config Config) {
		fixture := newProvenanceFixture(t, config)
		performer := fixture.performer(t, "Performer", "p-1")
		scenes := 40
		for range scenes {
			sceneID := fixture.scene(t)
			if err := fixture.database.SetSceneCatalogEntities(fixture.ctx, sceneID, CatalogEntityPerformer,
				[]string{performer.ID}); err != nil {
				t.Fatal(err)
			}
			seedClaimHistory(t, fixture, sceneID, 1_000, time.Now().UTC().Add(-time.Hour))
		}
		if err := ForgetSceneLinkSourcesForTest(fixture.database); err != nil {
			t.Fatal(err)
		}
		slowest, batches := time.Duration(0), 0
		for {
			began := time.Now()
			done, err := fixture.database.InferSceneLinkSourcesBatch(fixture.ctx, sceneLinkInferenceBatch)
			if err != nil {
				t.Fatal(err)
			}
			if done {
				break
			}
			batches++
			slowest = max(slowest, time.Since(began))
		}
		t.Log(fmt.Sprintf("%d scenes with 1,001 observations each: %d batches, slowest %s", scenes,
			batches, slowest))
	})
}
