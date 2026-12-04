package storage

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// drainIdentityChecks runs the queued identity checks until the queue is empty, as the job does.
func (fixture *splitFixture) drainIdentityChecks() {
	fixture.t.Helper()
	for range 10 {
		checked, err := fixture.database.ReconcileQueuedPerformerIdentities(fixture.ctx, MaxPerformerIdentityBatch)
		if err != nil {
			fixture.t.Fatal(err)
		}
		if checked == 0 {
			return
		}
	}
	fixture.t.Fatalf("the identity check queue did not drain")
}

// queuedIdentityChecks counts the identity checks queued for a performer.
func (fixture *splitFixture) queuedIdentityChecks(entityID string) int {
	fixture.t.Helper()
	var queued int
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT COUNT(*)
		FROM performer_identity_checks WHERE entity_id = ?`), entityID).Scan(&queued); err != nil {
		fixture.t.Fatal(err)
	}
	return queued
}

// moveID decides Move ID on the pair's provider ID move.
func (fixture *splitFixture) moveID(first, second string) error {
	fixture.t.Helper()
	candidate, _ := fixture.rehomeItem(first, second)
	return fixture.database.DecidePerformerIdentityProposal(fixture.ctx, defaultLibraryID, candidate.ID,
		PerformerProposalMoveID, "operator")
}

// A merge that changes either record of a held provider ID move queues an identity check of the
// record holding the moving ID, and that check gives the move a fingerprint Move ID accepts
// (merging away the move's destination queued only the survivor, which does not
// hold the ID; merging a third record into either side queued nothing, and Move ID stayed out of
// date with nothing in Match Review to refresh it). The pair stays held: the check merges nothing
// and moves nothing.
func TestAMergeIntoEitherSideOfAHeldProviderIDMoveRechecksTheHolder(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name, survivor, merged, destination string
	}{
		{"destination merged away", "p-s", "right", "p-s"},
		{"third record into the source", "p-corinne", "p-s", "right"},
		{"third record into the destination", "right", "p-s", "right"},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := heldRehome(t)
			f.drainIdentityChecks()
			f.performer("p-s", "Corinne", "theporndb", "t-s")
			if _, err := f.database.MergeCatalogEntities(f.ctx, example.survivor, example.merged, "operator"); err != nil {
				t.Fatal(err)
			}
			if f.queuedIdentityChecks(f.entity) == 0 {
				t.Fatalf("the merge queued no identity check of the record holding the moving ID")
			}
			f.drainIdentityChecks()
			if f.holder("theporndb:moving") != f.entity {
				t.Fatalf("a queued check moved the ID of a held pair")
			}
			f.wantIdentityItems("after the queued check",
				identityItem{f.entity, example.destination, MetadataMatchPending, performerRehomeRule, "split-a", ""})
			f.wantRehomeNames("after the queued check", f.entity, example.destination)
			if err := f.moveID(f.entity, example.destination); err != nil {
				t.Fatalf("Move ID after the queued check: %v", err)
			}
			if f.holder("theporndb:moving") != example.destination {
				t.Fatalf("Move ID after the queued check did not move the ID")
			}
		})
	}
}

// An unmerge that gives the moving ID back to the restored record queues its identity check, which
// proposes the move from the restored record, and the move still naming the survivor gives way:
// its split's hold on the survivor's pair stays as a name-only suggestion (the card
// kept naming the survivor, which no longer held the ID, and Move ID on it could never succeed).
func TestAnUnmergeReturningTheMovingIDRechecksTheRestoredRecord(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 1, false, false, false)
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	rehome, _ := f.rehomeItem(f.entity, "right")
	f.performer("p-n", "Corinne", "theporndb", "t-n")
	f.nameOnlySplit("split-a", f.entity, "p-n")
	f.suggestionUnder(rehome.ProviderID, "suggestion-a", nameOnlySuggestionEvidence("p-n", "right", "split-a"))
	if _, err := f.database.MergeCatalogEntities(f.ctx, "p-n", f.entity, "operator"); err != nil {
		t.Fatal(err)
	}
	f.drainIdentityChecks()
	f.wantIdentityItems("after the merge", identityItem{"p-n", "right", MetadataMatchPending, performerRehomeRule, "split-a", ""})

	if _, err := f.database.UnmergeCatalogEntity(f.ctx, "p-n"); err != nil {
		t.Fatal(err)
	}
	if f.holder("theporndb:moving") != f.entity {
		t.Fatalf("the unmerge did not give the moving ID back to the restored record")
	}
	if f.queuedIdentityChecks(f.entity) == 0 {
		t.Fatalf("the unmerge queued no identity check of the restored record")
	}
	f.drainIdentityChecks()
	f.wantIdentityItems("after the queued check",
		identityItem{f.entity, "right", MetadataMatchPending, performerRehomeRule, "", ""},
		identityItem{"p-n", "right", MetadataMatchPending, performerNameOnlyDetach, "split-a", ""})
	f.wantRehomeNames("after the queued check", f.entity, "right")
	f.reconcileKeepsApart("after the unmerge", "p-n", "theporndb:t-n", "right", "stashdb:right-id")
	if err := f.moveID(f.entity, "right"); err != nil {
		t.Fatalf("Move ID after the unmerge: %v", err)
	}
	if f.holder("theporndb:moving") != "right" {
		t.Fatalf("Move ID after the unmerge did not move the ID")
	}
}

// Move ID resolves the move when clicked, so a change since it was proposed that leaves its scene
// evidence naming the destination does not refuse it: Move ID applies it at once, with no check
// run first (it used to report the move out of date until a check proposed it again). The pair's
// hold stops only automatic moves.
func TestMoveIDAppliesAMoveWhoseRecordsChangedSinceItWasProposed(t *testing.T) {
	t.Parallel()
	f := heldRehome(t)
	f.drainIdentityChecks()
	// A change no check is queued for: the move's stored fingerprint no longer matches.
	f.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,'theporndb','t-late',?,?)`,
		defaultLibraryID, f.entity, f.now())
	if err := f.moveID(f.entity, "right"); err != nil {
		t.Fatalf("Move ID on a changed record: %v", err)
	}
	if f.holder("theporndb:moving") != "right" || f.holder("theporndb:t-late") != f.entity {
		t.Fatalf("Move ID on a changed record moved %s to %s and t-late to %s, want only the card's ID moved",
			"moving", f.holder("theporndb:moving"), f.holder("theporndb:t-late"))
	}
}

// Move ID on a move whose scene evidence no longer names its destination moves nothing, closes the
// card, keeps its split's hold on the pair as a name-only suggestion, queues an identity check of
// the record holding the ID, and reports the move out of date; the card is not offered again.
func TestMoveIDWithNothingValidLeftClosesTheCard(t *testing.T) {
	t.Parallel()
	f := heldRehome(t)
	f.drainIdentityChecks()
	f.sql(`DELETE FROM scene_provider_metadata_claims WHERE id = 'sc-rehome-scene-a-stashdb'`)
	if err := f.moveID(f.entity, "right"); !errors.Is(err, ErrMetadataMatchStale) {
		t.Fatalf("Move ID with no scene evidence left = %v, want out of date", err)
	}
	if f.holder("theporndb:moving") != f.entity {
		t.Fatalf("Move ID with no scene evidence left moved the ID")
	}
	if f.queuedIdentityChecks(f.entity) == 0 {
		t.Fatalf("closing the card queued no identity check of the record holding the ID")
	}
	f.wantIdentityItems("after Move ID", identityItem{f.entity, "right", MetadataMatchPending, performerNameOnlyDetach, "split-a", ""})
	if err := f.moveID(f.entity, "right"); !errors.Is(err, ErrMetadataMatchStale) {
		t.Fatalf("Move ID on the closed card = %v, want out of date", err)
	}
}

// pendingRehomes reads the provider IDs each pending provider ID move of the pair would move, in
// the order its moves list them.
func (fixture *splitFixture) pendingRehomes(first, second string) []string {
	fixture.t.Helper()
	candidate, evidence := fixture.rehomeItem(first, second)
	if candidate.Status != MetadataMatchPending || evidence.Rule != performerRehomeRule {
		fixture.t.Fatalf("the pair's item is %s %s, want a pending provider ID move", candidate.Status, evidence.Rule)
	}
	ids := []string{}
	for _, move := range evidence.Rehomes {
		for _, alias := range move.Aliases {
			ids = append(ids, alias.Namespace+":"+alias.ExternalID)
		}
	}
	return ids
}

// Unmerging the record a held provider ID move was rewritten onto gives the StashDB ID back to the
// restored record, and the move Match Review showed toward the survivor can never apply. Move ID
// on the card already shown gives one clear answer and moves nothing: clicked before the holder's
// check runs, it finds the scene evidence no longer names the survivor, closes the card and reports
// it out of date; clicked after, the check has proposed the move to the restored record and taken
// the moving ID off the card, which is gone. Either way the card is no longer offered, the split's
// hold stays on the pair, and the move Match Review then lists applies (the stale
// card stayed and was refused with a conflict on every click for ever).
func TestUnmergingAMovesDestinationLeavesNoMoveIDRefusedForEver(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name         string
		checkedFirst bool
	}{
		{"clicked before the check runs", false},
		{"clicked after the check runs", true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := heldRehome(t)
			f.drainIdentityChecks()
			f.performer("p-s", "Corinne", "theporndb", "t-s")
			if _, err := f.database.MergeCatalogEntities(f.ctx, "p-s", "right", "operator"); err != nil {
				t.Fatal(err)
			}
			f.drainIdentityChecks()
			shown, _ := f.rehomeItem(f.entity, "p-s")
			if _, err := f.database.UnmergeCatalogEntity(f.ctx, "p-s"); err != nil {
				t.Fatal(err)
			}
			if example.checkedFirst {
				f.drainIdentityChecks()
			}
			for click := range 2 {
				err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, shown.ID, PerformerProposalMoveID, "operator")
				if err == nil || !errors.Is(err, ErrMetadataMatchStale) && !errors.Is(err, ErrMetadataMatchNotFound) {
					t.Fatalf("Move ID %d on the card shown before the unmerge = %v, want out of date or gone", click, err)
				}
				if f.holder("theporndb:moving") != f.entity {
					t.Fatalf("Move ID moved the ID to a record the scene evidence no longer names")
				}
				if click == 0 {
					f.drainIdentityChecks()
				}
			}
			for _, item := range f.identityItems() {
				if item.first == f.entity && item.second == "p-s" && item.rule == performerRehomeRule {
					t.Fatalf("Match Review still offers Move ID toward the survivor: %+v", item)
				}
			}
			f.wantMoveIDOffered("after the unmerge")
			f.wantRehomeNames("after the unmerge", f.entity, "right")
			if _, evidence := f.rehomeItem(f.entity, "right"); !slices.Equal(evidence.SplitEventIDs, []string{"split-a"}) {
				t.Fatalf("the split's hold is not on the restored pair: %+v", f.identityItems())
			}
			if err := f.moveID(f.entity, "right"); err != nil {
				t.Fatalf("Move ID on the move Match Review lists: %v", err)
			}
			if f.holder("theporndb:moving") != "right" {
				t.Fatalf("Move ID on the move Match Review lists did not move the ID")
			}
		})
	}
}

// multiIDRehome gives p-corinne two ThePornDB IDs, "moving" and "zeta", whose scenes credit
// StashDB namesakes: "moving" is credited beside "right" and beside "other", "zeta" only beside
// "right". The check proposes p-corinne -> right for both IDs and p-corinne -> other for "moving".
func multiIDRehome(t *testing.T) *splitFixture {
	t.Helper()
	f := newSplitFixture(t)
	f.providerID("stashdb", "left-id", "")
	f.providerID("theporndb", "moving", "")
	f.providerID("theporndb", "zeta", "")
	f.performer("right", "Corinne", "stashdb", "right-id")
	f.performer("other", "Corinne", "stashdb", "other-id")
	for _, scene := range []struct{ id, destination, stash, moving string }{
		{"scene-moving-right", "right", "stashdb:right-id", "theporndb:moving"},
		{"scene-moving-other", "other", "stashdb:other-id", "theporndb:moving"},
		{"scene-zeta-right", "right", "stashdb:right-id", "theporndb:zeta"},
	} {
		f.scene(scene.id, false, scene.stash, scene.moving)
		f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,1)`, scene.id, scene.destination)
		f.sql(`INSERT INTO metadata_provider_relationship_ownership
			(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?, ?, ?, ?, TRUE, ?)`,
			f.providers["stashdb"], sceneLinkTarget, scene.id, f.entity, f.now())
	}
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	if got := f.pendingRehomes(f.entity, "right"); !slices.Equal(got, []string{"theporndb:moving", "theporndb:zeta"}) {
		t.Fatalf("moves to right = %v", got)
	}
	if got := f.pendingRehomes("other", f.entity); !slices.Equal(got, []string{"theporndb:moving"}) {
		t.Fatalf("moves to other = %v", got)
	}
	return f
}

// Move ID of one provider ID takes only that ID's move off the other cards that list it: a card
// that also moves a second ID the source still holds keeps that move, and Move ID on it applies it
// at once (retiring a card for one displaced ID deleted the move of every other ID
// on it, and nothing proposed that move again).
func TestMovingOneIDKeepsTheOtherIDsMoveOnASharedCard(t *testing.T) {
	t.Parallel()
	f := multiIDRehome(t)
	if err := f.moveID("other", f.entity); err != nil {
		t.Fatalf("Move ID toward other: %v", err)
	}
	if f.holder("theporndb:moving") != "other" {
		t.Fatalf("Move ID toward other did not move the ID")
	}
	if got := f.pendingRehomes(f.entity, "right"); !slices.Equal(got, []string{"theporndb:zeta"}) {
		t.Fatalf("moves to right after the other ID moved = %v, want the second ID's move only", got)
	}
	if err := f.moveID(f.entity, "right"); err != nil {
		t.Fatalf("Move ID of the second ID: %v", err)
	}
	if f.holder("theporndb:zeta") != "right" || f.holder("theporndb:moving") != "other" {
		t.Fatalf("after both moves: zeta on %s, moving on %s", f.holder("theporndb:zeta"), f.holder("theporndb:moving"))
	}
}

// Move ID on a card one of whose IDs has left its source moves the IDs still valid and leaves the
// one an administrator already moved elsewhere where it is, even when nothing pruned the card.
func TestMoveIDResolvesEachIDOfACardWhenClicked(t *testing.T) {
	t.Parallel()
	f := multiIDRehome(t)
	candidate, _ := f.rehomeItem(f.entity, "right")
	before := f.candidateState(candidate.ID)
	if err := f.moveID("other", f.entity); err != nil {
		t.Fatal(err)
	}
	// The card as it was when Match Review showed it, both IDs and its old fingerprint.
	f.sql(`UPDATE metadata_provider_match_candidates SET evidence_json = ?, review_status = ? WHERE id = ?`,
		before[4], MetadataMatchPending, candidate.ID)
	if err := f.moveID(f.entity, "right"); err != nil {
		t.Fatalf("Move ID on the card as shown: %v", err)
	}
	if f.holder("theporndb:zeta") != "right" || f.holder("theporndb:moving") != "other" {
		t.Fatalf("after Move ID on the card as shown: zeta on %s, moving on %s", f.holder("theporndb:zeta"), f.holder("theporndb:moving"))
	}
}

// An automatic move of a provider ID takes that ID's move off every card still naming the record
// that gave it up, and leaves a second ID's move on such a card (the automatic
// apply named the record that had just given the ID up as its holder, so a card from that record
// survived and Move ID on it was refused for ever, while a card from the new holder could go).
func TestAnAutomaticMoveCleansTheCardsOfTheRecordThatGaveTheIDUp(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 2, false, false, false)
	f.providerID("theporndb", "w-id", "")
	f.performer("other", "Somebody Else", "stashdb", "other-id")
	move := func(external string) PerformerIdentityCorrection {
		return PerformerIdentityCorrection{SourceID: f.entity, SourceName: "Corinne", DestinationID: "other",
			DestinationName: "Somebody Else", Aliases: []catalogMergeAlias{{Namespace: "theporndb", ExternalID: external}},
			Proposal: "insufficient_scene_evidence"}
	}
	f.suggestionUnder(f.providers["theporndb"], "earlier-move", performerIdentityEvidence{Rule: performerRehomeRule,
		LocalEntityIDs: []string{f.entity, "other"}, NameKeys: []string{"corinne"}, Corroborations: []string{},
		Contradictions: []string{}, Rehomes: []PerformerIdentityCorrection{move("moving"), move("w-id")}})

	outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.Rehomed) != 1 || f.holder("theporndb:moving") != "right" {
		t.Fatalf("automatic move = %+v, %v", outcome, err)
	}
	if got := f.pendingRehomes("other", f.entity); !slices.Equal(got, []string{"theporndb:w-id"}) {
		t.Fatalf("earlier card after the automatic move = %v, want the second ID's move only", got)
	}
}

// Move ID on a card whose source gave the ID back (an unmerge restored the record holding it)
// moves the ID from the record holding it now, settles that card, and undoing the move puts the
// card back as it was: the move's pruning of other cards never takes the card being decided.
func TestMoveIDFromTheRecordHoldingTheIDNowCanBeUndone(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 1, false, false, false)
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	f.performer("p-n", "Corinne", "theporndb", "t-n")
	if _, err := f.database.MergeCatalogEntities(f.ctx, "p-n", f.entity, "operator"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.UnmergeCatalogEntity(f.ctx, "p-n"); err != nil {
		t.Fatal(err)
	}
	if f.holder("theporndb:moving") != f.entity {
		t.Fatalf("the unmerge did not give the moving ID back")
	}
	candidate, evidence := f.rehomeItem("p-n", "right")
	if evidence.Rule != performerRehomeRule || evidence.Rehomes[0].SourceID != "p-n" {
		t.Fatalf("the card does not name the survivor as the source: %s", candidate.EvidenceJSON)
	}
	before := f.candidateState(candidate.ID)
	if err := f.moveID("p-n", "right"); err != nil {
		t.Fatalf("Move ID on the card naming the survivor: %v", err)
	}
	if f.holder("theporndb:moving") != "right" {
		t.Fatalf("Move ID did not move the ID from the record holding it")
	}
	if state := f.candidateState(candidate.ID); state[0] != MetadataMatchMatched || state[1] != "operator" {
		t.Fatalf("the decided card = %v", state)
	}
	var event string
	if err := f.database.sql.QueryRowContext(f.ctx, `SELECT id FROM performer_identity_corrections WHERE source_id = 'p-corinne'`).
		Scan(&event); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, event); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if f.holder("theporndb:moving") != f.entity {
		t.Fatalf("undo did not give the ID back")
	}
	if after := f.candidateState(candidate.ID); after != before {
		t.Fatalf("undo left the card %v, want %v", after, before)
	}
}

// correctionCount counts the performer identity corrections recorded in the library.
func (fixture *splitFixture) correctionCount() int {
	fixture.t.Helper()
	var count int
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT COUNT(*) FROM performer_identity_corrections`).
		Scan(&count); err != nil {
		fixture.t.Fatal(err)
	}
	return count
}

// correctionFrom is the open correction that moved IDs off the record given.
func (fixture *splitFixture) correctionFrom(sourceID string) string {
	fixture.t.Helper()
	var event string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT id FROM performer_identity_corrections
		WHERE source_id = ? AND reversed_at = ''`), sourceID).Scan(&event); err != nil {
		fixture.t.Fatal(err)
	}
	return event
}

// Move ID on a card whose destination was merged into another record since the card was written
// moves nothing: the operator approved the record the card named, and the survivor is a different
// record even though the merge gave it the destination's StashDB ID and scene credits (review
// finding: the click followed the merge and put the ID on the survivor). The card is closed, the
// record holding the ID is checked again, and the decision reports it out of date.
func TestMoveIDRefusesADestinationMergedIntoAnotherRecord(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 1, false, false, false)
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	shown, _ := f.rehomeItem(f.entity, "right")
	f.performer("p-s", "Corinne", "theporndb", "t-s")
	if _, err := f.database.MergeCatalogEntities(f.ctx, "p-s", "right", "operator"); err != nil {
		t.Fatal(err)
	}
	f.sql(`DELETE FROM performer_identity_checks`)
	err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, shown.ID, PerformerProposalMoveID, "operator")
	if !errors.Is(err, ErrMetadataMatchStale) {
		t.Fatalf("Move ID toward a destination merged away = %v, want out of date", err)
	}
	if f.holder("theporndb:moving") != f.entity || f.correctionCount() != 0 {
		t.Fatalf("Move ID toward a destination merged away moved the ID to %s (%d corrections)",
			f.holder("theporndb:moving"), f.correctionCount())
	}
	if f.queuedIdentityChecks(f.entity) == 0 {
		t.Fatalf("refusing the move queued no identity check of the record holding the ID")
	}
	for _, item := range f.identityItems() {
		if item.rule == performerRehomeRule {
			t.Fatalf("Match Review still offers the move toward the survivor: %+v", item)
		}
	}
}

// Move ID on a card one of whose IDs the scene evidence no longer sends to its destination moves
// the ID still valid and only that one: the card stays pending with the other ID's move, the
// record holding that ID is checked again, and the decision reports the card out of date (review
// finding: the whole card was marked matched, the dropped ID was left with no card and nothing
// checked it again). Undoing the move puts the card back exactly as it was when clicked.
func TestMoveIDOnACardWithOneIDNoLongerValidMovesOnlyTheOther(t *testing.T) {
	t.Parallel()
	f := multiIDRehome(t)
	candidate, _ := f.rehomeItem(f.entity, "right")
	before := f.candidateState(candidate.ID)
	f.sql(`DELETE FROM scene_provider_metadata_claims WHERE id = 'sc-scene-zeta-right-stashdb'`)
	f.sql(`DELETE FROM performer_identity_checks`)
	if err := f.moveID(f.entity, "right"); !errors.Is(err, ErrMetadataMatchStale) {
		t.Fatalf("Move ID on a card with one ID no longer valid = %v, want out of date", err)
	}
	if f.holder("theporndb:moving") != "right" || f.holder("theporndb:zeta") != f.entity {
		t.Fatalf("after Move ID: moving on %s, zeta on %s, want only moving moved",
			f.holder("theporndb:moving"), f.holder("theporndb:zeta"))
	}
	if got := f.pendingRehomes(f.entity, "right"); !slices.Equal(got, []string{"theporndb:zeta"}) {
		t.Fatalf("the card after Move ID moves %v, want the ID not moved only", got)
	}
	if f.queuedIdentityChecks(f.entity) == 0 {
		t.Fatalf("Move ID queued no identity check of the record holding the ID not moved")
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, f.correctionFrom(f.entity)); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if f.holder("theporndb:moving") != f.entity {
		t.Fatalf("undo did not give the ID back")
	}
	if after := f.candidateState(candidate.ID); after != before {
		t.Fatalf("undo left the card %v, want %v", after, before)
	}
}

// Move ID on a card whose IDs two records hold now (a split gave one of them to a new record)
// moves each from its holder, and undoing either move puts the card back exactly as it was when
// clicked, the move from the later holder included (only the first holder's move
// carried the card's review, so undoing the other left the card matched and its ID with no card).
// Undoing the second move after the first leaves the card as it was.
func TestUndoingAMoveIDFromALaterHolderRestoresTheCard(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name  string
		order []string
	}{
		{"later holder first", []string{"p-n", "p-corinne"}},
		{"first holder first", []string{"p-corinne", "p-n"}},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := multiIDRehome(t)
			candidate, _ := f.rehomeItem(f.entity, "right")
			f.performer("p-n", "Corinne", "theporndb", "t-n")
			f.sql(`UPDATE catalog_entity_aliases SET entity_id = 'p-n' WHERE namespace = 'theporndb' AND external_id = 'zeta'`)
			before := f.candidateState(candidate.ID)
			if err := f.moveID(f.entity, "right"); err != nil {
				t.Fatalf("Move ID: %v", err)
			}
			if f.holder("theporndb:moving") != "right" || f.holder("theporndb:zeta") != "right" {
				t.Fatalf("after Move ID: moving on %s, zeta on %s", f.holder("theporndb:moving"), f.holder("theporndb:zeta"))
			}
			events := map[string]string{"p-corinne": f.correctionFrom(f.entity), "p-n": f.correctionFrom("p-n")}
			for _, source := range example.order {
				if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, events[source]); err != nil {
					t.Fatalf("undo the move from %s: %v", source, err)
				}
				if after := f.candidateState(candidate.ID); after != before {
					t.Fatalf("undoing the move from %s left the card %v, want %v", source, after, before)
				}
			}
			if f.holder("theporndb:moving") != f.entity || f.holder("theporndb:zeta") != "p-n" {
				t.Fatalf("after both undos: moving on %s, zeta on %s", f.holder("theporndb:moving"), f.holder("theporndb:zeta"))
			}
		})
	}
}

// moveIDAsShown is Move ID on the pair's card naming what Match Review showed.
func (fixture *splitFixture) moveIDAsShown(first, second string, shown *PerformerProposalShown) error {
	fixture.t.Helper()
	candidate, _ := fixture.rehomeItem(first, second)
	return fixture.database.DecidePerformerIdentityProposalAsShown(fixture.ctx, defaultLibraryID, candidate.ID,
		PerformerProposalMoveID, "operator", shown)
}

// shownIDs are provider IDs as Match Review lists them ("namespace:external").
func shownIDs(keys ...string) []PerformerProposalProviderID {
	ids := []PerformerProposalProviderID{}
	for _, key := range keys {
		namespace, external, _ := strings.Cut(key, ":")
		ids = append(ids, PerformerProposalProviderID{Namespace: namespace, ExternalID: external})
	}
	return ids
}

// Move ID from a page fetched before the identity check re-proposed the card toward the record its
// destination was merged into applies only what that page showed. Naming the old
// destination is refused as out of date and writes nothing but a check of the record holding the
// ID: the card stays as the check wrote it, so the page shows it on refetch. Naming the survivor,
// or naming nothing (a client that does not send it), applies the card as it is now.
func TestMoveIDNamingAnOlderDestinationThanTheCardWritesNothing(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name    string
		shown   *PerformerProposalShown
		refused bool
	}{
		{"older destination", &PerformerProposalShown{DestinationID: "right"}, true},
		{"older destination with its IDs", &PerformerProposalShown{DestinationID: "right",
			ProviderIDs: shownIDs("theporndb:moving")}, true},
		{"current destination", &PerformerProposalShown{DestinationID: "p-s",
			ProviderIDs: shownIDs("theporndb:moving")}, false},
		{"nothing shown", nil, false},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			rehomeFixture(f, true, 1, false, false, false)
			if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
				t.Fatal(err)
			}
			f.performer("p-s", "Corinne", "theporndb", "t-s")
			if _, err := f.database.MergeCatalogEntities(f.ctx, "p-s", "right", "operator"); err != nil {
				t.Fatal(err)
			}
			f.drainIdentityChecks()
			candidate, evidence := f.rehomeItem(f.entity, "p-s")
			if len(evidence.RetargetedFrom) > 0 || len(evidence.Rehomes) == 0 || evidence.Rehomes[0].DestinationID != "p-s" {
				t.Fatalf("the re-check did not propose the move toward the survivor: %+v", evidence)
			}
			before := f.candidateState(candidate.ID)
			f.sql(`DELETE FROM performer_identity_checks`)
			err := f.moveIDAsShown(f.entity, "p-s", example.shown)
			if !example.refused {
				if err != nil || f.holder("theporndb:moving") != "p-s" {
					t.Fatalf("Move ID = %v, ID on %s, want moved to the survivor", err, f.holder("theporndb:moving"))
				}
				return
			}
			if !errors.Is(err, ErrMetadataMatchStale) {
				t.Fatalf("Move ID naming an older destination = %v, want out of date", err)
			}
			if f.holder("theporndb:moving") != f.entity || f.correctionCount() != 0 {
				t.Fatalf("a refused Move ID moved the ID to %s (%d corrections)", f.holder("theporndb:moving"), f.correctionCount())
			}
			if after := f.candidateState(candidate.ID); after != before {
				t.Fatalf("a refused Move ID changed the card to %v, want %v", after, before)
			}
			if f.queuedIdentityChecks(f.entity) == 0 {
				t.Fatalf("refusing the move queued no identity check of the record holding the ID")
			}
		})
	}
}

// Move ID naming other provider IDs than the card holds now is refused as out of date and writes
// nothing; naming the same IDs, in any order, applies them.
func TestMoveIDNamingOtherProviderIDsThanTheCardWritesNothing(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name    string
		ids     []PerformerProposalProviderID
		refused bool
	}{
		{"one ID fewer", shownIDs("theporndb:moving"), true},
		{"one ID more", shownIDs("theporndb:moving", "theporndb:zeta", "theporndb:other"), true},
		{"none", shownIDs(), true},
		{"the same IDs", shownIDs("theporndb:zeta", "theporndb:moving"), false},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := multiIDRehome(t)
			candidate, _ := f.rehomeItem(f.entity, "right")
			before := f.candidateState(candidate.ID)
			f.sql(`DELETE FROM performer_identity_checks`)
			err := f.moveIDAsShown(f.entity, "right", &PerformerProposalShown{DestinationID: "right", ProviderIDs: example.ids})
			if !example.refused {
				if err != nil || f.holder("theporndb:moving") != "right" || f.holder("theporndb:zeta") != "right" {
					t.Fatalf("Move ID = %v, moving on %s, zeta on %s, want both moved", err,
						f.holder("theporndb:moving"), f.holder("theporndb:zeta"))
				}
				return
			}
			if !errors.Is(err, ErrMetadataMatchStale) {
				t.Fatalf("Move ID naming other IDs = %v, want out of date", err)
			}
			if f.holder("theporndb:moving") != f.entity || f.holder("theporndb:zeta") != f.entity || f.correctionCount() != 0 {
				t.Fatalf("a refused Move ID moved an ID (%d corrections)", f.correctionCount())
			}
			if after := f.candidateState(candidate.ID); after != before {
				t.Fatalf("a refused Move ID changed the card to %v, want %v", after, before)
			}
			if f.queuedIdentityChecks(f.entity) == 0 {
				t.Fatalf("refusing the move queued no identity check of the record holding the IDs")
			}
		})
	}
}

// What Match Review showed belongs to Move ID only.
func TestOnlyMoveIDNamesWhatWasShown(t *testing.T) {
	t.Parallel()
	f := multiIDRehome(t)
	candidate, _ := f.rehomeItem(f.entity, "right")
	before := f.candidateState(candidate.ID)
	err := f.database.DecidePerformerIdentityProposalAsShown(f.ctx, defaultLibraryID, candidate.ID,
		PerformerProposalNotSame, "operator", &PerformerProposalShown{DestinationID: "right"})
	if !errors.Is(err, ErrMetadataClaimInvalid) {
		t.Fatalf("not the same naming a destination = %v, want not valid", err)
	}
	if after := f.candidateState(candidate.ID); after != before {
		t.Fatalf("a refused decision changed the card to %v, want %v", after, before)
	}
}
