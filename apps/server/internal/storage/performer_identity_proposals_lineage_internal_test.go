package storage

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestPerformerProposalPagesWhileTheIdentityQueueHoldsTheLibrary(t *testing.T) {
	t.Parallel()
	fixture := newConcurrencyFixture(t)
	fixture.performer("p-first", "Same Name", "stashdb:s1")
	fixture.performer("p-second", "Same Name", "stashdb:s2")
	insert := func(id, entity, external, kind, status, evidence string) {
		at := fixture.now()
		fixture.sql(`INSERT INTO metadata_provider_match_candidates (id,provider_id,library_id,entity_id,entity_kind,external_id,
				display_name,evidence_json,review_status,observed_at,updated_at,match_kind)
			VALUES (?,?,?,?,?,?,'Same Name',?,?,?,?,?)`, id, fixture.providers["stashdb"], defaultLibraryID,
			entity, "performer", external, evidence, status, at, at, kind)
	}
	// Insert the reasons out of priority order, including two ties that cross a page boundary.
	insert("01-corroborated", "p-first", "corroborated", MetadataMatchKindPerformerIdentity,
		MetadataMatchPending, `{"corroborations":["shared_scene"],"contradictions":[]}`)
	insert("02-tie", "scene-tie", "tie", MetadataMatchKindPerformerTie, MetadataMatchPending, `{}`)
	insert("03-pair", "p-first", "performer_identity:p-second", MetadataMatchKindPerformerIdentity,
		MetadataMatchPending, `{"localEntityIds":["p-first","p-second"],"stashdbPeople":["s1","s2"],"contradictions":["stashdb_people_differ"]}`)
	insert("04-name", "p-first", "name", MetadataMatchKindPerformerIdentity,
		MetadataMatchPending, `{"corroborations":[],"contradictions":[]}`)
	insert("05-tie", "scene-tie", "another-tie", MetadataMatchKindPerformerTie, MetadataMatchPending, `{}`)
	insert("06-contradicted", "p-first", "contradicted", MetadataMatchKindPerformerIdentity,
		MetadataMatchPending, `{"corroborations":["shared_scene"], "contradictions": [ "country_differs" ]}`)
	insert("07-split", "p-first", "performer_split:p-first", MetadataMatchKindPerformerIdentity,
		MetadataMatchPending, `{"rule":"ambiguous_split/1","stashdbPeople":["s1","s2"],"contradictions":["stashdb_people_differ"]}`)
	insert("08-stale", "p-first", "performer_identity:p-removed", MetadataMatchKindPerformerIdentity,
		MetadataMatchPending, `{}`)
	insert("09-decided-tie", "scene-tie", "decided-tie", MetadataMatchKindPerformerTie, MetadataMatchKeepSeparate, `{}`)

	ctx, cancel := context.WithTimeout(fixture.ctx, 10*time.Second)
	defer cancel()
	tx, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT 1 FROM libraries WHERE id = $1 FOR NO KEY UPDATE`, defaultLibraryID); err != nil {
		t.Fatal(err)
	}
	expectPages := func(params PerformerProposalParams, want ...[2]string) {
		t.Helper()
		params.LibraryID, params.Limit = defaultLibraryID, 1
		for index, expected := range want {
			page, err := fixture.database.ListPerformerIdentityProposals(ctx, params)
			if err != nil || page.Total != int64(len(want)) || len(page.Items) != 1 ||
				(page.NextCursor != "") != (index < len(want)-1) {
				t.Fatalf("page %d = %+v, %v", index, page, err)
			}
			item := page.Items[0]
			if item.ID != expected[0] || item.Reason != expected[1] || item.Mergeable {
				t.Fatalf("page %d item = %+v, want %v and no merge", index, item, expected)
			}
			params.Cursor = page.NextCursor
		}
	}
	expectPages(PerformerProposalParams{},
		[2]string{"02-tie", PerformerProposalReasonTie}, [2]string{"05-tie", PerformerProposalReasonTie},
		[2]string{"07-split", PerformerProposalReasonSplit}, [2]string{"06-contradicted", PerformerProposalReasonContradicted},
		[2]string{"03-pair", PerformerProposalReasonStashDB}, [2]string{"04-name", PerformerProposalReasonNameOnly},
		[2]string{"01-corroborated", PerformerProposalReasonCorroborated})
	expectPages(PerformerProposalParams{Reason: PerformerProposalReasonNameOnly, Reasons: []string{PerformerProposalReasonContradicted}},
		[2]string{"06-contradicted", PerformerProposalReasonContradicted}, [2]string{"04-name", PerformerProposalReasonNameOnly})
	if count, err := fixture.database.CountPerformerIdentityProposals(ctx, defaultLibraryID); err != nil || count != 7 {
		t.Fatalf("pending count = %d, %v", count, err)
	}
	params := PerformerProposalParams{LibraryID: defaultLibraryID, Status: MetadataMatchKeepSeparate, Limit: 1}
	decided, err := fixture.database.ListPerformerIdentityProposals(ctx, params)
	if err != nil || decided.Total != 0 || len(decided.Items) != 0 || decided.NextCursor != "" {
		t.Fatalf("decided proposal page = %+v, %v", decided, err)
	}
	params.Cursor = "9:06-contradicted"
	if _, err := fixture.database.ListPerformerIdentityProposals(ctx, params); !errors.Is(err, ErrPerformerProposalInvalid) {
		t.Fatalf("invalid priority in cursor: %v", err)
	}
}

// The possible-same-performer list never shows a deleted performer, and deciding an item that
// names one follows the merge (an item left on a deleted record stayed pending,
// and deciding it answered stale without clearing it). Every merge now moves the items it would
// leave behind; an item written before that is kept out of the list and its count.
func TestAProposalNamingAMergedPerformerIsHiddenAndDecidedThroughTheMerge(t *testing.T) {
	t.Parallel()
	fixture := alexFixture(t)
	fixture.performer("p-gil-s", "Gil Gone", "stashdb", "g-s")
	fixture.performer("p-gil-t", "Gil Gone", "theporndb", "g-t")
	fixture.performer("p-gil-f", "Gil Kept", "theporndb", "g-f")
	if _, err := fixture.database.MergeCatalogEntities(fixture.ctx, "p-gil-f", "p-gil-s", "operator"); err != nil {
		t.Fatal(err)
	}
	// An item from before merges moved them, naming the deleted record.
	fixture.sql(`INSERT INTO metadata_provider_match_candidates (id,provider_id,library_id,entity_id,entity_kind,external_id,
		display_name,evidence_json,review_status,available,reviewed_by,observed_at,reviewed_at,updated_at,match_kind)
		VALUES ('item-stale',?,?,'p-gil-s','performer','performer_identity:p-gil-t','Gil Gone',?, 'pending',TRUE,'',?,NULL,?,?)`,
		fixture.providers["stashdb"], defaultLibraryID,
		`{"rule":"cross_provider_performer/1","localEntityIds":["p-gil-s","p-gil-t"],"nameKeys":["gil gone"],"corroborations":[],"contradictions":[]}`,
		fixture.now(), fixture.now(), MetadataMatchKindPerformerIdentity)
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{LibraryID: defaultLibraryID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range page.Items {
		for _, side := range item.Performers {
			if side.Missing || side.Entity.ID == "p-gil-s" {
				t.Fatalf("the list shows a deleted performer: %+v", item)
			}
		}
	}
	if count, err := fixture.database.CountPerformerIdentityProposals(fixture.ctx, defaultLibraryID); err != nil || count != page.Total {
		t.Fatalf("count %d %v, list total %d", count, err, page.Total)
	}
	if err := fixture.database.DecidePerformerIdentityProposal(fixture.ctx, defaultLibraryID, "item-stale", PerformerProposalMerge, "admin"); err != nil {
		t.Fatalf("deciding an item through the merge: %v", err)
	}
	if fixture.holder("theporndb:g-t") != fixture.holder("theporndb:g-f") {
		t.Fatal("the decision did not merge ThePornDB's record with the deleted record's survivor")
	}
}

// A record's ambiguous-split item moves with the record when another performer absorbs it, as an
// unsplit's merge does.
func TestAnAmbiguousSplitItemMovesToTheRecordsSurvivor(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.providerID("stashdb", "s1", "")
	fixture.providerID("theporndb", "t1", "")
	fixture.providerID("stashdb", "s2", "")
	fixture.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
	fixture.scene("sc-2", false, "stashdb:s2", "theporndb:t1")
	if err := fixture.database.ProposePerformerSplitReview(fixture.ctx, fixture.entity); err != nil {
		t.Fatal(err)
	}
	fixture.performer("p-keeper", "Corinne", "babepedia", "corinne")
	tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.mergeCatalogEntitiesCheckedTx(fixture.ctx, tx, "p-keeper", fixture.entity, "unsplit", "{}", false); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{LibraryID: defaultLibraryID,
		Reason: PerformerProposalReasonSplit, Limit: 10})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].Performers) != 1 || page.Items[0].Performers[0].Entity.ID != "p-keeper" {
		t.Fatalf("split items %+v %v; want the item on the survivor", page, err)
	}
	var key string
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT external_id FROM metadata_provider_match_candidates
		WHERE id = $1`, page.Items[0].ID).Scan(&key); err != nil || key != "performer_split:p-keeper" {
		t.Fatalf("the item's key is %q (%v), want the survivor's split key", key, err)
	}
}
