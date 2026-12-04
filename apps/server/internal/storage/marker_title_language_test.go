package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func ptr[T any](value T) *T { return &value }

func TestManualMarkerTitleLanguageFollowsTheEditor(t *testing.T) {
	t.Parallel()
	database, _, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	marker, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scenes[0].ID, Title: "Anfang", TitleLanguage: "de-de", StartMS: 0,
	})
	if err != nil || marker.TitleLanguage != "de-DE" {
		t.Fatalf("create = %#v, %v", marker, err)
	}
	if _, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scenes[0].ID, Title: "Bad", TitleLanguage: "german", StartMS: 1,
	}); !errors.Is(err, storage.ErrSceneMarkerInvalid) {
		t.Fatalf("invalid language = %v", err)
	}
	// Timing alone keeps the language; a new title without one clears it.
	marker, err = database.UpdateSceneMarker(ctx, marker.ID, storage.UpdateSceneMarkerParams{StartMS: ptr(int64(5))})
	if err != nil || marker.TitleLanguage != "de-DE" {
		t.Fatalf("timing update = %#v, %v", marker, err)
	}
	marker, err = database.UpdateSceneMarker(ctx, marker.ID, storage.UpdateSceneMarkerParams{Title: ptr("Opening")})
	if err != nil || marker.TitleLanguage != "" {
		t.Fatalf("retitle without language = %#v, %v", marker, err)
	}
	marker, err = database.UpdateSceneMarker(ctx, marker.ID, storage.UpdateSceneMarkerParams{
		Title: ptr("Ouverture"), TitleLanguage: ptr("fr"),
	})
	if err != nil || marker.TitleLanguage != "fr" {
		t.Fatalf("retitle with language = %#v, %v", marker, err)
	}
	marker, err = database.UpdateSceneMarker(ctx, marker.ID, storage.UpdateSceneMarkerParams{TitleLanguage: ptr("und")})
	if err != nil || marker.TitleLanguage != "" {
		t.Fatalf("und = %#v, %v", marker, err)
	}
	listed, err := database.ListSceneMarkers(ctx, scenes[0].ID)
	if err != nil || len(listed) != 1 || listed[0].TitleLanguage != "" {
		t.Fatalf("list = %#v, %v", listed, err)
	}
}

func markerLanguageProvider(t *testing.T, database *storage.Database, libraryID string) storage.MetadataProvider {
	t.Helper()
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: libraryID, Key: "timestamp-trade", Name: "timestamp.trade", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTimestampTradePluginID,
		ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint:       "https://timestamp.trade", AllowedFields: []string{"marker_set"}, RequestBudget: 25,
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

func markerSetClaim(language, markers string) storage.ProviderMetadataClaim {
	return storage.ProviderMetadataClaim{Field: "marker_set", Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC(),
		TitleLanguage: language, EvidenceJSON: json.RawMessage(`{"pullOnly":true}`),
		ValueJSON: json.RawMessage(`{"namespace":"timestamp-trade","sceneExternalId":"tt","cursor":"","complete":true,` +
			`"policy":"review","markers":` + markers + `}`)}
}

func TestProviderMarkersTakeThePluginTitleLanguage(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	provider := markerLanguageProvider(t, database, library.ID)
	claim := markerSetClaim("en", `[{"externalId":"m-1","title":"Opening","startMs":1000,"endMs":1000}]`)
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID,
		[]storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatal(err)
	}
	items, err := database.ListProviderMarkers(ctx, provider.ID, scenes[0].ID, "", 10)
	if err != nil || len(items) != 1 || items[0].TitleLanguage != "en" {
		t.Fatalf("items = %#v, %v", items, err)
	}
	markers, err := database.ListSceneMarkers(ctx, scenes[0].ID)
	if err != nil || len(markers) != 1 || markers[0].TitleLanguage != "en" {
		t.Fatalf("markers = %#v, %v", markers, err)
	}
	// An explicit replace takes the provider's title and its language.
	if _, err := database.UpdateSceneMarker(ctx, markers[0].ID, storage.UpdateSceneMarkerParams{
		Title: ptr("Anfang"), TitleLanguage: ptr("de"),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ReviewProviderMarkers(ctx, storage.ReviewProviderMarkersParams{ProviderID: provider.ID,
		SceneID: scenes[0].ID, Policy: storage.ProviderMarkerPolicyExplicitReplace, Actor: "operator",
		ExternalIDs: []string{"m-1"}}); err != nil {
		t.Fatal(err)
	}
	marker, err := database.GetSceneMarker(ctx, markers[0].ID)
	if err != nil || marker.Title != "Opening" || marker.TitleLanguage != "en" {
		t.Fatalf("replaced = %#v, %v", marker, err)
	}
	invalid := markerSetClaim("english", `[{"externalId":"m-2","title":"Two","startMs":2000,"endMs":2000}]`)
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID,
		[]storage.ProviderMetadataClaim{invalid}); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("invalid language = %v", err)
	}
}

func TestMarkerTitleLanguageBackfillUsesProvenance(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	provider := markerLanguageProvider(t, database, library.ID)
	// Imported before plugins declared a language.
	claim := markerSetClaim("", `[{"externalId":"m-1","title":"Opening","startMs":1000,"endMs":1000},`+
		`{"externalId":"m-2","title":"Middle","startMs":2000,"endMs":2000},`+
		`{"externalId":"m-3","title":"Ending","startMs":3000,"endMs":3000}]`)
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID,
		[]storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatal(err)
	}
	manual, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scenes[0].ID, Title: "Manual", StartMS: 9000,
	})
	if err != nil {
		t.Fatal(err)
	}
	markers, err := database.ListSceneMarkers(ctx, scenes[0].ID)
	if err != nil || len(markers) != 4 {
		t.Fatalf("markers = %#v, %v", markers, err)
	}
	byTitle := map[string]storage.SceneMarker{}
	for _, marker := range markers {
		if marker.TitleLanguage != "" {
			t.Fatalf("language before backfill: %#v", marker)
		}
		byTitle[marker.Title] = marker
	}
	// Retitled since: the provider no longer wrote it. Set: never changes.
	if _, err := database.UpdateSceneMarker(ctx, byTitle["Middle"].ID, storage.UpdateSceneMarkerParams{
		Title: ptr("Mitte")}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateSceneMarker(ctx, byTitle["Ending"].ID, storage.UpdateSceneMarkerParams{
		TitleLanguage: ptr("fr")}); err != nil {
		t.Fatal(err)
	}
	filled, err := database.BackfillMarkerTitleLanguages(ctx, map[string]string{
		storage.MetadataTimestampTradePluginID: "en", "app.velvetproject.metadata.other": "de", "bad": "english",
	})
	if err != nil || filled != 1 {
		t.Fatalf("filled = %d, %v", filled, err)
	}
	want := map[string]string{byTitle["Opening"].ID: "en", byTitle["Middle"].ID: "", byTitle["Ending"].ID: "fr", manual.ID: ""}
	for id, language := range want {
		marker, err := database.GetSceneMarker(ctx, id)
		if err != nil || marker.TitleLanguage != language {
			t.Fatalf("marker %s = %#v, %v; want %q", id, marker, err, language)
		}
	}
	items, err := database.ListProviderMarkers(ctx, provider.ID, scenes[0].ID, "", 10)
	if err != nil || len(items) != 3 {
		t.Fatalf("items = %#v, %v", items, err)
	}
	for _, item := range items {
		if item.TitleLanguage != "en" {
			t.Fatalf("item = %#v", item)
		}
	}
	if filled, err := database.BackfillMarkerTitleLanguages(ctx, map[string]string{
		storage.MetadataTimestampTradePluginID: "en"}); err != nil || filled != 0 {
		t.Fatalf("second pass = %d, %v", filled, err)
	}
}
