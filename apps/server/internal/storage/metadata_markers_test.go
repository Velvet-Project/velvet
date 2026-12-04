package storage_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestProviderMarkerReviewIsPullOnlyToleranceAwareAndPreservesManualMarkersUntilExplicitReplace(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "timestamp-trade", Name: "timestamp.trade", Version: "1",
		Adapter: storage.MetadataProviderAdapterMarkerFeed, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/markers", AllowedFields: []string{"marker_set"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatalf("create marker provider: %v", err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator")
	if err != nil {
		t.Fatalf("enable marker provider: %v", err)
	}
	manual, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scenes[0].ID, Title: "Chapter", StartMS: 10_020,
	})
	if err != nil {
		t.Fatalf("create manual marker: %v", err)
	}
	now := time.Now().UTC()
	claim := storage.ProviderMetadataClaim{Field: "marker_set", Confidence: 1, Authority: 50, ObservedAt: now,
		EvidenceJSON: json.RawMessage(`{"pullOnly":true,"submittedLocalData":false}`),
		ValueJSON:    json.RawMessage(`{"namespace":"timestamp-trade","sceneExternalId":"remote-scene","cursor":"","complete":true,"policy":"review","markers":[{"externalId":"m-1","title":"Chapter","startMs":10000,"endMs":10000},{"externalId":"m-2","title":"Second","startMs":20000,"endMs":21000}]}`)}
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatalf("accumulate marker claim: %v", err)
	}
	claim.ObservedAt = claim.ObservedAt.Add(time.Minute)
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatalf("repeat marker evidence must retain its persisted claim identity: %v", err)
	}
	pending, err := database.ListProviderMarkers(ctx, provider.ID, scenes[0].ID, storage.ProviderMarkerPending, 100)
	if err != nil || len(pending) != 2 {
		t.Fatalf("marker evidence did not enter review: %#v, %v", pending, err)
	}
	applied, err := database.ReviewProviderMarkers(ctx, storage.ReviewProviderMarkersParams{
		ProviderID: provider.ID, SceneID: scenes[0].ID, Policy: storage.ProviderMarkerPolicyFill, Actor: "operator",
	})
	if err != nil || len(applied) != 2 || applied[0].MarkerID == nil || *applied[0].MarkerID != manual.ID {
		t.Fatalf("fill did not tolerance-dedupe the manual marker: %#v, %v", applied, err)
	}
	page, err := database.ListSceneMarkersPage(ctx, storage.ListSceneMarkersPageParams{SceneID: scenes[0].ID, Limit: 100})
	if err != nil || page.Total != 2 || page.Items[0].StartMS != 10_020 {
		t.Fatalf("fill overwrote manual authority or duplicated markers: %#v, %v", page, err)
	}
	claim.ObservedAt = now.Add(time.Minute)
	claim.ValueJSON = json.RawMessage(`{"namespace":"timestamp-trade","sceneExternalId":"remote-scene","cursor":"","complete":true,"policy":"review","markers":[{"externalId":"m-1","title":"Chapter","startMs":11000,"endMs":12000}]}`)
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatalf("refresh marker claim: %v", err)
	}
	removed, err := database.ListProviderMarkers(ctx, provider.ID, scenes[0].ID, storage.ProviderMarkerRemoved, 100)
	if err != nil || len(removed) != 1 || removed[0].ExternalID != "m-2" {
		t.Fatalf("refresh did not preserve removed provider provenance: %#v, %v", removed, err)
	}
	if _, err := database.ReviewProviderMarkers(ctx, storage.ReviewProviderMarkersParams{ProviderID: provider.ID,
		SceneID: scenes[0].ID, Policy: storage.ProviderMarkerPolicyExplicitReplace, Actor: "operator", ExternalIDs: []string{"m-1"}}); err != nil {
		t.Fatalf("explicit replace review failed: %v", err)
	}
	updated, err := database.GetSceneMarker(ctx, manual.ID)
	if err != nil || updated.StartMS != 11_000 {
		t.Fatalf("explicit replacement did not apply reviewed provider timing: %#v, %v", updated, err)
	}
}

func TestTimestampTradePullFillsAnEmptySceneAndLeavesExistingMarkers(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 2)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "timestamp-trade", Name: "timestamp.trade", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTimestampTradePluginID,
		ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint:       "https://timestamp.trade", AllowedFields: []string{"marker_set"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatalf("create timestamp trade provider: %v", err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator")
	if err != nil {
		t.Fatalf("enable timestamp trade provider: %v", err)
	}
	now := time.Now().UTC()
	claim := storage.ProviderMetadataClaim{Field: "marker_set", Confidence: 1, Authority: 50, ObservedAt: now,
		EvidenceJSON: json.RawMessage(`{"pullOnly":true,"submittedLocalData":false}`),
		ValueJSON:    json.RawMessage(`{"namespace":"timestamp-trade","sceneExternalId":"tt-scene","cursor":"","complete":true,"policy":"review","markers":[{"externalId":"m-1","title":"Opening","startMs":12500,"endMs":12500}]}`)}
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatalf("pull markers onto an empty scene: %v", err)
	}
	page, err := database.ListSceneMarkersPage(ctx, storage.ListSceneMarkersPageParams{SceneID: scenes[0].ID, Limit: 100})
	if err != nil || page.Total != 1 || page.Items[0].Title != "Opening" || page.Items[0].StartMS != 12500 {
		t.Fatalf("empty scene did not receive the pulled marker: %#v, %v", page, err)
	}
	manual, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scenes[1].ID, Title: "Kept", StartMS: 1000,
	})
	if err != nil {
		t.Fatalf("create existing marker: %v", err)
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[1].ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatalf("pull markers onto a scene that already has markers: %v", err)
	}
	kept, err := database.ListSceneMarkersPage(ctx, storage.ListSceneMarkersPageParams{SceneID: scenes[1].ID, Limit: 100})
	pending, pendingErr := database.ListProviderMarkers(ctx, provider.ID, scenes[1].ID, storage.ProviderMarkerPending, 100)
	if err != nil || pendingErr != nil || kept.Total != 1 || kept.Items[0].ID != manual.ID || len(pending) != 1 {
		t.Fatalf("pull replaced existing markers: kept=%#v pending=%#v err=%v %v", kept, pending, err, pendingErr)
	}
}

// Connecting timestamp.trade must cover scenes matched before it existed,
// not only scenes that gain a stash-box id afterwards.
func TestEnablingTimestampTradeQueuesScenesAlreadyMatched(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 2)
	ctx := context.Background()
	stashdb, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1", Adapter: storage.MetadataProviderAdapterStashBox,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias"},
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.AccumulateSceneMetadataClaims(ctx, stashdb.ID, scenes[0].ID, []storage.ProviderMetadataClaim{{
		Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"stashdb","externalId":"matched-scene"}`),
		EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "timestamp-trade", Name: "timestamp.trade", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTimestampTradePluginID,
		ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint:       "https://timestamp.trade", AllowedFields: []string{"marker_set"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatal(err)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Minute), 100)
	if err != nil {
		t.Fatal(err)
	}
	queued := map[string]bool{}
	for _, target := range targets {
		if target.ProviderID == provider.ID {
			queued[target.EntityID] = true
		}
	}
	if !queued[scenes[0].ID] || queued[scenes[1].ID] || len(queued) != 1 {
		t.Fatalf("timestamp.trade must queue exactly the already matched scene: %#v", queued)
	}
}

// A marker that appears on two incomplete pages of one
// paged sync is remembered once. The second page's insert of the same seen
// row conflicts; ignoring that error inside the transaction aborted it on
// PostgreSQL (SQLSTATE 25P02), so the page and its cursor were lost.
func TestAMarkerOnTwoIncompletePagesIsRememberedOnceAndTheCursorAdvances(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "timestamp-trade", Name: "timestamp.trade", Version: "1",
		Adapter: storage.MetadataProviderAdapterMarkerFeed, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/markers", AllowedFields: []string{"marker_set"}, RequestBudget: 25,
	})
	if err != nil {
		t.Fatalf("create marker provider: %v", err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatalf("enable marker provider: %v", err)
	}
	now := time.Now().UTC()
	for index, page := range []struct{ cursor, markers string }{
		{"page-2", `[{"externalId":"m-1","title":"Opening","startMs":10000,"endMs":10000}]`},
		{"page-3", `[{"externalId":"m-1","title":"Opening","startMs":10000,"endMs":10000},` +
			`{"externalId":"m-2","title":"Second","startMs":20000,"endMs":21000}]`},
	} {
		claim := storage.ProviderMetadataClaim{Field: "marker_set", Confidence: 1, Authority: 50,
			ObservedAt:   now.Add(time.Duration(index) * time.Minute),
			EvidenceJSON: json.RawMessage(`{"pullOnly":true,"submittedLocalData":false}`),
			ValueJSON: json.RawMessage(`{"namespace":"timestamp-trade","sceneExternalId":"remote-scene","cursor":"` +
				page.cursor + `","complete":false,"policy":"review","markers":` + page.markers + `}`)}
		if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID,
			[]storage.ProviderMetadataClaim{claim}); err != nil {
			t.Fatalf("accumulate incomplete marker page %s: %v", page.cursor, err)
		}
		cursor, err := database.GetMetadataProviderSyncCursor(ctx, provider.ID, scenes[0].ID, "markers")
		if err != nil || cursor != page.cursor {
			t.Fatalf("cursor after %s = %q, %v", page.cursor, cursor, err)
		}
	}
	for _, externalID := range []string{"m-1", "m-2"} {
		seen, err := storage.ProviderSyncSeenCountForTest(ctx, database, provider.ID, scenes[0].ID, "markers", externalID)
		if err != nil || seen != 1 {
			t.Fatalf("%s is remembered %d times, %v; want once", externalID, seen, err)
		}
	}
}
