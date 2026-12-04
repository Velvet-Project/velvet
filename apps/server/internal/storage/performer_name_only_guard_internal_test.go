package storage

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// nameOnlySplit records a name-only split of parent that made detached, as the repair records it.
func (fixture *splitFixture) nameOnlySplit(event, parent, detached string) {
	fixture.t.Helper()
	fixture.sql(`INSERT INTO catalog_entity_split_events (id,library_id,kind,entity_id,new_entity_id,reason,
		snapshot_json,evidence_json,occurred_at,reversed_at) VALUES (?,?,'performer',?,?,?,'{}','{}',?,'')`,
		event, defaultLibraryID, parent, detached, performerNameOnlySplitReason, fixture.now())
}

// suggestion records a pending performer_identity item between two performers with the evidence
// given, observed before any check the test runs.
func (fixture *splitFixture) suggestion(id string, evidence performerIdentityEvidence) {
	fixture.t.Helper()
	fixture.suggestionUnder(fixture.providers["theporndb"], id, evidence)
}

// suggestionUnder is suggestion under the provider given.
func (fixture *splitFixture) suggestionUnder(provider, id string, evidence performerIdentityEvidence) {
	fixture.t.Helper()
	ids := slices.Sorted(slices.Values(evidence.LocalEntityIDs))
	evidence.LocalEntityIDs = ids
	evidence.Entities = []performerIdentityEntityRef{{ID: ids[0], Name: "Corinne"}, {ID: ids[1], Name: "Corinne"}}
	encoded, err := json.Marshal(evidence)
	if err != nil {
		fixture.t.Fatal(err)
	}
	at := fixture.now()
	fixture.sql(`INSERT INTO metadata_provider_match_candidates (id,provider_id,library_id,entity_id,entity_kind,external_id,
		display_name,evidence_json,review_status,available,reviewed_by,observed_at,updated_at,match_kind)
		VALUES (?,?,?,?,'performer',?,'Corinne',?,?,TRUE,'',?,?,?)`, id, provider, defaultLibraryID,
		ids[0], MetadataMatchKindPerformerIdentity+":"+ids[1], string(encoded), MetadataMatchPending, at, at,
		MetadataMatchKindPerformerIdentity)
}

// nameOnlySuggestionEvidence is a name-only suggestion's evidence, as the repair records it.
func nameOnlySuggestionEvidence(first, second string, events ...string) performerIdentityEvidence {
	return performerIdentityEvidence{Rule: performerNameOnlyDetach, LocalEntityIDs: []string{first, second},
		NameKeys: []string{"corinne"}, Corroborations: []string{}, Contradictions: []string{}, SplitEventIDs: events}
}

func pendingSuggestion(first, second, events string) nameOnlySuggestion {
	pair := []string{first, second}
	slices.Sort(pair)
	return nameOnlySuggestion{pair[0], MetadataMatchKindPerformerIdentity + ":" + pair[1], MetadataMatchPending, events}
}

func (fixture *splitFixture) wantSuggestions(when string, want ...nameOnlySuggestion) {
	fixture.t.Helper()
	if want == nil {
		want = []nameOnlySuggestion{}
	}
	slices.SortFunc(want, func(a, b nameOnlySuggestion) int {
		if a.entityID != b.entityID {
			return strings.Compare(a.entityID, b.entityID)
		}
		return strings.Compare(a.externalID, b.externalID)
	})
	if got := nameOnlySuggestions(fixture); !slices.Equal(got, want) {
		fixture.t.Fatalf("suggestions %s = %+v, want %+v", when, got, want)
	}
}

// reconcileKeepsApart runs an identity check of the performer and fails if it merged the pair.
func (fixture *splitFixture) reconcileKeepsApart(when, performer, performerID, other, otherID string) {
	fixture.t.Helper()
	if _, err := fixture.database.ReconcilePerformerIdentity(fixture.ctx, performer, true); err != nil {
		fixture.t.Fatal(err)
	}
	if fixture.holder(performerID) != performer || fixture.holder(otherID) != other {
		fixture.t.Fatalf("%s: an identity check merged a detached performer while its name-only suggestion waited", when)
	}
}

// Merging one detached performer into another whose suggestion names the same namesake keeps
// both splits' suggestions, and the unmerge gives the restored performer its suggestion back
// (the two pending items tied, the restored performer's was deleted, and after the
// unmerge the next identity check merged it into the namesake on a shared scene).
func TestANameOnlySuggestionSurvivesAMergeAndItsUnmerge(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	f.performer("p-namesake", "Corinne", "stashdb", "s-e")
	f.performer("p-n", "Corinne", "theporndb", "t-n")
	f.performer("p-m", "Corinne", "theporndb", "t-m")
	f.performer("p-parent", "Corinne Parent", "stashdb", "s-parent")
	f.nameOnlySplit("split-a", f.entity, "p-n")
	f.nameOnlySplit("split-b", "p-parent", "p-m")
	f.suggestion("suggestion-a", nameOnlySuggestionEvidence("p-n", "p-namesake", "split-a"))
	f.suggestion("suggestion-b", nameOnlySuggestionEvidence("p-m", "p-namesake", "split-b"))
	// Without the hold, a shared scene would merge the detached performer into the namesake.
	f.linked("shared", "p-n", "p-namesake")
	f.reconcileKeepsApart("before the merge", "p-n", "theporndb:t-n", "p-namesake", "stashdb:s-e")

	if _, err := f.database.MergeCatalogEntities(f.ctx, "p-m", "p-n", "operator"); err != nil {
		t.Fatal(err)
	}
	f.wantSuggestions("after the merge", pendingSuggestion("p-m", "p-namesake", "split-a,split-b"))
	f.reconcileKeepsApart("after the merge", "p-m", "theporndb:t-m", "p-namesake", "stashdb:s-e")

	if _, err := f.database.UnmergeCatalogEntity(f.ctx, "p-m"); err != nil {
		t.Fatal(err)
	}
	f.wantSuggestions("after the unmerge", pendingSuggestion("p-m", "p-namesake", "split-b"),
		pendingSuggestion("p-n", "p-namesake", "split-a"))
	f.reconcileKeepsApart("after the unmerge", "p-n", "theporndb:t-n", "p-namesake", "stashdb:s-e")
	f.reconcileKeepsApart("after the unmerge", "p-m", "theporndb:t-m", "p-namesake", "stashdb:s-e")

	// Undo still finds the restored suggestion by its split.
	if err := f.database.UndoPerformerIdentityRepairEvent(f.ctx, defaultLibraryID, "split-a"); err != nil {
		t.Fatal(err)
	}
	f.wantSuggestions("after undoing the restored performer's split", pendingSuggestion("p-m", "p-namesake", "split-b"))
}

// Merging the namesake into a performer the detached record already has a pending proposal with
// keeps the name-only hold on the pair and the proposal's evidence (first the
// suggestion was the item deleted and the detached record could then be merged automatically; then
// the suggestion won and the corroborated proposal was deleted). The proposal stays and carries the
// split's ID; the unmerge gives the hold back to the namesake and the proposal stays a proposal.
func TestANameOnlySuggestionOutlastsAMergeOfItsNamesake(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	f.performer("p-x", "Corinne", "stashdb", "s-x")
	f.performer("p-namesake", "Corinne", "theporndb", "t-e")
	f.performer("p-n", "Corinne", "theporndb", "t-n")
	f.nameOnlySplit("split-a", f.entity, "p-n")
	f.suggestion("suggestion-a", nameOnlySuggestionEvidence("p-n", "p-namesake", "split-a"))
	f.suggestion("proposal-x", performerIdentityEvidence{Rule: "cross_provider_performer/1", LocalEntityIDs: []string{"p-n", "p-x"},
		NameKeys: []string{"corinne"}, Corroborations: []string{performerIdentityLinksOtherRecord}, Contradictions: []string{}})
	f.linked("shared", "p-n", "p-namesake")

	if _, err := f.database.MergeCatalogEntities(f.ctx, "p-x", "p-namesake", "operator"); err != nil {
		t.Fatal(err)
	}
	f.wantSuggestions("after the namesake merge")
	f.wantIdentityItems("after the namesake merge",
		identityItem{"p-n", "p-x", MetadataMatchPending, "cross_provider_performer/1", "split-a", performerIdentityLinksOtherRecord})
	f.reconcileKeepsApart("after the namesake merge", "p-n", "theporndb:t-n", "p-x", "stashdb:s-x")

	if _, err := f.database.UnmergeCatalogEntity(f.ctx, "p-x"); err != nil {
		t.Fatal(err)
	}
	f.wantSuggestions("after the unmerge", pendingSuggestion("p-n", "p-namesake", "split-a"))
	f.wantIdentityItems("after the unmerge",
		identityItem{"p-n", "p-namesake", MetadataMatchPending, performerNameOnlyDetach, "split-a", ""},
		identityItem{"p-n", "p-x", MetadataMatchPending, "cross_provider_performer/1", "", performerIdentityLinksOtherRecord})
	f.reconcileKeepsApart("after the unmerge", "p-n", "theporndb:t-n", "p-namesake", "theporndb:t-e")
}

// Two detached performers merged home collapse their suggestions into one item: undoing one split
// keeps it for the other, and undoing both removes it.
func TestUndoingOneOfTwoCollapsedNameOnlySplitsKeepsTheSuggestion(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	f.performer("p-namesake", "Corinne", "stashdb", "s-e")
	f.performer("p-n", "Corinne", "theporndb", "t-n")
	f.performer("p-m", "Corinne", "theporndb", "t-m")
	f.nameOnlySplit("split-a", f.entity, "p-n")
	f.nameOnlySplit("split-b", f.entity, "p-m")
	f.suggestion("suggestion-a", nameOnlySuggestionEvidence("p-n", "p-namesake", "split-a"))
	f.suggestion("suggestion-b", nameOnlySuggestionEvidence("p-m", "p-namesake", "split-b"))
	for _, detached := range []string{"p-n", "p-m"} {
		if _, err := f.database.MergeCatalogEntities(f.ctx, f.entity, detached, "operator"); err != nil {
			t.Fatal(err)
		}
	}
	f.wantSuggestions("after both merges home", pendingSuggestion(f.entity, "p-namesake", "split-a,split-b"))

	if err := f.database.UndoPerformerIdentityRepairEvent(f.ctx, defaultLibraryID, "split-a"); err != nil {
		t.Fatal(err)
	}
	f.wantSuggestions("after undoing one split", pendingSuggestion(f.entity, "p-namesake", "split-b"))
	if err := f.database.UndoPerformerIdentityRepairEvent(f.ctx, defaultLibraryID, "split-b"); err != nil {
		t.Fatal(err)
	}
	f.wantSuggestions("after undoing both splits")
}
