package storage_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func creditsProvider(t *testing.T, database *storage.Database, libraryID, key string) storage.MetadataProvider {
	t.Helper()
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: libraryID, Key: key, Name: key, Version: "1", Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: "app.velvetproject.metadata.credits-fixture", Endpoint: "https://metadata.invalid",
		AllowedFields: []string{"cast_names", "credits", "performers"}, RequestBudget: 5,
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, ContentProfile: provider.ContentProfile}, "operator")
	if err != nil {
		t.Fatalf("enable provider: %v", err)
	}
	return provider
}

func creditClaim(field, value string) storage.ProviderMetadataClaim {
	return storage.ProviderMetadataClaim{Field: field, ValueJSON: json.RawMessage(value), EvidenceJSON: json.RawMessage(`{}`),
		Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}
}

func TestSceneCreditsLinkPerformersOnlyByProviderID(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	names := creditsProvider(t, database, library.ID, "names-only")
	if err := database.AccumulateSceneMetadataClaims(ctx, names.ID, scenes[0].ID, []storage.ProviderMetadataClaim{
		creditClaim("cast_names", `[" Actor One ","","Actor Two"]`)}); err != nil {
		t.Fatalf("accumulate cast names: %v", err)
	}
	credits, err := database.SceneCredits(ctx, scenes[0].ID)
	if err != nil || len(credits) != 2 || credits[0] != (storage.SceneCredit{Role: storage.SceneCreditCast, Name: "Actor One"}) {
		t.Fatalf("cast names = %#v, %v", credits, err)
	}

	provider := creditsProvider(t, database, library.ID, "full-credits")
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, []storage.ProviderMetadataClaim{
		creditClaim("performers", `[{"performer":{"id":"p-7","name":"Actor One"},"as":"Captain"}]`),
		creditClaim("credits", `[
			{"role":"cast","name":"Actor One","character":"Captain","person":{"id":"p-7"}},
			{"role":"cast","name":"Actor One","person":{"id":"p-9"}},
			{"role":"cast","name":"Actor Elsewhere","person":{"id":"p-7","namespace":"another-provider"}},
			{"role":"director","name":"Director One","character":"Ignored","person":{"id":"p-8","namespace":"full-credits:person"}},
			{"role":"grip","name":"Not A Role"},
			{"role":"writer","name":""}
		]`)}); err != nil {
		t.Fatalf("accumulate credits: %v", err)
	}
	credits, err = database.SceneCredits(ctx, scenes[0].ID)
	if err != nil || len(credits) != 4 {
		t.Fatalf("credits = %#v, %v", credits, err)
	}
	if credits[0].PerformerID == "" || credits[0].Character != "Captain" || credits[1].PerformerID != "" || credits[2].PerformerID != "" {
		t.Fatalf("credits linked by something other than the provider ID: %#v", credits)
	}
	if credits[2].Name != "Actor Elsewhere" || credits[3] != (storage.SceneCredit{Role: storage.SceneCreditDirector, Name: "Director One"}) {
		t.Fatalf("unexpected crew: %#v", credits[2:])
	}
	empty, err := database.SceneCredits(ctx, "00000000-0000-4000-8000-000000000099")
	if err != nil || len(empty) != 0 {
		t.Fatalf("a scene without claims = %#v, %v", empty, err)
	}
}
