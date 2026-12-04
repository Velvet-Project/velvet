package storage

import (
	"errors"
	"slices"
	"testing"
)

// pendingRehomeMoves is the library's pending provider ID move card and the IDs it lists.
func (fixture *splitFixture) pendingRehomeMoves() (string, []string) {
	fixture.t.Helper()
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{
		LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10})
	if err != nil || page.Total != 1 || len(page.Items) != 1 {
		fixture.t.Fatalf("provider ID move cards = %+v, %v", page, err)
	}
	var ids []string
	for _, move := range page.Items[0].ProviderIDMoves {
		ids = append(ids, move.Namespace+":"+move.ExternalID+"="+move.ProfileVerdict)
	}
	slices.Sort(ids)
	return page.Items[0].ID, ids
}

func stayedIDs(t *testing.T, err error) (stayed, moved []string) {
	t.Helper()
	var stays *PerformerProviderIDsStayError
	if !errors.Is(err, ErrPerformerProviderIDStays) || !errors.As(err, &stays) {
		t.Fatalf("decision = %v, want the IDs that stay", err)
	}
	for _, id := range stays.Stayed {
		stayed = append(stayed, id.Namespace+":"+id.ExternalID)
	}
	for _, id := range stays.Moved {
		moved = append(moved, id.Namespace+":"+id.ExternalID)
	}
	return stayed, moved
}

// The server, not only Match Review, keeps an ID whose own profile matches its current record:
// Move ID and not-same are both refused on its card, nothing changes, and the card stays to
// explain it.
func TestAProviderIDThatStaysRefusesMoveIDAndNotSame(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name string
		// late gives the profile only after the card is written: the move is derived again when
		// clicked, and the library as it is then keeps the ID.
		late bool
	}{
		{name: "the card says it stays"},
		{name: "the library says so when clicked", late: true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			rehomeFixture(f, true, 3, true, false, false)
			profile := func() {
				f.fullProfile(f.entity, "stashdb", "left-id", "1995-03-04", "https://www.iafd.com/person.rme/id=corinne-1995")
				f.fullProfile(f.entity, "theporndb", "moving", "1995-03-04", "https://iafd.com/person.rme/id=corinne-1995")
			}
			if !example.late {
				profile()
			}
			if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
				t.Fatal(err)
			}
			if example.late {
				profile()
			}
			card, before := f.pendingRehomeMoves()
			// When late, the card as written does not say it stays: both decisions derive it from the
			// library as it is when clicked (not-same read only the stored card).
			for _, decision := range []string{PerformerProposalNotSame, PerformerProposalMoveID} {
				err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, card, decision, "operator")
				if stayed, moved := stayedIDs(t, err); !slices.Equal(stayed, []string{"theporndb:moving"}) || len(moved) != 0 {
					t.Fatalf("%s: stayed %v, moved %v", decision, stayed, moved)
				}
				if f.holder("theporndb:moving") != f.entity {
					t.Fatalf("%s moved the ID", decision)
				}
				if again, after := f.pendingRehomeMoves(); again != card || !slices.Equal(after, before) {
					t.Fatalf("%s changed the card: %v -> %v", decision, before, after)
				}
			}
		})
	}
}

// A card with two IDs is decided per ID: Move ID moves the one its profile lets go and answers
// that the other stayed, which stays on the pending card.
func TestMoveIDMovesOnlyTheIDsThatDoNotStay(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	provider, err := f.database.CreateMetadataProvider(f.ctx, CreateMetadataProviderParams{LibraryID: defaultLibraryID,
		Key: "fansdb", Name: "fansdb", Version: "1",
		AllowedFields: []string{"name", "disambiguation", "country", "external_alias", "performers"}})
	if err != nil {
		t.Fatal(err)
	}
	f.providers["fansdb"] = provider.ID
	f.providerID("stashdb", "left-id", "")
	f.providerID("theporndb", "moving", "")
	f.providerID("fansdb", "fans", "")
	f.performer("right", "Corinne", "stashdb", "right-id")
	for index := range 3 {
		scene := "rehome-scene-" + string(rune('a'+index))
		credits := []string{"stashdb:right-id", "theporndb:moving", "fansdb:fans"}
		if index == 2 {
			credits[0] = "stashdb:left-id" // one scene disagrees: proposed, not applied automatically
		}
		f.scene(scene, false, credits...)
		if index != 2 {
			f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'right',1)`, scene)
		}
		f.sql(`INSERT INTO metadata_provider_relationship_ownership
			(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?, ?, ?, ?, TRUE, ?)`,
			f.providers["stashdb"], sceneLinkTarget, scene, f.entity, f.now())
	}
	// ThePornDB's profile is the full StashDB one's; FansDB's gives nothing to compare.
	f.fullProfile(f.entity, "stashdb", "left-id", "1995-03-04", "https://www.iafd.com/person.rme/id=corinne-1995")
	f.fullProfile(f.entity, "theporndb", "moving", "1995-03-04", "https://iafd.com/person.rme/id=corinne-1995")

	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	card, ids := f.pendingRehomeMoves()
	if !slices.Equal(ids, []string{"fansdb:fans=", "theporndb:moving=stays"}) {
		t.Fatalf("card lists %v", ids)
	}
	if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, card, PerformerProposalNotSame,
		"operator"); !errors.Is(err, ErrPerformerProviderIDStays) {
		t.Fatalf("not-same on a card with an ID that stays = %v", err)
	}
	err = f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, card, PerformerProposalMoveID, "operator")
	stayed, moved := stayedIDs(t, err)
	if !slices.Equal(stayed, []string{"theporndb:moving"}) || !slices.Equal(moved, []string{"fansdb:fans"}) {
		t.Fatalf("stayed %v, moved %v", stayed, moved)
	}
	if f.holder("fansdb:fans") != "right" || f.holder("theporndb:moving") != f.entity {
		t.Fatalf("holders: fansdb %s, theporndb %s", f.holder("fansdb:fans"), f.holder("theporndb:moving"))
	}
	if _, ids := f.pendingRehomeMoves(); !slices.Equal(ids, []string{"theporndb:moving=stays"}) {
		t.Fatalf("the pending card lists %v", ids)
	}
	// Clicking Move ID again moves nothing more: the ID left stays, and the card says so, or the
	// answer is that the card is out of date.
	for range 2 {
		err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, card, PerformerProposalMoveID, "operator")
		if !errors.Is(err, ErrMetadataMatchStale) {
			if stayed, moved := stayedIDs(t, err); !slices.Equal(stayed, []string{"theporndb:moving"}) || len(moved) != 0 {
				t.Fatalf("retry: stayed %v, moved %v", stayed, moved)
			}
		}
		if f.holder("fansdb:fans") != "right" || f.holder("theporndb:moving") != f.entity {
			t.Fatalf("retry moved: fansdb %s, theporndb %s", f.holder("fansdb:fans"), f.holder("theporndb:moving"))
		}
		if _, ids := f.pendingRehomeMoves(); !slices.Equal(ids, []string{"theporndb:moving=stays"}) {
			t.Fatalf("after a retry the pending card lists %v", ids)
		}
	}
}
