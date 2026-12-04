package storage

import (
	"errors"
	"slices"
	"testing"
)

// creditedScene adds a scene crediting the record and its namesake "right", whose StashDB cast
// names right's StashDB ID and whose ThePornDB cast names the ID given.
func (fixture *splitFixture) creditedScene(id, providerID string) {
	fixture.t.Helper()
	fixture.scene(id, false, "stashdb:right-id", "theporndb:"+providerID)
	fixture.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'right',1)`, id)
	fixture.sql(`INSERT INTO metadata_provider_relationship_ownership
		(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?, ?, ?, ?, TRUE, ?)`,
		fixture.providers["stashdb"], sceneLinkTarget, id, fixture.entity, fixture.now())
}

// operatorMoveFrom is the open Move ID correction that moved IDs off the record given.
func (fixture *splitFixture) operatorMoveFrom(sourceID string) string {
	fixture.t.Helper()
	var event string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT id FROM performer_identity_corrections
		WHERE source_id = ? AND reversed_at = '' AND evidence_json::jsonb ->> 'rule' = ?`), sourceID,
		performerOperatorMoveRule).Scan(&event); err != nil {
		fixture.t.Fatal(err)
	}
	return event
}

// undoneMove moves p-corinne's ThePornDB ID "moving" to its namesake "right" with Move ID and
// undoes it. Then the scene evidence would move it automatically (a second scene names right), and
// a second ID, "zeta", that was never on the card, has scenes that name right too. The undo's
// queued check moves zeta automatically.
func undoneMove(t *testing.T) *splitFixture {
	t.Helper()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 1, false, false, false)
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	if err := f.moveID(f.entity, "right"); err != nil {
		t.Fatalf("Move ID: %v", err)
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, f.correctionFrom(f.entity)); err != nil {
		t.Fatalf("undo: %v", err)
	}
	f.creditedScene("rehome-scene-b", "moving")
	f.providerID("theporndb", "zeta", "")
	f.creditedScene("zeta-scene-a", "zeta")
	f.creditedScene("zeta-scene-b", "zeta")
	f.drainIdentityChecks()
	if f.holder("theporndb:zeta") != "right" {
		t.Fatalf("the check did not move the second ID automatically: zeta on %s", f.holder("theporndb:zeta"))
	}
	return f
}

// wantUndoneMoveOffered fails unless the pair's pending card lists only the undone move of
// "moving", flagged as undone, and Match Review shows it so.
func (fixture *splitFixture) wantUndoneMoveOffered(when string) {
	fixture.t.Helper()
	if fixture.holder("theporndb:moving") != fixture.entity {
		fixture.t.Fatalf("%s: the undone move was applied automatically (moving on %s)", when, fixture.holder("theporndb:moving"))
	}
	if got := fixture.pendingRehomes(fixture.entity, "right"); !slices.Equal(got, []string{"theporndb:moving"}) {
		fixture.t.Fatalf("%s: the pending card moves %v, want the undone ID", when, got)
	}
	if _, evidence := fixture.rehomeItem(fixture.entity, "right"); !evidence.Rehomes[0].Undone ||
		evidence.Rehomes[0].Proposal != performerRehomeUndone {
		fixture.t.Fatalf("%s: the undone move is not flagged: %+v", when, evidence.Rehomes[0])
	}
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{
		LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].ProviderIDMoves) != 1 ||
		page.Items[0].ProviderIDMoves[0].ExternalID != "moving" || !page.Items[0].ProviderIDMoves[0].PreviouslyUndone {
		fixture.t.Fatalf("%s: Match Review lists %+v, %v, want the undone move flagged", when, page, err)
	}
}

// An undone Move ID stays on the pair's card when the check its undo queues also moves another ID
// of the same pair automatically: the undone move is proposed, flagged as undone, never applied
// automatically, and the card stays pending until it is decided (the reversed move
// was skipped, the automatic move of the other ID marked the whole card matched, and later checks
// never offered the undone ID again). Move ID applies it again, and undoing that works the same.
func TestAnUndoneMoveIDStaysOnTheCardWhenACheckMovesAnotherID(t *testing.T) {
	t.Parallel()
	f := undoneMove(t)
	f.wantUndoneMoveOffered("after the check")
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	f.wantUndoneMoveOffered("after a later check")

	candidate, _ := f.rehomeItem(f.entity, "right")
	if err := f.moveIDAsShown(f.entity, "right", &PerformerProposalShown{DestinationID: "right",
		ProviderIDs: shownIDs("theporndb:moving")}); err != nil {
		t.Fatalf("Move ID of the undone move: %v", err)
	}
	if f.holder("theporndb:moving") != "right" {
		t.Fatalf("Move ID of the undone move did not move the ID")
	}
	if state := f.candidateState(candidate.ID); state[0] != MetadataMatchMatched {
		t.Fatalf("the card after Move ID = %v", state)
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, f.operatorMoveFrom(f.entity)); err != nil {
		t.Fatalf("second undo: %v", err)
	}
	f.drainIdentityChecks()
	f.wantUndoneMoveOffered("after the second undo")
	if f.holder("theporndb:zeta") != "right" {
		t.Fatalf("the second undo moved the other ID: zeta on %s", f.holder("theporndb:zeta"))
	}
}

// A settled card a later undo cannot put back as it was (a check rewrote it since) is pending again
// once the check proposes the undone move: it is never left matched without it.
func TestAnUndoneMoveReopensASettledCardTheUndoCouldNotRestore(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 1, false, false, false)
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	candidate, _ := f.rehomeItem(f.entity, "right")
	if err := f.moveID(f.entity, "right"); err != nil {
		t.Fatalf("Move ID: %v", err)
	}
	f.sql(`UPDATE metadata_provider_match_candidates SET updated_at = ?, evidence_json = evidence_json || ' ' WHERE id = ?`,
		f.now(), candidate.ID)
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, f.correctionFrom(f.entity)); err != nil {
		t.Fatalf("undo: %v", err)
	}
	if state := f.candidateState(candidate.ID); state[0] != MetadataMatchMatched {
		t.Fatalf("the undo restored a card a check changed: %v", state)
	}
	f.drainIdentityChecks()
	f.wantUndoneMoveOffered("after the check")
	if err := f.moveID(f.entity, "right"); err != nil || f.holder("theporndb:moving") != "right" {
		t.Fatalf("Move ID of the undone move = %v, moving on %s", err, f.holder("theporndb:moving"))
	}
}

// "Not the same" on the card of an undone move keeps the pair apart for good: no check moves or
// proposes the ID again. Reopening the card clears the undo of the moves it lists, so the normal
// rules decide them again: the scene evidence now moves the ID automatically.
func TestNotTheSameSettlesAnUndoneMoveAndReopenClearsTheUndo(t *testing.T) {
	t.Parallel()
	f := undoneMove(t)
	candidate, _ := f.rehomeItem(f.entity, "right")
	if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, candidate.ID,
		PerformerProposalNotSame, "operator"); err != nil {
		t.Fatalf("not the same: %v", err)
	}
	f.creditedScene("rehome-scene-c", "moving")
	for range 2 {
		if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
			t.Fatal(err)
		}
		f.drainIdentityChecks()
		if f.holder("theporndb:moving") != f.entity {
			t.Fatalf("a check moved the ID of a pair kept apart")
		}
		if state := f.candidateState(candidate.ID); state[0] != MetadataMatchKeepSeparate {
			t.Fatalf("a check changed the card kept apart: %v", state)
		}
	}

	if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, candidate.ID,
		PerformerProposalReopen, "operator"); err != nil {
		t.Fatalf("reopen: %v", err)
	}
	var cleared bool
	if err := f.database.sql.QueryRowContext(f.ctx, `SELECT bool_and(COALESCE(evidence_json::jsonb ->> 'reopenedAt', '') <> '')
		FROM performer_identity_corrections WHERE source_id = 'p-corinne' AND reversed_at <> ''`).Scan(&cleared); err != nil || !cleared {
		t.Fatalf("reopen left the undo of the card's move: %v, %v", cleared, err)
	}
	if f.queuedIdentityChecks(f.entity) == 0 {
		t.Fatalf("reopen queued no identity check of the move's records")
	}
	f.drainIdentityChecks()
	if f.holder("theporndb:moving") != "right" {
		t.Fatalf("after reopen the scene evidence did not move the ID (moving on %s)", f.holder("theporndb:moving"))
	}
	if state := f.candidateState(candidate.ID); state[0] != MetadataMatchMatched {
		t.Fatalf("the card after the automatic move = %v", state)
	}
	if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, candidate.ID,
		PerformerProposalReopen, "operator"); !errors.Is(err, ErrMetadataMatchNotFound) {
		t.Fatalf("reopen of a card not kept apart = %v, want not found", err)
	}
}
