package storage

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"
)

func TestPerformerRehomeMajority(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name                       string
		agree, contradict, unknown int
		namesake, moves            bool
		manual                     bool
	}{
		{"unconfirmed scenes travel with the ID", 81, 0, 11, false, true, false},
		{"80 percent needs review", 12, 3, 0, false, false, false},
		{"majority with a contradiction", 10, 1, 0, false, true, false},
		{"existing unanimous rule", 9, 0, 0, false, true, false},
		{"competing destination needs review", 10, 0, 0, true, false, false},
		{"majority preserves a manual scene", 10, 0, 1, false, true, true},
		{"unconfirmed manual scene blocks unanimous move", 9, 0, 1, false, false, true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			f.providerID("stashdb", "left-id", "")
			f.providerID("theporndb", "moving", "")
			f.performer("right", "Corinne", "stashdb", "right-id")
			if example.namesake {
				f.performer("other", "Corinne", "stashdb", "other-id")
			}
			var contradictions, unconfirmed []string
			for i := range example.agree + example.contradict + example.unknown {
				scene := fmt.Sprintf("scene-%03d", i)
				switch {
				case i < example.agree:
					cast := []string{"theporndb:moving", "stashdb:right-id"}
					if example.namesake && i == example.agree-1 {
						cast = append(cast, "stashdb:other-id")
						f.scene(scene, false, cast...)
						f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'other',2)`, scene)
					} else {
						f.scene(scene, false, cast...)
					}
					f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'right',1)`, scene)
				case i < example.agree+example.contradict:
					f.scene(scene, false, "theporndb:moving", "stashdb:left-id")
					contradictions = append(contradictions, scene)
					if example.moves {
						// The current destination already has a stray provider-owned link.
						f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,'right',1)`, scene)
						f.sql(`INSERT INTO metadata_provider_relationship_ownership
							(provider_id,target_kind,target_id,entity_id,active,created_at)
							VALUES (?,'scene',?,'right',TRUE,?)`, f.providers["theporndb"], scene, f.now())
					}
				default:
					f.scene(scene, example.manual, "theporndb:moving")
					unconfirmed = append(unconfirmed, scene)
				}
			}
			outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
			if err != nil {
				t.Fatal(err)
			}
			if !example.moves {
				if f.holder("theporndb:moving") != f.entity || len(outcome.Proposed) == 0 {
					t.Fatalf("expected a proposal, got %+v", outcome)
				}
				return
			}
			if f.holder("theporndb:moving") != "right" || len(outcome.Rehomed) != 1 || len(outcome.Merged) != 0 {
				t.Fatalf("expected one ID move between live records, got %+v", outcome)
			}
			rehome := outcome.Rehomed[0]
			if len(rehome.Agreeing) != example.agree || len(rehome.Contradicting) != example.contradict ||
				len(rehome.Unconfirmed) != example.unknown || len(rehome.FoldedContradictions) != example.contradict ||
				rehome.Majority != (example.contradict+example.unknown > 0) {
				t.Fatalf("incorrect re-home evidence: %+v", rehome)
			}
			rightScenes := f.scenes("right")
			if example.manual {
				if len(rightScenes) != example.agree || !slices.Equal(f.scenes(f.entity), unconfirmed) {
					t.Fatalf("manual credit was duplicated: destination %v, source %v", rightScenes, f.scenes(f.entity))
				}
				if len(rehome.RetainedCredits) != 1 || rehome.RetainedCredits[0].SceneID != unconfirmed[0] {
					t.Fatalf("retained credits missing from re-home evidence: %+v", rehome)
				}
				applyPerformerCastForTest(f, "theporndb", unconfirmed[0], `[{"performer":{"id":"moving","name":"Corinne"}}]`)
				if !slices.Equal(f.scenes("right"), rightScenes) || !slices.Equal(f.scenes(f.entity), unconfirmed) {
					t.Fatal("refresh changed the manual scene after re-home")
				}
				return
			}
			if len(rightScenes) != example.agree+example.unknown || !slices.Equal(f.scenes(f.entity), contradictions) {
				t.Fatalf("credits after re-home: destination %v, original %v", rightScenes, f.scenes(f.entity))
			}
			for _, scene := range unconfirmed {
				if !slices.Contains(rightScenes, scene) {
					t.Fatalf("unconfirmed scene %q stayed behind", scene)
				}
			}
		})
	}
}

func aidaSceneCredits(f *splitFixture, manual, namesake bool) {
	f.sql(`UPDATE catalog_entities SET name='Aida', name_key='aida', match_key='aida' WHERE id = ?`, f.entity)
	f.providerID("stashdb", "a02ac289-aida", "")
	f.providerID("theporndb", "80abd86c-aida", "")
	f.sql(`UPDATE relational_metadata_claims SET value_json='"Aida"' WHERE entity_id = ? AND field_name='name'`, f.entity)
	f.performer("aida-2", "Aida", "stashdb", "4b698998-aida")
	f.sql(`INSERT INTO relational_metadata_claims
		(id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
		VALUES ('aida-disambiguation','aida-2','disambiguation','"2014, 18videoz"','stashdb','1','{}',1,100,?,?)`, f.now(), f.now())
	cast := []string{"stashdb:4b698998-aida", "theporndb:80abd86c-aida"}
	if namesake {
		f.performer("aida-3", "Aida", "stashdb", "third-aida")
		cast = append(cast, "stashdb:third-aida")
	}
	f.scene("foot-massage", manual, cast...)
	f.scene("casual-three-way", false, "stashdb:a02ac289-aida", "theporndb:80abd86c-aida")
	f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('foot-massage','aida-2',4)`)
	f.sql(`UPDATE scene_entity_relationships SET position=2 WHERE scene_id='foot-massage' AND entity_id=?`, f.entity)
	if namesake {
		f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('foot-massage','aida-3',5)`)
	}
	f.sql(`INSERT INTO metadata_provider_relationship_ownership
		(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES
		(?,'scene','foot-massage','aida-2',TRUE,?),
		(?,'scene','foot-massage',?,TRUE,?),
		(?,'scene','casual-three-way',?,TRUE,?),
		(?,'scene','casual-three-way',?,TRUE,?)`, f.providers["stashdb"], f.now(), f.providers["theporndb"], f.entity,
		f.now(), f.providers["stashdb"], f.entity, f.now(), f.providers["theporndb"], f.entity, f.now())
}

func TestSceneRuleRepairPreservesTheAidaIdentitiesAndUndoesTheCredit(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
		aidaSceneCredits(f, true, false)
		if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
			t.Fatal(err)
		}
		f.sql(`DELETE FROM catalog_manual_relationship_authority WHERE target_id = 'foot-massage'`)
	})
	params := PerformerProposalParams{LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10}
	pending, err := f.database.ListPerformerIdentityProposals(f.ctx, params)
	if err != nil || len(pending.Items) != 1 {
		t.Fatalf("proposal before repair = %+v, %v", pending, err)
	}
	before := repairInputsForTest(f)
	preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || preview.Totals.CreditsRemoved != 1 || preview.Totals.DoubleCreditScenesRemaining != 0 ||
		preview.Totals.IDsRehomed != 0 || preview.Totals.SceneRuleFolds != 1 || preview.Totals.SceneRuleScenes != 1 ||
		preview.Totals.SceneRuleRecords != 2 || preview.Totals.SceneRuleProposalsClosed != 1 || len(preview.Actions) != 1 {
		t.Fatalf("repair preview = %+v, %v", preview, err)
	}
	if before != repairInputsForTest(f) {
		t.Fatal("preview changed the catalog")
	}
	applied, err := maintenance.ApplyRepair(f.ctx, preview)
	if err != nil || len(applied.EventIDs) != 1 {
		t.Fatalf("apply = %+v, %v", applied, err)
	}
	assertAidaSceneCredits(t, f)
	params.Status = MetadataMatchMatched
	history, err := f.database.ListPerformerIdentityProposals(f.ctx, params)
	if err != nil || len(history.Items) != 1 || history.Items[0].ID != pending.Items[0].ID ||
		!slices.Contains(history.Items[0].Corroborations, "resolved_by_scene_rule") {
		t.Fatalf("resolved review history = %+v, %v", history, err)
	}
	item := history.Items[0]
	reviewed, err := f.database.GetMetadataMatchCandidate(f.ctx, item.ProviderID, item.ID)
	if err != nil || reviewed.ReviewedBy != "system" {
		t.Fatalf("review actor = %q, %v", reviewed.ReviewedBy, err)
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, applied.EventIDs[0]); err != nil {
		t.Fatal(err)
	}
	for _, part := range ChangedPerformerIdentityInputs(before, repairInputsForTest(f)) {
		if part != "corrections" && part != "decisions" {
			t.Errorf("undo changed %s", part)
		}
	}
	params.Status = MetadataMatchPending
	restored, err := f.database.ListPerformerIdentityProposals(f.ctx, params)
	if err != nil || len(restored.Items) != 1 || restored.Items[0].ID != item.ID {
		t.Fatalf("restored review = %+v, %v", restored, err)
	}
}

func assertAidaSceneCredits(t *testing.T, f *splitFixture) {
	t.Helper()
	if !slices.Equal(f.scenes(f.entity), []string{"casual-three-way"}) || !slices.Equal(f.scenes("aida-2"), []string{"foot-massage"}) ||
		f.holder("theporndb:80abd86c-aida") != f.entity || f.holder("stashdb:a02ac289-aida") != f.entity ||
		f.holder("stashdb:4b698998-aida") != "aida-2" {
		t.Fatal("scene correction changed the wrong credits or provider ID ownership")
	}
	var position int
	if err := f.database.sql.QueryRowContext(f.ctx, `SELECT position FROM scene_entity_relationships
		WHERE scene_id='foot-massage' AND entity_id='aida-2'`).Scan(&position); err != nil || position != 4 {
		t.Fatalf("StashDB credit position = %d, %v", position, err)
	}
}

// awaitQuietLibrary waits until the library counts as quiet by the clock the queue reads. That is the wall clock, which
// the system can set back a little, so a sleep of just the quiet window can be too short.
func awaitQuietLibrary(f *splitFixture) {
	f.t.Helper()
	activity := &f.database.metadataApplyActivity
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		activity.mu.Lock()
		quiet := activity.libraries[defaultLibraryID].quiet(time.Now().UTC())
		activity.mu.Unlock()
		if quiet {
			return
		}
		select {
		case <-f.t.Context().Done():
			f.t.Fatal("the library never became quiet")
		case <-ticker.C:
		}
	}
}

func TestQueuedSceneRuleLeavesManualCreditsAndNamesakes(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name             string
		manual, namesake bool
	}{
		{"ordinary scene", false, false},
		{"manual credit", true, false},
		{"two StashDB namesakes", false, true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			aidaSceneCredits(f, false, example.namesake)
			provider := f.providers["theporndb"]
			f.sql(`DELETE FROM scene_entity_relationships WHERE scene_id = 'foot-massage' AND entity_id = ?`, f.entity)
			f.sql(`DELETE FROM metadata_provider_relationship_ownership WHERE target_id = 'foot-massage' AND provider_id = ?`, provider)
			if err := f.database.AccumulateSceneMetadataClaims(f.ctx, provider, "foot-massage", []ProviderMetadataClaim{{
				Field: "performers", ValueJSON: json.RawMessage(`[{"performer":{"id":"80abd86c-aida","name":"Aida"}}]`),
				EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 100, ObservedAt: time.Now().UTC(),
			}}); err != nil {
				t.Fatal(err)
			}
			if got := f.scenes(f.entity); !slices.Equal(got, []string{"casual-three-way", "foot-massage"}) {
				t.Fatalf("metadata apply did not publish the duplicate: %v", got)
			}
			if example.manual {
				f.sql(`INSERT INTO catalog_manual_relationship_authority (target_kind,target_id,entity_id,updated_at)
					VALUES ('scene','foot-massage',?,?)`, f.entity, f.now())
			}
			if checked, err := f.database.ReconcileQueuedPerformerIdentities(f.ctx, 5); err != nil || checked != 0 {
				t.Fatalf("check during the quiet window = %d, %v", checked, err)
			}
			awaitQuietLibrary(f)
			wantChecks := 2
			if example.namesake {
				wantChecks++
			}
			if checked, err := f.database.ReconcileQueuedPerformerIdentities(f.ctx, 5); err != nil || checked != wantChecks {
				t.Fatalf("queued check = %d, %v", checked, err)
			}
			if example.manual || example.namesake {
				if !slices.Equal(f.scenes(f.entity), []string{"casual-three-way", "foot-massage"}) {
					t.Fatal("unsafe scene fold")
				}
			} else {
				// The corrective position belongs to StashDB regardless of the
				// position the later provider assigned to its new relationship.
				assertAidaSceneCredits(t, f)
			}
		})
	}
}

func TestSceneRuleLeavesWholeRecordMergesToIndependentEvidence(t *testing.T) {
	t.Parallel()
	// A StashDB ID is a UUID: only a page naming it by ID is a link to its record.
	const rightID = "5e0b0000-0000-4000-8000-0000000000aa"
	for _, example := range []struct {
		name, sourceURL, stashURL       string
		sharedScene, fromStashDB, merge bool
	}{
		{name: "folded scene alone"},
		{name: "provider record link", sourceURL: "https://stashdb.org/performers/" + rightID, merge: true},
		{name: "shared profile", sourceURL: "https://www.iafd.com/person.rme/id=1234", stashURL: "https://iafd.com/person.rme/id=1234", fromStashDB: true, merge: true},
		{name: "another shared scene", sharedScene: true, merge: true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			f.providerID("theporndb", "moving", "")
			f.performer("right", "Corinne", "stashdb", rightID)
			f.scene("folded", false, "theporndb:moving", "stashdb:"+rightID)
			f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ('folded','right',1)`)
			f.sql(`INSERT INTO metadata_provider_relationship_ownership
				(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?,'scene','folded',?,TRUE,?)`,
				f.providers["theporndb"], f.entity, f.now())
			if example.sharedScene {
				f.linked("other-scene", f.entity, "right")
			}
			for _, profile := range []struct{ id, provider, url string }{
				{f.entity, "theporndb", example.sourceURL}, {"right", "stashdb", example.stashURL},
			} {
				if profile.url == "" {
					continue
				}
				f.sql(`INSERT INTO relational_metadata_claims
					(id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
					VALUES (?,?,'urls',?,?,'1','{}',1,100,?,?)`, "urls-"+profile.id, profile.id,
					string(mustMetadataJSON([]map[string]string{{"url": profile.url}})), profile.provider, f.now(), f.now())
			}
			start := f.entity
			if example.fromStashDB {
				start = "right"
			}
			outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, start, true)
			if err != nil || len(outcome.SceneFolds) != 1 || len(outcome.Rehomed) != 0 {
				t.Fatalf("expected one scene fold before a whole-record decision: %+v, %v", outcome, err)
			}
			if example.merge {
				if len(outcome.Merged) != 1 || f.holder("theporndb:moving") != f.holder("stashdb:"+rightID) {
					t.Fatalf("independent evidence did not merge the records: %+v", outcome)
				}
				return
			}
			if len(outcome.Merged) != 0 || len(outcome.Proposed) != 0 || f.holder("theporndb:moving") != f.entity ||
				len(f.scenes(f.entity)) != 0 {
				t.Fatalf("scene correction should only remove the duplicate credit: %+v", outcome)
			}

			var eventID string
			if err := f.database.sql.QueryRowContext(f.ctx, `SELECT id FROM performer_identity_corrections`).Scan(&eventID); err != nil {
				t.Fatal(err)
			}
			if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, eventID); err != nil {
				t.Fatal(err)
			}
			// With the cast observations gone, the restored scene link is the sole reason to merge.
			f.sql(`DELETE FROM scene_provider_metadata_claims WHERE scene_id = 'folded'`)
			outcome, err = f.database.ReconcilePerformerIdentity(f.ctx, start, true)
			if err != nil || len(outcome.Merged) != 0 || len(outcome.Proposed) != 1 || !slices.Equal(f.scenes(f.entity), []string{"folded"}) {
				t.Fatalf("expected the restored scene alone to go to review: %+v, %v", outcome, err)
			}
		})
	}
}

func TestSceneRuleClosesProposalsOnlyWhenTheirScenesAreResolved(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name      string
		contested bool
	}{
		{"namesakes on separate scenes", false},
		{"namesakes also share a scene", true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
				f.providerID("theporndb", "shared", "")
				f.performer("left", "Corinne", "stashdb", "left-id")
				f.performer("right", "Corinne", "stashdb", "right-id")
				add := func(scene string, people ...string) {
					cast := []string{"theporndb:shared"}
					for _, id := range people {
						cast = append(cast, "stashdb:"+id+"-id")
					}
					f.scene(scene, true, cast...)
					for position, id := range people {
						f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?)`, scene, id, position+1)
					}
					f.sql(`INSERT INTO metadata_provider_relationship_ownership
						(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?,'scene',?,?,TRUE,?)`,
						f.providers["theporndb"], scene, f.entity, f.now())
				}
				add("left-scene", "left")
				add("right-scene", "right")
				if example.contested {
					add("group-scene", "left", "right")
				}
				outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
				if err != nil || len(outcome.Proposed) != 2 {
					t.Fatalf("competing ID proposals = %+v, %v", outcome, err)
				}
				f.sql(`DELETE FROM catalog_manual_relationship_authority WHERE entity_id = ?`, f.entity)
			})
			wantClosed, wantRemaining := 2, 0
			if example.contested {
				wantClosed, wantRemaining = 0, 1
			}
			preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
			if err != nil || preview.Totals.SceneRuleFolds != 2 || preview.Totals.SceneRuleProposalsClosed != wantClosed ||
				preview.Totals.DoubleCreditScenesRemaining != wantRemaining {
				t.Fatalf("repair totals = %+v, %v", preview.Totals, err)
			}
			if _, err := maintenance.ApplyRepair(f.ctx, preview); err != nil {
				t.Fatal(err)
			}
			params := PerformerProposalParams{LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10}
			pending, err := f.database.ListPerformerIdentityProposals(f.ctx, params)
			if err != nil || pending.Total != int64(2-wantClosed) {
				t.Fatalf("pending review = %+v, %v", pending, err)
			}
			params.Status = MetadataMatchMatched
			history, err := f.database.ListPerformerIdentityProposals(f.ctx, params)
			if err != nil || history.Total != int64(wantClosed) {
				t.Fatalf("review history = %+v, %v", history, err)
			}
			if f.holder("theporndb:shared") != f.entity {
				t.Fatal("scene corrections moved the provider ID")
			}
		})
	}
}

func applyPerformerCastForTest(f *splitFixture, provider, scene, cast string) {
	f.t.Helper()
	if err := f.database.AccumulateSceneMetadataClaims(f.ctx, f.providers[provider], scene, []ProviderMetadataClaim{{
		Field: "performers", ValueJSON: json.RawMessage(cast), EvidenceJSON: json.RawMessage("{}"),
		Confidence: 1, Authority: 100, ObservedAt: time.Now().UTC(),
	}}); err != nil {
		f.t.Fatal(err)
	}
}

func TestSceneFoldSurvivesProviderRefreshAndUndo(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	aidaSceneCredits(f, false, false)
	const cast = `[{"performer":{"id":"80abd86c-aida","name":"Aida"}}]`
	applyPerformerCastForTest(f, "theporndb", "foot-massage", cast)
	before := repairInputsForTest(f)
	outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.SceneFolds) != 1 {
		t.Fatalf("initial fold = %+v, %v", outcome, err)
	}
	var correction string
	if err := f.database.sql.QueryRowContext(f.ctx, `SELECT id FROM performer_identity_corrections`).Scan(&correction); err != nil {
		t.Fatal(err)
	}
	f.sql(`DELETE FROM performer_identity_checks`)
	folded := repairInputsForTest(f)
	for range 3 {
		applyPerformerCastForTest(f, "theporndb", "foot-massage", cast)
		assertAidaSceneCredits(t, f)
		if changed := ChangedPerformerIdentityInputs(folded, repairInputsForTest(f)); len(changed) != 0 {
			t.Fatalf("same cast changed repair inputs: %v", changed)
		}
		var checks, corrections int
		if err := f.database.sql.QueryRowContext(f.ctx, `SELECT
			(SELECT count(*) FROM performer_identity_checks), (SELECT count(*) FROM performer_identity_corrections)`).
			Scan(&checks, &corrections); err != nil || checks != 0 || corrections != 1 {
			t.Fatalf("checks = %d, corrections = %d, error = %v", checks, corrections, err)
		}
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, correction); err != nil {
		t.Fatal(err)
	}
	for _, part := range ChangedPerformerIdentityInputs(before, repairInputsForTest(f)) {
		if part != "corrections" && part != "scene casts" {
			t.Errorf("undo changed %s", part)
		}
	}
	applyPerformerCastForTest(f, "theporndb", "foot-massage", cast)
	outcome, err = f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.SceneFolds) != 0 || !slices.Contains(f.scenes(f.entity), "foot-massage") {
		t.Fatalf("same evidence reapplied an undone fold: %+v, %v", outcome, err)
	}

	// A new observation can support a new decision after the original undo.
	const changedCast = `[{"performer":{"id":"80abd86c-aida","name":"AIDA"}}]`
	applyPerformerCastForTest(f, "theporndb", "foot-massage", changedCast)
	outcome, err = f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.SceneFolds) != 1 {
		t.Fatalf("changed evidence did not support a new fold: %+v, %v", outcome, err)
	}
	assertAidaSceneCredits(t, f)
	applyPerformerCastForTest(f, "theporndb", "foot-massage", "[]")
	assertAidaSceneCredits(t, f)
	var active bool
	if err := f.database.sql.QueryRowContext(f.ctx, f.database.bind(`SELECT active FROM metadata_provider_relationship_ownership
		WHERE target_kind='scene' AND target_id='foot-massage' AND entity_id='aida-2' AND provider_id=?`),
		f.providers["theporndb"]).Scan(&active); err != nil || active {
		t.Fatalf("provider ownership active after it dropped the folded performer: %t, %v", active, err)
	}
}

func TestSceneRuleResolvesEitherProviderNamespaceSpelling(t *testing.T) {
	t.Parallel()
	for _, importedAlias := range []bool{true, false} {
		t.Run(fmt.Sprintf("imported alias %t", importedAlias), func(t *testing.T) {
			f := newSplitFixture(t)
			aidaSceneCredits(f, false, false)
			if importedAlias {
				f.sql(`UPDATE catalog_entity_aliases SET namespace='stash-box:theporndb.net:performer' WHERE namespace='theporndb'`)
			} else {
				f.sql(`UPDATE scene_provider_metadata_claims SET value_json=replace(value_json, '"namespace":"theporndb"', '"namespace":"stash-box:theporndb.net:performer"')
					WHERE provider_id=?`, f.providers["theporndb"])
			}
			outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
			if err != nil || len(outcome.SceneFolds) != 1 {
				t.Fatalf("expected fold across equivalent provider namespaces, got %+v, %v", outcome, err)
			}
		})
	}
}

func TestOperatorSplitKeepsItsSharedSceneCredits(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	f.providerID("stashdb", "keeper", "")
	f.providerID("stashdb", "leaving", "")
	f.providerID("theporndb", "known-keeper", "")
	f.scene("keeper-scene", false, "stashdb:keeper", "theporndb:known-keeper")
	f.scene("shared", false, "stashdb:keeper", "stashdb:leaving", "theporndb:known-keeper")
	split, err := f.database.SplitPerformer(f.ctx, f.entity)
	if err != nil || len(split.NewEntities) != 1 || f.holder("theporndb:known-keeper") != f.entity {
		t.Fatalf("split = %+v, %v", split, err)
	}
	other := split.NewEntities[0]
	if !slices.Contains(f.scenes(other), "shared") || !slices.Contains(f.scenes(f.entity), "shared") {
		t.Fatal("split did not assign both people to the shared scene")
	}
	applyPerformerCastForTest(f, "stashdb", "shared", `[{"performer":{"id":"leaving","name":"Corinne"}}]`)
	awaitQuietLibrary(f)
	checked, err := f.database.ReconcileQueuedPerformerIdentities(f.ctx, 5)
	if err != nil || checked != 2 || !slices.Contains(f.scenes(f.entity), "shared") || !slices.Contains(f.scenes(other), "shared") {
		t.Fatalf("queued checks = %d, source scenes = %v, split scenes = %v, error = %v",
			checked, f.scenes(f.entity), f.scenes(other), err)
	}
}

func TestPerformerReviewDistinguishesContradictingAndUnconfirmedScenes(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	f.providerID("stashdb", "left-id", "")
	f.providerID("theporndb", "moving", "")
	f.performer("right", "Corinne", "stashdb", "right-id")
	for i := range 32 {
		cast := []string{"theporndb:moving"}
		switch {
		case i < 10:
			cast = append(cast, "stashdb:right-id")
		case i < 12:
			cast = append(cast, "stashdb:left-id")
		}
		f.scene(fmt.Sprintf("scene-%02d", i), false, cast...)
	}
	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{
		LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10,
	})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].ProviderIDMoves) != 1 {
		t.Fatalf("review = %+v, %v", page, err)
	}
	encoded := mustMetadataJSON(page.Items[0].ProviderIDMoves[0])
	var counts map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &counts); err != nil {
		t.Fatal(err)
	}
	if string(counts["agreeingScenes"]) != "10" || string(counts["contradictingScenes"]) != "2" || string(counts["unconfirmedScenes"]) != "20" {
		t.Fatalf("scene counts = %s", encoded)
	}
}
