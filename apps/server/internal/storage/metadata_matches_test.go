package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestMetadataMatchReviewPersistsManualMatchUnmatchAndKeepSeparate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, _ := createEntityTestCatalog(t, 0)
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Ambiguous performer",
	})
	if err != nil {
		t.Fatalf("create performer: %v", err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias"}, RequestBudget: 2,
	})
	if err != nil {
		t.Fatalf("create provider: %v", err)
	}
	items, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
		[]storage.MetadataMatchCandidateInput{
			{ExternalID: "p-1", DisplayName: "Candidate one", EvidenceJSON: json.RawMessage(`{"nameExact":true}`)},
			{ExternalID: "p-2", DisplayName: "Candidate two", EvidenceJSON: json.RawMessage(`{"aliasExact":true}`)},
		}, time.Now().UTC())
	if err != nil || len(items) != 2 {
		t.Fatalf("record match candidates: %#v, %v", items, err)
	}
	var first, second storage.MetadataMatchCandidate
	for _, item := range items {
		if item.ExternalID == "p-1" {
			first = item
		} else if item.ExternalID == "p-2" {
			second = item
		}
	}
	if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, second.ID,
		storage.MetadataMatchKeepSeparate, "operator"); err != nil {
		t.Fatalf("keep candidate separate: %v", err)
	}
	if _, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
		[]storage.MetadataMatchCandidateInput{{ExternalID: "p-2", DisplayName: "Candidate two refreshed",
			EvidenceJSON: json.RawMessage(`{"aliasExact":true}`)}}, time.Now().UTC()); err != nil {
		t.Fatalf("refresh kept-separate candidate: %v", err)
	}
	kept, err := database.ListMetadataMatchCandidates(ctx, provider.ID, performer.ID,
		storage.MetadataMatchKeepSeparate, 100)
	if err != nil || len(kept) != 1 || kept[0].ExternalID != "p-2" {
		t.Fatalf("refresh erased keep-separate authority: %#v, %v", kept, err)
	}
	if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, first.ID,
		storage.MetadataMatchMatched, "operator"); err != nil {
		t.Fatalf("match candidate: %v", err)
	}
	if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, first.ID,
		storage.MetadataMatchMatched, "operator"); err != nil {
		t.Fatalf("repeat match with the same provider alias: %v", err)
	}
	graph, err := database.GetCatalogEntityGraph(ctx, performer.ID)
	if err != nil || len(graph.Aliases) != 1 || graph.Aliases[0].ExternalID != "p-1" {
		t.Fatalf("manual match did not attach provider alias: %#v, %v", graph.Aliases, err)
	}
	other, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Another performer",
	})
	if err != nil {
		t.Fatalf("create other performer: %v", err)
	}
	conflicts, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, other.ID, "performer",
		[]storage.MetadataMatchCandidateInput{{ExternalID: "p-1", DisplayName: "Candidate one",
			EvidenceJSON: json.RawMessage(`{}`)}}, time.Now().UTC())
	if err != nil || len(conflicts) != 1 || conflicts[0].MatchedEntityID != performer.ID {
		t.Fatalf("candidate owner was hidden: %#v, %v", conflicts, err)
	}
	if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, conflicts[0].ID,
		storage.MetadataMatchMatched, "operator"); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("conflicting match should have a specific error: %v", err)
	}
	if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, first.ID,
		storage.MetadataMatchUnmatched, "operator"); err != nil {
		t.Fatalf("unmatch candidate: %v", err)
	}
	graph, err = database.GetCatalogEntityGraph(ctx, performer.ID)
	if err != nil || len(graph.Aliases) != 0 {
		t.Fatalf("manual unmatch did not detach provider alias: %#v, %v", graph.Aliases, err)
	}
}

func TestUnavailableMetadataMatchDoesNotApproveGalleryPull(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, _ := createEntityTestCatalog(t, 0)
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Unavailable performer",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, Endpoint: "https://example.test/graphql",
		AllowedFields: []string{"external_alias"},
	})
	if err != nil {
		t.Fatal(err)
	}
	input := storage.MetadataMatchCandidateInput{ExternalID: "p-1", DisplayName: "Candidate one", EvidenceJSON: json.RawMessage(`{}`)}
	items, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
		[]storage.MetadataMatchCandidateInput{input}, time.Now().UTC())
	if err != nil || len(items) != 1 {
		t.Fatalf("create candidate: %+v %v", items, err)
	}
	if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, items[0].ID, storage.MetadataMatchMatched, "operator"); err != nil {
		t.Fatal(err)
	}
	decision, err := database.GetMetadataMatchDecision(ctx, provider.ID, performer.ID, input.ExternalID)
	if err != nil || decision != storage.MetadataMatchMatched || !metadata.GalleryPullApproved("performer", "", decision) {
		t.Fatalf("available match did not approve gallery pull: %q %v", decision, err)
	}
	input.Unavailable = true
	items, err = database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
		[]storage.MetadataMatchCandidateInput{input}, time.Now().UTC())
	if err != nil || len(items) != 1 || items[0].Available || items[0].Status != storage.MetadataMatchMatched {
		t.Fatalf("unavailable refresh lost saved match: %+v %v", items, err)
	}
	graph, err := database.GetCatalogEntityGraph(ctx, performer.ID)
	if err != nil || len(graph.Aliases) != 0 {
		t.Fatalf("unavailable match retained linked identity: %+v %v", graph.Aliases, err)
	}
	decision, err = database.GetMetadataMatchDecision(ctx, provider.ID, performer.ID, input.ExternalID)
	if err != nil || decision != "" {
		t.Fatalf("unavailable positive decision exposed: %q %v", decision, err)
	}
	if metadata.GalleryPullApproved("performer", "", decision) {
		t.Fatal("unavailable match approved gallery pull")
	}
}

func TestProviderSceneIdentityAutomaticallyCombinesLocalVersions(t *testing.T) {
	t.Parallel()
	for _, namespace := range []string{"stashdb", "theporndb"} {
		t.Run(namespace, func(t *testing.T) {
			ctx := context.Background()
			database, library, scenes := createEntityTestCatalog(t, 2)
			provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
				LibraryID: library.ID, Key: namespace, Name: namespace, Version: "1",
				Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
				Endpoint: "https://example.test/graphql", AllowedFields: []string{"external_alias"}, RequestBudget: 2,
			})
			if err != nil {
				t.Fatal(err)
			}
			performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
				LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Version performer",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := database.SetSceneCatalogEntities(ctx, scenes[1].ID, storage.CatalogEntityPerformer,
				[]string{performer.ID}); err != nil {
				t.Fatal(err)
			}
			if _, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
				SceneID: scenes[1].ID, Title: "Version marker", StartMS: 1000,
			}); err != nil {
				t.Fatal(err)
			}
			const externalID = "e0000000-0000-4000-8000-0000000000b3"
			for _, scene := range scenes {
				candidates, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, scene.ID, "scene",
					[]storage.MetadataMatchCandidateInput{{ExternalID: externalID, DisplayName: "The Dawnfarers",
						EvidenceJSON: json.RawMessage(`{}`)}}, time.Now().UTC())
				if err != nil || len(candidates) != 1 {
					t.Fatalf("create match candidate: %#v %v", candidates, err)
				}
				if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID,
					storage.MetadataMatchMatched, "operator"); err != nil {
					t.Fatalf("match scene version: %v", err)
				}
			}
			page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 10})
			if err != nil || page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != scenes[0].ID {
				t.Fatalf("expected one canonical scene in browse: %#v %v", page, err)
			}
			stats, err := database.GetCatalogStatistics(ctx, library.ID)
			if err != nil || stats.Scenes != 1 {
				t.Fatalf("catalog still counted the merged source as a scene: %#v %v", stats, err)
			}
			graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
			if err != nil || len(graph.Editions) != 4 || len(graph.Aliases) != 1 {
				t.Fatalf("local media versions were not combined: %#v %v", graph, err)
			}
			redirected, err := database.GetCanonicalSceneGraph(ctx, scenes[1].ID)
			if err != nil || redirected.Scene.ID != scenes[0].ID || len(redirected.Editions) != 4 {
				t.Fatalf("old scene ID did not resolve to canonical media: %#v %v", redirected, err)
			}
			performers, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer)
			if err != nil || len(performers) != 1 || performers[0].ID != performer.ID {
				t.Fatalf("performer relationship was lost: %#v %v", performers, err)
			}
			markers, err := database.ListSceneMarkers(ctx, scenes[0].ID)
			if err != nil || len(markers) != 1 || markers[0].Title != "Version marker" {
				t.Fatalf("scene marker was lost: %#v %v", markers, err)
			}
			resolved, err := database.ResolveExternalAlias(ctx, namespace, externalID)
			if err != nil || resolved != scenes[0].ID {
				t.Fatalf("provider ID did not resolve to canonical scene: %q %v", resolved, err)
			}
			snapshot, err := database.ExportPortableCatalog(ctx, library.ID)
			if err != nil || len(snapshot.Scenes) != 1 || len(snapshot.Relationships) != 1 || len(snapshot.Markers) != 1 {
				t.Fatalf("portable catalog did not retain canonical scene relationships: %#v %v", snapshot.Manifest, err)
			}
		})
	}
}

func TestProviderIdentityClaimCombinesExistingScenes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, scenes := createEntityTestCatalog(t, 2)
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "theporndb", Name: "ThePornDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
		Endpoint: "https://example.test/graphql", AllowedFields: []string{"external_alias"}, RequestBudget: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, scene := range scenes {
		err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scene.ID,
			[]storage.ProviderMetadataClaim{{Field: "external_alias",
				ValueJSON:    json.RawMessage(`{"namespace":"theporndb","externalId":"shared-id"}`),
				EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 50,
				ObservedAt: time.Now().UTC()}})
		if err != nil {
			t.Fatalf("record provider identity: %v", err)
		}
	}
	page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 10})
	if err != nil || page.Total != 1 || page.Items[0].ID != scenes[0].ID {
		t.Fatalf("provider identity did not combine scenes: %#v %v", page, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil || len(graph.Editions) != 4 {
		t.Fatalf("provider identity lost local versions: %#v %v", graph, err)
	}
}

func TestDirectProviderIDEditCombinesExistingScenes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, library, scenes := createEntityTestCatalog(t, 2)
	aliases := []storage.CreateExternalAliasParams{{Namespace: "stashdb", ExternalID: "shared-id"}}
	for _, scene := range scenes {
		graph, err := database.UpdateScene(ctx, scene.ID, storage.UpdateSceneParams{
			Title: scene.Title, Actor: "operator", Aliases: &aliases,
		})
		if err != nil || graph.Scene.ID != scenes[0].ID {
			t.Fatalf("editing provider ID did not resolve to canonical scene: %#v %v", graph.Scene, err)
		}
	}
	page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 10})
	if err != nil || page.Total != 1 {
		t.Fatalf("direct provider ID did not combine scenes: %#v %v", page, err)
	}
	otherLibrary, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Other library"})
	if err != nil {
		t.Fatal(err)
	}
	otherSource, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: otherLibrary.ID, Name: "Other source", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: otherLibrary.ID, SourceID: otherSource.ID, RelativePath: "other.mp4",
		SHA256: "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
		Size:   4, ModifiedAt: time.Now().UTC(), ObservedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, otherLibrary.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("other library file: %#v %v", locations, err)
	}
	_, err = database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: otherLibrary.ID, Title: "Separate scene", Aliases: aliases,
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{
				BlobID: locations[0].BlobID, Label: "1080p",
			}},
		}}}},
	})
	if !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("same provider ID across libraries should not merge: %v", err)
	}
}

func TestConflictingSceneIdentitiesBlockProviderBridge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db, library, scenes := createEntityTestCatalog(t, 3)
	providers := map[string]string{}
	for _, key := range []string{"stashdb", "theporndb"} {
		p, err := db.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: key, Name: key, Version: "1", Adapter: storage.MetadataProviderAdapterStashBox,
			ContentProfile: storage.MetadataContentProfileAdult, Endpoint: "https://example.test/graphql", AllowedFields: []string{"external_alias"}, RequestBudget: 2})
		if err != nil {
			t.Fatal(err)
		}
		providers[key] = p.ID
	}
	claim := func(index int, key, id string) error {
		value, err := json.Marshal(map[string]string{"namespace": key, "externalId": id})
		if err != nil {
			t.Fatal(err)
		}
		return db.AccumulateSceneMetadataClaims(ctx, providers[key], scenes[index].ID, []storage.ProviderMetadataClaim{{
			Field: "external_alias", ValueJSON: value, EvidenceJSON: json.RawMessage(`{}`), Authority: 50, Confidence: 1, ObservedAt: time.Now().UTC()}})
	}
	for i, id := range []string{"first", "second", "second"} {
		if err := claim(i, "stashdb", id); err != nil {
			t.Fatal(err)
		}
	}
	const shared = "e0000000-0000-4000-8000-0000000000b3"
	if err := claim(0, "theporndb", shared); err != nil {
		t.Fatal(err)
	}
	if err := claim(1, "theporndb", shared); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("automatic bridge: %v", err)
	}
	provider := providers["theporndb"]
	candidates, err := db.UpsertMetadataMatchCandidates(ctx, provider, scenes[1].ID, "scene", []storage.MetadataMatchCandidateInput{{
		ExternalID: shared, DisplayName: "Second", EvidenceJSON: json.RawMessage(`{}`)}}, time.Now().UTC())
	if err != nil || len(candidates) != 1 {
		t.Fatalf("candidates: %v %v", candidates, err)
	}
	if _, err := db.ReviewMetadataMatchCandidate(ctx, provider, candidates[0].ID, storage.MetadataMatchMatched, "operator"); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("reviewed bridge: %v", err)
	}
	for i, want := range []struct{ editions, aliases int }{{2, 2}, {4, 1}, {4, 1}} {
		graph, err := db.GetCanonicalSceneGraph(ctx, scenes[i].ID)
		if err != nil || len(graph.Editions) != want.editions || len(graph.Aliases) != want.aliases {
			t.Fatalf("scene %d changed after rejected match: %v", i, err)
		}
	}
}
