package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestSceneMatchTransferPreviewApplyAndUndo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storagetest.Open(t)
	source := createReconciliationLibrary(t, database, "Source")
	target := createReconciliationLibrary(t, database, "Target")
	sourceFiles := createReconciliationSource(t, database, source.ID, "Source videos", t.TempDir())
	targetFiles := createReconciliationSource(t, database, target.ID, "Target videos", t.TempDir())

	now := time.Now().UTC()
	var files []storage.ObservedFile
	for index := 1; index <= 5; index++ {
		digest := fmt.Sprintf("%064x", index)
		files = append(files,
			storage.ObservedFile{LibraryID: source.ID, SourceID: sourceFiles.ID, RelativePath: fmt.Sprintf("Source %d.mp4", index),
				SHA256: digest, Size: 100, ModifiedAt: now, ObservedAt: now},
			storage.ObservedFile{LibraryID: target.ID, SourceID: targetFiles.ID, RelativePath: fmt.Sprintf("Target %d.mp4", index),
				SHA256: digest, Size: 100, ModifiedAt: now, ObservedAt: now})
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := database.CompleteInspection(ctx, storage.InspectionResult{
			BlobID: work.BlobID, Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000,
		}); err != nil {
			t.Fatal(err)
		}
	}
	scenes := func(libraryID string) map[string]storage.Scene {
		t.Helper()
		list, err := database.ListScenes(ctx, libraryID)
		if err != nil || len(list) != 5 {
			t.Fatalf("list scanned scenes: %d, %v", len(list), err)
		}
		byTitle := map[string]storage.Scene{}
		for _, scene := range list {
			byTitle[scene.Title] = scene
		}
		return byTitle
	}
	from, to := scenes(source.ID), scenes(target.ID)
	alias := func(namespace, id string) storage.CreateExternalAliasParams {
		return storage.CreateExternalAliasParams{Namespace: namespace, ExternalID: id}
	}
	setAliases := func(scene storage.Scene, aliases ...storage.CreateExternalAliasParams) {
		t.Helper()
		if _, err := database.UpdateScene(ctx, scene.ID, storage.UpdateSceneParams{
			Title: scene.Title, Actor: "operator", Aliases: &aliases,
		}); err != nil {
			t.Fatalf("set scene identities: %v", err)
		}
	}
	const customNamespace = "stash-box:catalog.invalid:scene"
	const unconfiguredNamespace = "stash-box:unconfigured.invalid:scene"
	setAliases(from["Source 1"], alias("stashdb", "transfer-stash"), alias(customNamespace, "transfer-custom"),
		alias(unconfiguredNamespace, "transfer-unconfigured"), alias("stash", "source-local"))
	setAliases(from["Source 2"], alias("theporndb", "source-conflict"))
	setAliases(from["Source 3"], alias("stashdb", "ambiguous"))
	setAliases(from["Source 5"], alias("stash-box:stashdb.org:scene", "shared-id"), alias(customNamespace, "rejected-match"))
	setAliases(to["Target 1"], alias("theporndb", "target-other-provider"))
	setAliases(to["Target 2"], alias("theporndb", "target-conflict"))
	// Combining these scenes gives one target two different source counterparts.
	setAliases(to["Target 3"], alias("theporndb", "target-combined"))
	setAliases(to["Target 4"], alias("theporndb", "target-combined"))
	setAliases(to["Target 5"], alias("stashdb", "shared-id"))

	provider := func(libraryID, key, endpoint, policy string) storage.MetadataProvider {
		t.Helper()
		created, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
			LibraryID: libraryID, Key: key, Name: key, Version: "1", AllowedFields: []string{"external_alias", "urls"},
			Endpoint: endpoint, Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
			RefreshPolicy: policy,
		})
		if err != nil {
			t.Fatal(err)
		}
		enabled, err := database.UpdateMetadataProviderPolicy(ctx, created.ID, storage.UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileAdult,
		}, "operator")
		if err != nil {
			t.Fatal(err)
		}
		return enabled
	}
	sourceProvider := provider(source.ID, "stashdb", "https://stashdb.org/graphql", storage.MetadataRefreshPolicyOnInterest)
	stashDB := provider(target.ID, "stashdb", "https://stashdb.org/graphql", storage.MetadataRefreshPolicyOnInterest)
	custom := provider(target.ID, "custom-box", "https://catalog.invalid/graphql", "")
	candidates, err := database.UpsertMetadataMatchCandidates(ctx, custom.ID, to["Target 5"].ID, "scene",
		[]storage.MetadataMatchCandidateInput{{
			ExternalID: "rejected-match", DisplayName: "Rejected match", EvidenceJSON: json.RawMessage(`{}`),
		}}, time.Now().UTC())
	if err != nil || len(candidates) != 1 {
		t.Fatalf("record target match candidate: %+v, %v", candidates, err)
	}
	if _, err := database.ReviewMetadataMatchCandidate(ctx, custom.ID, candidates[0].ID, storage.MetadataMatchKeepSeparate, "operator"); err != nil {
		t.Fatal(err)
	}

	if err := database.AccumulateSceneMetadataClaims(ctx, sourceProvider.ID, from["Source 1"].ID, []storage.ProviderMetadataClaim{{
		Field: "urls", EvidenceJSON: json.RawMessage(`{}`), ValueJSON: json.RawMessage(`["https://metadata.invalid/source-only"]`), Authority: 80, Confidence: 1,
		ObservedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatal(err)
	}

	beforeDue := time.Now().UTC().Add(time.Hour)
	if err := database.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{
		ProviderID: stashDB.ID, LibraryID: target.ID, EntityID: to["Target 1"].ID, Purpose: "discovery", DueAt: beforeDue,
	}); err != nil {
		t.Fatal(err)
	}
	aliasesOn := func(sceneID string) map[string]string {
		t.Helper()
		graph, err := database.GetCanonicalSceneGraph(ctx, sceneID)
		if err != nil {
			t.Fatal(err)
		}
		aliases := map[string]string{}
		for _, alias := range graph.Aliases {
			aliases[alias.Namespace] = alias.ExternalID
		}
		return aliases
	}
	previewTransfer := func() storage.SceneMatchTransferPreview {
		t.Helper()
		preview, err := database.PreviewSceneMatchTransfer(ctx, source.ID, target.ID)
		if err != nil {
			t.Fatal(err)
		}
		// Apply reads the JSON document produced by preview.
		encoded, err := json.Marshal(preview)
		if err != nil {
			t.Fatal(err)
		}
		var reviewed storage.SceneMatchTransferPreview
		if err := json.Unmarshal(encoded, &reviewed); err != nil {
			t.Fatal(err)
		}
		return reviewed
	}
	reviewed := previewTransfer()
	wantCounts := map[string]int{"stashdb": 1, customNamespace: 1, unconfiguredNamespace: 1}
	if totals := reviewed.Totals; totals.Pairs != 3 || totals.Ambiguous != 2 || totals.Conflicts != 2 ||
		totals.ScenesAlreadyMatched != 3 || totals.WithoutRefresh != 1 || !maps.Equal(totals.AttachByProvider, wantCounts) {
		t.Fatalf("preview totals: %+v", totals)
	}
	conflicts := map[string]storage.SceneMatchTransferConflict{}
	for _, conflict := range reviewed.Conflicts {
		conflicts[conflict.Reason] = conflict
	}
	if conflict := conflicts["target_has_different_id"]; conflict.Provider != "theporndb" ||
		len(conflict.TargetExternalIDs) != 1 || conflict.TargetExternalIDs[0] != "target-conflict" {
		t.Fatalf("preview conflict: %+v", conflict)
	}
	if conflict := conflicts["target_match_rejected"]; conflict.TargetSceneID != to["Target 5"].ID {
		t.Fatalf("preview did not preserve the existing Match Review decision: %+v", reviewed.Conflicts)
	}
	setAliases(to["Target 1"], alias("theporndb", "target-other-provider"), alias("stashdb", "newer-match"))
	if _, err := database.ApplySceneMatchTransfer(ctx, reviewed); !errors.Is(err, storage.ErrSceneMatchTransferStale) {
		t.Fatalf("apply after a changed alias: %v", err)
	}
	if got := aliasesOn(to["Target 1"].ID); !maps.Equal(got, map[string]string{
		"theporndb": "target-other-provider", "stashdb": "newer-match",
	}) {
		t.Fatalf("stale apply wrote aliases: %v", got)
	}
	setAliases(to["Target 1"], alias("theporndb", "target-other-provider"))
	reviewed = previewTransfer()
	result, err := database.ApplySceneMatchTransfer(ctx, reviewed)
	if err != nil || result.Attachments != 3 || len(result.EventID) != 36 {
		t.Fatalf("apply reviewed transfer: %+v, %v", result, err)
	}
	if got := aliasesOn(to["Target 1"].ID); !maps.Equal(got, map[string]string{
		"theporndb": "target-other-provider", "stashdb": "transfer-stash",
		"custom-box": "transfer-custom", unconfiguredNamespace: "transfer-unconfigured",
	}) {
		t.Fatalf("applied identities: %v", got)
	}
	if got := aliasesOn(from["Source 1"].ID); got["stashdb"] != "transfer-stash" || got[customNamespace] != "transfer-custom" {
		t.Fatalf("transfer moved a source alias: %v", got)
	}
	if got := aliasesOn(to["Target 2"].ID); got["theporndb"] != "target-conflict" {
		t.Fatalf("transfer changed a conflicting alias: %v", got)
	}
	if got := aliasesOn(to["Target 3"].ID); got["stashdb"] != "" {
		t.Fatalf("transfer used an ambiguous pair: %v", got)
	}
	if got := aliasesOn(to["Target 5"].ID); got["custom-box"] != "" {
		t.Fatalf("transfer attached a previously rejected match: %v", got)
	}
	if graph, err := database.GetCanonicalSceneGraph(ctx, to["Target 1"].ID); err != nil || len(graph.Scene.URLs) != 0 {
		t.Fatalf("transfer copied provider metadata: %v, %v", graph.Scene.URLs, err)
	}
	dueForTarget := func(at time.Time) map[string]storage.MetadataProviderRefreshTarget {
		t.Helper()
		due, err := database.ListDueMetadataProviderRefreshTargets(ctx, at, 20)
		if err != nil {
			t.Fatal(err)
		}
		targets := map[string]storage.MetadataProviderRefreshTarget{}
		for _, refresh := range due {
			if refresh.LibraryID == target.ID {
				targets[refresh.ProviderID] = refresh
			}
		}
		return targets
	}
	due := dueForTarget(time.Now().UTC())
	if len(due) != 2 || due[stashDB.ID].Purpose != "interest" || due[custom.ID].Purpose != "recurring" ||
		due[stashDB.ID].EntityID != to["Target 1"].ID || due[custom.ID].EntityID != to["Target 1"].ID {
		t.Fatalf("wrong target refreshes after transfer: %+v", due)
	}
	setAliases(to["Target 1"], alias("theporndb", "target-other-provider"), alias("stashdb", "transfer-stash"),
		alias("custom-box", "transfer-custom"), alias(unconfiguredNamespace, "transfer-unconfigured"))
	for _, scene := range []storage.Scene{from["Source 1"], to["Target 1"]} {
		if sceneID, err := database.ResolveExternalAliasInLibrary(ctx, scene.LibraryID, "stashdb", "transfer-stash"); err != nil || sceneID != scene.ID {
			t.Fatalf("scoped alias lookup: got %q, %v, want %q", sceneID, err, scene.ID)
		}
	}
	if _, err := database.ResolveExternalAlias(ctx, "stashdb", "transfer-stash"); !errors.Is(err, storage.ErrExternalAliasNotFound) {
		t.Fatalf("unscoped alias lookup chose between two libraries: %v", err)
	}
	// Undo remains available after the source library is removed.
	if _, err := database.DeleteLibrary(ctx, source.ID, storage.DeleteLibraryOptions{Cascade: true}); err != nil {
		t.Fatal(err)
	}
	if sceneID, err := database.ResolveExternalAlias(ctx, "stashdb", "transfer-stash"); err != nil || sceneID != to["Target 1"].ID {
		t.Fatalf("copied alias did not survive source deletion: %q, %v", sceneID, err)
	}
	undone, err := database.UndoSceneMatchTransfer(ctx, result.EventID)
	if err != nil || undone.Attachments != 3 {
		t.Fatalf("undo transfer: %+v, %v", undone, err)
	}
	if got := aliasesOn(to["Target 1"].ID); !maps.Equal(got, map[string]string{"theporndb": "target-other-provider"}) {
		t.Fatalf("undo changed unrelated identities or left transferred ones: %v", got)
	}
	due = dueForTarget(beforeDue.Add(time.Second))
	if len(due) != 1 || due[stashDB.ID].Purpose != "discovery" || !due[stashDB.ID].DueAt.Equal(beforeDue) {
		t.Fatalf("undo did not restore the previous refresh: %+v", due)
	}
	if again, err := database.UndoSceneMatchTransfer(ctx, result.EventID); err != nil || again.Attachments != 0 {
		t.Fatalf("repeat undo: %+v, %v", again, err)
	}
}

func TestSceneMatchTransferUndoAfterRefreshProgress(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"scheduled", "completed", "operator edit", "operator removal"} {
		t.Run(stage, func(t *testing.T) {
			ctx, database, source, target := createSceneMatchTransferPair(t)
			provider := createSceneMatchTransferProvider(t, database, target.LibraryID, "stashdb")
			beforeDue := time.Now().UTC().Add(time.Hour)
			if err := database.DeferMetadataProviderRefresh(ctx, storage.MetadataProviderRefreshTarget{
				ProviderID: provider.ID, LibraryID: target.LibraryID, EntityID: target.ID, Purpose: "discovery", DueAt: beforeDue,
			}); err != nil {
				t.Fatal(err)
			}
			preview, err := database.PreviewSceneMatchTransfer(ctx, source.LibraryID, target.LibraryID)
			if err != nil || len(preview.Attachments) != 1 {
				t.Fatalf("preview: %+v, %v", preview, err)
			}
			result, err := database.ApplySceneMatchTransfer(ctx, preview)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Now().UTC()
			due, err := database.ListDueMetadataProviderRefreshTargets(ctx, at, 20)
			if err != nil || len(due) != 1 || due[0].EntityID != target.ID || due[0].Purpose != "interest" {
				t.Fatalf("transfer refresh: %+v, %v", due, err)
			}
			if stage == "operator edit" {
				aliases := []storage.CreateExternalAliasParams{
					{Namespace: "stashdb", ExternalID: "shared-match"},
					{Namespace: "theporndb", ExternalID: "operator-match"},
				}
				if _, err := database.UpdateScene(ctx, target.ID, storage.UpdateSceneParams{
					Title: target.Title, Actor: "operator", Aliases: &aliases,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := database.UndoSceneMatchTransfer(ctx, result.EventID); !errors.Is(err, storage.ErrSceneMatchTransferUndo) {
					t.Fatalf("undo after independent identity edit: %v", err)
				}
				graph, err := database.GetCanonicalSceneGraph(ctx, target.ID)
				if err != nil || len(graph.Aliases) != 2 {
					t.Fatalf("refusal changed aliases: %+v, %v", graph.Aliases, err)
				}
				stillDue, err := database.ListDueMetadataProviderRefreshTargets(ctx, at, 20)
				if err != nil || len(stillDue) != 1 || !stillDue[0].DueAt.Equal(due[0].DueAt) {
					t.Fatalf("refusal changed refresh enrollment: %+v, %v", stillDue, err)
				}
				return
			}
			if stage == "operator removal" {
				// The operator drops the transferred alias: the transfer's queued
				// refresh must not search again and attach it back.
				aliases := []storage.CreateExternalAliasParams{{Namespace: "theporndb", ExternalID: "operator-match"}}
				if _, err := database.UpdateScene(ctx, target.ID, storage.UpdateSceneParams{
					Title: target.Title, Actor: "operator", Aliases: &aliases,
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := database.UndoSceneMatchTransfer(ctx, result.EventID); !errors.Is(err, storage.ErrSceneMatchTransferUndo) {
					t.Fatalf("undo after operator removal: %v", err)
				}
				active, err := database.SceneMatchTransferRefreshActive(ctx, provider.ID, target.ID, due[0].SceneMatchTransferID)
				if err != nil || active {
					t.Fatalf("removal left the transfer refresh armed: %v, %v", active, err)
				}
				refreshCtx := storage.WithSceneMatchTransferRefresh(ctx, due[0].SceneMatchTransferID)
				claim := storage.ProviderMetadataClaim{Field: "external_alias",
					ValueJSON:    json.RawMessage(`{"namespace":"stashdb","externalId":"shared-match"}`),
					EvidenceJSON: json.RawMessage(`{"providerId":"shared-match"}`), Authority: 80, Confidence: 1, ObservedAt: at}
				if err := database.AccumulateSceneMetadataClaims(refreshCtx, provider.ID, target.ID,
					[]storage.ProviderMetadataClaim{claim}); !errors.Is(err, storage.ErrMetadataMatchStale) {
					t.Fatalf("in-flight transfer refresh could publish after removal: %v", err)
				}
				graph, err := database.GetCanonicalSceneGraph(ctx, target.ID)
				if err != nil || len(graph.Aliases) != 1 || graph.Aliases[0].Namespace != "theporndb" {
					t.Fatalf("removed alias came back: %+v, %v", graph.Aliases, err)
				}
				return
			}
			if err := database.MarkMetadataProviderRefreshScheduled(ctx, due[0], at); err != nil {
				t.Fatal(err)
			}
			refreshCtx := storage.WithSceneMatchTransferRefresh(ctx, due[0].SceneMatchTransferID)
			claims := []storage.ProviderMetadataClaim{
				{Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"stashdb","externalId":"shared-match"}`)},
				{Field: "urls", ValueJSON: json.RawMessage(`["https://catalog.invalid/scene"]`)},
				performerClaim("cast-member", "Transferred performer"),
			}
			for index := range claims {
				claims[index].EvidenceJSON = json.RawMessage(`{"providerId":"shared-match"}`)
				claims[index].Authority, claims[index].Confidence, claims[index].ObservedAt = 80, 1, at
			}
			if stage == "completed" {
				if err := database.AccumulateSceneMetadataClaims(refreshCtx, provider.ID, target.ID, claims); err != nil {
					t.Fatal(err)
				}
				graph, err := database.GetCanonicalSceneGraph(ctx, target.ID)
				cast, castErr := database.ListSceneCatalogEntities(ctx, target.ID, storage.CatalogEntityPerformer)
				if err != nil || len(graph.Scene.URLs) != 1 || castErr != nil || len(cast) != 1 {
					t.Fatalf("refresh did not publish claims and credit: %v, %v, %+v, %v", graph.Scene.URLs, err, cast, castErr)
				}
			}
			undone, err := database.UndoSceneMatchTransfer(ctx, result.EventID)
			if err != nil || undone.Attachments != 1 {
				t.Fatalf("undo after %s: %+v, %v", stage, undone, err)
			}
			if err := database.AccumulateSceneMetadataClaims(refreshCtx, provider.ID, target.ID, claims); !errors.Is(err, storage.ErrMetadataMatchStale) {
				t.Fatalf("stale refresh could publish after undo: %v", err)
			}
			graph, err := database.GetCanonicalSceneGraph(ctx, target.ID)
			cast, castErr := database.ListSceneCatalogEntities(ctx, target.ID, storage.CatalogEntityPerformer)
			if err != nil || len(graph.Aliases) != 0 || len(graph.Scene.URLs) != 0 || castErr != nil || len(cast) != 0 {
				t.Fatalf("undo left alias, claims or credit: %+v, %v, %v, %+v, %v", graph.Aliases, graph.Scene.URLs, err, cast, castErr)
			}
			due, err = database.ListDueMetadataProviderRefreshTargets(ctx, beforeDue.Add(time.Second), 20)
			if err != nil || len(due) != 1 || due[0].Purpose != "discovery" || !due[0].DueAt.Equal(beforeDue) {
				t.Fatalf("undo did not restore prior enrollment: %+v, %v", due, err)
			}
		})
	}
}

// While an undo holds its scene, a search still finds an edit committed before it, and a provider
// result for the transfer waits for the undo and is then refused.
func TestSceneMatchTransferUndoLeavesSearchAndRefusesProviderWrites(t *testing.T) {
	t.Parallel()
	ctx, database, source, target := createSceneMatchTransferPair(t)
	provider := createSceneMatchTransferProvider(t, database, target.LibraryID, "stashdb")
	preview, err := database.PreviewSceneMatchTransfer(ctx, source.LibraryID, target.LibraryID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := database.ApplySceneMatchTransfer(ctx, preview)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.RefreshSearchDocuments(ctx, 25); err != nil {
		t.Fatal(err)
	}
	if err := database.ExecForTest(ctx, `UPDATE scenes SET title='Zephyrine' WHERE id=?`, target.ID); err != nil {
		t.Fatal(err)
	}
	// The undo locks the scene, then waits here for its refresh target.
	release, err := storage.HoldMetadataRefreshTargetsForTest(database, target.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	// blocked returns once count connections wait on a lock; the operation behind done is to be the last of them.
	blocked := func(count int, name string, done <-chan error) {
		t.Helper()
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case err := <-done:
				t.Fatalf("%s returned without waiting: %v", name, err)
			case <-t.Context().Done():
				t.Fatal(t.Context().Err())
			case <-ticker.C:
				var waiting int
				if err := database.QueryRowForTest(ctx, `SELECT COUNT(*) FROM pg_stat_activity
					WHERE datname=current_database() AND wait_event_type='Lock'`, nil, &waiting); err != nil {
					t.Fatal(err)
				}
				if waiting >= count {
					return
				}
			}
		}
	}
	undone := make(chan error, 1)
	go func() { _, err := database.UndoSceneMatchTransfer(ctx, result.EventID); undone <- err }()
	blocked(1, "undo", undone)
	page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: target.LibraryID, Query: "zephyrine", Limit: 10})
	if err != nil || len(page.Items) != 1 {
		t.Errorf("search during the undo found %d scenes (%v), want the renamed one", len(page.Items), err)
	}
	applied := make(chan error, 1)
	go func() {
		applied <- database.AccumulateSceneMetadataClaims(storage.WithSceneMatchTransferRefresh(ctx, result.EventID), provider.ID, target.ID,
			[]storage.ProviderMetadataClaim{{Field: "urls", ValueJSON: json.RawMessage(`["https://catalog.invalid/scene"]`),
				EvidenceJSON: json.RawMessage(`{"providerId":"shared-match"}`), Authority: 80, Confidence: 1, ObservedAt: time.Now().UTC()}})
	}()
	blocked(2, "provider result", applied)
	release()
	if err := <-undone; err != nil {
		t.Errorf("undo: %v", err)
	}
	if err := <-applied; !errors.Is(err, storage.ErrMetadataMatchStale) {
		t.Errorf("provider result during the undo: %v", err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, target.ID)
	if err != nil || len(graph.Aliases) != 0 || len(graph.Scene.URLs) != 0 {
		t.Errorf("undo left %+v, %v (%v)", graph.Aliases, graph.Scene.URLs, err)
	}
}

func TestSceneMatchTransferRefreshSurvivesJobRecovery(t *testing.T) {
	t.Parallel()
	ctx, database, source, target := createSceneMatchTransferPair(t)
	provider := createSceneMatchTransferProvider(t, database, target.LibraryID, "stashdb")
	preview, err := database.PreviewSceneMatchTransfer(ctx, source.LibraryID, target.LibraryID)
	if err != nil {
		t.Fatal(err)
	}
	result, err := database.ApplySceneMatchTransfer(ctx, preview)
	if err != nil || result.Attachments != 1 {
		t.Fatalf("apply transfer: %+v, %v", result, err)
	}
	for _, id := range []string{source.LibraryID, target.LibraryID, source.ID, target.ID, provider.ID, result.EventID} {
		if len(id) != 36 {
			t.Fatalf("transfer fixture requires UUID-length IDs, got %d bytes", len(id))
		}
	}

	var jobID string
	for range 2 {
		service, err := jobs.New(database)
		if err != nil {
			t.Fatal(err)
		}
		service.SetBackgroundAdmission(func(context.Context) string { return "Background work paused" }, time.Second)
		t.Cleanup(func() { _ = service.Close() })
		if err := service.Recover(ctx); err != nil {
			t.Fatalf("recover durable jobs after a transfer: %v", err)
		}
		listed, err := database.ListJobs(ctx, storage.ListJobsParams{
			LibraryID: target.LibraryID, Type: storage.JobTypeMetadataProvider, Limit: 10,
		})
		if err != nil || len(listed) != 1 || listed[0].Status != storage.JobQueued {
			t.Fatalf("recovery should leave exactly one queued transfer refresh: %+v, %v", listed, err)
		}
		var request struct {
			ProviderID, EntityID, SceneMatchTransferID, Purpose string
		}
		if err := json.Unmarshal(listed[0].RequestJSON, &request); err != nil {
			t.Fatal(err)
		}
		if request.ProviderID != provider.ID || request.EntityID != target.ID ||
			request.SceneMatchTransferID != result.EventID || request.Purpose != "interest" {
			t.Fatalf("wrong transfer refresh request: %+v", request)
		}
		if jobID != "" && listed[0].ID != jobID {
			t.Fatal("restart replaced the transfer refresh job")
		}
		jobID = listed[0].ID
		if err := service.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSceneMatchTransferRejectsDecisionUnderEquivalentProvider(t *testing.T) {
	t.Parallel()
	ctx, database, source, target := createSceneMatchTransferPair(t)
	createSceneMatchTransferProvider(t, database, target.LibraryID, "stashdb")
	equivalent := createSceneMatchTransferProvider(t, database, target.LibraryID, "custom-stashdb")
	preview, err := database.PreviewSceneMatchTransfer(ctx, source.LibraryID, target.LibraryID)
	if err != nil || len(preview.Attachments) != 1 || preview.Attachments[0].Namespace != "stashdb" {
		t.Fatalf("preview did not select the canonical configuration: %+v, %v", preview, err)
	}
	candidates, err := database.UpsertMetadataMatchCandidates(ctx, equivalent.ID, target.ID, "scene",
		[]storage.MetadataMatchCandidateInput{{ExternalID: "shared-match", DisplayName: "Rejected match",
			EvidenceJSON: json.RawMessage(`{}`)}}, time.Now().UTC())
	if err != nil || len(candidates) != 1 {
		t.Fatalf("record target match candidate: %+v, %v", candidates, err)
	}
	if _, err := database.ReviewMetadataMatchCandidate(ctx, equivalent.ID, candidates[0].ID, storage.MetadataMatchKeepSeparate, "operator"); err != nil {
		t.Fatal(err)
	}
	updated, err := database.PreviewSceneMatchTransfer(ctx, source.LibraryID, target.LibraryID)
	if err != nil || len(updated.Attachments) != 0 || len(updated.Conflicts) != 1 ||
		updated.Conflicts[0].Reason != "target_match_rejected" || updated.Fingerprint == preview.Fingerprint {
		t.Fatalf("preview missed the rejection: %+v, %v", updated, err)
	}
	if _, err := database.ApplySceneMatchTransfer(ctx, preview); !errors.Is(err, storage.ErrSceneMatchTransferStale) {
		t.Fatalf("apply of newly rejected match: %v", err)
	}
}

func createSceneMatchTransferPair(t *testing.T) (context.Context, *storage.Database, storage.Scene, storage.Scene) {
	t.Helper()
	ctx := context.Background()
	database := storagetest.Open(t)
	source := createReconciliationLibrary(t, database, "Source")
	target := createReconciliationLibrary(t, database, "Target")
	for _, library := range []storage.Library{source, target} {
		files := createReconciliationSource(t, database, library.ID, library.Name+" videos", t.TempDir())
		observeReconciliationFile(t, database, library.ID, files.ID, "Scene.mp4", fmt.Sprintf("%064x", 1), 100)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{
		BlobID: work.BlobID, Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000,
	}); err != nil {
		t.Fatal(err)
	}
	sceneIn := func(libraryID string) storage.Scene {
		t.Helper()
		scenes, err := database.ListScenes(ctx, libraryID)
		if err != nil || len(scenes) != 1 {
			t.Fatalf("scanned scene: %+v, %v", scenes, err)
		}
		return scenes[0]
	}
	from, to := sceneIn(source.ID), sceneIn(target.ID)
	aliases := []storage.CreateExternalAliasParams{{Namespace: "stashdb", ExternalID: "shared-match"}}
	if _, err := database.UpdateScene(ctx, from.ID, storage.UpdateSceneParams{
		Title: from.Title, Actor: "operator", Aliases: &aliases,
	}); err != nil {
		t.Fatal(err)
	}
	return ctx, database, from, to
}

func createSceneMatchTransferProvider(t *testing.T, database *storage.Database, libraryID, key string) storage.MetadataProvider {
	t.Helper()
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: libraryID, Key: key, Name: key, Version: "1",
		AllowedFields: []string{"external_alias", "urls", "performers"}, Endpoint: "https://stashdb.org/graphql",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		RefreshPolicy: storage.MetadataRefreshPolicyOnInterest,
	})
	if err != nil {
		t.Fatal(err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	return provider
}
