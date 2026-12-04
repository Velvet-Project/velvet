package storage

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"testing"
	"time"
)

// nameMatchKeyFixture is a library with performers that have aliases
// claims, reopened by DSN so a test can interrupt the backfill and restart.
type nameMatchKeyFixture struct {
	dsn     string
	library Library
	claims  []string
}

func newNameMatchKeyFixture(t *testing.T, performers int) nameMatchKeyFixture {
	t.Helper()
	ctx := context.Background()
	dsn := testDSN(t)
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Keys"})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "profiles", Name: "Profiles", Version: "1", AllowedFields: []string{"aliases"}})
	if err != nil {
		t.Fatal(err)
	}
	fixture := nameMatchKeyFixture{dsn: dsn, library: library}
	for index := range performers {
		entity, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: library.ID,
			Kind: CatalogEntityPerformer, Name: "Performer " + strconv.Itoa(index)})
		if err != nil {
			t.Fatal(err)
		}
		claims, err := database.AccumulateMetadataClaims(ctx, provider.ID, entity.ID, []ProviderMetadataClaim{{
			Field: "aliases", ValueJSON: json.RawMessage(`["Alias ` + strconv.Itoa(index) + `"]`),
			EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}})
		if err != nil || len(claims) != 1 {
			t.Fatalf("claims = %#v %v", claims, err)
		}
		fixture.claims = append(fixture.claims, claims[0].ID)
	}
	if err := ForgetNameMatchKeysForTest(database); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func (fixture nameMatchKeyFixture) open(t *testing.T) *Database {
	t.Helper()
	database, err := Open(context.Background(), Config{DSN: fixture.dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

// An interrupted backfill resumes after the last batch it committed, even
// after the server restarts, instead of walking the keyed prefix again.
func TestNameMatchKeyBackfillResumesAfterARestart(t *testing.T) {
	fixture := newNameMatchKeyFixture(t, 10)
	first := fixture.open(t)
	ctx, cancel := context.WithCancel(context.Background())
	claimBatches := 0
	nameMatchKeyBatchCommitted = func(phase, from, to string) {
		if phase == "claims" {
			claimBatches++
			if claimBatches == 2 {
				cancel()
			}
		}
	}
	t.Cleanup(func() { nameMatchKeyBatchCommitted = nil })
	if done, err := first.BackfillNameMatchKeys(ctx, 3); done || err == nil {
		t.Fatalf("an interrupted backfill reported %v %v", done, err)
	}
	ordered := slices.Sorted(slices.Values(fixture.claims))
	interruptedAfter := ordered[5] // two batches of three, in id order
	_ = first.Close()

	second := fixture.open(t)
	resumedFrom, resumed := "", false
	nameMatchKeyBatchCommitted = func(phase, from, to string) {
		if phase == "claims" && !resumed {
			resumedFrom, resumed = from, true
		}
	}
	if done, err := second.BackfillNameMatchKeys(context.Background(), 3); !done || err != nil {
		t.Fatalf("resumed backfill = %v %v", done, err)
	}
	// A batch keys the rows after its from id, so resuming after the
	// committed prefix means starting from its last id.
	if resumedFrom != interruptedAfter {
		t.Fatalf("the resumed backfill started after %q, not after %q", resumedFrom, interruptedAfter)
	}
	if missing, err := MissingNameMatchKeysForTest(second); err != nil || missing != 0 {
		t.Fatalf("missing keys = %d %v", missing, err)
	}
}

// Keys stored under an older namekey.Version are made again, and matching
// stays right meanwhile.
func TestNameMatchKeysFromAnOlderVersionAreRekeyed(t *testing.T) {
	t.Parallel()
	fixture := newNameMatchKeyFixture(t, 0)
	database := fixture.open(t)
	ctx := context.Background()
	entity, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: fixture.library.ID,
		Kind: CatalogEntityPerformer, Name: "Straße"})
	if err != nil {
		t.Fatal(err)
	}
	// Version 1 lower-cased: its key for Straße was "straße", and it marked
	// the keys ready with "true".
	if _, err := database.sql.Exec(database.bind(`UPDATE catalog_entities SET match_key='straße' WHERE id=?`), entity.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.Exec(database.bind(`INSERT INTO server_settings (key,value,updated_at) VALUES (?,?,?)
		ON CONFLICT (key) DO UPDATE SET value=excluded.value`), nameMatchKeysReadySetting, "true", "2026-11-09T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	lookup := func() []string {
		tx, err := database.sql.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		ids, err := database.entitiesNamedTx(ctx, tx, fixture.library.ID, CatalogEntityPerformer, "STRASSE")
		if err != nil {
			t.Fatal(err)
		}
		return ids
	}
	if ids := lookup(); len(ids) != 1 || ids[0] != entity.ID {
		t.Fatalf("a stale key hid the entity before the rekey: %v", ids)
	}
	if done, err := database.BackfillNameMatchKeys(ctx, 2); !done || err != nil {
		t.Fatalf("rekey = %v %v", done, err)
	}
	var key string
	if err := database.sql.QueryRow(database.bind(`SELECT match_key FROM catalog_entities WHERE id=?`), entity.ID).Scan(&key); err != nil ||
		key != "strasse" {
		t.Fatalf("rekeyed match_key = %q %v", key, err)
	}
	if ids := lookup(); len(ids) != 1 || ids[0] != entity.ID {
		t.Fatalf("after the rekey: %v", ids)
	}
}
