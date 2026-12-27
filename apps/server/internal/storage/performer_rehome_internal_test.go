package storage

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func rehomeFixture(f *splitFixture, sourceStash bool, n int, disagree, rejected, manual bool) {
	if sourceStash {
		f.providerID("stashdb", "left-id", "")
	}
	f.providerID("theporndb", "moving", "")
	f.performer("right", "Corinne", "stashdb", "right-id")
	for index := range n {
		scene := "rehome-scene-" + string(rune('a'+index))
		stash := "stashdb:right-id"
		if disagree && index == n-1 {
			stash = "stashdb:left-id"
		}
		f.scene(scene, manual && index == 0, stash, "theporndb:moving")
		if stash == "stashdb:right-id" && (!rejected || index > 0) {
			f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'right',1)`, scene)
		}
		f.sql(`INSERT INTO metadata_provider_relationship_ownership
			(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?, ?, ?, ?, TRUE, ?)`,
			f.providers["stashdb"], sceneLinkTarget, scene, f.entity, f.now())
		if rejected && index == 0 {
			f.sql(`INSERT INTO catalog_manual_relationship_rejections
				(extension_id,target_kind,target_id,entity_id,created_at) VALUES ('*',?,?,'right',?)`,
				sceneLinkTarget, scene, f.now())
		}
	}
}

func TestRehomeRequiresTwoAgreeingScenesAndNoDisagreement(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name     string
		n        int
		disagree bool
		rejected bool
		proposal string
	}{
		{"one scene", 1, false, false, "insufficient_scene_evidence"},
		{"one scene disagrees", 3, true, false, "scene_evidence_disagrees"},
		{"destination hand removal", 2, false, true, "manual_credit_rejection"},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			rehomeFixture(f, true, example.n, example.disagree, example.rejected, false)
			outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
			if err != nil || len(outcome.Rehomed) != 0 || len(outcome.Merged) != 0 || f.holder("theporndb:moving") != f.entity {
				t.Fatalf("unproven move was applied: %+v, %v", outcome, err)
			}
			page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{
				LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10})
			if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].Mergeable {
				t.Fatalf("provider-ID review page = %+v, %v", page, err)
			}
			if moves := page.Items[0].ProviderIDMoves; len(moves) != 1 || moves[0].ExternalID != "moving" ||
				moves[0].SourceID != f.entity || moves[0].DestinationID != "right" {
				t.Fatalf("proposed provider ID moves = %+v", moves)
			}
			candidate, err := f.database.GetMetadataMatchCandidate(f.ctx, page.Items[0].ProviderID, page.Items[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			var evidence performerIdentityEvidence
			if err := json.Unmarshal(candidate.EvidenceJSON, &evidence); err != nil ||
				len(evidence.Rehomes) != 1 || evidence.Rehomes[0].Proposal != example.proposal {
				t.Fatalf("proposal evidence = %s, %v", candidate.EvidenceJSON, err)
			}
			if example.rejected {
				if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, candidate.ID, PerformerProposalMoveID, "operator"); err != nil {
					t.Fatal(err)
				}
				if f.holder("theporndb:moving") != "right" || !slices.Equal(f.scenes("right"), []string{"rehome-scene-b"}) {
					t.Fatalf("moving the ID overrode the scene's manual removal: %v", f.scenes("right"))
				}
			}
		})
	}
}

func TestSharedScenesWithStashDBNamesakesRequireReview(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name       string
		castScenes int
		checkFrom  string
	}{
		{name: "group cast from the unanchored record", castScenes: 2, checkFrom: "p-corinne"},
		{name: "group cast from a StashDB holder", castScenes: 2, checkFrom: "right"},
		{name: "links across separate scenes", checkFrom: "p-corinne"},
		{name: "links from a StashDB holder", checkFrom: "right"},
		{name: "cast and links from a StashDB holder", castScenes: 1, checkFrom: "right"},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			f.providerID("theporndb", "moving", "")
			f.performer("right", "Corinne", "stashdb", "right-id")
			f.performer("other", "Another Stage Name", "stashdb", "other-id")
			f.sql(`INSERT INTO relational_metadata_claims
				(id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
				VALUES ('other-alias','other','aliases','["Corinne"]','stashdb','1','{}',1,100,?,?)`, f.now(), f.now())
			f.sql(`INSERT INTO metadata_claim_match_keys (claim_id,match_key) VALUES ('other-alias','corinne')`)
			wantSourceScenes := []string{"group-a", "group-b"}
			for i, scene := range wantSourceScenes {
				if example.castScenes == 1 && i == 0 {
					f.scene(scene, false, "theporndb:moving", "stashdb:right-id")
					f.sql(`DELETE FROM scene_entity_relationships WHERE scene_id = ? AND entity_id = ?`, scene, f.entity)
					wantSourceScenes = wantSourceScenes[1:]
				} else if example.castScenes == 2 {
					f.scene(scene, false, "theporndb:moving", "stashdb:right-id", "stashdb:other-id")
					f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'right',1),(?,'other',2)`, scene, scene)
				} else {
					f.scene(scene, false)
					other := "right"
					if scene == "group-b" {
						other = "other"
					}
					f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,1)`, scene, other)
				}
			}

			outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, example.checkFrom, true)
			if err != nil || len(outcome.Rehomed) != 0 || len(outcome.Merged) != 0 || f.holder("theporndb:moving") != f.entity ||
				!slices.Equal(f.scenes(f.entity), wantSourceScenes) {
				t.Fatalf("ambiguous identity changed: %+v, %v", outcome, err)
			}
			page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{
				LibraryID: defaultLibraryID, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			var candidates []string
			for _, item := range page.Items {
				if !slices.ContainsFunc(item.Performers, func(side PerformerProposalSide) bool { return side.Entity.ID == f.entity }) {
					continue
				}
				if item.Mergeable || !slices.Contains(item.Contradictions, "ambiguous_stashdb_performer") ||
					!slices.Equal(item.StashDBPeople, []string{"other-id", "right-id"}) {
					t.Fatalf("proposal does not explain the ambiguity: %+v", item)
				}
				if example.castScenes == 2 && (item.Reason != PerformerProposalReasonRehome || len(item.ProviderIDMoves) != 1 ||
					item.ProviderIDMoves[0].AgreeingScenes != 0 || item.ProviderIDMoves[0].DisagreeingScenes != 2) {
					t.Fatalf("group cast proposal = %+v", item)
				}
				for _, side := range item.Performers {
					if side.Entity.ID != f.entity {
						candidates = append(candidates, side.Entity.ID)
					}
				}
			}
			slices.Sort(candidates)
			want := []string{"other", "right"}
			if !slices.Equal(candidates, want) {
				t.Fatalf("proposal candidates = %v, want %v", candidates, want)
			}
		})
	}
}

func TestPerformerReviewCountsOnlyCompatibleDistinctStashDBPeople(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name                        string
		field, source, right, other string
		ambiguous                   bool
	}{
		{name: "different gender", field: "gender", source: "FEMALE", right: "FEMALE", other: "MALE"},
		{name: "different birth date", field: "birth_date", source: "1990-01-01", right: "1990-01-01", other: "1990-01-03"},
		{name: "birth date off by one day", field: "birth_date", source: "1990-01-01", right: "1990-01-01", other: "1990-01-02", ambiguous: true},
		{name: "same ID under both namespaces"},
		{name: "upstream redirect"},
		{name: "upstream merged ID listing"},
		{name: "retired ID"},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			f.providerID("theporndb", "moving", "")
			f.performer("right", "Corinne", "stashdb", "right-id")
			f.performer("other", "Corinne", "stash-box:stashdb.org:performer", "other-id")
			f.linked("scene-a", f.entity, "right")
			f.linked("scene-b", f.entity, "other")
			if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
				t.Fatal(err)
			}
			// The original proposal held the merge for ambiguity before the new profile evidence arrived.
			switch example.name {
			case "same ID under both namespaces":
				f.sql(`UPDATE catalog_entity_aliases SET external_id = 'right-id' WHERE entity_id = 'other'`)
			case "upstream redirect":
				f.sql(`UPDATE relational_metadata_claims SET provider = 'stashdb', evidence_json = ? WHERE entity_id = 'other'`,
					`{"externalId":"other-id","mergedIntoId":"right-id"}`)
			case "upstream merged ID listing":
				f.sql(`INSERT INTO relational_metadata_claims
					(id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
					VALUES ('right-listing','right','external_alias',?,'stashdb','1',?,1,100,?,?)`,
					`{"namespace":"stashdb","externalId":"other-id"}`, `{"externalId":"right-id"}`, f.now(), f.now())
			case "retired ID":
				f.sql(`UPDATE catalog_entity_aliases SET retired_into = 'right-id' WHERE entity_id = 'other'`)
			default:
				for _, profile := range []struct{ id, provider, value string }{
					{f.entity, "theporndb", example.source}, {"right", "stashdb", example.right}, {"other", "stashdb", example.other},
				} {
					value, _ := json.Marshal(profile.value)
					at := f.now()
					f.sql(`INSERT INTO relational_metadata_claims
						(id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
						VALUES (?,?,?,?,?,'1','{}',1,100,?,?)`, profile.id+"-profile", profile.id, example.field,
						string(value), profile.provider, at, at)
				}
			}
			page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{LibraryID: defaultLibraryID, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			for _, item := range page.Items {
				if !slices.ContainsFunc(item.Performers, func(side PerformerProposalSide) bool { return side.Entity.ID == "right" }) {
					continue
				}
				if item.Mergeable == example.ambiguous || slices.Contains(item.Contradictions, performerIdentityAmbiguousStashDB) != example.ambiguous {
					t.Errorf("review of the merge with Right = %+v, want ambiguity %v", item, example.ambiguous)
				}
				err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, item.ID, "merge", "reviewer")
				if example.ambiguous {
					if !errors.Is(err, ErrPerformerStashDBAmbiguous) {
						t.Fatalf("merge decision = %v, want a namesake refusal", err)
					}
				} else if err != nil {
					t.Fatalf("merge decision = %v", err)
				}
				return
			}
			t.Fatal("review item for Right is missing")
		})
	}
}

func TestExpiredLatestCastsCannotRehomeProviderIDs(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
		f.sql(`UPDATE metadata_providers SET adapter_kind = ? WHERE id = ?`,
			MetadataProviderAdapterTMDB, f.providers["theporndb"])
		f.sql(`UPDATE metadata_providers SET provider_key = 'tmdb' WHERE id = ?`, f.providers["theporndb"])
		f.providers["tmdb"] = f.providers["theporndb"]
		f.providerID("stashdb", "left-id", "")
		f.providerID("tmdb", "moving", "")
		f.performer("right", "Corinne", "stashdb", "right-id")
		for _, scene := range []string{"expired-a", "expired-b"} {
			f.scene(scene, false, "stashdb:right-id", "tmdb:moving")
			f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'right',1)`, scene)
			f.sql(`INSERT INTO scene_provider_metadata_claims
				(id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
				SELECT id||'-older',scene_id,provider_id,field_name,value_json,'{}',evidence_digest||'-older',1,100,?,created_at
				FROM scene_provider_metadata_claims WHERE id = ?`, "2026-09-08T00:00:00Z", "sc-"+scene+"-tmdb")
		}
	})
	now := time.Date(2027, 3, 8, 0, 0, 0, 0, time.UTC)
	f.database.claimClock = func() time.Time { return now }
	fresh, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || fresh.Totals.IDsRehomed != 1 || fresh.Totals.CreditsRemoved != 2 {
		t.Fatalf("preview with fresh TMDB casts = %+v, %v", fresh, err)
	}

	// An empty latest cast must also suppress history while the older cast is still eligible.
	for _, scene := range []string{"expired-a", "expired-b"} {
		f.sql(`UPDATE scene_provider_metadata_claims SET value_json = '[]' WHERE id = ?`, "sc-"+scene+"-tmdb")
	}
	empty, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || len(empty.Actions) != 0 {
		t.Fatalf("preview fell back to the older, valid TMDB casts: %+v, %v", empty, err)
	}
	for _, scene := range []string{"expired-a", "expired-b"} {
		f.sql(`UPDATE scene_provider_metadata_claims latest SET value_json = older.value_json
			FROM scene_provider_metadata_claims older WHERE latest.id = ? AND older.id = latest.id||'-older'`, "sc-"+scene+"-tmdb")
	}

	now = now.AddDate(0, 0, 2)
	var drift *PerformerIdentityInputsChangedError
	if applied, err := maintenance.ApplyRepair(f.ctx, fresh); applied.Actions != 0 ||
		!errors.As(err, &drift) || !slices.Contains(drift.Changed, "expired latest scene casts") {
		t.Fatalf("applying a preview after its evidence expired = %+v, %v", applied, err)
	}
	expired, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || len(expired.Actions) != 0 {
		t.Fatalf("preview with expired TMDB casts = %+v, %v", expired, err)
	}
	outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.Rehomed) != 0 || len(outcome.Merged) != 0 || f.holder("tmdb:moving") != f.entity ||
		!slices.Equal(f.scenes(f.entity), []string{"expired-a", "expired-b"}) {
		t.Fatalf("expired evidence changed the performer or credits: %+v, %v", outcome, err)
	}
}

func TestARehomeAndItsUndoRestoreTheCreditsAndTheirOwnership(t *testing.T) {
	t.Parallel()
	for _, stays := range []bool{true, false} {
		name := "retired source"
		if stays {
			name = "source still has a StashDB ID and a hand credit"
		}
		t.Run(name, func(t *testing.T) {
			f := newSplitFixture(t)
			rehomeFixture(f, stays, 2, false, false, stays)
			before := repairInputsForTest(f)
			outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
			if err != nil || len(outcome.Rehomed) != 1 || (len(outcome.Merged) == 0) != stays {
				t.Fatalf("rehome outcome = %+v, %v", outcome, err)
			}
			if got := f.scenes(f.entity); stays && !slices.Equal(got, []string{"rehome-scene-a"}) || !stays && len(got) > 0 {
				t.Fatalf("source scenes after rehome = %v", got)
			}
			if f.holder("theporndb:moving") != "right" {
				t.Fatal("the provider ID stayed on the source")
			}
			var event string
			if err := f.database.sql.QueryRowContext(f.ctx, `SELECT id FROM performer_identity_corrections`).Scan(&event); err != nil {
				t.Fatal(err)
			}
			if stays {
				if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, event); err != nil {
					t.Fatal(err)
				}
			} else if _, err := f.database.UnmergeCatalogEntity(f.ctx, "right"); err != nil {
				t.Fatal(err)
			}
			changed := ChangedPerformerIdentityInputs(before, repairInputsForTest(f))
			for _, part := range []string{"provider IDs", "claims", "scene links", "provider ownership", "manual credits", "manual removals"} {
				if slices.Contains(changed, part) {
					t.Fatalf("undo did not restore %s: %v", part, changed)
				}
			}
			if again, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil || len(again.Rehomed) > 0 {
				t.Fatalf("reversed move ran again: %+v, %v", again, err)
			}
		})
	}
}

func TestPerformerRehomeUndoRequiresOuterMergeFirst(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, false, 2, false, false, false)
	out, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(out.Rehomed) != 1 || len(out.Merged) != 1 {
		t.Fatalf("rehome and retire source: %+v, %v", out, err)
	}
	var event string
	if err := f.database.sql.QueryRowContext(f.ctx, `SELECT id FROM performer_identity_corrections`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	f.performer("outer", "Corinne", "iafd", "outer")
	if _, err := f.database.MergeCatalogEntities(f.ctx, "outer", "right", "operator"); err != nil {
		t.Fatal(err)
	}
	before := repairInputsForTest(f)
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, event); err == nil ||
		!strings.Contains(err.Error(), "unmerge outer first") {
		t.Errorf("undo of rehome should name the outer merge: %v", err)
	}
	if after := repairInputsForTest(f); after != before || f.holder("theporndb:moving") != "outer" {
		t.Fatalf("refused undo changed identity: %v", ChangedPerformerIdentityInputs(before, after))
	}
	if _, err := f.database.UnmergeCatalogEntity(f.ctx, "outer"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, event); err != nil {
		t.Fatal(err)
	}
	if f.holder("theporndb:moving") != f.entity {
		t.Fatal("undo did not restore the provider ID to the original performer")
	}
}

// A re-home whose source keeps its own StashDB ID is undone without an unmerge. When its
// destination was merged onward since, undo must still name the merge to undo first.
func TestPerformerRehomeUndoNamesOuterMergeWhenSourceStays(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 2, false, false, true)
	out, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(out.Rehomed) != 1 || len(out.Merged) != 0 {
		t.Fatalf("rehome keeping the source: %+v, %v", out, err)
	}
	var event string
	if err := f.database.sql.QueryRowContext(f.ctx, `SELECT id FROM performer_identity_corrections`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	f.performer("outer", "Corinne", "iafd", "outer")
	if _, err := f.database.MergeCatalogEntities(f.ctx, "outer", "right", "operator"); err != nil {
		t.Fatal(err)
	}
	before := repairInputsForTest(f)
	err = f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, event)
	var order *CatalogUnmergeOrderError
	if !errors.As(err, &order) || order.SurvivorID != "outer" || !strings.Contains(err.Error(), "unmerge outer first") {
		t.Fatalf("undo should name the outer merge: %v", err)
	}
	if after := repairInputsForTest(f); after != before {
		t.Fatalf("refused undo changed identity: %v", ChangedPerformerIdentityInputs(before, after))
	}
	if _, err := f.database.UnmergeCatalogEntity(f.ctx, "outer"); err != nil {
		t.Fatal(err)
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, event); err != nil {
		t.Fatal(err)
	}
	if f.holder("theporndb:moving") != f.entity {
		t.Fatal("undo did not restore the provider ID to the original performer")
	}
}

func repairInputsForTest(f *splitFixture) string {
	f.t.Helper()
	tx, err := f.database.sql.BeginTx(f.ctx, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	defer tx.Rollback()
	inputs, err := f.database.performerRepairInputsTx(f.ctx, tx, defaultLibraryID)
	if err != nil {
		f.t.Fatal(err)
	}
	return inputs
}

func TestRepairPreviewChangesNothingAndItsReviewedActionsAreApplied(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
		rehomeFixture(f, true, 2, false, false, false)
		f.scene("stale-only", false, "stashdb:right-id")
		f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('stale-only','right',1)`)
		f.sql(`INSERT INTO metadata_provider_relationship_ownership
			(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?, ?, 'stale-only', ?, TRUE, ?)`,
			f.providers["stashdb"], sceneLinkTarget, f.entity, f.now())
	})
	before := repairInputsForTest(f)
	preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || preview.Totals.IDsRehomed != 1 || preview.Totals.CreditsRemoved != 3 || len(preview.Actions) != 2 {
		t.Fatalf("repair preview = %+v, %v", preview, err)
	}
	if after := repairInputsForTest(f); before != after {
		t.Fatalf("preview changed %v", ChangedPerformerIdentityInputs(before, after))
	}
	var reviewed PerformerIdentityRepairPreview
	if err := json.Unmarshal(mustMetadataJSON(preview), &reviewed); err != nil {
		t.Fatal(err)
	}

	// A new provider observation changes evidence even when the present credits did not change.
	f.sql(`UPDATE scene_provider_metadata_claims SET observed_at = ? WHERE id = 'sc-rehome-scene-a-stashdb'`, f.now())
	applied, err := maintenance.ApplyRepair(f.ctx, reviewed)
	var drift *PerformerIdentityInputsChangedError
	if !errors.As(err, &drift) || applied.Actions != 0 || f.holder("theporndb:moving") != f.entity {
		t.Fatalf("reviewed repair accepted changed inputs: %+v, %v", applied, err)
	}
	reviewed, err = maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	applied, err = maintenance.ApplyRepair(f.ctx, reviewed)
	if err != nil || applied.Digest != reviewed.Digest || applied.Actions != len(reviewed.Actions) || len(applied.EventIDs) != 2 {
		t.Fatalf("apply did not match the preview: %+v, %v", applied, err)
	}
	if f.holder("theporndb:moving") != "right" || len(f.scenes(f.entity)) != 0 {
		t.Fatal("apply did not make the reviewed ID and credit changes")
	}
	resumed, err := maintenance.ApplyRepair(f.ctx, reviewed)
	if err != nil || resumed.Actions != applied.Actions || !slices.Equal(resumed.EventIDs, applied.EventIDs) {
		t.Fatalf("applying the same preview twice = %+v, %v", resumed, err)
	}
}

func TestRepairCorrectsACreditLeftOnlyOnTheWrongSplitParticipant(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
		f.providerID("stashdb", "wrong", "")
		f.performer("actual", "Different stage name", "stashdb", "actual-id")
		f.scene("old-split-credit", false, "stashdb:actual-id")
		f.sql(`INSERT INTO catalog_entity_split_events
			(id,library_id,kind,entity_id,new_entity_id,reason,snapshot_json,evidence_json,occurred_at,reversed_at)
			VALUES ('old-split',?,'performer',?,'actual','old split','{}','{}',?,'')`, defaultLibraryID, f.entity, f.now())
		f.sql(`INSERT INTO metadata_provider_relationship_ownership
			(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?, ?, 'old-split-credit', ?, TRUE, ?)`,
			f.providers["stashdb"], sceneLinkTarget, f.entity, f.now())
	})
	preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || preview.Totals.PastSplits != 1 || preview.Totals.DoubleCreditScenes != 0 ||
		preview.Totals.CreditsRemoved != 1 || preview.Totals.CreditsAdded != 1 {
		t.Fatalf("historical split preview = %+v, %v", preview, err)
	}
	applied, err := maintenance.ApplyRepair(f.ctx, preview)
	if err != nil || len(applied.EventIDs) != 1 ||
		!slices.Equal(f.scenes("actual"), []string{"old-split-credit"}) || len(f.scenes(f.entity)) > 0 {
		t.Fatalf("historical split apply = %+v, %v", applied, err)
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, applied.EventIDs[0]); err != nil {
		t.Fatal(err)
	}
	if len(f.scenes("actual")) > 0 || !slices.Equal(f.scenes(f.entity), []string{"old-split-credit"}) {
		t.Fatal("undo did not put the prior credit back")
	}
}

func TestOperatorMoveIDOverridesSharedSplitAndUndoRestoresCredits(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	f.providerID("stashdb", "left-id", "")
	f.providerID("theporndb", "moving", "")
	f.performer("right", "Corinne", "stashdb", "right-id")
	f.scene("left-only", false, "stashdb:left-id")
	f.scene("shared", false, "stashdb:right-id")
	f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('shared','right',1)`)
	applyPerformerCastForTest(f, "theporndb", "shared", `[{"performer":{"id":"moving","name":"Corinne"}}]`)
	f.sql(`INSERT INTO catalog_entity_split_events
		(id,library_id,kind,entity_id,new_entity_id,reason,snapshot_json,evidence_json,occurred_at,reversed_at)
		VALUES ('split',?,'performer',?,'right','operator split',
		'{"sharedScenes":["shared"],"aliases":[{"namespace":"stashdb","externalId":"right-id"}]}','{}',?,'')`,
		defaultLibraryID, f.entity, f.now())
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{
		LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("review items = %+v, %v", page, err)
	}
	proposal := page.Items[0]
	move := func() error {
		return f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, proposal.ID, "move_id", "operator")
	}
	if err := move(); err != nil {
		t.Fatal(err)
	}
	assertMoved := func() {
		t.Helper()
		if f.holder("theporndb:moving") != "right" || !slices.Equal(f.scenes(f.entity), []string{"left-only"}) ||
			!slices.Equal(f.scenes("right"), []string{"shared"}) {
			t.Fatalf("after move: holder %s, left scenes %v, right scenes %v",
				f.holder("theporndb:moving"), f.scenes(f.entity), f.scenes("right"))
		}
	}
	assertMoved()
	item, err := f.database.GetMetadataMatchCandidate(f.ctx, proposal.ProviderID, proposal.ID)
	if err != nil || item.Status != MetadataMatchMatched || item.ReviewedBy != "operator" {
		t.Fatalf("closed review item = %+v, %v", item, err)
	}
	var event string
	if err := f.database.sql.QueryRowContext(f.ctx, `SELECT id FROM performer_identity_corrections`).Scan(&event); err != nil {
		t.Fatal(err)
	}
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, "right", true); err != nil {
		t.Fatal(err)
	}
	assertMoved()
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, event); err != nil {
		t.Fatal(err)
	}
	item, err = f.database.GetMetadataMatchCandidate(f.ctx, proposal.ProviderID, proposal.ID)
	if err != nil || item.Status != MetadataMatchPending || item.ReviewedAt != nil || item.ReviewedBy != "" {
		t.Fatalf("restored review item = %+v, %v", item, err)
	}
	if f.holder("theporndb:moving") != f.entity || !slices.Equal(f.scenes(f.entity), []string{"left-only", "shared"}) ||
		!slices.Equal(f.scenes("right"), []string{"shared"}) {
		t.Fatalf("undo: holder %s, left scenes %v, right scenes %v",
			f.holder("theporndb:moving"), f.scenes(f.entity), f.scenes("right"))
	}

	// Move ID is resolved when clicked: an edit since the move was proposed that leaves the scene
	// evidence naming the destination does not refuse it, and an undone move may be chosen again.
	f.sql(`UPDATE relational_metadata_claims SET value_json = '"A different name"' WHERE id = 'c-moving-name'`)
	if err := move(); err != nil {
		t.Fatalf("move against edited claims = %v", err)
	}
	assertMoved()
}
