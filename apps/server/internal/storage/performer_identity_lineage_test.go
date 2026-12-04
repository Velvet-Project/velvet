package storage_test

import (
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// pendingIdentityItems lists the pending performer_identity items stored on any of the entities,
// under any of the providers.
func (fixture *identityFixture) pendingIdentityItems(providers []storage.MetadataProvider, entities ...storage.CatalogEntity) []storage.MetadataMatchCandidate {
	fixture.t.Helper()
	items := []storage.MetadataMatchCandidate{}
	for _, provider := range providers {
		for _, entity := range entities {
			found, err := fixture.database.ListMetadataMatchCandidatesOfKind(fixture.ctx, provider.ID, entity.ID,
				storage.MetadataMatchPending, storage.MetadataMatchKindPerformerIdentity, 10)
			if err != nil {
				fixture.t.Fatal(err)
			}
			items = append(items, found...)
		}
	}
	return items
}

// A pair is decided again after every merge, also one that keeps the survivor's ID (review
// finding): A proposed B on a bare name, then absorbed C, which shares a scene with B. The shared
// scene now corroborates A and B, so they merge; before, A/B stayed proposed.
func TestAPairIsDecidedAgainAfterItsRecordAbsorbsAnother(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	fansdb := fixture.provider("fansdb", "FansDB")
	a := fixture.performer(fixture.stashdb, "cleo-stash", "Cleo Cache", claim{field: "country", value: "US"})
	b := fixture.performer(fixture.theporndb, "cleo-tpdb", "Cleo Cache")
	c := fixture.performer(fansdb, "cleo-fans", "Cleo Cache")
	fixture.onScene(0, a, c)
	fixture.onScene(1, c, b)
	fixture.onScene(2, a)
	outcome := fixture.reconcile(a)
	if !fixture.exists(a) || fixture.exists(b) || fixture.exists(c) || len(outcome.Merged) != 2 || len(outcome.Proposed) != 0 {
		t.Fatalf("outcome %+v; want A to absorb C, then B", outcome)
	}
	if items := fixture.pendingIdentityItems([]storage.MetadataProvider{fixture.stashdb, fixture.theporndb, fansdb}, a, b, c); len(items) != 0 {
		t.Fatalf("pending items %+v after the pair merged", items)
	}
}

// A proposal follows its records through merges: A/B is proposed, A is merged
// into C, and the item names C and B; C then absorbs B, and the item is settled. Before, it stayed
// pending on the deleted A, and Match Review offered to merge a performer that no longer exists.
func TestAProposalFollowsItsRecordsThroughMerges(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	fansdb := fixture.provider("fansdb", "FansDB")
	providers := []storage.MetadataProvider{fixture.stashdb, fixture.theporndb, fansdb}
	a := fixture.performer(fixture.stashdb, "dana-stash", "Dana Drift")
	b := fixture.performer(fixture.theporndb, "dana-tpdb", "Dana Drift")
	c := fixture.performer(fansdb, "other-fans", "Someone Else")
	if outcome := fixture.reconcile(a); len(outcome.Proposed) != 1 {
		t.Fatalf("outcome %+v; want A/B proposed", outcome)
	}
	if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, c.ID, a.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	items := fixture.pendingIdentityItems(providers, a, b, c)
	if len(items) != 1 {
		t.Fatalf("pending items %+v; want the one proposal", items)
	}
	low, high := c.ID, b.ID
	if high < low {
		low, high = high, low
	}
	if items[0].EntityID != low || strings.TrimPrefix(items[0].ExternalID, storage.MetadataMatchKindPerformerIdentity+":") != high {
		t.Fatalf("item %+v; want it to name C and B", items[0])
	}
	if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, c.ID, b.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	if items := fixture.pendingIdentityItems(providers, a, b, c); len(items) != 0 {
		t.Fatalf("pending items %+v; want the proposal settled once C holds both", items)
	}
}

// A redirect's merge remaps the proposals of the record it removes too (it
// settled only entity_merge items).
func TestARedirectMergeRemapsTheRemovedRecordsProposals(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	providers := []storage.MetadataProvider{fixture.stashdb, fixture.theporndb}
	old := fixture.performer(fixture.stashdb, "fay-old", "Fay Forward")
	tpdb := fixture.performer(fixture.theporndb, "fay-tpdb", "Fay Forward")
	survivor := fixture.performer(fixture.stashdb, "fay-new", "Fay Onward", claim{field: "country", value: "US"})
	fixture.onScene(0, survivor)
	fixture.onScene(1, survivor)
	if outcome := fixture.reconcile(tpdb); len(outcome.Proposed) != 1 {
		t.Fatalf("outcome %+v; want the old record and ThePornDB's proposed", outcome)
	}
	if _, err := fixture.database.AccumulateMetadataClaims(fixture.ctx, fixture.stashdb.ID, old.ID, []storage.ProviderMetadataClaim{
		fixture.value(claim{field: "gender", value: "FEMALE", evidence: redirected("fay-old", "fay-new")})}); err != nil {
		t.Fatal(err)
	}
	fixture.reconcile(old)
	if fixture.exists(old) {
		t.Fatal("the redirect did not merge the old record")
	}
	for _, item := range fixture.pendingIdentityItems(providers, old, tpdb, survivor) {
		if item.EntityID == old.ID || strings.TrimPrefix(item.ExternalID, storage.MetadataMatchKindPerformerIdentity+":") == old.ID {
			t.Fatalf("item %+v still names the removed record", item)
		}
	}
}

// "Not the same person" holds through a merge and its unmerge: A and B were
// decided apart, A was merged into C, which rewrote the decision to C and B, and after the unmerge
// A and B merged on new shared evidence. The decision now names A and B for good; while A is in C,
// C and B are apart too.
func TestNotTheSamePersonHoldsThroughAMergeAndItsUnmerge(t *testing.T) {
	t.Parallel()
	fixture := newIdentityFixture(t)
	fansdb := fixture.provider("fansdb", "FansDB")
	a := fixture.performer(fixture.stashdb, "nina-stash", "Nina Never")
	b := fixture.performer(fixture.theporndb, "nina-tpdb", "Nina Never")
	c := fixture.performer(fansdb, "nina-fans", "Somebody Else")
	if outcome := fixture.reconcile(a); len(outcome.Proposed) != 1 {
		t.Fatalf("outcome %+v; want A and B proposed", outcome)
	}
	items := fixture.identityItems(a, b)
	if len(items) != 1 {
		t.Fatalf("items %+v", items)
	}
	if _, err := fixture.database.DecideMetadataMatchCandidate(fixture.ctx, storage.MetadataMatchDecisionParams{
		ProviderID: items[0].ProviderID, CandidateID: items[0].ID, Decision: storage.MetadataMatchKeepSeparate, Actor: "operator"}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, c.ID, a.ID, "operator"); err != nil {
		t.Fatal(err)
	}
	fixture.onScene(0, c, b)
	if outcome := fixture.reconcile(c); len(outcome.Merged) != 0 {
		t.Fatalf("while A is in C: %+v; want C and B apart", outcome)
	}
	if _, err := fixture.database.UnmergeCatalogEntity(fixture.ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	fixture.onScene(1, a, b)
	if outcome := fixture.reconcile(a); len(outcome.Merged) != 0 || !fixture.exists(a) || !fixture.exists(b) {
		t.Fatalf("after the unmerge: %+v; want A and B still apart", outcome)
	}
}
