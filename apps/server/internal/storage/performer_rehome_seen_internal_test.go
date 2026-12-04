package storage

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// stayingCard writes the library's pending provider ID move card whose one ID stays with its
// current record (as TestAProviderIDThatStaysRefusesMoveIDAndNotSame does) and returns it.
func stayingCard(t *testing.T, f *splitFixture) PerformerIdentityProposal {
	t.Helper()
	rehomeFixture(f, true, 3, true, false, false)
	f.fullProfile(f.entity, "stashdb", "left-id", "1995-03-04", "https://www.iafd.com/person.rme/id=corinne-1995")
	f.fullProfile(f.entity, "theporndb", "moving", "1995-03-04", "https://iafd.com/person.rme/id=corinne-1995")
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{LibraryID: defaultLibraryID, Limit: 10})
	if err != nil || page.Total != 1 || len(page.Items) != 1 {
		t.Fatalf("pending list = %+v, %v", page, err)
	}
	return page.Items[0]
}

// pendingCount is the pending list's total, its badge count and its items, which must agree.
func pendingCount(t *testing.T, f *splitFixture) int64 {
	t.Helper()
	page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{LibraryID: defaultLibraryID, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	rehome, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{LibraryID: defaultLibraryID,
		Reasons: []string{PerformerProposalReasonRehome}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	badge, err := f.database.CountPerformerIdentityProposals(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != int64(len(page.Items)) || badge != page.Total || rehome.Total != page.Total {
		t.Fatalf("counts disagree: list %d (%d items), provider ID moves %d, badge %d", page.Total, len(page.Items),
			rehome.Total, badge)
	}
	return page.Total
}

// "Seen" on a stays card records the pair and the evidence it showed, moves nothing, and keeps
// the card out of the pending list and its counts until that evidence changes.
func TestSeenHidesAStaysCardUntilItsEvidenceChanges(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	card := stayingCard(t, f)
	if len(card.ProviderIDMoves) != 1 || card.ProviderIDMoves[0].ProfileVerdict != PerformerRehomeProfileStays {
		t.Fatalf("card moves = %+v", card.ProviderIDMoves)
	}
	if len(card.StaysFingerprint) != 64 {
		t.Fatalf("a stays card has no fingerprint: %q", card.StaysFingerprint)
	}

	if err := f.database.MarkPerformerStaysCardSeen(f.ctx, defaultLibraryID, card.ID, "not-a-fingerprint", "operator"); !errors.Is(err, ErrPerformerStaysSeenInvalid) {
		t.Fatalf("an invalid fingerprint = %v", err)
	}
	if err := f.database.MarkPerformerStaysCardSeen(f.ctx, defaultLibraryID, card.ID, strings.Repeat("0", 64), "operator"); !errors.Is(err, ErrMetadataMatchStale) {
		t.Fatalf("another card's fingerprint = %v", err)
	}
	if err := f.database.MarkPerformerStaysCardSeen(f.ctx, defaultLibraryID, "missing", card.StaysFingerprint, "operator"); !errors.Is(err, ErrMetadataMatchNotFound) {
		t.Fatalf("no such card = %v", err)
	}
	if got := pendingCount(t, f); got != 1 {
		t.Fatalf("a refused Seen hid the card: %d pending", got)
	}

	if err := f.database.MarkPerformerStaysCardSeen(f.ctx, defaultLibraryID, card.ID, card.StaysFingerprint, "operator"); err != nil {
		t.Fatal(err)
	}
	if got := pendingCount(t, f); got != 0 {
		t.Fatalf("a seen stays card is still listed: %d pending", got)
	}
	var seenBy, seenAt, namespace, external, status string
	seenRow(t, f, `SELECT seen_by, seen_at, namespace, external_id FROM performer_stays_seen`, nil, &seenBy, &seenAt, &namespace, &external)
	if seenBy != "operator" || seenAt == "" || namespace+":"+external != "theporndb:moving" {
		t.Fatalf("recorded %q at %q for %s:%s", seenBy, seenAt, namespace, external)
	}
	// An acknowledgment only: the ID is where it was, and the card is still pending, not decided.
	seenRow(t, f, `SELECT review_status FROM metadata_provider_match_candidates WHERE id = ?`, []any{card.ID}, &status)
	if f.holder("theporndb:moving") != f.entity || status != MetadataMatchPending {
		t.Fatalf("Seen changed the library: holder %s, card %s", f.holder("theporndb:moving"), status)
	}

	// The identity check runs again and finds the same evidence: the card stays out.
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	if got := pendingCount(t, f); got != 0 {
		t.Fatalf("an unchanged re-check brought a seen card back: %d pending", got)
	}

	// The evidence changes (another scene now counts as unconfirmed): the card comes back by itself.
	var encoded string
	seenRow(t, f, `SELECT evidence_json FROM metadata_provider_match_candidates WHERE id = ?`, []any{card.ID}, &encoded)
	var evidence performerIdentityEvidence
	if err := json.Unmarshal([]byte(encoded), &evidence); err != nil {
		t.Fatal(err)
	}
	evidence.Rehomes[0].Unconfirmed = append(evidence.Rehomes[0].Unconfirmed, performerRehomeScene{SceneID: "new-scene"})
	changed, err := json.Marshal(evidence)
	if err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE metadata_provider_match_candidates SET evidence_json = ? WHERE id = ?`, string(changed), card.ID)
	if got := pendingCount(t, f); got != 1 {
		t.Fatalf("changed evidence did not bring the card back: %d pending", got)
	}
	again := stayingCardNow(t, f)
	if again.StaysFingerprint == card.StaysFingerprint || again.StaysFingerprint == "" {
		t.Fatalf("the fingerprint did not follow the evidence: %q", again.StaysFingerprint)
	}
	// The page that showed the old evidence is out of date.
	if err := f.database.MarkPerformerStaysCardSeen(f.ctx, defaultLibraryID, card.ID, card.StaysFingerprint, "operator"); !errors.Is(err, ErrMetadataMatchStale) {
		t.Fatalf("Seen with the old evidence = %v", err)
	}
}

func seenRow(t *testing.T, f *splitFixture, query string, args []any, into ...any) {
	t.Helper()
	if err := f.database.sql.QueryRowContext(f.ctx, f.database.bind(query), args...).Scan(into...); err != nil {
		t.Fatal(err)
	}
}

func stayingCardNow(t *testing.T, f *splitFixture) PerformerIdentityProposal {
	t.Helper()
	page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{LibraryID: defaultLibraryID, Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("pending list = %+v, %v", page, err)
	}
	return page.Items[0]
}

// Only a card whose every ID stays has a fingerprint: one with an ID that can move has a decision.
func TestOnlyAnAllStaysCardHasAFingerprint(t *testing.T) {
	t.Parallel()
	stays := PerformerIdentityCorrection{SourceID: "a", DestinationID: "b", ProfileVerdict: PerformerRehomeProfileStays,
		Aliases: []catalogMergeAlias{{Namespace: "theporndb", ExternalID: "one"}}}
	moves := stays
	moves.ProfileVerdict, moves.Aliases = PerformerRehomeProfileSupported, []catalogMergeAlias{{Namespace: "fansdb", ExternalID: "two"}}
	for _, example := range []struct {
		name     string
		evidence performerIdentityEvidence
		status   string
		want     bool
	}{
		{"every ID stays", performerIdentityEvidence{Rule: performerRehomeRule, Rehomes: []PerformerIdentityCorrection{stays}}, MetadataMatchPending, true},
		{"an ID can move", performerIdentityEvidence{Rule: performerRehomeRule, Rehomes: []PerformerIdentityCorrection{stays, moves}}, MetadataMatchPending, false},
		{"decided", performerIdentityEvidence{Rule: performerRehomeRule, Rehomes: []PerformerIdentityCorrection{stays}}, MetadataMatchKeepSeparate, false},
		{"another rule", performerIdentityEvidence{Rule: "name_only/1", Rehomes: []PerformerIdentityCorrection{stays}}, MetadataMatchPending, false},
	} {
		if got := performerStaysFingerprint(example.status, example.evidence) != ""; got != example.want {
			t.Errorf("%s: fingerprint %v, want %v", example.name, got, example.want)
		}
	}
	// Claim IDs are renewed by a provider refresh without changing what the card shows.
	renewed := stays
	renewed.Agreeing = []performerRehomeScene{{SceneID: "s", ClaimIDs: []string{"old"}}}
	again := renewed
	again.Agreeing = []performerRehomeScene{{SceneID: "s", ClaimIDs: []string{"new"}}}
	if performerStaysMoveFingerprint(renewed) != performerStaysMoveFingerprint(again) {
		t.Error("a renewed claim ID changed the fingerprint")
	}
}
