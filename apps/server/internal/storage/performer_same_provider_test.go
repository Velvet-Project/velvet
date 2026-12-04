package storage_test

import (
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Two StashDB IDs are two people to StashDB: a scene apply whose performer's StashDB ID is new
// never attaches it, by name or by a local AKA, to a record that already holds another StashDB ID
// (a reported bug: one "Corinne" record collected three StashDB and three ThePornDB IDs this way).
// Another provider's record still matches by name. Each record is on the scene it is matched on,
// the corroboration a single name match needs, so only the StashDB rule keeps it out.
func TestASceneApplyNeverGivesARecordASecondIDFromOneProvider(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	fixture.sceneApply(fixture.stashdb, 0, "corinne-a", "Corinne")
	corinne := storage.CatalogEntity{ID: fixture.performerHolding("stashdb", "corinne-a")}
	fixture.onScene(1, corinne)
	fixture.sceneApply(fixture.stashdb, 1, "corinne-b", "Corinne")
	first, second := fixture.performerHolding("stashdb", "corinne-a"), fixture.performerHolding("stashdb", "corinne-b")
	if first == "" || second == "" || first == second {
		t.Fatalf("by name: corinne-a on %q, corinne-b on %q; want two records", first, second)
	}

	// By a local AKA: a record whose alias is "Lola" and that holds a StashDB ID.
	aka := fixture.performer(fixture.stashdb, "lola-a", "Lola Example", claim{field: "aliases", value: []string{"Lola"}})
	fixture.onScene(2, aka)
	fixture.sceneApply(fixture.stashdb, 2, "lola-b", "Lola")
	if holder := fixture.performerHolding("stashdb", "lola-b"); holder == "" || holder == aka.ID {
		t.Fatalf("by AKA: lola-b on %q, want a record of its own", holder)
	}

	// Two StashDB records named Corinne are a tie for ThePornDB's Corinne, held for review.
	fixture.sceneApply(fixture.theporndb, 0, "corinne-t", "Corinne")
	if holder := fixture.performerHolding("theporndb", "corinne-t"); holder != "" {
		t.Fatalf("ThePornDB's Corinne was linked to %q while two records share the name", holder)
	}
	// Another provider's record of a name only one record has still matches by name.
	mia := fixture.performer(fixture.stashdb, "mia-s", "Mia Example")
	fixture.onScene(2, mia)
	fixture.sceneApply(fixture.theporndb, 2, "mia-t", "Mia Example")
	if holder := fixture.performerHolding("theporndb", "mia-t"); holder != mia.ID {
		t.Fatalf("ThePornDB's Mia is on %q, want StashDB's record %q", holder, mia.ID)
	}
}

// Only StashDB's IDs are kept apart: ThePornDB lists one person more than once, so its second ID
// for a name may still reach the record that holds its first (2026-11-19).
func TestOnlyStashDBIDsAreKeptApartAtSceneApply(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	fixture.sceneApply(fixture.theporndb, 0, "tp-corinne-a", "Corinne")
	fixture.onScene(1, storage.CatalogEntity{ID: fixture.performerHolding("theporndb", "tp-corinne-a")})
	fixture.sceneApply(fixture.theporndb, 1, "tp-corinne-b", "Corinne")
	if first, second := fixture.performerHolding("theporndb", "tp-corinne-a"), fixture.performerHolding("theporndb", "tp-corinne-b"); first == "" || first != second {
		t.Fatalf("ThePornDB's two Charlees on %q and %q, want one record", first, second)
	}
}
