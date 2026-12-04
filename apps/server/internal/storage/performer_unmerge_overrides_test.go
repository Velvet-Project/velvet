package storage_test

import (
	"encoding/json"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// An unmerge returns the source's user edits with it: its overrides move back,
// and one the merge deactivated because the destination had its own for the field is active again.
func TestAnUnmergeReturnsTheSourcesOverrides(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	stash, tpdb := fixture.halden()
	set := func(entity storage.CatalogEntity, field, value string) {
		t.Helper()
		if _, _, err := fixture.database.SetMetadataOverride(fixture.ctx, storage.SetMetadataOverrideParams{EntityID: entity.ID,
			Field: field, Actor: "operator", ValueJSON: json.RawMessage(value)}); err != nil {
			t.Fatal(err)
		}
	}
	set(tpdb, "description", `"source user edit"`)
	set(tpdb, "aliases", `["Source Alias"]`)
	set(stash, "aliases", `["Destination Alias"]`)
	outcome := fixture.reconcile(tpdb)
	if len(outcome.Merged) != 1 || outcome.Merged[0].SurvivorID != stash.ID {
		t.Fatalf("merge: %+v", outcome)
	}
	if _, err := fixture.database.UnmergeCatalogEntity(fixture.ctx, stash.ID); err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{"description": `"source user edit"`, "aliases": `["Source Alias"]`} {
		history, err := fixture.database.ListMetadataOverrideHistory(fixture.ctx, tpdb.ID, field)
		if err != nil || len(history) != 1 {
			t.Fatalf("%s: restored source has %d overrides (%v), want its user edit back", field, len(history), err)
		}
		resolved, err := fixture.database.ResolveMetadataField(fixture.ctx, tpdb.ID, field)
		if err != nil || string(resolved.ValueJSON) != want {
			t.Fatalf("%s resolves to %s (%v), want the active user edit %s", field, resolved.ValueJSON, err, want)
		}
	}
	if resolved, err := fixture.database.ResolveMetadataField(fixture.ctx, stash.ID, "aliases"); err != nil ||
		string(resolved.ValueJSON) != `["Destination Alias"]` {
		t.Fatalf("the destination's own edit is %s %v", resolved.ValueJSON, err)
	}
}
