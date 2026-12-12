package storage_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The possible-same-performer list holds the pairs the identity check proposed, each with why:
// two StashDB records on one scene are StashDB's two performers, listed but not mergeable; a
// cross-provider bare name match can merge. "Not the same person" takes a pair off the list and
// is remembered; reopening puts it back.
func TestThePossibleSamePerformerList(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	first := fixture.performer(fixture.stashdb, "s-a", "Bea Example", claim{field: "country", value: "US"},
		claim{field: "birth_date", value: "1990-01-02"}, claim{field: "aliases", value: []string{"B. Example"}})
	if _, _, err := fixture.database.SetMetadataOverride(fixture.ctx, storage.SetMetadataOverrideParams{
		EntityID: first.ID, Field: "country", ValueJSON: json.RawMessage(`"CZ"`), Actor: "admin",
	}); err != nil {
		t.Fatal(err)
	}
	second := fixture.performer(fixture.stashdb, "s-b", "Bea Example")
	fixture.onScene(0, first, second)
	fixture.reconcile(second)
	stash := fixture.performer(fixture.stashdb, "s-c", "Dee Example")
	tpdb := fixture.performer(fixture.theporndb, "t-c", "Dee Example")
	fixture.reconcile(tpdb)

	list := func(params storage.PerformerProposalParams) storage.PerformerProposalPage {
		t.Helper()
		params.LibraryID, params.Limit = fixture.library.ID, 10
		page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	page := list(storage.PerformerProposalParams{})
	if page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("list %+v, want two pairs", page)
	}
	byReason := map[string]storage.PerformerIdentityProposal{}
	for _, item := range page.Items {
		byReason[item.Reason] = item
	}
	twins, names := byReason[storage.PerformerProposalReasonStashDB], byReason[storage.PerformerProposalReasonNameOnly]
	if twins.Kind != storage.PerformerProposalPair || twins.Mergeable || len(twins.StashDBPeople) != 2 || len(twins.Performers) != 2 ||
		twins.Performers[0].Country+twins.Performers[1].Country != "CZ" {
		t.Fatalf("StashDB twins %+v", twins)
	}
	for _, side := range twins.Performers {
		if side.Entity.SceneCount != 1 || len(side.ProviderIDs) != 1 {
			t.Fatalf("side did not carry its scene count and provider alias: %+v", side)
		}
		if side.Entity.ID == first.ID && (side.BirthDate != "1990-01-02" || len(side.Aliases) != 1 || side.Aliases[0] != "B. Example") {
			t.Fatalf("side did not carry its resolved fields: %+v", side)
		}
	}
	if !names.Mergeable || len(names.StashDBPeople) != 0 {
		t.Fatalf("cross-provider names %+v, want mergeable", names)
	}
	// Every reason by default, name-only pairs included; an administrator includes or excludes each
	// reason, and the count is everything pending whatever the filter.
	if got := list(storage.PerformerProposalParams{Reasons: []string{storage.PerformerProposalReasonNameOnly,
		storage.PerformerProposalReasonStashDB}}); got.Total != 2 {
		t.Fatalf("both reasons included: %d items", got.Total)
	}
	if got := list(storage.PerformerProposalParams{Reasons: []string{storage.PerformerProposalReasonStashDB,
		storage.PerformerProposalReasonContradicted, storage.PerformerProposalReasonCorroborated}}); got.Total != 1 {
		t.Fatalf("name-only excluded: %d items", got.Total)
	}
	if _, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, storage.PerformerProposalParams{
		LibraryID: fixture.library.ID, Reasons: []string{"everything"}, Limit: 10}); !errors.Is(err, storage.ErrPerformerProposalInvalid) {
		t.Fatalf("an unknown reason: %v", err)
	}
	if got := list(storage.PerformerProposalParams{Reason: storage.PerformerProposalReasonStashDB}); got.Total != 1 {
		t.Fatalf("filtered by StashDB: %+v", got)
	}
	if count, err := fixture.database.CountPerformerIdentityProposals(fixture.ctx, fixture.library.ID); err != nil || count != 2 {
		t.Fatalf("count %d %v", count, err)
	}

	// Merging StashDB's two performers is refused, and the pair stays listed.
	err := fixture.database.DecidePerformerIdentityProposal(fixture.ctx, fixture.library.ID, twins.ID, storage.PerformerProposalMerge, "admin")
	if !errors.Is(err, storage.ErrPerformerProviderIDsDiffer) {
		t.Fatalf("merging StashDB's two performers: %v", err)
	}
	// Not the same person: off the list, remembered, reopenable.
	if err := fixture.database.DecidePerformerIdentityProposal(fixture.ctx, fixture.library.ID, twins.ID, storage.PerformerProposalNotSame, "admin"); err != nil {
		t.Fatal(err)
	}
	if outcome := fixture.reconcile(second); len(outcome.Proposed) != 0 {
		t.Fatalf("a pair decided not the same was proposed again: %+v", outcome)
	}
	if got := list(storage.PerformerProposalParams{Status: storage.MetadataMatchKeepSeparate}); got.Total != 1 {
		t.Fatalf("decided not the same: %+v", got)
	}
	if err := fixture.database.DecidePerformerIdentityProposal(fixture.ctx, fixture.library.ID, twins.ID, storage.PerformerProposalReopen, "admin"); err != nil {
		t.Fatal(err)
	}
	if got := list(storage.PerformerProposalParams{}); got.Total != 2 {
		t.Fatalf("after reopening: %+v", got)
	}
	// The cross-provider pair merges from the list.
	if err := fixture.database.DecidePerformerIdentityProposal(fixture.ctx, fixture.library.ID, names.ID, storage.PerformerProposalMerge, "admin"); err != nil {
		t.Fatal(err)
	}
	if fixture.exists(stash) && fixture.exists(tpdb) {
		t.Fatal("the merge decision merged nothing")
	}
}

// When StashDB later joins a pair it was proposed for (a refresh of one ID says it was merged into
// the other), the pair merges as an upstream join and its pending proposal settles itself.
func TestAProposalStashDBJoinsSettlesAsAnUpstreamJoin(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	first := fixture.performer(fixture.stashdb, "s-live", "Gia Example")
	second := fixture.performer(fixture.stashdb, "s-old", "Gia Example")
	fixture.onScene(0, first, second)
	fixture.reconcile(second)
	if items := fixture.identityItems(first, second); len(items) != 1 {
		t.Fatalf("pending proposals %+v", items)
	}
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, second.ID, []storage.ProviderMetadataClaim{
		fixture.value(claim{field: "gender", value: "FEMALE", evidence: redirected("s-old", "s-live")})}); err != nil {
		t.Fatal(err)
	}
	outcome := fixture.reconcile(second)
	if len(outcome.Merged) != 1 {
		t.Fatalf("outcome %+v, want the upstream join merged", outcome)
	}
	survivor := storage.CatalogEntity{ID: outcome.Merged[0].SurvivorID}
	if count, err := fixture.database.CountPerformerIdentityProposals(fixture.ctx, fixture.library.ID); err != nil || count != 0 {
		t.Fatalf("%d pending proposals (%v) after StashDB joined the pair", count, err)
	}
	merges, err := fixture.database.ListCatalogEntityMerges(fixture.ctx, survivor.ID)
	if err != nil || len(merges) != 1 || merges[0].Reason != storage.ProviderRedirectMergeReason {
		t.Fatalf("merges %+v %v, want an upstream join", merges, err)
	}
}

func TestPendingProposalShowsCurrentTMDBPersonLink(t *testing.T) {
	t.Parallel()
	f := newIdentityFixture(t)
	stash := f.performer(f.stashdb, "s-example", "Taylor Example")
	person, err := f.database.CreateCatalogEntity(f.ctx, storage.CreateCatalogEntityParams{
		LibraryID: f.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Taylor Example",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "plugin-tmdb:person", ExternalID: "123"}}})
	if err != nil {
		t.Fatal(err)
	}
	f.reconcile(person)
	read := func() storage.PerformerIdentityProposal {
		t.Helper()
		page, err := f.database.ListPerformerIdentityProposals(f.ctx, storage.PerformerProposalParams{LibraryID: f.library.ID, Limit: 10})
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("pending proposals %+v: %v", page, err)
		}
		return page.Items[0]
	}
	before := read()
	if _, err := f.database.AccumulateMetadataClaims(f.ctx, f.stashdb.ID, stash.ID, []storage.ProviderMetadataClaim{f.value(claim{field: "urls", value: []string{"https://www.themoviedb.org/person/123-example"}})}); err != nil {
		t.Fatal(err)
	}
	after := read()
	if before.ID != after.ID || before.Mergeable != after.Mergeable || before.Reason != after.Reason || len(before.Corroborations) != 0 || len(after.Corroborations) != 1 || after.Corroborations[0] != "stashdb_links_tmdb_person" {
		t.Fatalf("before %+v, after %+v", before, after)
	}
}
