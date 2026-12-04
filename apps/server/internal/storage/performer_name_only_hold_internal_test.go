package storage

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// identityItem is one performer_identity item between two performers: its pair, status, rule,
// split event IDs and corroborations, each list joined with commas.
type identityItem struct {
	first, second, status, rule, events, corroborations string
}

func (fixture *splitFixture) identityItems() []identityItem {
	fixture.t.Helper()
	rows, err := fixture.database.sql.QueryContext(fixture.ctx, fixture.database.bind(`SELECT entity_id, external_id,
		review_status, evidence_json FROM metadata_provider_match_candidates WHERE match_kind = ? AND external_id LIKE ?
		ORDER BY entity_id, external_id`), MetadataMatchKindPerformerIdentity, MetadataMatchKindPerformerIdentity+":%")
	if err != nil {
		fixture.t.Fatal(err)
	}
	defer rows.Close()
	items := []identityItem{}
	for rows.Next() {
		var item identityItem
		var external, encoded string
		if err := rows.Scan(&item.first, &external, &item.status, &encoded); err != nil {
			fixture.t.Fatal(err)
		}
		var evidence performerIdentityEvidence
		if err := json.Unmarshal([]byte(encoded), &evidence); err != nil {
			fixture.t.Fatal(err)
		}
		item.second = strings.TrimPrefix(external, MetadataMatchKindPerformerIdentity+":")
		item.rule, item.events = evidence.Rule, strings.Join(evidence.SplitEventIDs, ",")
		item.corroborations = strings.Join(evidence.Corroborations, ",")
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		fixture.t.Fatal(err)
	}
	return items
}

func (fixture *splitFixture) wantIdentityItems(when string, want ...identityItem) {
	fixture.t.Helper()
	if want == nil {
		want = []identityItem{}
	}
	if got := fixture.identityItems(); !slices.Equal(got, want) {
		fixture.t.Fatalf("performer identity items %s = %+v, want %+v", when, got, want)
	}
}

// rehomeItem reads the pair's performer_identity item and its evidence.
func (fixture *splitFixture) rehomeItem(first, second string) (MetadataMatchCandidate, performerIdentityEvidence) {
	fixture.t.Helper()
	var provider, id string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT provider_id, id
		FROM metadata_provider_match_candidates WHERE match_kind = ? AND entity_id = ? AND external_id = ?`),
		MetadataMatchKindPerformerIdentity, first, MetadataMatchKindPerformerIdentity+":"+second).Scan(&provider, &id); err != nil {
		fixture.t.Fatal(err)
	}
	candidate, err := fixture.database.GetMetadataMatchCandidate(fixture.ctx, provider, id)
	if err != nil {
		fixture.t.Fatal(err)
	}
	var evidence performerIdentityEvidence
	if err := json.Unmarshal(candidate.EvidenceJSON, &evidence); err != nil {
		fixture.t.Fatal(err)
	}
	return candidate, evidence
}

// wantMoveIDOffered fails unless Match Review lists the pair's provider ID move.
func (fixture *splitFixture) wantMoveIDOffered(when string) {
	fixture.t.Helper()
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{
		LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].Mergeable ||
		len(page.Items[0].ProviderIDMoves) != 1 || page.Items[0].ProviderIDMoves[0].ExternalID != "moving" {
		fixture.t.Fatalf("provider ID moves %s = %+v, %v", when, page, err)
	}
}

// heldRehome proposes a provider ID move of p-corinne's ThePornDB ID to its namesake "right" (one
// scene, too few to move it automatically), then merges home a detached performer whose name-only
// suggestion names the same namesake, under the same provider: the two items collide.
func heldRehome(t *testing.T) *splitFixture {
	t.Helper()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 1, false, false, false)
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	rehome, _ := f.rehomeItem(f.entity, "right")
	f.performer("p-n", "Corinne", "theporndb", "t-n")
	f.nameOnlySplit("split-a", f.entity, "p-n")
	f.suggestionUnder(rehome.ProviderID, "suggestion-a", nameOnlySuggestionEvidence("p-n", "right", "split-a"))
	if _, err := f.database.MergeCatalogEntities(f.ctx, f.entity, "p-n", "operator"); err != nil {
		t.Fatal(err)
	}
	return f
}

// A name-only suggestion that collides with a provider ID move gives way to it, and the move takes
// the split's ID (the suggestion won, deleting the move and its stored correction,
// so Match Review no longer offered Move ID). The pair stays held: an identity check proposing the
// move again keeps the ID and merges nothing, and Move ID still applies the move.
func TestANameOnlySuggestionCollidingWithAProviderIDMoveKeepsBoth(t *testing.T) {
	t.Parallel()
	f := heldRehome(t)
	f.wantIdentityItems("after the merge home", identityItem{f.entity, "right", MetadataMatchPending, performerRehomeRule, "split-a", ""})
	f.wantMoveIDOffered("after the merge home")
	if _, evidence := f.rehomeItem(f.entity, "right"); len(evidence.Rehomes) != 1 || evidence.RehomeInputs == "" {
		t.Fatalf("the provider ID move lost its correction: %+v", evidence)
	}

	f.reconcileKeepsApart("after the merge home", f.entity, "theporndb:moving", "right", "stashdb:right-id")
	f.wantIdentityItems("after an identity check", identityItem{f.entity, "right", MetadataMatchPending, performerRehomeRule, "split-a", ""})
	f.wantMoveIDOffered("after an identity check")
	f.reconcileKeepsApart("after a second identity check", "right", "stashdb:right-id", f.entity, "theporndb:moving")

	candidate, _ := f.rehomeItem(f.entity, "right")
	if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, candidate.ID, PerformerProposalMoveID, "operator"); err != nil {
		t.Fatal(err)
	}
	if f.holder("theporndb:moving") != "right" {
		t.Fatalf("Move ID on a held pair did not move the ID")
	}
}

// An administrator's "not the same" on the item a collision left decides both the move and the
// suggestion: nothing on the pair is pending, and no check merges or moves anything.
func TestNotTheSameOnACollapsedItemSettlesTheMoveAndTheSuggestion(t *testing.T) {
	t.Parallel()
	f := heldRehome(t)
	candidate, _ := f.rehomeItem(f.entity, "right")
	if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, candidate.ID, PerformerProposalNotSame, "operator"); err != nil {
		t.Fatal(err)
	}
	f.reconcileKeepsApart("after not the same", f.entity, "theporndb:moving", "right", "stashdb:right-id")
	f.wantIdentityItems("after not the same", identityItem{f.entity, "right", MetadataMatchKeepSeparate, performerRehomeRule, "split-a", ""})
}

// Undoing the split whose ID a provider ID move carries takes the ID off and leaves the move, which
// no longer holds the pair; a pure name-only suggestion left with no ID goes.
func TestUndoingASplitKeepsTheProviderIDMoveItRodeOn(t *testing.T) {
	t.Parallel()
	f := heldRehome(t)
	if err := f.database.UndoPerformerIdentityRepairEvent(f.ctx, defaultLibraryID, "split-a"); err != nil {
		t.Fatal(err)
	}
	f.wantIdentityItems("after undoing the split", identityItem{f.entity, "right", MetadataMatchPending, performerRehomeRule, "", ""})
	f.wantMoveIDOffered("after undoing the split")
	tx, err := f.database.sql.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if held, err := f.database.nameOnlySplitHoldTx(f.ctx, tx, f.entity, "right"); err != nil || held {
		t.Fatalf("the pair is still held after its split was undone: %v, %v", held, err)
	}
}

// An identity check proposing a pair a name-only suggestion holds keeps the suggestion's split ID
// on the refreshed item, and a provider ID move it would apply automatically waits for Move ID.
func TestAHeldPairIsProposedAgainWithItsSplitAndNotMovedAutomatically(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 2, false, false, false)
	f.performer("p-parent", "Corinne Parent", "stashdb", "s-parent")
	f.nameOnlySplit("split-a", "p-parent", f.entity)
	f.suggestionUnder(f.providers["stashdb"], "suggestion-a", nameOnlySuggestionEvidence(f.entity, "right", "split-a"))

	outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.Rehomed) != 0 || len(outcome.Merged) != 0 || f.holder("theporndb:moving") != f.entity {
		t.Fatalf("a held pair was changed automatically: %+v, %v", outcome, err)
	}
	f.wantIdentityItems("after the identity check", identityItem{f.entity, "right", MetadataMatchPending, performerRehomeRule, "split-a", ""})
	f.wantMoveIDOffered("after the identity check")
	if _, evidence := f.rehomeItem(f.entity, "right"); len(evidence.Rehomes) != 1 ||
		evidence.Rehomes[0].Proposal != PerformerIdentityAwaitingReview {
		t.Fatalf("held move evidence = %+v", evidence.Rehomes)
	}
	candidate, _ := f.rehomeItem(f.entity, "right")
	if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, candidate.ID, PerformerProposalMoveID, "operator"); err != nil {
		t.Fatal(err)
	}
	if f.holder("theporndb:moving") != "right" {
		t.Fatalf("Move ID on a held pair did not move the ID")
	}
}

// candidateState is a performer_identity item's stored review state and evidence.
func (fixture *splitFixture) candidateState(id string) [5]string {
	fixture.t.Helper()
	var status, reviewer, reviewedAt, updatedAt, evidence string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, fixture.database.bind(`SELECT review_status, reviewed_by,
		COALESCE(reviewed_at, ''), updated_at, evidence_json FROM metadata_provider_match_candidates WHERE id = ?`), id).
		Scan(&status, &reviewer, &reviewedAt, &updatedAt, &evidence); err != nil {
		fixture.t.Fatal(err)
	}
	return [5]string{status, reviewer, reviewedAt, updatedAt, evidence}
}

// A scene credit fold that covers a held provider ID move's only scene moves that scene's credit
// and leaves the move waiting (the fold marked the move matched, so the pair's
// hold went with it, Move ID left the list, and a later check could merge the pair or apply the
// move). The fold answers which record the scene credits, not whether the two are one performer.
// Undoing the fold leaves the item exactly as it was.
func TestASceneCreditFoldLeavesAHeldProviderIDMoveWaiting(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	aidaSceneCredits(f, true, false)
	applyPerformerCastForTest(f, "theporndb", "foot-massage", lifecycleSourceCast)
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	candidate, evidence := f.rehomeItem("aida-2", f.entity)
	if evidence.Rule != performerRehomeRule || len(evidence.Rehomes) != 1 || len(evidence.Rehomes[0].Agreeing) != 1 {
		t.Fatalf("one-scene provider ID move = %s", candidate.EvidenceJSON)
	}
	f.nameOnlySplit("split-a", "aida-2", f.entity)
	f.sql(`UPDATE metadata_provider_match_candidates SET evidence_json = ? WHERE id = ?`,
		withNameOnlySplitEvents(string(candidate.EvidenceJSON), []string{"split-a"}), candidate.ID)
	f.sql(`DELETE FROM catalog_manual_relationship_authority WHERE target_id = 'foot-massage'`)
	before := f.candidateState(candidate.ID)

	outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.SceneFolds) != 1 || len(outcome.Merged) != 0 || len(outcome.Rehomed) != 0 {
		t.Fatalf("identity check of a held pair = %+v, %v", outcome, err)
	}
	if !slices.Equal(f.scenes("aida-2"), []string{"foot-massage"}) || slices.Contains(f.scenes(f.entity), "foot-massage") {
		t.Fatalf("the fold did not move the scene credit: %v, %v", f.scenes("aida-2"), f.scenes(f.entity))
	}
	if after := f.candidateState(candidate.ID); after != before {
		t.Fatalf("the fold changed the held provider ID move: %v, want %v", after, before)
	}
	page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{
		LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != candidate.ID {
		t.Fatalf("held provider ID moves after the fold = %+v, %v", page, err)
	}
	for range 2 {
		outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
		if err != nil || len(outcome.Merged) != 0 || len(outcome.Rehomed) != 0 || f.holder("theporndb:80abd86c-aida") != f.entity {
			t.Fatalf("a later check changed the held pair: %+v, %v", outcome, err)
		}
	}
	tx, err := f.database.sql.BeginTx(f.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	held, err := f.database.nameOnlySplitHoldTx(f.ctx, tx, f.entity, "aida-2")
	_ = tx.Rollback()
	if err != nil || !held {
		t.Fatalf("the pair is no longer held after the fold: %v, %v", held, err)
	}
	waiting := f.candidateState(candidate.ID)
	if waiting[0] != MetadataMatchPending || !strings.Contains(waiting[4], `"splitEventIds":["split-a"]`) {
		t.Fatalf("held provider ID move after later checks = %v", waiting)
	}

	f.undoSceneFold()
	if after := f.candidateState(candidate.ID); after != waiting {
		t.Fatalf("undoing the fold changed the held provider ID move: %v, want %v", after, waiting)
	}
}

// wantRehomeNames fails unless every record a provider ID move's evidence names, in either
// orientation, is source or destination, and the move runs from source to destination.
func (fixture *splitFixture) wantRehomeNames(when, source, destination string) {
	fixture.t.Helper()
	first, second := min(source, destination), max(source, destination)
	candidate, evidence := fixture.rehomeItem(first, second)
	pair := []string{source, destination}
	named := slices.Clone(evidence.LocalEntityIDs)
	for _, entity := range evidence.Entities {
		named = append(named, entity.ID)
	}
	for _, move := range evidence.Rehomes {
		if move.SourceID != source || move.DestinationID != destination {
			fixture.t.Fatalf("provider ID move %s runs %s -> %s, want %s -> %s", when, move.SourceID, move.DestinationID,
				source, destination)
		}
		for _, credit := range move.Credits {
			named = append(named, credit.EntityID)
		}
		for _, suppression := range move.SceneSuppressions {
			named = append(named, suppression.EntityID, suppression.RetainedEntityID)
		}
	}
	if len(evidence.Rehomes) == 0 || slices.ContainsFunc(named, func(id string) bool { return !slices.Contains(pair, id) }) {
		fixture.t.Fatalf("provider ID move %s names a record outside the pair: %s", when, candidate.EvidenceJSON)
	}
}

// A merge that keeps a held provider ID move names the survivor throughout its stored move, and
// Move ID applies it at once, even when the merge changed the records the move was proposed on:
// Move ID resolves the move when clicked (when the move's source was merged away,
// the move still named it, and Move ID failed on a deleted record).
func TestAMergeKeepingAHeldProviderIDMoveNamesTheSurvivor(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name string
		// moving merges the move's source away into the record the name-only suggestion names;
		// otherwise the suggestion's record is merged into the move's source.
		moving bool
	}{
		{"stationary source", false},
		{"source merged away", true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			rehomeFixture(f, true, 1, false, false, false)
			if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
				t.Fatal(err)
			}
			rehome, _ := f.rehomeItem(f.entity, "right")
			f.performer("p-n", "Corinne", "theporndb", "t-n")
			f.nameOnlySplit("split-a", f.entity, "p-n")
			f.suggestionUnder(rehome.ProviderID, "suggestion-a", nameOnlySuggestionEvidence("p-n", "right", "split-a"))
			survivor, merged := f.entity, "p-n"
			if example.moving {
				survivor, merged = merged, survivor
			}
			if _, err := f.database.MergeCatalogEntities(f.ctx, survivor, merged, "operator"); err != nil {
				t.Fatal(err)
			}
			f.wantIdentityItems("after the merge", identityItem{survivor, "right", MetadataMatchPending, performerRehomeRule, "split-a", ""})
			f.wantRehomeNames("after the merge", survivor, "right")
			if f.holder("theporndb:moving") != survivor {
				t.Fatalf("the merge did not leave the moving ID on the survivor")
			}

			var queued int
			if err := f.database.sql.QueryRowContext(f.ctx, f.database.bind(`SELECT COUNT(*) FROM performer_identity_checks
				WHERE entity_id = ?`), survivor).Scan(&queued); err != nil || queued == 0 {
				t.Fatalf("the merge queued no check of the survivor: %d, %v", queued, err)
			}

			candidate, _ := f.rehomeItem(survivor, "right")
			err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, candidate.ID, PerformerProposalMoveID, "operator")
			if err != nil {
				t.Fatalf("Move ID after the merge: %v", err)
			}
			if f.holder("theporndb:moving") != "right" {
				t.Fatalf("Move ID after the merge did not move the ID")
			}
		})
	}
}
