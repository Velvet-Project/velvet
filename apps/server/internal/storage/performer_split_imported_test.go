package storage_test

import (
	"testing"
)

// A Stash import's record holding StashDB IDs A and C under the stash-box spelling, with StashDB's
// recorded redirects A to B and B to C, is one person: it is not split, and A is retired into C
// (the chain's held roots were looked up under the claims' stashdb namespace, so
// the two IDs were planned as two people and split).
func TestAnImportedRecordJoinedByStashDBsChainIsNotSplit(t *testing.T) {
	t.Parallel()
	const a, b, c = "a0000000-0000-4000-8000-00000000000a", "b0000000-0000-4000-8000-00000000000b", "c0000000-0000-4000-8000-00000000000c"
	fixture := newIdentityFixture(t)
	record := fixture.importedPerformer("Imogen Import", []string{a, c},
		claim{field: "gender", value: "FEMALE", evidence: redirected(a, b)},
		claim{field: "country", value: "US", evidence: redirected(b, c)})
	plan, err := fixture.database.PlanPerformerSplit(fixture.ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if plan.Splits() || plan.Ambiguous {
		t.Fatalf("plan %+v; want one person", plan)
	}
	graph, err := fixture.database.GetCatalogEntityGraph(fixture.ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	retired := map[string]string{}
	for _, alias := range graph.Aliases {
		retired[alias.ExternalID] = alias.RetiredInto
	}
	if retired[a] != c || retired[c] != "" {
		t.Fatalf("retired %v; want %s retired into %s", retired, a, c)
	}
}
