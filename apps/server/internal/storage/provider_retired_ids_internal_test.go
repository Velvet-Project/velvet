package storage

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

// The "Cleo Mercer" record: StashDB's current record b4246a54 ("Cleo Cove", alias "Cleo
// Miller") lists merged_ids [7d58546c], and a fetch of 7d58546c says it was merged into b4246a54.
// The performer keeps both IDs (old references still resolve), and 7d58546c is retired into
// b4246a54, by its listing, by a redirect, by the stash-box plugin's marker, and by the backfill of
// rows written before the mark existed.
func TestARetiredStashDBIDIsMarkedAndKept(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		name     string
		evidence []string // evidence of the external_alias claims of b4246a54 and 7d58546c
	}{
		{"listed by the current record", []string{`{"sourceEvidence":{"externalId":"b4246a54"}}`, `{"sourceEvidence":{"externalId":"b4246a54"}}`}},
		{"marked by the plugin", []string{`{"externalId":"b4246a54"}`, `{"externalId":"b4246a54","retiredId":true,"mergedInto":"b4246a54"}`}},
		{"redirected by its own fetch", []string{`{"externalId":"b4246a54"}`, `{"externalId":"7d58546c","deleted":true,"mergedIntoId":"b4246a54"}`}},
	} {
		t.Run(item.name, func(t *testing.T) {
			fixture := newConcurrencyFixture(t)
			fixture.performer("p-cleo", "Cleo Mercer", "stashdb:b4246a54", "stashdb:7d58546c", "theporndb:t-cleo")
			at := fixture.now()
			for index, id := range []string{"b4246a54", "7d58546c"} {
				fixture.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,
					evidence_json,confidence,authority,observed_at,created_at) VALUES (?,'p-cleo','external_alias',?,'stashdb','1',?,1,100,?,?)`,
					"alias-"+id, `{"namespace":"stashdb","externalId":"`+id+`"}`, item.evidence[index], at, at)
			}
			ctx := context.Background()
			tx, err := fixture.database.sql.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := fixture.database.backfillRetiredProviderIDs(ctx, tx); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			graph, err := fixture.database.GetCatalogEntityGraph(ctx, "p-cleo")
			if err != nil {
				t.Fatal(err)
			}
			retired := map[string]string{}
			for _, alias := range graph.Aliases {
				retired[alias.Namespace+":"+alias.ExternalID] = alias.RetiredInto
			}
			if len(retired) != 3 || retired["stashdb:7d58546c"] != "b4246a54" || retired["stashdb:b4246a54"] != "" ||
				retired["theporndb:t-cleo"] != "" {
				t.Fatalf("IDs and their retirement %v, want 7d58546c retired into b4246a54 and kept", retired)
			}
			// A metadata lookup must know it too, or it would ask for the retired ID.
			if _, aliases, err := fixture.database.GetCatalogEntityWithAliases(ctx, "p-cleo"); err != nil || !slices.Equal(aliases, graph.Aliases) {
				t.Fatalf("a lookup reads the IDs %v (%v), want those of the graph %v", aliases, err, graph.Aliases)
			}
			if owner, err := fixture.database.ResolveCatalogEntityAlias(ctx, defaultLibraryID, "stashdb", "7d58546c"); err != nil || owner != "p-cleo" {
				t.Fatalf("the retired ID resolves to %q (%v), want the performer", owner, err)
			}
		})
	}
}

// Retirement follows the provider's explicit word. A redirected answer (fetched
// "old", which StashDB merged into "new") lists both IDs: the listing used to point "new" back at
// the fetched "old", against the redirect, and the cycle marked neither. And a retired ID a record
// holds under both StashDB spellings is marked under both.
func TestRetirementFollowsTheRedirectAndMarksEverySpelling(t *testing.T) {
	t.Parallel()
	alias := func(id, fetched, into string) ProviderMetadataClaim {
		evidence := `{"externalId":"` + fetched + `"}`
		if into != "" {
			evidence = `{"externalId":"` + fetched + `","deleted":true,"mergedIntoId":"` + into + `"}`
		}
		return ProviderMetadataClaim{Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"stashdb","externalId":"` + id + `"}`),
			EvidenceJSON: json.RawMessage(evidence)}
	}
	t.Run("a redirected answer listing the old and the new ID", func(t *testing.T) {
		old, current := heldProviderID{"stashdb", "old"}, heldProviderID{"stashdb", "new"}
		retired := retiredProviderIDs([]heldProviderID{old, current},
			[]ProviderMetadataClaim{alias("old", "old", "new"), alias("new", "old", "new")}, []string{"stashdb", "stashdb"})
		if retired[old] != "new" || retired[current] != "" {
			t.Fatalf("retired %v; want old retired into new, new current", retired)
		}
	})
	t.Run("a retired ID held under both StashDB spellings", func(t *testing.T) {
		plain, imported := heldProviderID{"stashdb", "old"}, heldProviderID{"stash-box:stashdb.org:performer", "old"}
		current := heldProviderID{"stashdb", "new"}
		retired := retiredProviderIDs([]heldProviderID{plain, imported, current},
			[]ProviderMetadataClaim{alias("new", "new", ""), alias("old", "new", "")}, []string{"stashdb", "stashdb"})
		if retired[plain] != "new" || retired[imported] != "new" || retired[current] != "" {
			t.Fatalf("retired %v; want both spellings of old retired into new", retired)
		}
	})
}
