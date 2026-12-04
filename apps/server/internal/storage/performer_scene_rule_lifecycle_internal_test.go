package storage

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

const lifecycleSourceCast = `[{"performer":{"id":"80abd86c-aida","name":"Aida"}}]`

func newSceneFoldFixture(t *testing.T) *splitFixture {
	t.Helper()
	f := newSplitFixture(t)
	aidaSceneCredits(f, false, false)
	applyPerformerCastForTest(f, "theporndb", "foot-massage", lifecycleSourceCast)
	out, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(out.SceneFolds) != 1 {
		t.Fatalf("fold: %+v, %v", out, err)
	}
	return f
}

func (f *splitFixture) undoSceneFold() {
	f.t.Helper()
	var event string
	if err := f.database.sql.QueryRowContext(f.ctx, `SELECT id FROM performer_identity_corrections`).Scan(&event); err != nil {
		f.t.Fatal(err)
	}
	if err := f.database.UndoPerformerIdentityCorrection(f.ctx, defaultLibraryID, event); err != nil {
		f.t.Fatal(err)
	}
}

func assertFoldLink(t *testing.T, f *splitFixture, scene, from, to string, undone bool) {
	t.Helper()
	if slices.Contains(f.scenes(from), scene) != undone || !slices.Contains(f.scenes(to), scene) {
		t.Fatalf("scene %s after fold lifecycle: %s = %v, %s = %v, undone = %t", scene, from, f.scenes(from), to, f.scenes(to), undone)
	}
}

func assertFoldOwner(t *testing.T, f *splitFixture, scene, entity string, wantActive bool) {
	t.Helper()
	var active bool
	if err := f.database.sql.QueryRowContext(f.ctx, f.database.bind(`SELECT EXISTS (
		SELECT 1 FROM metadata_provider_relationship_ownership WHERE target_kind='scene' AND target_id=?
		AND entity_id=? AND provider_id=? AND active)`), scene, entity, f.providers["theporndb"]).Scan(&active); err != nil || active != wantActive {
		t.Fatalf("%s provider ownership: active %t, want %t, error %v", entity, active, wantActive, err)
	}
}

func assertAutomaticFoldReversal(t *testing.T, f *splitFixture, reason string) {
	t.Helper()
	var reversedAt, evidence string
	if err := f.database.sql.QueryRowContext(f.ctx, `SELECT reversed_at, scene_reversals_json
		FROM performer_identity_corrections`).Scan(&reversedAt, &evidence); err != nil {
		t.Fatal(err)
	}
	var reversals []performerSceneReversal
	if err := json.Unmarshal([]byte(evidence), &reversals); err != nil || reversedAt != "" || len(reversals) != 1 ||
		reversals[0].Reason != reason || reversals[0].At == "" || len(reversals[0].ClaimIDs) == 0 {
		t.Fatalf("expected an automatic reversal with claim evidence: %q %s %v", reversedAt, evidence, err)
	}
	events, err := f.database.ListMetadataProviderEvents(f.ctx, f.providers["theporndb"], 10, "foot-massage")
	if err != nil || !slices.ContainsFunc(events, func(event MetadataProviderEvent) bool {
		return event.Action == MetadataProviderSceneFoldReversed && event.Actor == "system"
	}) {
		t.Fatalf("automatic reversal absent from provider history: %v, %v", events, err)
	}

}

func TestPerformerSceneFoldUndoFollowsEntityMerge(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name        string
		mergeSource bool
		refresh     bool
		unmerge     bool
	}{
		{name: "retained merged and refreshed", refresh: true},
		{name: "suppressed merged and refreshed", mergeSource: true, refresh: true},
		{name: "unmerged directly", unmerge: true},
		{name: "merged refreshed and unmerged", refresh: true, unmerge: true},
		{name: "suppressed merged refreshed and unmerged", mergeSource: true, refresh: true, unmerge: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newSceneFoldFixture(t)
			from, to := f.entity, "aida-2"
			retiring := to
			if scenario.mergeSource {
				retiring = from
			}
			f.performer("third", "Aida", "iafd", "third-id")
			if _, err := f.database.MergeCatalogEntities(f.ctx, "third", retiring, "operator"); err != nil {
				t.Fatal(err)
			}
			if scenario.mergeSource {
				from = "third"
			} else {
				to = "third"
			}
			if scenario.refresh {
				applyPerformerCastForTest(f, "theporndb", "foot-massage", lifecycleSourceCast)
				assertFoldLink(t, f, "foot-massage", from, to, false)
				assertFoldOwner(t, f, "foot-massage", to, true)
			}
			if scenario.unmerge {
				if _, err := f.database.UnmergeCatalogEntity(f.ctx, "third"); err != nil {
					t.Fatal(err)
				}
				from, to = f.entity, "aida-2"
				applyPerformerCastForTest(f, "theporndb", "foot-massage", lifecycleSourceCast)
				assertFoldLink(t, f, "foot-massage", from, to, false)
			}
			f.undoSceneFold()
			assertFoldLink(t, f, "foot-massage", from, to, true)
			assertFoldOwner(t, f, "foot-massage", from, true)
			assertFoldOwner(t, f, "foot-massage", to, false)
			out, err := f.database.ReconcilePerformerIdentity(f.ctx, from, true)
			if err != nil || len(out.SceneFolds) != 0 {
				t.Fatalf("same evidence reapplied an operator undo: %+v, %v", out, err)
			}
			assertFoldLink(t, f, "foot-massage", from, to, true)
		})
	}
}

func TestPerformerSceneFoldReleasesWithdrawnStashDBCredit(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name, cast string
		apply      bool
	}{
		{"withdrawal", `[]`, true},
		{"rematched scene", `[{"performer":{"id":"other-id","name":"Aida"}}]`, true},
		{"identity check reads current evidence", `[]`, false},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newSceneFoldFixture(t)
			if scenario.apply {
				f.performer("other", "Aida", "stashdb", "other-id")
				applyPerformerCastForTest(f, "stashdb", "foot-massage", scenario.cast)
			} else {
				f.sql(`INSERT INTO scene_provider_metadata_claims
					(id,scene_id,provider_id,field_name,value_json,evidence_json,evidence_digest,confidence,authority,observed_at,created_at)
					VALUES ('replacement','foot-massage',?,'performers',?,'{}','replacement',1,100,?,?)`,
					f.providers["stashdb"], scenario.cast, formatTime(time.Now()), formatTime(time.Now()))
				if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Contains(f.scenes(f.entity), "foot-massage") {
				t.Fatal("current provider credit stayed hidden after StashDB dropped the retained performer")
			}
			assertFoldOwner(t, f, "foot-massage", f.entity, true)
			assertFoldOwner(t, f, "foot-massage", "aida-2", false)
			assertAutomaticFoldReversal(t, f, "stashdb_credit_withdrawn")
			applyPerformerCastForTest(f, "theporndb", "foot-massage", lifecycleSourceCast)
			assertFoldOwner(t, f, "foot-massage", f.entity, true)
		})
	}
}

func TestPerformerSceneFoldReleasesChangedNameEvidence(t *testing.T) {
	t.Parallel()
	f := newSceneFoldFixture(t)
	applyPerformerCastForTest(f, "stashdb", "foot-massage", `[{"performer":{"id":"4b698998-aida","name":"Ally","aliases":[]}}]`)
	assertFoldLink(t, f, "foot-massage", f.entity, "aida-2", true)
	assertFoldOwner(t, f, "foot-massage", f.entity, true)
	assertAutomaticFoldReversal(t, f, "cast_match_changed")
}

func TestPerformerSceneFoldReleasesUnlinkedRetainedCredit(t *testing.T) {
	t.Parallel()
	const scene = "foot-massage"
	for _, scenario := range []struct {
		name               string
		removeFoldedCredit bool
		providerOnly       bool
	}{
		{name: "retained credit manually removed"},
		{name: "both credits manually removed", removeFoldedCredit: true},
		{name: "retained credit unlinked without manual removal", providerOnly: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newSceneFoldFixture(t)
			if scenario.removeFoldedCredit {
				// Add the hidden performer by hand so the next edit removes both credits.
				if err := f.database.SetSceneCatalogEntities(f.ctx, scene, CatalogEntityPerformer, []string{"aida-2", f.entity}); err != nil {
					t.Fatal(err)
				}
			}
			if scenario.providerOnly {
				f.sql(`DELETE FROM scene_entity_relationships WHERE scene_id = ? AND entity_id = 'aida-2'`, scene)
			} else if err := f.database.SetSceneCatalogEntities(f.ctx, scene, CatalogEntityPerformer, nil); err != nil {
				t.Fatal(err)
			}
			applyPerformerCastForTest(f, "theporndb", scene, lifecycleSourceCast)
			out, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
			if err != nil || len(out.SceneFolds) != 0 {
				t.Fatalf("reconcile after unlinking: %+v, %v", out, err)
			}
			if got := slices.Contains(f.scenes(f.entity), scene); got == scenario.removeFoldedCredit {
				t.Fatalf("folded performer linked = %t, manual removal = %t", got, scenario.removeFoldedCredit)
			}
			assertFoldOwner(t, f, scene, f.entity, !scenario.removeFoldedCredit)
			assertFoldOwner(t, f, scene, "aida-2", false)
			assertAutomaticFoldReversal(t, f, "retained_credit_unlinked")
			if !scenario.providerOnly {
				applyPerformerCastForTest(f, "stashdb", scene, `[{"performer":{"id":"4b698998-aida","name":"Aida"}}]`)
				if slices.Contains(f.scenes("aida-2"), scene) {
					t.Fatal("StashDB refresh restored the manually removed retained credit")
				}
			}
		})
	}
}

func TestPerformerSceneFoldUnmergeRequiresOuterMergeFirst(t *testing.T) {
	t.Parallel()
	f := newSceneFoldFixture(t)
	for _, id := range []string{"middle", "outer"} {
		f.performer(id, "Aida", "iafd", id)
	}
	for _, pair := range [][2]string{{"middle", f.entity}, {"outer", "middle"}} {
		if _, err := f.database.MergeCatalogEntities(f.ctx, pair[0], pair[1], "operator"); err != nil {
			t.Fatal(err)
		}
	}
	assertSuppressionOwner := func(want string) {
		t.Helper()
		rows, err := f.database.sql.QueryContext(f.ctx, `SELECT entity_id FROM performer_scene_credit_suppressions`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var owners []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				t.Fatal(err)
			}
			owners = append(owners, id)
		}
		if err := rows.Err(); err != nil || !slices.Equal(owners, []string{want}) {
			t.Fatalf("folded credit owners = %v, want one %s, error %v", owners, want, err)
		}
	}
	assertSuppressionOwner("outer")
	_, unmergeErr := f.database.UnmergeCatalogEntity(f.ctx, "middle")
	assertSuppressionOwner("outer")
	merges, err := f.database.ListCatalogEntityMerges(f.ctx, "middle")
	if err != nil || len(merges) != 1 || merges[0].SourceID != f.entity {
		t.Fatalf("refused unmerge changed merge history: %+v, %v", merges, err)
	}
	if unmergeErr == nil || !strings.Contains(unmergeErr.Error(), "unmerge outer first") {
		t.Fatalf("unmerge of middle should name the outer merge: %v", unmergeErr)
	}
	if _, err := f.database.GetCatalogEntityGraph(f.ctx, f.entity); !errors.Is(err, ErrCatalogEntityNotFound) {
		t.Fatalf("refused unmerge restored the folded performer: %v", err)
	}
	for _, step := range [][2]string{{"outer", "middle"}, {"middle", f.entity}} {
		graph, err := f.database.UnmergeCatalogEntity(f.ctx, step[0])
		if err != nil || graph.Entity.ID != step[0] || graph.SceneCount != 0 {
			t.Fatalf("unmerge %s returned the wrong graph: %+v, %v", step[0], graph, err)
		}
		assertSuppressionOwner(step[1])
	}
	assertFoldLink(t, f, "foot-massage", f.entity, "aida-2", false)
}

func TestPerformerSceneFoldPortablePreviewValidatesReferences(t *testing.T) {
	t.Parallel()
	f := newSceneFoldFixture(t)
	snapshot, err := f.database.ExportPortableCatalog(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.PerformerFolds.Corrections[0].Suppressions[0].SceneID = "missing-scene"
	snapshot, err = FinalizePortableCatalog(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	target, err := Open(f.ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()

	preview, previewErr := target.ImportPortableCatalog(f.ctx, defaultLibraryID, snapshot, PortableCatalogImportOptions{DryRun: true})
	applied, applyErr := target.ImportPortableCatalog(f.ctx, defaultLibraryID, snapshot, PortableCatalogImportOptions{})
	if !errors.Is(previewErr, ErrPortableCatalogConflict) || !errors.Is(applyErr, ErrPortableCatalogConflict) ||
		len(preview.Conflicts) != 1 || !strings.Contains(preview.Conflicts[0].Reason, "missing-scene") ||
		!slices.Equal(preview.Conflicts, applied.Conflicts) || applied.Applied {
		t.Fatalf("dry run: %+v, %v; apply: %+v, %v", preview, previewErr, applied, applyErr)
	}
}

func TestPerformerSceneFoldPortableRejectsOlderFormat(t *testing.T) {
	t.Parallel()
	f := newSceneFoldFixture(t)
	snapshot, err := f.database.ExportPortableCatalog(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	snapshot.Manifest.Version = 2
	snapshot.Manifest.Checksum, err = portableCatalogChecksum(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{true, false} {
		// An import onto the originating catalog exercises the resumed path too.
		if _, err := f.database.ImportPortableCatalog(f.ctx, defaultLibraryID, snapshot, PortableCatalogImportOptions{DryRun: dryRun}); !errors.Is(err, ErrPortableCatalogVersion) {
			t.Errorf("dry run %t accepted performerFolds in version 2: %v", dryRun, err)
		}
	}
}

func TestPerformerSceneFoldFollowsStashDBRedirect(t *testing.T) {
	t.Parallel()
	f := newSceneFoldFixture(t)
	f.performer("survivor", "Aida", "stashdb", "surviving-id")
	for _, scene := range []string{"survivor-1", "survivor-2"} {
		f.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,'Scene',?,?)`, scene, defaultLibraryID, f.now(), f.now())
		applyPerformerCastForTest(f, "stashdb", scene, `[{"performer":{"id":"surviving-id","name":"Aida"}}]`)
	}
	if _, err := f.database.AccumulateMetadataClaims(f.ctx, f.providers["stashdb"], "aida-2", []ProviderMetadataClaim{{
		Field: "external_alias", ValueJSON: []byte(`{"namespace":"stashdb","externalId":"surviving-id"}`),
		EvidenceJSON: []byte(`{"externalId":"4b698998-aida","mergedIntoId":"surviving-id"}`),
		Confidence:   1, Authority: 100, ObservedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatal(err)
	}
	out, err := f.database.ReconcilePerformerIdentity(f.ctx, "aida-2", true)
	if err != nil || len(out.Merged) != 1 || out.Merged[0].SurvivorID != "survivor" {
		t.Fatalf("upstream merge: %+v, %v", out, err)
	}
	applyPerformerCastForTest(f, "stashdb", "foot-massage", `[{"performer":{"id":"surviving-id","name":"Aida"}}]`)
	applyPerformerCastForTest(f, "theporndb", "foot-massage", lifecycleSourceCast)
	assertFoldLink(t, f, "foot-massage", f.entity, "survivor", false)
	assertFoldOwner(t, f, "foot-massage", "survivor", true)
}

func TestPerformerSceneFoldPortableRestore(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name                            string
		configuredProviders, superseded bool
	}{
		{name: "remaps existing provider keys", configuredProviders: true},
		{name: "retains evidence on an empty installation"},
		{name: "revalidates imported claims", superseded: true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			f := newSceneFoldFixture(t)
			if scenario.superseded {
				f.sql(`UPDATE scene_provider_metadata_claims SET value_json='[]' WHERE scene_id='foot-massage' AND provider_id=?`,
					f.providers["stashdb"])
			}
			snapshot, err := f.database.ExportPortableCatalog(f.ctx, defaultLibraryID)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			var decoded PortableCatalogSnapshot
			if err := json.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			var target *splitFixture
			if scenario.configuredProviders {
				target = newSplitFixture(t)
				target.sql(`DELETE FROM catalog_entities`)
			} else {
				database, err := Open(f.ctx, upgradeTestConfig(t))
				if err != nil {
					t.Fatal(err)
				}
				defer database.Close()
				target = &splitFixture{t: t, database: database, ctx: f.ctx, entity: f.entity, providers: map[string]string{}}
			}
			result, err := target.database.ImportPortableCatalog(target.ctx, defaultLibraryID, decoded, PortableCatalogImportOptions{})
			if err != nil || !result.Applied {
				t.Fatalf("import: %+v, %v", result, err)
			}
			providers, err := target.database.ListMetadataProviders(target.ctx, defaultLibraryID)
			if err != nil {
				t.Fatal(err)
			}
			for _, provider := range providers {
				if provider.ID == f.providers[provider.Key] || provider.OutboundEnabled {
					t.Fatalf("portable provider %q retained source configuration", provider.Key)
				}
				target.providers[provider.Key] = provider.ID
			}
			if scenario.superseded {
				assertFoldLink(t, target, "foot-massage", f.entity, "aida-2", true)
				assertFoldOwner(t, target, "foot-massage", f.entity, true)
				assertAutomaticFoldReversal(t, target, "stashdb_credit_withdrawn")
				return
			}
			applyPerformerCastForTest(target, "theporndb", "foot-massage", lifecycleSourceCast)
			assertFoldLink(t, target, "foot-massage", f.entity, "aida-2", false)
			assertFoldOwner(t, target, "foot-massage", "aida-2", true)
			target.undoSceneFold()
			assertFoldLink(t, target, "foot-massage", f.entity, "aida-2", true)
			assertFoldOwner(t, target, "foot-massage", f.entity, true)
		})
	}
}

func TestPerformerSceneFoldInstallationRestorePreservesFold(t *testing.T) {
	t.Parallel()
	f := newSceneFoldFixture(t)
	snapshot, err := f.database.ExportInstallationDatabase(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	target, err := Open(f.ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if result, err := target.ApplyInstallationDatabase(f.ctx, snapshot); err != nil {
		t.Fatalf("restore: %+v, %v", result, err)
	}
	f.database = target
	applyPerformerCastForTest(f, "theporndb", "foot-massage", lifecycleSourceCast)
	assertAidaSceneCredits(t, f)
}

func TestPerformerSceneFoldSplitProtectsCreditAssignedOnlyToKeeper(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	f.providerID("stashdb", "keeper", "")
	f.providerID("stashdb", "leaving", "")
	f.providerID("theporndb", "known-keeper", "")
	f.scene("keeper-scene", false, "stashdb:keeper", "theporndb:known-keeper")
	f.scene("shared", false, "stashdb:keeper", "stashdb:leaving", "theporndb:known-keeper")
	applyPerformerCastForTest(f, "theporndb", "keeper-scene", `[{"performer":{"id":"known-keeper","name":"Corinne"}}]`)
	split, err := f.database.SplitPerformer(f.ctx, f.entity)
	if err != nil || len(split.NewEntities) != 1 {
		t.Fatalf("split: %+v, %v", split, err)
	}
	if slices.Contains(f.scenes(split.NewEntities[0]), "keeper-scene") || !slices.Contains(f.scenes(f.entity), "keeper-scene") {
		t.Fatal("split did not assign the scene to the keeper alone")
	}
	// Match the format already on disk in the base release: this scene is
	// recorded only in originalCredits, with no per-person assignment field.
	f.sql(`UPDATE catalog_entity_split_events SET snapshot_json = jsonb_build_object(
		'aliases', snapshot_json::jsonb -> 'aliases', 'claims', snapshot_json::jsonb -> 'claims',
		'sharedScenes', snapshot_json::jsonb -> 'sharedScenes', 'movedScenes', snapshot_json::jsonb -> 'movedScenes',
		'originalCredits', snapshot_json::jsonb -> 'originalCredits')::text`)
	applyPerformerCastForTest(f, "stashdb", "keeper-scene", `[{"performer":{"id":"leaving","name":"Corinne"}}]`)
	out, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.SceneFolds) != 0 || !slices.Contains(f.scenes(f.entity), "keeper-scene") {
		t.Fatalf("fold undid operator split's keeper-only assignment: %+v", out)
	}
}

func TestPerformerSceneFoldFollowsSceneCombineAndRedirectRemoval(t *testing.T) {
	t.Parallel()
	f := newSceneFoldFixture(t)
	f.sql(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES ('canonical',?,'Canonical',?,?)`, defaultLibraryID, f.now(), f.now())
	for _, scene := range []string{"canonical", "foot-massage"} {
		if err := f.database.AccumulateSceneMetadataClaims(f.ctx, f.providers["stashdb"], scene, []ProviderMetadataClaim{{
			Field: "external_alias", ValueJSON: []byte(`{"namespace":"stashdb","externalId":"same-scene"}`),
			EvidenceJSON: []byte(`{}`), Confidence: 1, Authority: 100, ObservedAt: time.Now().UTC(),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	applyPerformerCastForTest(f, "theporndb", "foot-massage", lifecycleSourceCast)
	assertFoldLink(t, f, "canonical", f.entity, "aida-2", false)

	// The scene store has no uncombine command. Exercise returning the
	// original scene's metadata and clearing its redirect in one transaction.
	f.sql(`DO $$ BEGIN
		UPDATE scene_provider_metadata_claims SET scene_id='foot-massage' WHERE scene_id='canonical' AND field_name='performers';
		UPDATE scene_entity_relationships SET scene_id='foot-massage' WHERE scene_id='canonical';
		UPDATE metadata_provider_relationship_ownership SET target_id='foot-massage'
			WHERE target_kind='scene' AND target_id='canonical';
		DELETE FROM scene_identity_merges WHERE source_scene_id='foot-massage';
	END $$`)
	applyPerformerCastForTest(f, "theporndb", "foot-massage", lifecycleSourceCast)
	assertFoldLink(t, f, "foot-massage", f.entity, "aida-2", false)
	f.undoSceneFold()
	assertFoldLink(t, f, "foot-massage", f.entity, "aida-2", true)
}

func TestPerformerSceneFoldDeletingRetainedPerformerReleasesCredit(t *testing.T) {
	t.Parallel()
	f := newSceneFoldFixture(t)
	// Leave the fold in place to exercise deleting an already-unlinked record.
	f.sql(`DELETE FROM scene_entity_relationships WHERE scene_id = 'foot-massage' AND entity_id = 'aida-2'`)
	if err := f.database.DeleteCatalogEntity(f.ctx, "aida-2"); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(f.scenes(f.entity), "foot-massage") {
		t.Fatal("source credit still hidden after retained performer deletion")
	}
	assertFoldOwner(t, f, "foot-massage", f.entity, true)
	assertAutomaticFoldReversal(t, f, "stashdb_credit_withdrawn")
}
