package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestMetadataClaimsResolveDeterministicallyAndOverridesRemainReversible(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Original name",
	})
	if err != nil {
		t.Fatalf("create metadata identity: %v", err)
	}
	firstProvider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "local-one", Name: "Local provider one", Version: "1",
		AllowedFields: []string{"name"},
	})
	if err != nil {
		t.Fatalf("create first metadata provider: %v", err)
	}
	secondProvider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "local-two", Name: "Local provider two", Version: "2",
		AllowedFields: []string{"name"},
	})
	if err != nil {
		t.Fatalf("create second metadata provider: %v", err)
	}
	observed := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	if _, err := database.AccumulateMetadataClaims(ctx, firstProvider.ID, entity.ID, []storage.ProviderMetadataClaim{{
		Field: "name", ValueJSON: json.RawMessage(`"Provider one"`), EvidenceJSON: json.RawMessage(`{"match":"alias"}`),
		Confidence: 0.8, Authority: 20, ObservedAt: observed,
	}}); err != nil {
		t.Fatalf("accumulate first provider claim: %v", err)
	}
	if _, err := database.AccumulateMetadataClaims(ctx, secondProvider.ID, entity.ID, []storage.ProviderMetadataClaim{{
		Field: "name", ValueJSON: json.RawMessage(`"Provider two"`), EvidenceJSON: json.RawMessage(`{"match":"operator-id"}`),
		Confidence: 0.95, Authority: 20, ObservedAt: observed.Add(time.Minute),
	}}); err != nil {
		t.Fatalf("accumulate second provider claim: %v", err)
	}
	resolution, err := database.ResolveMetadataField(ctx, entity.ID, "name")
	if err != nil || string(resolution.ValueJSON) != `"Provider two"` || resolution.Source != storage.MetadataResolutionClaim ||
		resolution.ProviderKey != secondProvider.Key || resolution.Reason != "highest confidence among equal-authority claims" {
		t.Fatalf("metadata claim resolution was not deterministic and explainable: %#v, %v", resolution, err)
	}
	if resolution.CandidateCount != 2 {
		t.Fatalf("metadata resolution lost competing claims: %#v", resolution)
	}
	override, overridden, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{
		EntityID: entity.ID, Field: "name", ValueJSON: json.RawMessage(`"User choice"`), Actor: "operator-1",
	})
	if err != nil || string(overridden.ValueJSON) != `"User choice"` || overridden.Source != storage.MetadataResolutionOverride {
		t.Fatalf("user override did not win resolution: %#v, %#v, %v", override, overridden, err)
	}
	cleared, err := database.ClearMetadataOverride(ctx, entity.ID, "name", "operator-1")
	if err != nil || cleared == nil || string(cleared.ValueJSON) != `"Provider two"` || cleared.Source != storage.MetadataResolutionClaim {
		t.Fatalf("clearing override did not reveal preserved provider evidence: %#v, %v", cleared, err)
	}
	claims, err := database.ListMetadataClaims(ctx, entity.ID, "name")
	if err != nil || len(claims) != 2 {
		t.Fatalf("override lifecycle destroyed lower-authority evidence: %#v, %v", claims, err)
	}
	history, err := database.ListMetadataOverrideHistory(ctx, entity.ID, "name")
	if err != nil || len(history) != 1 || history[0].ClearedAt == nil || history[0].ClearedBy != "operator-1" {
		t.Fatalf("override history is not durable and reversible: %#v, %v", history, err)
	}
}

func TestCatalogGraphKeepsManualDetailsAboveRefreshedProviderClaims(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Example performer",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "profile", Name: "Profile source", Version: "1", AllowedFields: []string{"country"},
	})
	if err != nil {
		t.Fatal(err)
	}
	observed := time.Now().UTC()
	for index, value := range []string{`"US"`, `"GB"`} {
		if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, entity.ID, []storage.ProviderMetadataClaim{{
			Field: "country", ValueJSON: json.RawMessage(value), EvidenceJSON: json.RawMessage(`{}`),
			Confidence: 1, Authority: 100, ObservedAt: observed.Add(time.Duration(index) * time.Minute),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	for field, value := range map[string]string{"country": `"CZ"`, "birth_date": `"2005"`} {
		if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{
			EntityID: entity.ID, Field: field, ValueJSON: json.RawMessage(value), Actor: "operator",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A later, equally authoritative provider result must not replace an explicit edit.
	if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, entity.ID, []storage.ProviderMetadataClaim{{
		Field: "country", ValueJSON: json.RawMessage(`"FR"`), EvidenceJSON: json.RawMessage(`{}`),
		Confidence: 1, Authority: 100, ObservedAt: observed.Add(2 * time.Minute),
	}}); err != nil {
		t.Fatal(err)
	}
	graph, err := database.GetCatalogEntityGraph(ctx, entity.ID)
	if err != nil {
		t.Fatal(err)
	}
	for field, value := range map[string]string{"country": `"CZ"`, "birth_date": `"2005"`} {
		count := 0
		for _, claim := range graph.Claims {
			if claim.Field != field {
				continue
			}
			count++
			if string(claim.ValueJSON) != value || claim.Provider != "manual" {
				t.Fatalf("graph exposed provider data instead of the manual %s: %#v", field, claim)
			}
		}
		if count != 1 {
			t.Fatalf("graph must expose one effective %s value, got %d", field, count)
		}
	}
	raw, err := database.ListMetadataClaims(ctx, entity.ID, "country")
	if err != nil || len(raw) != 3 {
		t.Fatalf("lost provider evidence: %#v, %v", raw, err)
	}
	if _, err := database.ClearMetadataOverride(ctx, entity.ID, "country", "operator"); err != nil {
		t.Fatal(err)
	}
	graph, err = database.GetCatalogEntityGraph(ctx, entity.ID)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, claim := range graph.Claims {
		if claim.Field == "country" {
			count++
			if claim.Provider == "manual" {
				t.Fatal("cleared override still in graph")
			}
		}
	}
	if count != 3 {
		t.Fatalf("clearing override did not restore provider claims: %d", count)
	}
}

func TestMatchedSceneEnrollsNewRelatedIdentitiesWithoutResettingTheirRefreshDeadline(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1", Adapter: storage.MetadataProviderAdapterStashBox,
		Endpoint: "https://stashdb.org/graphql", ImageHosts: []string{"images.example"}, AllowedFields: []string{"external_alias", "performers", "studio", "performer_image_set", "studio_image_set"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, AutoGalleryPull: true, RefreshIntervalHours: 24, ContentProfile: storage.MetadataContentProfileAdult}, "operator"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Add(time.Minute)
	for i := 0; i < 3; i++ {
		targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, now, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, target := range targets {
			if err := database.MarkMetadataProviderRefreshScheduled(ctx, target, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	claims := []storage.ProviderMetadataClaim{{Field: "performers", ValueJSON: json.RawMessage(`[{"performer":{"id":"person-a","name":"Test Person"}}]`), EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50, ObservedAt: now}}
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, claims); err != nil {
		t.Fatal(err)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, now, 100)
	if err != nil || len(targets) != 1 || targets[0].EntityID == scenes[0].ID {
		t.Fatalf("new performer follow-up = %#v, %v", targets, err)
	}
	if err := database.MarkMetadataProviderRefreshScheduled(ctx, targets[0], now); err != nil {
		t.Fatal(err)
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, claims); err != nil {
		t.Fatal(err)
	}
	targets, err = database.ListDueMetadataProviderRefreshTargets(ctx, now.Add(time.Minute), 100)
	if err != nil || len(targets) != 0 {
		t.Fatalf("same match repeated completed/scheduled follow-up: %#v, %v", targets, err)
	}
}

func TestSceneProviderClaimsCreateAndDeduplicateCanonicalPerformersAndStudio(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	first, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		AllowedFields: []string{"performers", "studio"},
	})
	if err != nil {
		t.Fatalf("create first provider: %v", err)
	}
	second, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "theporndb", Name: "ThePornDB", Version: "stash-box-v1",
		AllowedFields: []string{"performers", "studio"},
	})
	if err != nil {
		t.Fatalf("create second provider: %v", err)
	}
	observed := time.Date(2026, 8, 24, 12, 0, 0, 0, time.UTC)
	providerClaims := func(performerID, studioID string) []storage.ProviderMetadataClaim {
		return []storage.ProviderMetadataClaim{
			{Field: "performers", ValueJSON: json.RawMessage(`[{"performer":{"id":"` + performerID + `","name":"Jane Doe"},"as":"Jane"}]`),
				EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50, ObservedAt: observed},
			{Field: "studio", ValueJSON: json.RawMessage(`{"id":"` + studioID + `","name":"North Studio"}`),
				EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50, ObservedAt: observed},
		}
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, first.ID, scenes[0].ID, providerClaims("performer-a", "studio-a")); err != nil {
		t.Fatalf("apply first provider identities: %v", err)
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, second.ID, scenes[0].ID, providerClaims("performer-b", "studio-b")); err != nil {
		t.Fatalf("apply second provider identities: %v", err)
	}
	acceptedAt := observed
	tmdb, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "tmdb", Name: "TMDB", Version: "tmdb-v3-credits-v1",
		Adapter: storage.MetadataProviderAdapterTMDB, ContentProfile: storage.MetadataContentProfileGeneral,
		Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"external_alias", "performers", "studio"},
		TermsAcceptedAt: &acceptedAt,
	})
	if err != nil {
		t.Fatalf("create TMDB provider: %v", err)
	}
	film := "film"
	if _, err := database.UpdateScene(ctx, scenes[0].ID, storage.UpdateSceneParams{Title: scenes[0].Title, Actor: "operator", ContentTypeOverride: &film}); err != nil {
		t.Fatal(err)
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, tmdb.ID, scenes[0].ID, []storage.ProviderMetadataClaim{
		{Field: "performers", ValueJSON: json.RawMessage(`[{"performer":{"id":"77","name":"Jane Doe","namespace":"tmdb:person"},"as":"Jane"}]`),
			EvidenceJSON: json.RawMessage(`{"match":"tmdb"}`), Confidence: 1, Authority: 50, ObservedAt: observed},
		{Field: "studio", ValueJSON: json.RawMessage(`{"id":"77","name":"North Studio","namespace":"tmdb:company"}`),
			EvidenceJSON: json.RawMessage(`{"match":"tmdb"}`), Confidence: 1, Authority: 50, ObservedAt: observed},
	}); err != nil {
		t.Fatalf("apply TMDB identities: %v", err)
	}

	performers, err := database.ListCatalogEntities(ctx, library.ID, storage.CatalogEntityPerformer)
	if err != nil || len(performers) != 1 || performers[0].Name != "Jane Doe" {
		t.Fatalf("performers were not deduplicated: %#v, %v", performers, err)
	}
	studios, err := database.ListCatalogEntities(ctx, library.ID, storage.CatalogEntityStudio)
	if err != nil || len(studios) != 1 || studios[0].Name != "North Studio" {
		t.Fatalf("studio was not deduplicated: %#v, %v", studios, err)
	}
	for _, expected := range []struct {
		namespace, externalID, entityID string
	}{{"stashdb", "performer-a", performers[0].ID}, {"theporndb", "performer-b", performers[0].ID},
		{"tmdb:person", "77", performers[0].ID}, {"stashdb", "studio-a", studios[0].ID},
		{"theporndb", "studio-b", studios[0].ID}, {"tmdb:company", "77", studios[0].ID}} {
		resolved, resolveErr := database.ResolveCatalogEntityAlias(ctx, library.ID, expected.namespace, expected.externalID)
		if resolveErr != nil || resolved != expected.entityID {
			t.Fatalf("provider identity alias was not retained: %#v, %q, %v", expected, resolved, resolveErr)
		}
	}
	relatedPerformers, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer)
	if err != nil || len(relatedPerformers) != 1 || relatedPerformers[0].ID != performers[0].ID {
		t.Fatalf("scene performer relationship was not applied: %#v, %v", relatedPerformers, err)
	}
	relatedStudios, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityStudio)
	if err != nil || len(relatedStudios) != 1 || relatedStudios[0].ID != studios[0].ID {
		t.Fatalf("scene studio relationship was not applied: %#v, %v", relatedStudios, err)
	}
}

func TestSceneProviderStudiosJoinOnlyOnDedicatedWebsiteAndNameOrAKA(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 6)
	ctx := context.Background()
	providers := make([]storage.MetadataProvider, 2)
	for index, key := range []string{"stashdb", "theporndb"} {
		provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: key, Name: key, Version: "stash-box-v1",
			AllowedFields: []string{"studio"},
		})
		if err != nil {
			t.Fatal(err)
		}
		providers[index] = provider
	}
	apply := func(provider storage.MetadataProvider, sceneID, value string) {
		t.Helper()
		if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, sceneID, []storage.ProviderMetadataClaim{{
			Field: "studio", ValueJSON: json.RawMessage(value), EvidenceJSON: json.RawMessage(`{"match":"id"}`),
			Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC(),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	apply(providers[0], scenes[0].ID, `{"id":"stash-vrp","name":"VirtualRealFilm","urls":[{"url":"https://virtualrealfilm.com/"}]}`)
	// The AKA equals the stashdb name on the shared match key; "Virtual
	// Real Porn" would not.
	apply(providers[1], scenes[1].ID, `{"id":"tpdb-vrp","name":"VRP","aliases":["VirtualRealFilm!"],"urls":[{"url":"https://virtualrealfilm.com"}]}`)
	firstStudio, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityStudio)
	if err != nil || len(firstStudio) != 1 {
		t.Fatalf("first studio = %#v, %v", firstStudio, err)
	}
	secondStudio, err := database.ListSceneCatalogEntities(ctx, scenes[1].ID, storage.CatalogEntityStudio)
	if err != nil || len(secondStudio) != 1 || secondStudio[0].ID != firstStudio[0].ID {
		t.Fatalf("website and AKA did not resolve the same studio: %#v, %v", secondStudio, err)
	}
	for _, expected := range []struct{ namespace, id string }{{"stashdb", "stash-vrp"}, {"theporndb", "tpdb-vrp"}} {
		resolved, resolveErr := database.ResolveCatalogEntityAlias(ctx, library.ID, expected.namespace, expected.id)
		if resolveErr != nil || resolved != firstStudio[0].ID {
			t.Fatalf("provider alias %s = %q, %v", expected.namespace, resolved, resolveErr)
		}
	}
	apply(providers[0], scenes[2].ID, `{"id":"stash-family","name":"Fennel.XXX","urls":[{"url":"https://fennel.test"}]}`)
	apply(providers[1], scenes[3].ID, `{"id":"tpdb-family","name":"Fennel XXX","urls":[{"url":"https://newsense.test"}]}`)
	familyA, err := database.ListSceneCatalogEntities(ctx, scenes[2].ID, storage.CatalogEntityStudio)
	if err != nil || len(familyA) != 1 {
		t.Fatal(err)
	}
	familyB, err := database.ListSceneCatalogEntities(ctx, scenes[3].ID, storage.CatalogEntityStudio)
	if err != nil || len(familyB) != 1 || familyA[0].ID == familyB[0].ID {
		t.Fatalf("distinct websites were merged: %#v, %#v, %v", familyA, familyB, err)
	}
	apply(providers[0], scenes[4].ID, `{"id":"stash-other","name":"Same Label","urls":[{"url":"https://samelabel.com"}]}`)
	apply(providers[1], scenes[5].ID, `{"id":"tpdb-other","name":"Same Label","urls":[{"url":"https://differentlabel.com"}]}`)
	sameNameA, err := database.ListSceneCatalogEntities(ctx, scenes[4].ID, storage.CatalogEntityStudio)
	if err != nil || len(sameNameA) != 1 {
		t.Fatal(err)
	}
	sameNameB, err := database.ListSceneCatalogEntities(ctx, scenes[5].ID, storage.CatalogEntityStudio)
	if err != nil || len(sameNameB) != 1 || sameNameA[0].ID == sameNameB[0].ID {
		t.Fatalf("identical names at different sites were merged: %#v, %#v, %v", sameNameA, sameNameB, err)
	}
}

func TestSceneProviderClaimsCreateAndDeduplicateCanonicalTags(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	first, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		AllowedFields: []string{"tags"},
	})
	if err != nil {
		t.Fatalf("create first provider: %v", err)
	}
	second, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "theporndb", Name: "ThePornDB", Version: "stash-box-v1",
		AllowedFields: []string{"tags"},
	})
	if err != nil {
		t.Fatalf("create second provider: %v", err)
	}
	observed := time.Date(2026, 8, 27, 12, 0, 0, 0, time.UTC)
	claim := func(id, name string) storage.ProviderMetadataClaim {
		return storage.ProviderMetadataClaim{Field: "tags",
			ValueJSON:    json.RawMessage(`[{"id":"` + id + `","name":"` + name + `"}]`),
			EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50,
			ObservedAt: observed}
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, first.ID, scenes[0].ID,
		[]storage.ProviderMetadataClaim{claim("tag-a", "Bondage")}); err != nil {
		t.Fatalf("apply first provider tag: %v", err)
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, second.ID, scenes[0].ID,
		[]storage.ProviderMetadataClaim{claim("tag-b", "BONDAGE")}); err != nil {
		t.Fatalf("apply second provider tag: %v", err)
	}

	tags, err := database.ListCatalogEntities(ctx, library.ID, storage.CatalogEntityTag)
	if err != nil || len(tags) != 1 || tags[0].Name != "Bondage" {
		t.Fatalf("provider tags were not matched by canonical name: %#v, %v", tags, err)
	}
	related, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityTag)
	if err != nil || len(related) != 1 || related[0].ID != tags[0].ID {
		t.Fatalf("provider tag was not attached to scene: %#v, %v", related, err)
	}
	for _, expected := range []struct{ namespace, externalID string }{{"stashdb", "tag-a"}, {"theporndb", "tag-b"}} {
		resolved, resolveErr := database.ResolveCatalogEntityAlias(ctx, library.ID, expected.namespace, expected.externalID)
		if resolveErr != nil || resolved != tags[0].ID {
			t.Fatalf("provider tag alias was not retained: %#v, %q, %v", expected, resolved, resolveErr)
		}
	}
}

func TestSceneProviderTitleClaimsPublishCanonicalNameWithoutOverwritingManualEdits(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		AllowedFields: []string{"title"},
	})
	if err != nil {
		t.Fatalf("create title provider: %v", err)
	}
	claim := storage.ProviderMetadataClaim{Field: "title", ValueJSON: json.RawMessage(`"Provider title"`),
		EvidenceJSON: json.RawMessage(`{"match":"fingerprint"}`), Confidence: 1, Authority: 50,
		ObservedAt: time.Now().UTC()}
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID,
		[]storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatalf("accumulate provider title: %v", err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil || graph.Scene.Title != "Provider title" {
		t.Fatalf("provider title was not published: %#v, %v", graph.Scene, err)
	}
	if _, err := database.UpdateScene(ctx, scenes[0].ID, storage.UpdateSceneParams{Title: "Manual title"}); err != nil {
		t.Fatalf("set manual title: %v", err)
	}
	claim.ValueJSON = json.RawMessage(`"Later provider title"`)
	claim.ObservedAt = claim.ObservedAt.Add(time.Hour)
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID,
		[]storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatalf("refresh provider title: %v", err)
	}
	graph, err = database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil || graph.Scene.Title != "Manual title" {
		t.Fatalf("provider title replaced a manual edit: %#v, %v", graph.Scene, err)
	}
}

func TestSceneProviderIdentityReconciliationPreservesManualAndAmbiguousRelationships(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		AllowedFields: []string{"performers", "studio"},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	for range 2 {
		if _, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Alex",
		}); err != nil {
			t.Fatalf("create ambiguous performer: %v", err)
		}
	}
	manualStudio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Operator Studio",
	})
	if err != nil || database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityStudio, []string{manualStudio.ID}) != nil {
		t.Fatalf("seed manual studio: %#v, %v", manualStudio, err)
	}
	claims := []storage.ProviderMetadataClaim{
		{Field: "performers", ValueJSON: json.RawMessage(`[{"performer":{"id":"remote-alex","name":"Alex"},"as":""}]`),
			EvidenceJSON: json.RawMessage(`{"match":"title"}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()},
		{Field: "studio", ValueJSON: json.RawMessage(`{"id":"remote-studio","name":"Provider Studio"}`),
			EvidenceJSON: json.RawMessage(`{"match":"title"}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()},
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, claims); err != nil {
		t.Fatalf("retain ambiguous provider evidence: %v", err)
	}
	performers, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer)
	if err != nil || len(performers) != 0 {
		t.Fatalf("ambiguous performer was silently selected: %#v, %v", performers, err)
	}
	studios, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityStudio)
	if err != nil || len(studios) != 1 || studios[0].ID != manualStudio.ID {
		t.Fatalf("provider replaced the operator studio: %#v, %v", studios, err)
	}
	providerStudios, err := database.ListCatalogEntities(ctx, library.ID, storage.CatalogEntityStudio)
	if err != nil || len(providerStudios) != 1 {
		t.Fatalf("conflicting provider studio created a duplicate: %#v, %v", providerStudios, err)
	}
	// Neither is dropped silently any more: both await Match Review.
	reviews, err := database.ListMetadataMatchCandidates(ctx, provider.ID, scenes[0].ID, storage.MetadataMatchPending, 100)
	kinds := map[string]string{}
	for _, review := range reviews {
		kinds[review.Kind] = review.ExternalID
	}
	if err != nil || len(reviews) != 2 || kinds[storage.MetadataMatchKindPerformerTie] != "remote-alex" ||
		kinds[storage.MetadataMatchKindStudioConflict] != "remote-studio" {
		t.Fatalf("ambiguous and conflicting identities were not held for review: %#v, %v", reviews, err)
	}
}

func TestSceneProviderIdentityCannotClaimAnotherProviderNamespace(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		AllowedFields: []string{"performers"},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	err = database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, []storage.ProviderMetadataClaim{{
		Field: "performers", ValueJSON: json.RawMessage(`[{"performer":{"id":"remote","name":"Injected","namespace":"theporndb"},"as":""}]`),
		EvidenceJSON: json.RawMessage(`{"match":"provider"}`), Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC(),
	}})
	if !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("cross-provider identity namespace was accepted: %v", err)
	}
	performers, listErr := database.ListCatalogEntities(ctx, library.ID, storage.CatalogEntityPerformer)
	if listErr != nil || len(performers) != 0 {
		t.Fatalf("rejected identity mutated the catalog: %#v, %v", performers, listErr)
	}
}

func TestMetadataProviderDefaultsArePrivateAndBoundsFailSafely(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "bounded", Name: "Bounded provider", Version: "1",
		Endpoint: "https://metadata.invalid/claims", SecretReference: "VELVET_METADATA_BOUNDED_TOKEN",
		AllowedFields: []string{"name", "description"},
	})
	if err != nil {
		t.Fatalf("create bounded provider: %v", err)
	}
	if provider.OutboundEnabled || provider.IncludeDrafts || provider.IncludeFingerprints || provider.SecretReference == "" ||
		provider.Timeout != 5*time.Second || provider.MaxRetries != 0 || provider.MaxResultBytes != 64<<10 {
		t.Fatalf("metadata provider defaults are not private and bounded: %#v", provider)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true,
	}, "operator-1")
	if err != nil || !provider.OutboundEnabled || provider.IncludeDrafts || provider.IncludeFingerprints {
		t.Fatalf("explicit provider policy update did not preserve private defaults: %#v, %v", provider, err)
	}
	if _, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "unsafe", Name: "Unsafe", Version: "1", AllowedFields: []string{"name"},
		Timeout: 31 * time.Second,
	}); err == nil {
		t.Fatal("metadata provider accepted an unsafe timeout")
	}
	events, err := database.ListMetadataProviderEvents(ctx, provider.ID, 50)
	if err != nil || len(events) != 2 || events[0].Action != storage.MetadataProviderPolicyUpdated ||
		events[0].Actor != "operator-1" || events[1].Action != storage.MetadataProviderCreated {
		t.Fatalf("provider creation was not operator-visible and audited: %#v, %v", events, err)
	}
}

func TestMetadataProviderAdapterPolicyIsExplicitAndTMDBFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, _ := createEntityTestCatalog(t, 0)
	stashBox, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", SecretReference: "VELVET_METADATA_STASHDB_TOKEN",
		AllowedFields: []string{"external_alias", "aliases", "name", "performer_image_set"}, RequestBudget: 40,
		AutoGalleryPull: true,
	})
	if err != nil {
		t.Fatalf("create stash-box adapter: %v", err)
	}
	// stash_box is a retired built-in: it creates a provider backed by the
	// stash-box plugin with stash-box claim semantics.
	if stashBox.Adapter != storage.MetadataProviderAdapterPlugin || stashBox.PluginID != storage.MetadataStashBoxPluginID ||
		stashBox.ClaimAdapter() != storage.MetadataProviderAdapterStashBox ||
		stashBox.ContentProfile != storage.MetadataContentProfileAdult || stashBox.RequestBudget != 40 ||
		stashBox.AutoGalleryPull {
		t.Fatalf("adapter policy was not normalized/private by default: %#v", stashBox)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: storage.CatalogEntityPerformer, Name: "Alias target"})
	if err != nil {
		t.Fatalf("create alias target: %v", err)
	}
	claim := storage.ProviderMetadataClaim{
		Field: "name", ValueJSON: json.RawMessage(`"Alias target"`), EvidenceJSON: json.RawMessage(`{"match":"exact"}`),
		Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC(),
	}
	if _, err := database.AccumulateMetadataClaims(ctx, stashBox.ID, performer.ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatalf("seed adapter claim: %v", err)
	}
	if _, err := database.AccumulateMetadataClaims(ctx, stashBox.ID, performer.ID, []storage.ProviderMetadataClaim{claim}); err != nil {
		t.Fatalf("repeat idempotent adapter claim: %v", err)
	}
	claims, err := database.ListMetadataClaims(ctx, performer.ID, "name")
	if err != nil || len(claims) != 1 {
		t.Fatalf("durable retry duplicated provider claim: %#v, %v", claims, err)
	}
	if _, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "tmdb", Name: "TMDB", Version: "v3",
		Adapter: storage.MetadataProviderAdapterTMDB, ContentProfile: storage.MetadataContentProfileGeneral,
		Endpoint: "https://api.themoviedb.org/3", SecretReference: "VELVET_METADATA_TMDB_TOKEN",
		AllowedFields: []string{"external_alias", "name"}, RequestBudget: 20,
	}); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("TMDB provider accepted missing terms/attribution acknowledgment: %v", err)
	}
	acceptedAt := time.Now().UTC()
	tmdb, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "tmdb", Name: "TMDB", Version: "v3",
		Adapter: storage.MetadataProviderAdapterTMDB, ContentProfile: storage.MetadataContentProfileGeneral,
		Endpoint: "https://api.themoviedb.org/3", SecretReference: "VELVET_METADATA_TMDB_TOKEN",
		AllowedFields: []string{"external_alias", "name"}, RequestBudget: 20, TermsAcceptedAt: &acceptedAt,
	})
	if err != nil || tmdb.TermsAcceptedAt == nil || tmdb.ContentProfile != storage.MetadataContentProfileGeneral {
		t.Fatalf("create compliant TMDB adapter: %#v, %v", tmdb, err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, tmdb.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator-1"); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
		t.Fatalf("TMDB adapter accepted adult content routing: %v", err)
	}
	if _, err := database.AccumulateMetadataClaims(ctx, tmdb.ID, performer.ID, []storage.ProviderMetadataClaim{{
		Field: "name", ValueJSON: json.RawMessage(`"Expired TMDB name"`), EvidenceJSON: json.RawMessage(`{"attribution":"TMDB"}`),
		Confidence: 1, Authority: 100, ObservedAt: time.Now().UTC().AddDate(0, -7, 0),
	}}); err != nil {
		t.Fatalf("seed expired TMDB claim: %v", err)
	}
	resolution, err := database.ResolveMetadataField(ctx, performer.ID, "name")
	if err != nil || string(resolution.ValueJSON) != `"Alias target"` || resolution.ProviderKey != stashBox.Key {
		t.Fatalf("expired TMDB metadata remained eligible after six months: %#v, %v", resolution, err)
	}
}

func TestAutoGalleryPolicySeedsAllResolvedPerformersAndUsesConfiguredInterval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, _ := createEntityTestCatalog(t, 0)
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Already resolved",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "performer-1"}},
	})
	if err != nil {
		t.Fatalf("create resolved performer: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPerformerGallery, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/gallery", SecretReference: "VELVET_METADATA_STASHDB",
		AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.example"},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, RefreshIntervalHours: 48,
		ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator")
	if err != nil {
		t.Fatalf("enable automatic gallery policy: %v", err)
	}
	if provider.RefreshIntervalHours != 48 {
		t.Fatalf("configured refresh interval did not round-trip: %#v", provider)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Minute), 100)
	if err != nil || len(targets) != 1 || targets[0].EntityID != performer.ID {
		t.Fatalf("existing resolved performer was not enrolled: %#v, %v", targets, err)
	}
	if err := database.MarkMetadataProviderRefreshScheduled(ctx, targets[0], time.Now().UTC()); err != nil {
		t.Fatalf("advance configured refresh: %v", err)
	}
	if due, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(47*time.Hour), 100); err != nil || len(due) != 0 {
		t.Fatalf("refresh became due before configured interval: %#v, %v", due, err)
	}
	if due, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(49*time.Hour), 100); err != nil || len(due) != 1 {
		t.Fatalf("refresh did not become due after configured interval: %#v, %v", due, err)
	}
	for _, invalid := range []int{5, 721} {
		if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
			OutboundEnabled: true, AutoGalleryPull: true, RefreshIntervalHours: invalid,
			ContentProfile: storage.MetadataContentProfileAdult,
		}, "operator"); !errors.Is(err, storage.ErrMetadataProviderInvalid) {
			t.Fatalf("accepted invalid refresh interval %d: %v", invalid, err)
		}
	}
}

func TestManualMetadataRefreshScopesAndCoalescesProviderBackfills(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, _ := createEntityTestCatalog(t, 0)
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Performer",
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Studio",
	})
	if err != nil {
		t.Fatalf("create studio: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPerformerGallery, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://metadata.invalid/gallery", SecretReference: "VELVET_METADATA_STASHDB",
		AllowedFields: []string{"performer_image_set"}, ImageHosts: []string{"images.example"},
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	if _, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, RefreshIntervalHours: 24,
		ContentProfile: storage.MetadataContentProfileAdult,
	}, "operator"); err != nil {
		t.Fatalf("enable provider: %v", err)
	}

	result, err := queueLibraryRefresh(ctx, database, library.ID, storage.MetadataRefreshPerformerGalleries, "operator")
	if err != nil || result.ProviderCount != 1 {
		t.Fatalf("queue performer galleries: %#v, %v", result, err)
	}
	if duplicate, err := queueLibraryRefresh(ctx, database, library.ID, storage.MetadataRefreshPerformerGalleries, "operator"); err != nil || duplicate.ProviderCount != 1 {
		t.Fatalf("coalesce repeated performer gallery refresh: %#v, %v", duplicate, err)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Minute), 100)
	if err != nil || len(targets) != 1 || targets[0].EntityID != performer.ID {
		t.Fatalf("gallery refresh was not performer-scoped: %#v, %v", targets, err)
	}

	if _, err = queueLibraryRefresh(ctx, database, library.ID, storage.MetadataRefreshAll, "operator"); err != nil {
		t.Fatalf("queue full metadata refresh: %v", err)
	}
	targets, err = database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Minute), 100)
	if err != nil || len(targets) != 2 {
		t.Fatalf("full metadata refresh did not broaden the coalesced backfill: %#v, %v", targets, err)
	}
	seen := map[string]bool{}
	for _, target := range targets {
		seen[target.EntityID] = true
	}
	if !seen[performer.ID] || !seen[studio.ID] {
		t.Fatalf("full metadata refresh omitted entities: %#v", targets)
	}
}

func TestMetadataProviderEventsAreIdempotentForDurableRunIdentity(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, _ := createEntityTestCatalog(t, 0)
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "custom", Name: "Custom", Version: "1",
		Endpoint: "https://metadata.invalid/claims", AllowedFields: []string{"name"}, RequestBudget: 1,
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	event := storage.MetadataProviderEvent{ID: "0c56be4d-f91b-5bdb-82cc-2d68db56b548", ProviderID: provider.ID,
		LibraryID: library.ID, Action: storage.MetadataProviderRunCompleted, Actor: "operator",
		DetailJSON: json.RawMessage(`{"claimCount":1}`), OccurredAt: time.Now().UTC()}
	if err := database.RecordMetadataProviderEvent(ctx, event); err != nil {
		t.Fatalf("record first durable event: %v", err)
	}
	if err := database.RecordMetadataProviderEvent(ctx, event); err != nil {
		t.Fatalf("replay durable event: %v", err)
	}
	events, err := database.ListMetadataProviderEvents(ctx, provider.ID, 50)
	if err != nil {
		t.Fatalf("list durable events: %v", err)
	}
	count := 0
	for _, candidate := range events {
		if candidate.ID == event.ID {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("durable run replay duplicated provider event: %#v", events)
	}
}

func TestMetadataMergePreservesClaimsAndResolvesOverrideConflicts(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	destination, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Destination",
	})
	if err != nil {
		t.Fatalf("create metadata merge destination: %v", err)
	}
	source, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Source",
	})
	if err != nil {
		t.Fatalf("create metadata merge source: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "merge-provider", Name: "Merge provider", Version: "1",
		AllowedFields: []string{"name"},
	})
	if err != nil {
		t.Fatalf("create metadata merge provider: %v", err)
	}
	for index, entityID := range []string{destination.ID, source.ID} {
		if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, entityID, []storage.ProviderMetadataClaim{{
			Field: "name", ValueJSON: json.RawMessage(`"Provider name"`), EvidenceJSON: json.RawMessage(`{}`),
			Confidence: 0.8, Authority: int64(index), ObservedAt: time.Now().UTC(),
		}}); err != nil {
			t.Fatalf("accumulate metadata merge claim: %v", err)
		}
	}
	if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{
		EntityID: destination.ID, Field: "name", ValueJSON: json.RawMessage(`"Destination choice"`), Actor: "operator-1",
	}); err != nil {
		t.Fatalf("set destination override: %v", err)
	}
	if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{
		EntityID: source.ID, Field: "name", ValueJSON: json.RawMessage(`"Source choice"`), Actor: "operator-2",
	}); err != nil {
		t.Fatalf("set source override: %v", err)
	}
	if _, err := database.MergeCatalogEntities(ctx, destination.ID, source.ID, "metadata_dedupe"); err != nil {
		t.Fatalf("merge metadata identities: %v", err)
	}
	resolution, err := database.ResolveMetadataField(ctx, destination.ID, "name")
	if err != nil || string(resolution.ValueJSON) != `"Destination choice"` {
		t.Fatalf("destination override did not win merge conflict: %#v, %v", resolution, err)
	}
	claims, err := database.ListMetadataClaims(ctx, destination.ID, "name")
	if err != nil || len(claims) != 2 {
		t.Fatalf("metadata merge lost provider evidence: %#v, %v", claims, err)
	}
	history, err := database.ListMetadataOverrideHistory(ctx, destination.ID, "name")
	foundMergedSource := false
	for _, override := range history {
		if override.Actor == "operator-2" && override.ClearedAt != nil && override.ClearedBy == "merge:metadata_dedupe" {
			foundMergedSource = true
		}
	}
	if err != nil || len(history) != 2 || !foundMergedSource {
		t.Fatalf("metadata merge did not preserve and explain the source override: %#v, %v", history, err)
	}
}

func TestListStudioRefreshEntityIDsIncludesTheStudioAndItsScenes(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Studio",
	})
	if err != nil {
		t.Fatalf("create studio: %v", err)
	}
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Performer",
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityStudio, []string{studio.ID}); err != nil {
		t.Fatalf("link studio scene: %v", err)
	}
	ids, err := database.ListStudioRefreshEntityIDs(ctx, library.ID, studio.ID)
	if err != nil || len(ids) != 2 || ids[0] != studio.ID || ids[1] != scenes[0].ID {
		t.Fatalf("studio refresh targets = %#v, %v", ids, err)
	}
	if _, err := database.ListStudioRefreshEntityIDs(ctx, library.ID, performer.ID); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
		t.Fatalf("performer was accepted as a studio refresh: %v", err)
	}
}

func TestJavDBSourceIdentitiesDoNotMergeByNameAndReuseTheirOwnAlias(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	local, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Same name",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "javdb", Name: "JavDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataJavDBPluginID,
		AllowedFields: []string{"performers"},
	})
	if err != nil {
		t.Fatal(err)
	}
	claims := []storage.ProviderMetadataClaim{{Field: "performers",
		ValueJSON:    json.RawMessage(`[{"performer":{"id":"Actor1","name":"Same name"}}]`),
		EvidenceJSON: json.RawMessage(`{}`), Confidence: .85, Authority: 20, ObservedAt: time.Now().UTC()}}
	for range 2 {
		if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, claims); err != nil {
			t.Fatal(err)
		}
	}
	linked, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer)
	if err != nil || len(linked) != 1 || linked[0].ID == local.ID {
		t.Fatalf("JavDB actor merged on name alone: %#v %v", linked, err)
	}
	people, err := database.ListCatalogEntities(ctx, library.ID, storage.CatalogEntityPerformer)
	if err != nil || len(people) != 2 {
		t.Fatalf("source alias did not remain idempotent: %#v %v", people, err)
	}
	id, err := database.ResolveCatalogEntityAlias(ctx, library.ID, "javdb", "Actor1")
	if err != nil || id != linked[0].ID {
		t.Fatalf("source identity missing: %q %v", id, err)
	}
}

func TestSceneInterestRefreshesOnlyLinkedStaleJavDBScenes(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 2)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "javdb", Name: "JavDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataJavDBPluginID,
		Endpoint: "https://javdb.com", SecretReference: "public",
		AllowedFields: []string{"external_alias", "performers"}, RefreshPolicy: storage.MetadataRefreshPolicyOnInterest,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, RefreshIntervalHours: 168, ContentProfile: provider.ContentProfile,
	}, "operator"); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID, []storage.ProviderMetadataClaim{{
		Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"javdb","externalId":"AbC123"}`),
		EvidenceJSON: json.RawMessage(`{}`), Confidence: .85, Authority: 20, ObservedAt: now,
	}, {Field: "performers", ValueJSON: json.RawMessage(`[{"performer":{"id":"Actor1","name":"Source Actor"}}]`),
		EvidenceJSON: json.RawMessage(`{}`), Confidence: .85, Authority: 20, ObservedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	for _, scene := range scenes {
		if err := database.RecordSceneMetadataInterest(ctx, scene.ID, now); err != nil {
			t.Fatal(err)
		}
	}
	due, err := database.ListDueMetadataProviderRefreshTargets(ctx, now.Add(time.Second), 10)
	if err != nil || len(due) != 1 || due[0].EntityID != scenes[0].ID || due[0].ProviderID != provider.ID {
		t.Fatalf("linked scene was not the only interest target: %#v %v", due, err)
	}
	if err := database.MarkMetadataProviderRefreshScheduled(ctx, due[0], now); err != nil {
		t.Fatal(err)
	}
	if err := database.RecordSceneMetadataInterest(ctx, scenes[0].ID, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if due, err := database.ListDueMetadataProviderRefreshTargets(ctx, now.Add(2*time.Hour), 10); err != nil || len(due) != 0 {
		t.Fatalf("fresh scene refetched: %#v %v", due, err)
	}
	if due, err := database.ListDueMetadataProviderRefreshTargets(ctx, now.Add(200*time.Hour), 10); err != nil || len(due) != 0 {
		t.Fatalf("scene refreshed without interest: %#v %v", due, err)
	}
	if err := database.RecordSceneMetadataInterest(ctx, scenes[0].ID, now.Add(200*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if due, err := database.ListDueMetadataProviderRefreshTargets(ctx, now.Add(200*time.Hour), 10); err != nil || len(due) != 1 {
		t.Fatalf("stale scene interest not queued: %#v %v", due, err)
	}
}
