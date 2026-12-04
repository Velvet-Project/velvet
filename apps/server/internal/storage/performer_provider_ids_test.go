package storage_test

import (
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A performer never ends up holding two people's StashDB IDs, whichever way it gains IDs: an entity
// apply, the automatic identity check, or a manual merge (creating one through the catalog API is
// the HTTP test's). Only StashDB's own word joins two of its IDs (a redirect, or one fetch of its
// record listing both), and there is no override. ThePornDB and the other providers may give one
// performer several IDs (2026-11-19).
func TestAPerformerNeverHoldsTwoPeoplesStashDBIDs(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	refused := func(t *testing.T, err error) {
		t.Helper()
		var conflict *storage.PerformerProviderIDsError
		if !errors.Is(err, storage.ErrPerformerProviderIDsDiffer) || !errors.As(err, &conflict) || conflict.Provider != "stashdb" {
			t.Fatalf("error %v, want two StashDB people refused", err)
		}
	}
	externalAlias := func(namespace, externalID string) storage.ProviderMetadataClaim {
		return fixture.value(claim{field: "external_alias", value: map[string]string{"namespace": namespace, "externalId": externalID}})
	}

	t.Run("a manual merge of two StashDB people is refused", func(t *testing.T) {
		first := fixture.performer(fixture.stashdb, "s-a", "Mia Example")
		second := fixture.performer(fixture.stashdb, "s-b", "Mia Example")
		_, err := fixture.database.MergeCatalogEntities(fixture.ctx, first.ID, second.ID, "operator merge")
		refused(t, err)
		if !fixture.exists(first) || !fixture.exists(second) {
			t.Fatal("a refused merge removed a performer")
		}
	})

	t.Run("a manual merge of two ThePornDB records goes through", func(t *testing.T) {
		first := fixture.performer(fixture.theporndb, "tp-a", "Nia Example")
		second := fixture.performer(fixture.theporndb, "tp-b", "Nia Example")
		if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, first.ID, second.ID, "operator merge"); err != nil {
			t.Fatal(err)
		}
		if got := fixture.aliasesOf(first.ID); !slices.Equal(got, []string{"theporndb:tp-a", "theporndb:tp-b"}) {
			t.Fatalf("IDs %v, want both ThePornDB IDs", got)
		}
	})

	t.Run("both StashDB spellings are one provider", func(t *testing.T) {
		stash := fixture.performer(fixture.stashdb, "s-c", "Lea Example")
		imported, err := fixture.database.CreateCatalogEntity(fixture.ctx, storage.CreateCatalogEntityParams{
			LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Lea Example",
			Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stash-box:stashdb.org:performer", ExternalID: "s-d"}}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = fixture.database.MergeCatalogEntities(fixture.ctx, stash.ID, imported.ID, "operator merge")
		refused(t, err)
	})

	t.Run("an entity apply naming a second StashDB ID is refused, a second ThePornDB ID attaches", func(t *testing.T) {
		performer := fixture.performer(fixture.stashdb, "s-e", "Ivy Example")
		_, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, performer.ID,
			[]storage.ProviderMetadataClaim{externalAlias("stashdb", "s-f")})
		refused(t, err)
		if got := fixture.aliasesOf(performer.ID); !slices.Equal(got, []string{"stashdb:s-e"}) {
			t.Fatalf("IDs %v after a refused apply", got)
		}
		fixture.addProviderID(performer, fixture.theporndb, "tp-e")
		fixture.addProviderID(performer, fixture.theporndb, "tp-f")
		if got := fixture.aliasesOf(performer.ID); len(got) != 3 {
			t.Fatalf("IDs %v, want the StashDB ID and two ThePornDB IDs", got)
		}
	})

	t.Run("a fetch of StashDB's record listing both IDs joins them", func(t *testing.T) {
		performer := fixture.performer(fixture.stashdb, "s-h", "Uma Example")
		// A profile fetch lists the record's own ID and the IDs merged into it.
		self, merged := externalAlias("stashdb", "s-h"), externalAlias("stashdb", "s-i")
		self.EvidenceJSON, merged.EvidenceJSON = json.RawMessage(`{"externalId":"s-h"}`), json.RawMessage(`{"externalId":"s-h"}`)
		if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, performer.ID,
			[]storage.ProviderMetadataClaim{self, merged}); err != nil {
			t.Fatal(err)
		}
		if got := fixture.aliasesOf(performer.ID); !slices.Equal(got, []string{"stashdb:s-h", "stashdb:s-i"}) {
			t.Fatalf("IDs %v, want both the record lists", got)
		}
	})

	t.Run("a scene apply's evidence joins nothing, even through the scene's ID", func(t *testing.T) {
		performer := fixture.performer(fixture.stashdb, "s-j", "Vi Example")
		scene := json.RawMessage(`{"sourceEvidence":{"adapter":"stash_box","externalId":"scene-1","matchedByFingerprint":true}}`)
		first, second := externalAlias("stashdb", "s-j"), externalAlias("stashdb", "s-k")
		first.EvidenceJSON, second.EvidenceJSON = scene, scene
		_, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, performer.ID,
			[]storage.ProviderMetadataClaim{first, second})
		refused(t, err)
	})

	t.Run("one ID from each of several providers still combines", func(t *testing.T) {
		performer := fixture.performer(fixture.stashdb, "s-g", "Zoe Example")
		fixture.addProviderID(performer, fixture.theporndb, "tp-g")
		other := fixture.performer(fixture.provider("babepedia", "Babepedia"), "zoe-example", "Zoe Example")
		if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, performer.ID, other.ID, "operator merge"); err != nil {
			t.Fatal(err)
		}
		if got := fixture.aliasesOf(performer.ID); len(got) != 3 {
			t.Fatalf("IDs %v, want one from each of three providers", got)
		}
	})
}
