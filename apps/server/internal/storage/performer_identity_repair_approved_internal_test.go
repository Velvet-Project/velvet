package storage

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// approvedRepairPair gives source (a new record named name, unless it is the fixture's own) a
// provider ID move to "<prefix>right" on two scenes and a stale credit on a third: a re-home and a
// stale credit correction, linked by their records.
func approvedRepairPair(f *splitFixture, source, name, prefix string) {
	f.t.Helper()
	if source != f.entity {
		key := strings.ToLower(name)
		f.sql(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,match_key,description,created_at,updated_at)
			VALUES (?,?,'performer',?,?,?,'',?,?)`, source, defaultLibraryID, name, key, key, f.now(), f.now())
	}
	saved := f.entity
	f.entity = source
	defer func() { f.entity = saved }()
	for _, id := range [][2]string{{"stashdb", prefix + "left-id"}, {"theporndb", prefix + "moving"}} {
		at := f.now()
		f.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at) VALUES (?,?,?,?,?)`,
			defaultLibraryID, id[0], id[1], source, at)
		for field, value := range map[string]any{"external_alias": map[string]string{"namespace": id[0], "externalId": id[1]},
			"name": name, "disambiguation": ""} {
			encoded, _ := json.Marshal(value)
			f.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
				VALUES (?,?,?,?,?,'1',?,1,100,?,?)`, "c-"+id[1]+"-"+field, source, field, string(encoded), id[0],
				`{"externalId":"`+id[1]+`"}`, at, at)
		}
	}
	right := prefix + "right"
	f.performer(right, name, "stashdb", prefix+"right-id")
	for _, scene := range []string{prefix + "rehome-scene-a", prefix + "rehome-scene-b", prefix + "stale-only"} {
		named := []string{"stashdb:" + prefix + "right-id"}
		if !strings.HasSuffix(scene, "stale-only") {
			named = append(named, "theporndb:"+prefix+"moving")
		}
		f.scene(scene, false, named...)
		f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,1)`, scene, right)
		f.sql(`INSERT INTO metadata_provider_relationship_ownership
			(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?, ?, ?, ?, TRUE, ?)`,
			f.providers["stashdb"], sceneLinkTarget, scene, source, f.now())
	}
}

// twoRepairPairs is a library with two unrelated pairs to repair: Corinne's and Dana's.
func twoRepairPairs(f *splitFixture) {
	approvedRepairPair(f, f.entity, "Corinne", "")
	approvedRepairPair(f, "p-dana", "Dana", "dana-")
}

// repairPosition is the position of the plan's kind action from source.
func repairPosition(t *testing.T, preview PerformerIdentityRepairPreview, kind, source string) int {
	t.Helper()
	for i, action := range preview.Actions {
		if action.Kind == kind && action.Correction != nil && action.Correction.SourceID == source {
			return i
		}
	}
	t.Fatalf("no %s action from %s in %+v", kind, source, preview.Actions)
	return -1
}

// approvedWithout is the preview as an administrator approved it with the actions at skipped
// left out.
func approvedWithout(preview PerformerIdentityRepairPreview, skipped ...int) PerformerIdentityRepairPreview {
	var keep []int
	for i := range preview.Actions {
		if !slices.Contains(skipped, i) {
			keep = append(keep, i)
		}
	}
	return performerRepairSubset(preview, keep)
}

func repairKeys(t *testing.T, actions []PerformerRepairAction) []string {
	t.Helper()
	keys := []string{}
	for _, action := range actions {
		key, err := performerRepairKey(action)
		if err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	return keys
}

func driftRepairInputs(f *splitFixture) {
	// A provider refresh: the evidence's observation time changes, the substance does not.
	f.sql(`UPDATE scene_provider_metadata_claims SET observed_at = ? WHERE id = 'sc-rehome-scene-a-stashdb'`, f.now())
}

// The problem: the library changes while a preview is reviewed, so the
// exact apply refuses it. The approved apply plans again and applies every approved action, each
// as the fresh plan has it, with an event the undo takes back.
func TestApprovedRepairAppliesEveryApprovedActionAfterTheLibraryChangedAndUndoes(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
	approved, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || len(approved.Actions) != 4 {
		t.Fatalf("preview = %+v, %v", approved, err)
	}
	before := repairInputsForTest(f)
	driftRepairInputs(f)
	var drift *PerformerIdentityInputsChangedError
	if applied, err := maintenance.ApplyRepair(f.ctx, approved); !errors.As(err, &drift) || applied.Actions != 0 {
		t.Fatalf("the exact apply accepted a changed library: %+v, %v", applied, err)
	}
	result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
	if err != nil {
		t.Fatal(err)
	}
	want := PerformerRepairApprovedCounts{Approved: 4, Fresh: 4, Matched: 4, Applied: 4}
	if result.Counts != want || len(result.EventIDs) != 4 || result.AppliedDigest == "" ||
		!slices.Equal(result.ApprovedDigests, []string{approved.Digest}) {
		t.Fatalf("approved apply = %+v", result)
	}
	var events []string
	for _, item := range result.Applied {
		if len(item.EventIDs) != 1 || item.Approved != approved.Digest || item.Reason != "" {
			t.Fatalf("applied action %+v", item)
		}
		events = append(events, item.EventIDs...)
	}
	if !slices.Equal(events, result.EventIDs) {
		t.Fatalf("per-action events %v, all events %v", events, result.EventIDs)
	}
	if held := result.HeldBackPreview; !held.Valid() || len(held.Actions) != 0 {
		t.Fatalf("held-back preview = %+v", held)
	}
	if f.holder("theporndb:moving") != "right" || f.holder("theporndb:dana-moving") != "dana-right" ||
		len(f.scenes(f.entity)) != 0 || len(f.scenes("p-dana")) != 0 {
		t.Fatal("the approved apply did not move the IDs and credits")
	}
	for _, event := range slices.Backward(result.EventIDs) {
		if err := f.database.UndoPerformerIdentityRepairEvent(f.ctx, defaultLibraryID, event); err != nil {
			t.Fatalf("undo %s: %v", event, err)
		}
	}
	if f.holder("theporndb:moving") != f.entity || f.holder("theporndb:dana-moving") != "p-dana" ||
		len(f.scenes(f.entity)) != 3 || len(f.scenes("p-dana")) != 3 {
		t.Fatal("undo did not restore the IDs and credits")
	}
	for _, part := range ChangedPerformerIdentityInputs(before, repairInputsForTest(f)) {
		if part != "corrections" && part != "scene casts" {
			t.Errorf("apply and undo changed %s", part)
		}
	}
}

// A new action is held back, and so is the approved action planned on the same records after it;
// the held-back preview holds exactly those two, and approving it applies them next time, the
// actions applied before counting as dropped.
func TestApprovedRepairHoldsBackANewActionWithTheApprovedActionsLinkedToIt(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
	preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	rehome, stale := repairPosition(t, preview, "rehome", "p-dana"), repairPosition(t, preview, "stale_credit", "p-dana")
	approved := approvedWithout(preview, rehome)
	if !approved.Valid() || len(approved.Actions) != 3 {
		t.Fatalf("approved = %+v", approved)
	}
	driftRepairInputs(f)
	result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
	if err != nil {
		t.Fatal(err)
	}
	if want := (PerformerRepairApprovedCounts{Approved: 3, Fresh: 4, Matched: 3, Applied: 2, HeldBack: 2}); result.Counts != want {
		t.Fatalf("counts = %+v, want %+v", result.Counts, want)
	}
	if len(result.HeldBack) != 2 {
		t.Fatalf("held back = %+v", result.HeldBack)
	}
	for _, item := range result.HeldBack {
		switch item.Index {
		case rehome:
			if item.Reason != PerformerRepairNotApproved || item.Approved != "" {
				t.Errorf("new action held back as %+v", item)
			}
		case stale:
			if item.Reason != PerformerRepairLinkedToHeldBack || !slices.Equal(item.BlockedBy, []int{rehome}) ||
				item.Approved != approved.Digest || item.Detail == "" {
				t.Errorf("dependent action held back as %+v", item)
			}
		default:
			t.Errorf("held back %+v", item)
		}
	}
	if f.holder("theporndb:dana-moving") != "p-dana" || len(f.scenes("p-dana")) != 3 {
		t.Fatal("a held-back action was applied")
	}
	if f.holder("theporndb:moving") != "right" || len(f.scenes(f.entity)) != 0 {
		t.Fatal("the unrelated approved actions were not applied")
	}
	held := result.HeldBackPreview
	if !held.Valid() || held.Version != performerRepairVersion || held.LibraryID != defaultLibraryID ||
		!slices.Equal(repairKeys(t, held.Actions), repairKeys(t, []PerformerRepairAction{preview.Actions[rehome], preview.Actions[stale]})) {
		t.Fatalf("held-back preview = %+v", held)
	}
	var decoded PerformerIdentityRepairPreview
	if err := json.Unmarshal(mustMetadataJSON(held), &decoded); err != nil || !decoded.Valid() {
		t.Fatalf("held-back preview read back: %v", err)
	}
	// Its inputs are the fresh plan's, so the exact apply refuses it once anything was applied.
	var changed *PerformerIdentityInputsChangedError
	if _, err := maintenance.ApplyRepair(f.ctx, held); !errors.As(err, &changed) {
		t.Fatalf("the exact apply accepted the held-back preview: %v", err)
	}
	next, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved, decoded})
	if err != nil {
		t.Fatal(err)
	}
	if want := (PerformerRepairApprovedCounts{Approved: 4, Fresh: 2, Matched: 2, Applied: 2, Dropped: 2}); next.Counts != want ||
		!slices.Equal(next.ApprovedDigests, []string{approved.Digest, decoded.Digest}) {
		t.Fatalf("second run = %+v, want counts %+v", next, want)
	}
	if f.holder("theporndb:dana-moving") != "dana-right" || len(f.scenes("p-dana")) != 0 {
		t.Fatal("the approved held-back actions were not applied")
	}
}

// A provider ID the pair's record gained since the review is a new re-home of the same pair: it is
// held back. The approved re-home of that pair now moves other credits (the scenes name both IDs,
// and one re-home moves them), so it changed in substance and is held back as not approved too,
// its approved version dropped; the approved stale credit after them waits with them.
func TestApprovedRepairHoldsBackTheApprovedActionsOfAPairThatGainedAMove(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
	approved, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	at := f.now()
	f.sql(`INSERT INTO catalog_entity_aliases (library_id,namespace,external_id,entity_id,created_at)
		VALUES (?,'theporndb','dana-moving-2','p-dana',?)`, defaultLibraryID, at)
	for field, value := range map[string]string{"external_alias": `{"namespace":"theporndb","externalId":"dana-moving-2"}`,
		"name": `"Dana"`, "disambiguation": `""`} {
		f.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
			VALUES (?,'p-dana',?,?,'theporndb','1','{"externalId":"dana-moving-2"}',1,100,?,?)`, "c-dana-moving-2-"+field, field, value, at, at)
	}
	f.sql(`UPDATE scene_provider_metadata_claims SET value_json = ?
		WHERE id IN ('sc-dana-rehome-scene-a-theporndb', 'sc-dana-rehome-scene-b-theporndb')`,
		`[{"performer":{"id":"dana-moving","namespace":"theporndb"}},{"performer":{"id":"dana-moving-2","namespace":"theporndb"}}]`)
	result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
	if err != nil {
		t.Fatal(err)
	}
	var held []string
	var causes []int
	for _, item := range result.HeldBack {
		moves := map[bool]string{true: "dana-moving-2", false: "dana-moving"}[strings.Contains(item.Key, `["theporndb","dana-moving-2"]`)]
		if item.Kind == "stale_credit" {
			moves = "none"
		}
		held = append(held, item.Kind+" "+moves+" "+item.Reason)
		if item.Reason == PerformerRepairNotApproved {
			causes = append(causes, item.Index)
		}
	}
	slices.Sort(held)
	want := []string{
		"rehome dana-moving " + PerformerRepairNotApproved,
		"rehome dana-moving-2 " + PerformerRepairNotApproved,
		"stale_credit none " + PerformerRepairLinkedToHeldBack,
	}
	if !slices.Equal(held, want) || result.Counts.Applied != 2 || len(result.Dropped) != 1 || result.Dropped[0].Kind != "rehome" {
		t.Fatalf("held back %v, applied %+v, dropped %+v", held, result.Applied, result.Dropped)
	}
	for _, item := range result.HeldBack {
		if item.Reason == PerformerRepairLinkedToHeldBack && !slices.Equal(item.BlockedBy, causes) {
			t.Errorf("%s blocked by %v, want %v", item.Key, item.BlockedBy, causes)
		}
	}
	if f.holder("theporndb:dana-moving") != "p-dana" || f.holder("theporndb:dana-moving-2") != "p-dana" ||
		len(f.scenes("p-dana")) != 3 || f.holder("theporndb:moving") != "right" {
		t.Fatal("a held-back action was applied, or the unrelated pair was not")
	}
}

// resealedPreview is preview changed by change, with its digest made again: an approved preview
// whose action is not the fresh plan's.
func resealedPreview(preview PerformerIdentityRepairPreview, change func(*PerformerIdentityRepairPreview)) PerformerIdentityRepairPreview {
	var copied PerformerIdentityRepairPreview
	_ = json.Unmarshal(mustMetadataJSON(preview), &copied)
	change(&copied)
	copied.Digest = copied.checksum()
	return copied
}

// An action that changed in substance since its review (the same pair, but other provider IDs or
// other scenes) is held back as not approved, and the approved version is dropped.
func TestApprovedRepairHoldsBackAChangedAction(t *testing.T) {
	t.Parallel()
	t.Run("other provider IDs", func(t *testing.T) {
		f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
		preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
		if err != nil {
			t.Fatal(err)
		}
		rehome := repairPosition(t, preview, "rehome", "p-dana")
		approved := resealedPreview(preview, func(p *PerformerIdentityRepairPreview) {
			p.Actions[rehome].Correction.Aliases = append(p.Actions[rehome].Correction.Aliases,
				catalogMergeAlias{Namespace: "theporndb", ExternalID: "dana-moving-2"})
		})
		result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Dropped) != 1 || result.Dropped[0].Index != rehome || !strings.Contains(result.Dropped[0].Key, "dana-moving-2") {
			t.Fatalf("dropped = %+v", result.Dropped)
		}
		reasons := map[int]string{}
		for _, item := range result.HeldBack {
			reasons[item.Index] = item.Reason
		}
		stale := repairPosition(t, preview, "stale_credit", "p-dana")
		if len(reasons) != 2 || reasons[rehome] != PerformerRepairNotApproved || reasons[stale] != PerformerRepairLinkedToHeldBack ||
			result.Counts.Applied != 2 {
			t.Fatalf("held back %v, applied %+v", reasons, result.Applied)
		}
		if f.holder("theporndb:dana-moving") != "p-dana" || f.holder("theporndb:moving") != "right" {
			t.Fatal("the changed action was applied, or the unrelated pair was not")
		}
	})
	t.Run("other scenes", func(t *testing.T) {
		f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
			aidaSceneCredits(f, true, false)
			if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
				t.Fatal(err)
			}
			f.sql(`DELETE FROM catalog_manual_relationship_authority WHERE target_id = 'foot-massage'`)
		})
		preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
		if err != nil || len(preview.Actions) != 1 || preview.Actions[0].Kind != performerSceneCreditFold {
			t.Fatalf("preview = %+v, %v", preview, err)
		}
		approved := resealedPreview(preview, func(p *PerformerIdentityRepairPreview) {
			c := p.Actions[0].Correction
			c.Agreeing = append(c.Agreeing, performerRehomeScene{SceneID: "casual-three-way"})
		})
		before := repairInputsForTest(f)
		result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
		if err != nil {
			t.Fatal(err)
		}
		if want := (PerformerRepairApprovedCounts{Approved: 1, Fresh: 1, HeldBack: 1, Dropped: 1}); result.Counts != want ||
			result.HeldBack[0].Reason != PerformerRepairNotApproved {
			t.Fatalf("approved apply = %+v", result)
		}
		if changed := ChangedPerformerIdentityInputs(before, repairInputsForTest(f)); len(changed) != 0 {
			t.Fatalf("the changed fold was applied: %v", changed)
		}
		// Approving the fresh fold, from the held-back preview, applies it.
		next, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{result.HeldBackPreview})
		if err != nil || next.Counts.Applied != 1 || len(next.Applied[0].EventIDs) != 1 {
			t.Fatalf("approved held-back fold = %+v, %v", next, err)
		}
		assertAidaSceneCredits(t, f)
	})
}

// Approved actions the library no longer needs are reported as dropped; the rest apply.
func TestApprovedRepairDropsApprovedActionsThatAreGone(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
	approved, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	// Someone removed Corinne's stale credit by hand.
	f.sql(`DELETE FROM scene_entity_relationships WHERE scene_id = 'stale-only' AND entity_id = ?`, f.entity)
	result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
	if err != nil {
		t.Fatal(err)
	}
	stale := repairPosition(t, approved, "stale_credit", f.entity)
	if want := (PerformerRepairApprovedCounts{Approved: 4, Fresh: 3, Matched: 3, Applied: 3, Dropped: 1}); result.Counts != want ||
		result.Dropped[0].Index != stale || result.Dropped[0].Kind != "stale_credit" {
		t.Fatalf("approved apply = %+v", result)
	}
	if f.holder("theporndb:moving") != "right" || f.holder("theporndb:dana-moving") != "dana-right" {
		t.Fatal("the approved actions were not applied")
	}
}

// When no fresh action is approved, nothing is applied, and every fresh action is held back.
func TestApprovedRepairAppliesNothingWhenNothingMatches(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
	preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	gone := preview.Actions[0]
	correction := *gone.Correction
	correction.SourceID = "p-merged-away"
	gone.Correction = &correction
	approved := performerRepairSubset(PerformerIdentityRepairPreview{Version: preview.Version, LibraryID: preview.LibraryID,
		Inputs: preview.Inputs, Actions: []PerformerRepairAction{gone}}, []int{0})
	before := repairInputsForTest(f)
	result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
	if err != nil {
		t.Fatal(err)
	}
	if want := (PerformerRepairApprovedCounts{Approved: 1, Fresh: 4, HeldBack: 4, Dropped: 1}); result.Counts != want ||
		result.AppliedDigest != "" || len(result.EventIDs) != 0 || len(result.HeldBackPreview.Actions) != 4 {
		t.Fatalf("approved apply = %+v", result)
	}
	for _, item := range result.HeldBack {
		if item.Reason != PerformerRepairNotApproved {
			t.Errorf("held back %+v", item)
		}
	}
	if changed := ChangedPerformerIdentityInputs(before, repairInputsForTest(f)); len(changed) != 0 {
		t.Fatalf("applying nothing changed %v", changed)
	}
}

// A preview the exact apply would refuse is refused before anything is planned or changed.
func TestApprovedRepairRefusesPreviewsTheApplyWouldRefuse(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
	preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	resealed := func(change func(*PerformerIdentityRepairPreview)) PerformerIdentityRepairPreview {
		return resealedPreview(preview, change)
	}
	tampered := resealed(func(*PerformerIdentityRepairPreview) {})
	tampered.Actions = tampered.Actions[1:]
	unknown := resealed(func(p *PerformerIdentityRepairPreview) { p.Actions[0].Kind = "rename" })
	twice := resealed(func(p *PerformerIdentityRepairPreview) { p.Actions = append(p.Actions, p.Actions[0]) })
	before := repairInputsForTest(f)
	for name, test := range map[string]struct {
		approved []PerformerIdentityRepairPreview
		want     string
	}{
		"none":            {nil, "no approved"},
		"version 4":       {[]PerformerIdentityRepairPreview{resealed(func(p *PerformerIdentityRepairPreview) { p.Version = 4 })}, "version 4"},
		"digest":          {[]PerformerIdentityRepairPreview{preview, tampered}, "approved preview 2 does not match its digest"},
		"no inputs":       {[]PerformerIdentityRepairPreview{resealed(func(p *PerformerIdentityRepairPreview) { p.Inputs = "" })}, "digest or has no inputs"},
		"another library": {[]PerformerIdentityRepairPreview{resealed(func(p *PerformerIdentityRepairPreview) { p.LibraryID = "other" })}, "another library"},
		"unknown kind":    {[]PerformerIdentityRepairPreview{unknown}, "unknown performer identity repair action"},
		"same substance":  {[]PerformerIdentityRepairPreview{twice}, "same substance"},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, test.approved)
			if err == nil || !strings.Contains(err.Error(), test.want) || result.FreshDigest != "" || len(result.Applied) != 0 {
				t.Fatalf("ApplyApprovedRepair = %+v, %v; want an error with %q", result, err, test.want)
			}
		})
	}
	if changed := ChangedPerformerIdentityInputs(before, repairInputsForTest(f)); len(changed) != 0 {
		t.Fatalf("a refused apply changed %v", changed)
	}
}

// The rehearsal applies the actions to apply in a transaction it rolls back and finds the first
// whose own checks fail; the selection then holds back that action's whole group.
func TestApprovedRepairRehearsalFindsAnActionWhoseChecksFail(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
	fresh, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := SelectApprovedPerformerRepairActions(fresh, []PerformerIdentityRepairPreview{fresh})
	if err != nil || len(selection.Apply) != 4 {
		t.Fatalf("selection = %+v, %v", selection, err)
	}
	before := repairInputsForTest(f)
	if failed, failure, err := maintenance.rehearsePerformerRepairActions(f.ctx, fresh, selection.batches()); failed != -1 || failure != nil || err != nil {
		t.Fatalf("rehearsal of the plan = %d, %v, %v", failed, failure, err)
	}
	// Corinne's stale credit as if planned on a credit another action should have changed first.
	stale := repairPosition(t, fresh, "stale_credit", f.entity)
	correction := *fresh.Actions[stale].Correction
	correction.Credits = slices.Clone(correction.Credits)
	position := 7
	correction.Credits[0].Before.Position = &position
	fresh.Actions[stale].Correction = &correction
	failed, failure, err := maintenance.rehearsePerformerRepairActions(f.ctx, fresh, selection.batches())
	if err != nil || failed != stale || failure == nil || !strings.Contains(failure.Error(), "changed since preview") {
		t.Fatalf("rehearsal = %d, %v, %v", failed, failure, err)
	}
	if changed := ChangedPerformerIdentityInputs(before, repairInputsForTest(f)); len(changed) != 0 {
		t.Fatalf("the rehearsal changed %v", changed)
	}
	selection.holdGroup(failed, PerformerRepairRehearsalFailed, failure.Error())
	rehome := repairPosition(t, fresh, "rehome", f.entity)
	committed := map[int][]string{}
	for _, position := range selection.Apply {
		committed[position] = []string{}
	}
	result := selection.result(fresh, committed)
	if slices.Contains(selection.Apply, stale) || slices.Contains(selection.Apply, rehome) || len(selection.Apply) != 2 ||
		len(result.HeldBack) != 2 {
		t.Fatalf("after the failed rehearsal: apply %v, held back %+v", selection.Apply, result.HeldBack)
	}
	for _, item := range result.HeldBack {
		if item.Index == stale && item.Reason != PerformerRepairRehearsalFailed ||
			item.Index == rehome && (item.Reason != PerformerRepairLinkedToHeldBack || !slices.Equal(item.BlockedBy, []int{stale})) {
			t.Errorf("held back %+v", item)
		}
	}
}

// The dependency rule's links, on a made-up plan.
func TestPerformerRepairGroupsLinkActionsByRecordsIDsCardsAndProposalEvidence(t *testing.T) {
	t.Parallel()
	credit := func(scene, entity string) []performerCreditChange {
		position := 0
		return []performerCreditChange{{SceneID: scene, EntityID: entity, Before: performerCreditState{Position: &position}}}
	}
	correction := func(kind, source, destination string, change func(*PerformerIdentityCorrection)) PerformerRepairAction {
		c := PerformerIdentityCorrection{SourceID: source, DestinationID: destination}
		if change != nil {
			change(&c)
		}
		return PerformerRepairAction{Kind: kind, Correction: &c}
	}
	detach := func(entity, created, review string) PerformerRepairAction {
		split := &PerformerRepairSplit{Plan: PerformerSplitPlan{EntityID: entity}, NewEntities: []string{created}}
		if review != "" {
			split.NameOnlyReviews = []PerformerNameOnlyReview{{NewEntityID: created, ExistingEntityID: review}}
		}
		return PerformerRepairAction{Kind: performerNameOnlyDetach, Split: split}
	}
	actions := []PerformerRepairAction{
		0: correction("rehome", "a", "b", func(c *PerformerIdentityCorrection) { c.Credits = credit("s1", "a") }),
		1: correction(performerSceneCreditFold, "c", "d", func(c *PerformerIdentityCorrection) { c.Credits = credit("s1", "c") }),
		2: correction("stale_credit", "b", "e", nil),
		// A proposal citing scene s1 links to both actions changing credits there.
		3: {Kind: "rehome_proposal", Proposals: []PerformerIdentityCorrection{{SourceID: "f", DestinationID: "g",
			Agreeing: []performerRehomeScene{{SceneID: "s1"}}}}},
		// One-word detachments suggest reviews against each other's new records: the earlier
		// depends on the later.
		4: detach("h", "new-1", "new-2"),
		5: detach("j", "new-2", ""),
		6: correction("rehome", "k", "l", func(c *PerformerIdentityCorrection) {
			c.Aliases = []catalogMergeAlias{{Namespace: "theporndb", ExternalID: "y"}}
		}),
		7: {Kind: "rehome_proposal", Proposals: []PerformerIdentityCorrection{{SourceID: "m", DestinationID: "n",
			Aliases: []catalogMergeAlias{{Namespace: "theporndb", ExternalID: "y"}}}}},
		8: correction(performerSceneCreditFold, "p", "q", func(c *PerformerIdentityCorrection) { c.ClosedProposals = []string{"card-1"} }),
		9: correction(performerSceneCreditFold, "r", "s", func(c *PerformerIdentityCorrection) { c.ClosedProposals = []string{"card-1"} }),
		// Changing credits of different records on the same scene does not link: each checks
		// its own credits.
		10: correction(performerSceneCreditFold, "t", "u", func(c *PerformerIdentityCorrection) { c.Credits = credit("s9", "t") }),
		11: correction(performerSceneCreditFold, "v", "w", func(c *PerformerIdentityCorrection) { c.Credits = credit("s9", "v") }),
	}
	want := []int{0, 0, 0, 0, 4, 4, 6, 6, 8, 8, 10, 11}
	if groups := performerRepairGroups(actions); !slices.Equal(groups, want) {
		t.Fatalf("groups = %v, want %v", groups, want)
	}
}

// An action's substance leaves out what every preview makes again (claim IDs, new records' IDs,
// ownership times) and keeps what the action writes or was planned on.
func TestPerformerRepairKeyComparesSubstance(t *testing.T) {
	t.Parallel()
	position := func(n int) *int { return &n }
	credit := func(scene, entity string, before, after *int, owners ...string) performerCreditChange {
		change := performerCreditChange{SceneID: scene, EntityID: entity, Before: performerCreditState{Position: before},
			After: performerCreditState{Position: after}}
		for _, owner := range owners {
			change.Before.Owners = append(change.Before.Owners, performerCreditOwner{ProviderID: owner, CreatedAt: "t1", Active: true})
			change.After.Owners = append(change.After.Owners, performerCreditOwner{ProviderID: owner, CreatedAt: "t1", Active: true})
		}
		return change
	}
	correction := func(kind string, change func(*PerformerIdentityCorrection)) PerformerRepairAction {
		c := PerformerIdentityCorrection{SourceID: "a", DestinationID: "b", ClosedProposals: []string{"card-2", "card-1"},
			Claims: []string{"claim-1"}}
		change(&c)
		return PerformerRepairAction{Kind: kind, Correction: &c}
	}
	fold := func(scenes []string, claim string) PerformerRepairAction {
		return correction(performerSceneCreditFold, func(c *PerformerIdentityCorrection) {
			for _, scene := range scenes {
				c.Agreeing = append(c.Agreeing, performerRehomeScene{SceneID: scene, ClaimIDs: []string{claim}})
			}
		})
	}
	// A re-home moving IDs, given as namespace and external ID, with credits on scenes.
	rehome := func(retire bool, ids [][2]string, scenes ...string) PerformerRepairAction {
		return correction("rehome", func(c *PerformerIdentityCorrection) {
			c.RetireSource, c.Claims = retire, []string{"claim-" + ids[0][1]}
			for _, id := range ids {
				c.Aliases = append(c.Aliases, catalogMergeAlias{Namespace: id[0], ExternalID: id[1]})
			}
			for _, scene := range scenes {
				c.Credits = append(c.Credits, credit(scene, "a", position(0), nil, "provider-s"))
			}
		})
	}
	tpdb := func(ids ...string) [][2]string {
		var out [][2]string
		for _, id := range ids {
			out = append(out, [2]string{"theporndb", id})
		}
		return out
	}
	stale := func(scene, claim string) PerformerRepairAction {
		return correction("stale_credit", func(c *PerformerIdentityCorrection) {
			c.Agreeing = []performerRehomeScene{{SceneID: scene, ClaimIDs: []string{claim}}}
			c.Credits = []performerCreditChange{credit(scene, "a", position(0), nil, "provider-s")}
		})
	}
	proposal := func(namespace string, scenes ...string) PerformerRepairAction {
		c := PerformerIdentityCorrection{SourceID: "a", DestinationID: "b", Proposal: "majority",
			Aliases: []catalogMergeAlias{{Namespace: namespace, ExternalID: "abc"}}}
		for _, scene := range scenes {
			c.Agreeing = append(c.Agreeing, performerRehomeScene{SceneID: scene, ClaimIDs: []string{"claim-" + scene}})
		}
		return PerformerRepairAction{Kind: "rehome_proposal", Proposals: []PerformerIdentityCorrection{c}}
	}
	// A split of record a into the keeper (stashdb:1) and a new record (theporndb:2) on scenes,
	// whose new record's ID is created; change alters the result.
	split := func(kind, created string, change func(*PerformerRepairSplit), scenes ...string) PerformerRepairAction {
		repair := &PerformerRepairSplit{NewEntities: []string{created},
			Plan: PerformerSplitPlan{EntityID: "a", Groups: []PerformerSplitGroup{{Name: "Ana", Keeps: true, IDs: []string{"stashdb:1"}},
				{Name: "Ana", IDs: []string{"theporndb:2"}, Scenes: scenes}}}}
		for _, scene := range scenes {
			repair.Credits = append(repair.Credits, credit(scene, "a", position(0), nil, "provider-s"),
				credit(scene, created, nil, position(0), "provider-t"))
		}
		if change != nil {
			change(repair)
		}
		return PerformerRepairAction{Kind: kind, Split: repair}
	}
	evidence := func(scenes ...string) func(*PerformerRepairSplit) {
		return func(repair *PerformerRepairSplit) {
			id := performerStaleID{Namespace: "theporndb", ExternalID: "old", CreatedAt: "t1"}
			for _, scene := range scenes {
				id.Evidence = append(id.Evidence, performerRehomeScene{SceneID: scene, ClaimIDs: []string{"claim-" + scene}})
			}
			repair.Plan.StaleIDs = []performerStaleID{id}
		}
	}
	ambiguous := func(unmatched int, people ...string) PerformerRepairAction {
		return PerformerRepairAction{Kind: "split_proposal", Split: &PerformerRepairSplit{
			Plan: PerformerSplitPlan{EntityID: "a", Ambiguous: true, Unmatched: unmatched}, ProposedPeople: people}}
	}
	review := func(created, existing string) func(*PerformerRepairSplit) {
		return func(repair *PerformerRepairSplit) {
			repair.NameOnlyReviews = []PerformerNameOnlyReview{{NewEntityID: created, ExistingEntityID: existing,
				SharedNetworks: []PerformerRepairStudio{{ID: "network-1", Name: "Network"}}}}
		}
	}
	key := func(action PerformerRepairAction) string {
		key, err := performerRepairKey(action)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	for name, pair := range map[string][2]PerformerRepairAction{
		"fold claim IDs and scene order": {fold([]string{"s1", "s2"}, "claim-1"), fold([]string{"s2", "s1"}, "claim-2")},
		"rehome claims and ID order":     {rehome(false, tpdb("x", "y"), "s1"), rehome(false, tpdb("y", "x"), "s1")},
		"stale credit claim IDs":         {stale("s1", "claim-1"), stale("s1", "claim-2")},
		"proposal claim IDs":             {proposal("theporndb", "s1"), proposal("theporndb", "s1")},
		"split new record IDs":           {split("split", "new-1", nil, "s1", "s2"), split("split", "new-2", nil, "s2", "s1")},
		"detach new record IDs":          {split(performerNameOnlyDetach, "new-1", nil, "s1"), split(performerNameOnlyDetach, "new-2", nil, "s1")},
		"stale ID claim IDs": {split("detach_stale_ids", "new-1", evidence("s1")),
			split("detach_stale_ids", "new-2", func(r *PerformerRepairSplit) {
				evidence("s1")(r)
				r.Plan.StaleIDs[0].Evidence[0].ClaimIDs = []string{"claim-other"}
			})},
		"review of a new record": {split(performerNameOnlyDetach, "new-1", review("new-1", "p-x"), "s1"),
			split(performerNameOnlyDetach, "new-2", review("new-2", "p-x"), "s1")},
		"ownership times": {split("split", "new-1", nil, "s1"), split("split", "new-1", func(r *PerformerRepairSplit) {
			r.Credits[0].Before.Owners[0].CreatedAt = "t2"
		}, "s1")},
	} {
		if key(pair[0]) != key(pair[1]) {
			t.Errorf("%s: %s != %s", name, key(pair[0]), key(pair[1]))
		}
	}
	for name, pair := range map[string][2]PerformerRepairAction{
		"fold scenes":   {fold([]string{"s1", "s2"}, "c"), fold([]string{"s1"}, "c")},
		"rehome IDs":    {rehome(false, tpdb("x"), "s1"), rehome(false, tpdb("x", "y"), "s1")},
		"rehome retire": {rehome(false, tpdb("x"), "s1"), rehome(true, tpdb("x"), "s1")},
		// The same external ID in another provider's namespace is another ID.
		"rehome namespace": {rehome(false, [][2]string{{"stashdb", "abc"}}, "s1"), rehome(false, [][2]string{{"theporndb", "abc"}}, "s1")},
		// A namespace may hold colons: the pair is not joined.
		"rehome namespace with colons": {rehome(false, [][2]string{{"stash-box:x", "y:z"}}, "s1"),
			rehome(false, [][2]string{{"stash-box:x:y", "z"}}, "s1")},
		"rehome credit scenes":     {rehome(false, tpdb("x"), "s1"), rehome(false, tpdb("x"), "s1", "s2")},
		"stale credit scene":       {stale("s1", "c"), stale("s2", "c")},
		"proposal namespace":       {proposal("stashdb", "s1"), proposal("theporndb", "s1")},
		"proposal evidence":        {proposal("theporndb", "s1"), proposal("theporndb", "s1", "s2")},
		"detach scenes":            {split(performerNameOnlyDetach, "new-1", nil, "s1"), split(performerNameOnlyDetach, "new-1", nil, "s1", "s3")},
		"stale ID evidence":        {split("detach_stale_ids", "new-1", evidence("s1")), split("detach_stale_ids", "new-1", evidence("s1", "s2"))},
		"split unmatched":          {split("split", "new-1", nil, "s1"), split("split", "new-1", func(r *PerformerRepairSplit) { r.Plan.Unmatched = 1 }, "s1")},
		"split proposal people":    {ambiguous(0, "stashdb-1", "stashdb-2"), ambiguous(0, "stashdb-1", "stashdb-2", "stashdb-3")},
		"split proposal unmatched": {ambiguous(0, "stashdb-1", "stashdb-2"), ambiguous(1, "stashdb-1", "stashdb-2")},
		"split credit position": {split("split", "new-1", nil, "s1"), split("split", "new-1", func(r *PerformerRepairSplit) {
			r.Credits[1].After.Position = position(3)
		}, "s1")},
		"split credit owners": {split("split", "new-1", nil, "s1"), split("split", "new-1", func(r *PerformerRepairSplit) {
			r.Credits[1].After.Owners = append(r.Credits[1].After.Owners, performerCreditOwner{ProviderID: "provider-u", Active: true})
		}, "s1")},
		// A credit moved to the record split keeps, not to its new record.
		"split credit record": {split("split", "new-1", nil, "s1"), split("split", "new-1", func(r *PerformerRepairSplit) {
			r.Credits[1].EntityID = "a"
		}, "s1")},
		"review of another record": {split(performerNameOnlyDetach, "new-1", review("new-1", "p-x"), "s1"),
			split(performerNameOnlyDetach, "new-1", review("new-1", "p-y"), "s1")},
	} {
		if key(pair[0]) == key(pair[1]) {
			t.Errorf("%s: both %s", name, key(pair[0]))
		}
	}
	// A key reads as nested lists, a provider ID as its pair.
	if got := key(rehome(false, [][2]string{{"stash-box:x", "abc"}})); got != `["rehome",["a","b",[["stash-box:x","abc"]],[],false,"","",false,false,"",["card-1","card-2"],[],[],[],[],[],[],[],"",[],null]]` {
		t.Errorf("rehome key = %s", got)
	}
	if _, err := performerRepairKey(PerformerRepairAction{Kind: "rename"}); err == nil {
		t.Error("an unknown kind has a key")
	}
}

// staleCreditScene gives the pair of source (approvedRepairPair's, with prefix) one more stale
// credit, on scene.
func staleCreditScene(f *splitFixture, source, prefix, scene string) {
	f.t.Helper()
	saved := f.entity
	f.entity = source
	defer func() { f.entity = saved }()
	f.scene(scene, false, "stashdb:"+prefix+"right-id")
	f.sql(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,1)`, scene, prefix+"right")
	f.sql(`INSERT INTO metadata_provider_relationship_ownership
		(provider_id,target_kind,target_id,entity_id,active,created_at) VALUES (?, ?, ?, ?, TRUE, ?)`,
		f.providers["stashdb"], sceneLinkTarget, scene, source, f.now())
}

// staleCreditPositions are the plan's stale credit positions from source, by scene.
func staleCreditPositions(t *testing.T, preview PerformerIdentityRepairPreview, source string) map[string]int {
	t.Helper()
	positions := map[string]int{}
	for i, action := range preview.Actions {
		if action.Kind == "stale_credit" && action.Correction.SourceID == source {
			positions[action.Correction.Agreeing[0].SceneID] = i
		}
	}
	return positions
}

// One pair's stale credits on two scenes are two actions: approved together, both apply; a scene
// the review did not see is held back, with the rest of its pair.
func TestApprovedRepairTellsAPairsStaleCreditsApartByScene(t *testing.T) {
	t.Parallel()
	setup := func(f *splitFixture) {
		twoRepairPairs(f)
		staleCreditScene(f, "p-dana", "dana-", "dana-stale-two")
	}
	t.Run("both approved", func(t *testing.T) {
		f, maintenance, _ := maintenanceFixture(t, setup)
		approved, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
		if err != nil {
			t.Fatal(err)
		}
		if stale := staleCreditPositions(t, approved, "p-dana"); len(stale) != 2 {
			t.Fatalf("stale credits = %v in %+v", stale, approved.Actions)
		}
		driftRepairInputs(f)
		result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
		if err != nil {
			t.Fatal(err)
		}
		if want := (PerformerRepairApprovedCounts{Approved: 5, Fresh: 5, Matched: 5, Applied: 5}); result.Counts != want {
			t.Fatalf("approved apply = %+v", result)
		}
		if len(f.scenes("p-dana")) != 0 || len(f.scenes(f.entity)) != 0 {
			t.Fatal("the stale credits were not removed")
		}
	})
	t.Run("a scene not approved", func(t *testing.T) {
		f, maintenance, _ := maintenanceFixture(t, setup)
		preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
		if err != nil {
			t.Fatal(err)
		}
		stale := staleCreditPositions(t, preview, "p-dana")
		approved := approvedWithout(preview, stale["dana-stale-two"])
		result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
		if err != nil {
			t.Fatal(err)
		}
		reasons := map[int]string{}
		for _, item := range result.HeldBack {
			reasons[item.Index] = item.Reason
		}
		if reasons[stale["dana-stale-two"]] != PerformerRepairNotApproved || reasons[stale["dana-stale-only"]] != PerformerRepairLinkedToHeldBack ||
			len(reasons) != 3 || result.Counts.Applied != 2 {
			t.Fatalf("held back %v, applied %+v", reasons, result.Applied)
		}
		if len(f.scenes("p-dana")) != 4 || len(f.scenes(f.entity)) != 0 {
			t.Fatal("a held-back stale credit was applied, or the other pair was not")
		}
	})
	t.Run("a changed scene", func(t *testing.T) {
		f, maintenance, _ := maintenanceFixture(t, setup)
		preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
		if err != nil {
			t.Fatal(err)
		}
		two := staleCreditPositions(t, preview, "p-dana")["dana-stale-two"]
		approved := resealedPreview(preview, func(p *PerformerIdentityRepairPreview) {
			c := p.Actions[two].Correction
			c.Agreeing[0].SceneID, c.Credits[0].SceneID = "dana-stale-elsewhere", "dana-stale-elsewhere"
		})
		result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
		if err != nil {
			t.Fatal(err)
		}
		if len(result.Dropped) != 1 || result.Dropped[0].Index != two || result.Counts.HeldBack != 3 || len(f.scenes("p-dana")) != 4 {
			t.Fatalf("approved apply = %+v", result)
		}
	})
}

// A re-home approved for another provider's ID of the same external ID, or for credits on other
// scenes, is not the fresh re-home.
func TestApprovedRepairHoldsBackARehomeOfAnotherNamespaceOrOtherCredits(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*PerformerIdentityCorrection){
		"another namespace": func(c *PerformerIdentityCorrection) {
			for i := range c.Aliases {
				c.Aliases[i].Namespace = "stashdb"
			}
		},
		"a credit scene fewer": func(c *PerformerIdentityCorrection) {
			kept := c.Credits[:0]
			for _, credit := range c.Credits {
				if credit.SceneID != "dana-rehome-scene-b" {
					kept = append(kept, credit)
				}
			}
			c.Credits = kept
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
			preview, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
			if err != nil {
				t.Fatal(err)
			}
			rehome := repairPosition(t, preview, "rehome", "p-dana")
			before := len(preview.Actions[rehome].Correction.Credits)
			approved := resealedPreview(preview, func(p *PerformerIdentityRepairPreview) { change(p.Actions[rehome].Correction) })
			if name == "a credit scene fewer" && len(approved.Actions[rehome].Correction.Credits) == before {
				t.Fatalf("the re-home has no credit on dana-rehome-scene-b: %+v", preview.Actions[rehome].Correction.Credits)
			}
			result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
			if err != nil {
				t.Fatal(err)
			}
			reasons := map[int]string{}
			for _, item := range result.HeldBack {
				reasons[item.Index] = item.Reason
			}
			if len(result.Dropped) != 1 || reasons[rehome] != PerformerRepairNotApproved || len(reasons) != 2 || result.Counts.Applied != 2 {
				t.Fatalf("held back %v, dropped %+v", reasons, result.Dropped)
			}
			if f.holder("theporndb:dana-moving") != "p-dana" || f.holder("theporndb:moving") != "right" {
				t.Fatal("the changed re-home was applied, or the other pair was not")
			}
		})
	}
}

// repairActionInDB reports whether a re-home or stale credit of approvedRepairPair's pairs is in
// the library: its moving ID moved, or its stale credit removed.
func repairActionInDB(t *testing.T, f *splitFixture, action PerformerRepairAction) bool {
	t.Helper()
	c := action.Correction
	switch action.Kind {
	case "rehome":
		return f.holder(c.Aliases[0].Namespace+":"+c.Aliases[0].ExternalID) == c.DestinationID
	case "stale_credit":
		return !slices.Contains(f.scenes(c.SourceID), c.Agreeing[0].SceneID)
	}
	t.Fatalf("unexpected action %+v", action)
	return false
}

// assertApplyFailureReport checks a stopped apply's report against the library: the applied
// actions are exactly those in it, each other approved action is held back as apply_failed with
// the failure, and the held-back preview holds exactly those.
func assertApplyFailureReport(t *testing.T, f *splitFixture, fresh PerformerIdentityRepairPreview,
	result PerformerRepairApprovedResult, failure error, wantApplied int) {
	t.Helper()
	if result.Counts.Applied != wantApplied || len(result.Applied) != wantApplied ||
		result.Counts.HeldBack != len(fresh.Actions)-wantApplied {
		t.Fatalf("counts = %+v", result.Counts)
	}
	var events []string
	for _, item := range result.Applied {
		if !repairActionInDB(t, f, fresh.Actions[item.Index]) || len(item.EventIDs) != 1 {
			t.Errorf("reported as applied but not in the library: %+v", item)
		}
		events = append(events, item.EventIDs...)
	}
	if !slices.Equal(events, result.EventIDs) {
		t.Errorf("per-action events %v, all events %v", events, result.EventIDs)
	}
	var held []PerformerRepairAction
	for _, item := range result.HeldBack {
		if repairActionInDB(t, f, fresh.Actions[item.Index]) {
			t.Errorf("held back but in the library: %+v", item)
		}
		if item.Reason != PerformerRepairApplyFailed || item.Detail != failure.Error() || item.Approved == "" {
			t.Errorf("held back as %+v", item)
		}
		held = append(held, fresh.Actions[item.Index])
	}
	preview := result.HeldBackPreview
	if !preview.Valid() || len(held) == 0 || !slices.Equal(repairKeys(t, preview.Actions), repairKeys(t, held)) {
		t.Fatalf("held-back preview = %+v", preview)
	}
}

// When the first batch fails (here the library changed after the plan), nothing is committed, and
// nothing is reported as applied: every approved action is in the held-back preview.
func TestApprovedRepairReportsAFirstBatchThatFailedAsNotApplied(t *testing.T) {
	t.Parallel()
	f, maintenance, _ := maintenanceFixture(t, twoRepairPairs)
	fresh, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := SelectApprovedPerformerRepairActions(fresh, []PerformerIdentityRepairPreview{fresh})
	if err != nil || len(selection.Apply) != 4 {
		t.Fatalf("selection = %+v, %v", selection, err)
	}
	driftRepairInputs(f)
	// The rehearsal refuses the changed library too.
	var changed *PerformerIdentityInputsChangedError
	if _, _, err := maintenance.rehearsePerformerRepairActions(f.ctx, fresh, selection.batches()); !errors.As(err, &changed) {
		t.Fatalf("the rehearsal accepted a changed library: %v", err)
	}
	result, err := maintenance.applyApprovedSelection(f.ctx, fresh, &selection, nil)
	if !errors.As(err, &changed) {
		t.Fatalf("apply = %v", err)
	}
	if result.AppliedDigest != "" || len(result.EventIDs) != 0 {
		t.Fatalf("approved apply = %+v", result)
	}
	assertApplyFailureReport(t, f, fresh, result, err, 0)
}

// When a later batch fails, the batches before it stay committed and are reported as applied,
// with their events; the failed batch's actions are held back for the next review.
func TestApprovedRepairReportsOnlyTheCommittedBatchesOfAFailedApply(t *testing.T) {
	t.Parallel()
	const pairs = performerRepairBatch/2 + 1
	f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
		for i := range pairs {
			approvedRepairPair(f, fmt.Sprintf("p-pair-%02d", i), fmt.Sprintf("Pairperformer%02d", i), fmt.Sprintf("pair-%02d-", i))
		}
	})
	fresh, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || len(fresh.Actions) != 2*pairs {
		t.Fatalf("preview has %d actions, %v", len(fresh.Actions), err)
	}
	selection, err := SelectApprovedPerformerRepairActions(fresh, []PerformerIdentityRepairPreview{fresh})
	if err != nil || len(selection.Apply) != len(fresh.Actions) {
		t.Fatalf("selection = %v, %v", selection.Apply, err)
	}
	// The last action, in the second batch, as if planned on a credit that changed.
	last := len(fresh.Actions) - 1
	c := *fresh.Actions[last].Correction
	c.Credits = slices.Clone(c.Credits)
	c.Credits[0].Before.Position = new(int)
	*c.Credits[0].Before.Position = 7
	fresh.Actions[last].Correction = &c
	result, err := maintenance.applyApprovedSelection(f.ctx, fresh, &selection, nil)
	if err == nil || !strings.Contains(err.Error(), "changed since preview") ||
		!strings.Contains(err.Error(), fmt.Sprintf("%d of %d committed", performerRepairBatch, len(fresh.Actions))) {
		t.Fatalf("apply = %v", err)
	}
	if result.AppliedDigest == "" {
		t.Fatal("no applied digest for the committed batch")
	}
	assertApplyFailureReport(t, f, fresh, result, err, performerRepairBatch)
}

// An ambiguous record's split proposal has no groups; the StashDB people its Match Review card
// names tell an approved proposal from one for a record that gained a person since.
func TestApprovedRepairTellsSplitProposalsApartByTheirPeople(t *testing.T) {
	t.Parallel()
	ambiguous := func(f *splitFixture) {
		f.providerID("stashdb", "s1", "")
		f.providerID("theporndb", "t1", "")
		f.providerID("stashdb", "s2", "")
		f.scene("sc-1", false, "stashdb:s1", "theporndb:t1")
		f.scene("sc-2", false, "stashdb:s2", "theporndb:t1")
	}
	cards := func(f *splitFixture) int {
		var count int
		if err := f.database.sql.QueryRowContext(f.ctx, f.database.bind(`SELECT count(*) FROM metadata_provider_match_candidates
			WHERE external_id = ?`), "performer_split:"+f.entity).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	proposal := func(t *testing.T, preview PerformerIdentityRepairPreview) PerformerRepairAction {
		t.Helper()
		for _, action := range preview.Actions {
			if action.Kind == "split_proposal" {
				return action
			}
		}
		t.Fatalf("no split proposal in %+v", preview.Actions)
		return PerformerRepairAction{}
	}
	f, maintenance, _ := maintenanceFixture(t, ambiguous)
	approved, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	if people := proposal(t, approved).Split.ProposedPeople; !slices.Equal(people, []string{"s1", "s2"}) {
		t.Fatalf("proposed people = %v", people)
	}
	f.providerID("stashdb", "s3", "")
	f.scene("sc-3", false, "stashdb:s3", "theporndb:t1")
	result, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{approved})
	if err != nil {
		t.Fatal(err)
	}
	fresh := proposal(t, result.HeldBackPreview)
	if !slices.Equal(fresh.Split.ProposedPeople, []string{"s1", "s2", "s3"}) || len(result.Dropped) != 1 || result.Counts.Applied != 0 ||
		cards(f) != 0 {
		t.Fatalf("approved apply = %+v, %d cards", result, cards(f))
	}
	next, err := maintenance.ApplyApprovedRepair(f.ctx, defaultLibraryID, []PerformerIdentityRepairPreview{result.HeldBackPreview})
	if err != nil || next.Counts.Applied != len(result.HeldBackPreview.Actions) || cards(f) != 1 {
		t.Fatalf("approved held-back proposal = %+v, %v, %d cards", next, err, cards(f))
	}
}

// The approved apply's batches keep each linked group whole when it fits: whole groups, in the
// order of their first actions, at most a batch each, each batch in plan order; a group larger
// than a batch has batches of its own.
func TestApprovedRepairBatchesKeepLinkedGroupsWhole(t *testing.T) {
	t.Parallel()
	selection := func(groups []int) *PerformerRepairSelection {
		s := &PerformerRepairSelection{groups: groups, reasons: make([]string, len(groups))}
		s.refresh()
		return s
	}
	span := func(from, to int) []int {
		out := []int{}
		for i := from; i < to; i++ {
			out = append(out, i)
		}
		return out
	}
	// 60 linked pairs: re-homes 0-59, then their stale credits 60-119.
	pairs := make([]int, 120)
	for i := range pairs {
		pairs[i] = i % 60
	}
	got := selection(pairs).batches()
	if len(got) != 2 || !slices.Equal(got[0], slices.Concat(span(0, 50), span(60, 110))) ||
		!slices.Equal(got[1], slices.Concat(span(50, 60), span(110, 120))) {
		t.Errorf("60 pairs: batches %v", got)
	}
	// A group of 30, one of 150 and one of 80, interleaved in plan order.
	groups := make([]int, 0, 260)
	for i := range 260 {
		switch {
		case i < 30:
			groups = append(groups, 0)
		case i < 180:
			groups = append(groups, 30)
		default:
			groups = append(groups, 180)
		}
	}
	got = selection(groups).batches()
	if len(got) != 4 || !slices.Equal(got[0], span(0, 30)) || !slices.Equal(got[1], span(30, 130)) ||
		!slices.Equal(got[2], span(130, 180)) || !slices.Equal(got[3], span(180, 260)) {
		t.Errorf("a group larger than a batch: batches %v", got)
	}
	for _, batch := range got {
		if len(batch) > performerRepairBatch {
			t.Errorf("a batch of %d actions", len(batch))
		}
	}
}

// failRepairAction makes the fresh plan's action at position fail its checks at apply, as if it
// was planned on a credit that changed.
func failRepairAction(fresh PerformerIdentityRepairPreview, position int) {
	c := *fresh.Actions[position].Correction
	c.Credits = slices.Clone(c.Credits)
	c.Credits[0].Before.Position = new(int)
	*c.Credits[0].Before.Position = 7
	fresh.Actions[position].Correction = &c
}

// 60 linked pairs are 120 actions: every re-home, then every stale credit. Cut into fixed batches
// of 100, a failed second batch would leave 20 re-homes applied without their stale credits. The
// approved apply's batches keep each pair whole, so a failed later batch leaves no pair split.
func TestApprovedRepairKeepsLinkedPairsInOneBatch(t *testing.T) {
	t.Parallel()
	const pairs = 60
	f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
		for i := range pairs {
			approvedRepairPair(f, fmt.Sprintf("p-pair-%02d", i), fmt.Sprintf("Pairperformer%02d", i), fmt.Sprintf("pair-%02d-", i))
		}
	})
	fresh, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil || len(fresh.Actions) != 2*pairs {
		t.Fatalf("preview has %d actions, %v", len(fresh.Actions), err)
	}
	selection, err := SelectApprovedPerformerRepairActions(fresh, []PerformerIdentityRepairPreview{fresh})
	if err != nil || len(selection.Apply) != len(fresh.Actions) {
		t.Fatalf("selection = %v, %v", selection.Apply, err)
	}
	if fresh.Actions[0].Kind != "rehome" || fresh.Actions[len(fresh.Actions)-1].Kind != "stale_credit" {
		t.Fatalf("the plan no longer lists re-homes first: %s ... %s", fresh.Actions[0].Kind, fresh.Actions[len(fresh.Actions)-1].Kind)
	}
	failRepairAction(fresh, len(fresh.Actions)-1)
	result, err := maintenance.applyApprovedSelection(f.ctx, fresh, &selection, nil)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d of %d committed", performerRepairBatch, len(fresh.Actions))) {
		t.Fatalf("apply = %v", err)
	}
	assertApplyFailureReport(t, f, fresh, result, err, performerRepairBatch)
	applied := map[string]int{}
	for _, item := range result.Applied {
		applied[fresh.Actions[item.Index].Correction.SourceID]++
		if item.Reason != "" || len(item.GroupApplyFailed) > 0 {
			t.Errorf("a pair applied whole is reported as partly applied: %+v", item)
		}
	}
	for source, count := range applied {
		if count != 2 {
			t.Errorf("%s: %d of its pair's 2 actions applied", source, count)
		}
	}
	if result.Counts.PartlyApplied != 0 {
		t.Errorf("counts = %+v", result.Counts)
	}
}

// A linked group larger than a batch is applied over batches of its own. When a later one fails,
// the actions its earlier batches committed stay applied, and the report names each of them as
// partly applied, with the group's actions that were not.
func TestApprovedRepairReportsAGroupLargerThanABatchThatFailedPartway(t *testing.T) {
	t.Parallel()
	const extra = performerRepairBatch + 5
	f, maintenance, _ := maintenanceFixture(t, func(f *splitFixture) {
		twoRepairPairs(f)
		for i := range extra {
			staleCreditScene(f, f.entity, "", fmt.Sprintf("big-stale-%03d", i))
		}
	})
	fresh, err := maintenance.PreviewRepair(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := SelectApprovedPerformerRepairActions(fresh, []PerformerIdentityRepairPreview{fresh})
	if err != nil || len(selection.Apply) != len(fresh.Actions) {
		t.Fatalf("selection = %v, %v", selection.Apply, err)
	}
	var big []int
	for i, action := range fresh.Actions {
		if action.Correction.SourceID == f.entity {
			big = append(big, i)
		}
	}
	if len(big) != extra+2 || len(fresh.Actions) != len(big)+2 {
		t.Fatalf("the large group has %d of %d actions", len(big), len(fresh.Actions))
	}
	// The group's last action fails, in its second batch.
	failRepairAction(fresh, big[len(big)-1])
	result, err := maintenance.applyApprovedSelection(f.ctx, fresh, &selection, nil)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%d of %d committed", performerRepairBatch, len(fresh.Actions))) {
		t.Fatalf("apply = %v", err)
	}
	assertApplyFailureReport(t, f, fresh, result, err, performerRepairBatch)
	notApplied := big[performerRepairBatch:]
	for _, item := range result.Applied {
		if !slices.Contains(big, item.Index) || item.Reason != PerformerRepairGroupPartlyApplied ||
			!slices.Equal(item.GroupApplyFailed, notApplied) {
			t.Errorf("applied = %+v, want partly applied with %v", item, notApplied)
		}
	}
	if result.Counts.PartlyApplied != performerRepairBatch {
		t.Errorf("counts = %+v", result.Counts)
	}
}
