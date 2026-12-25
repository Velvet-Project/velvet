package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestEntityDirectoryFiltersUseResolvedProfileValues(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "profiles", Name: "Profiles", Version: "1",
		AllowedFields: []string{"gender", "country", "death_date"},
	})
	if err != nil {
		t.Fatal(err)
	}
	active, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Active",
	})
	if err != nil {
		t.Fatal(err)
	}
	deceased, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Deceased",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ id, gender, country, death string }{
		{active.ID, `"FEMALE"`, `"US"`, `""`},
		{deceased.ID, `"MALE"`, `"CA"`, `"2020-01-01"`},
	} {
		claims := []storage.ProviderMetadataClaim{}
		for field, value := range map[string]string{"gender": item.gender, "country": item.country, "death_date": item.death} {
			claims = append(claims, storage.ProviderMetadataClaim{Field: field, ValueJSON: json.RawMessage(value),
				EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 100, ObservedAt: time.Now().UTC()})
		}
		if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, item.id, claims); err != nil {
			t.Fatal(err)
		}
	}
	filter := func(filters storage.EntityDirectoryFilters) []storage.CatalogEntity {
		t.Helper()
		items, err := database.ListCatalogEntityDirectoryFiltered(ctx, library.ID, storage.CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	if items := filter(storage.EntityDirectoryFilters{Gender: []string{"female"}, Country: []string{"us"}, ActiveOnly: true}); len(items) != 1 || items[0].ID != active.ID {
		t.Fatalf("resolved filters returned %#v", items)
	}
	if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{
		EntityID: active.ID, Field: "country", ValueJSON: json.RawMessage(`"GB"`), Actor: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	if items := filter(storage.EntityDirectoryFilters{Country: []string{"US"}}); len(items) != 0 {
		t.Fatalf("provider value survived active override: %#v", items)
	}
	if items := filter(storage.EntityDirectoryFilters{Country: []string{"GB"}}); len(items) != 1 || items[0].ID != active.ID {
		t.Fatalf("override value was not used: %#v", items)
	}
	if items := filter(storage.EntityDirectoryFilters{Sort: "name", Direction: "desc"}); len(items) != 2 || items[0].ID != deceased.ID {
		t.Fatalf("descending name order returned %#v", items)
	}
	for id, birthDate := range map[string]string{active.ID: `"1990-01-01"`, deceased.ID: `"2000-01-01"`} {
		if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{
			EntityID: id, Field: "birth_date", ValueJSON: json.RawMessage(birthDate), Actor: "operator",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if items := filter(storage.EntityDirectoryFilters{Sort: "birth_date", Direction: "desc"}); len(items) != 2 || items[0].ID != deceased.ID {
		t.Fatalf("youngest first returned %#v", items)
	}
}

func TestCatalogChangeGenerationAdvancesOnEveryEntityMutation(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	generation, err := database.CatalogChangeGeneration(ctx)
	if err != nil {
		t.Fatalf("read initial catalog generation: %v", err)
	}
	advanced := func(step string) {
		t.Helper()
		next, err := database.CatalogChangeGeneration(ctx)
		if err != nil || next <= generation {
			t.Fatalf("%s did not advance the catalog generation: %d -> %d, %v", step, generation, next, err)
		}
		generation = next
	}
	destination, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Destination"})
	if err != nil {
		t.Fatalf("create destination: %v", err)
	}
	advanced("create")
	source, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Source"})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	advanced("create source")
	renamed := "Renamed destination"
	if _, err := database.UpdateCatalogEntity(ctx, destination.ID, storage.UpdateCatalogEntityParams{Name: &renamed}); err != nil {
		t.Fatalf("update destination: %v", err)
	}
	advanced("update")
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer,
		[]string{source.ID}); err != nil {
		t.Fatalf("relate source: %v", err)
	}
	advanced("relationship replace")
	if _, err := database.MergeCatalogEntities(ctx, destination.ID, source.ID, "same person"); err != nil {
		t.Fatalf("merge: %v", err)
	}
	advanced("merge")
	if _, err := database.UnmergeCatalogEntity(ctx, destination.ID); err != nil {
		t.Fatalf("unmerge: %v", err)
	}
	advanced("unmerge")
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer, nil); err != nil {
		t.Fatalf("clear relationships: %v", err)
	}
	advanced("relationship clear")
	if err := database.DeleteCatalogEntity(ctx, destination.ID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	advanced("delete")
	events, err := database.ListPendingCatalogEvents(ctx, 500)
	if err != nil {
		t.Fatalf("list catalog events: %v", err)
	}
	for _, event := range events {
		if err := database.MarkCatalogEventDispatched(ctx, event.ID); err != nil {
			t.Fatalf("dispatch catalog event: %v", err)
		}
	}
	if after, err := database.CatalogChangeGeneration(ctx); err != nil || after != generation {
		t.Fatalf("dispatching catalog events moved the generation: %d -> %d, %v", generation, after, err)
	}
}

func TestCatalogEntitiesHierarchyRelationshipsMarkersAndMerge(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 2)
	ctx := context.Background()

	studio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Parent studio",
	})
	if err != nil {
		t.Fatalf("create parent studio: %v", err)
	}
	childStudio, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: "Child studio", ParentID: studio.ID,
	})
	if err != nil {
		t.Fatalf("create child studio: %v", err)
	}
	tag, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Feature",
	})
	if err != nil {
		t.Fatalf("create tag: %v", err)
	}
	performers, err := database.BulkCreateCatalogEntities(ctx, []storage.CreateCatalogEntityParams{
		{LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Primary performer"},
		{LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Duplicate identity",
			Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stash:performer", ExternalID: "p-42"}},
			Claims: []storage.CreateMetadataClaimParams{{Field: "name", ValueJSON: json.RawMessage(`"Claimed name"`),
				Provider: "fixture", ProviderVersion: "1", EvidenceJSON: json.RawMessage(`{"source":"fixture"}`),
				Confidence: 0.9, Authority: 20, ObservedAt: time.Now().UTC()}},
		},
	})
	if err != nil || len(performers) != 2 {
		t.Fatalf("bulk create performers: %#v, %v", performers, err)
	}
	group, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityGroup, Name: "Ordered collection",
	})
	if err != nil {
		t.Fatalf("create group: %v", err)
	}

	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer,
		[]string{performers[0].ID, performers[1].ID}); err != nil {
		t.Fatalf("set scene performers: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityStudio,
		[]string{childStudio.ID}); err != nil {
		t.Fatalf("set scene studio: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityTag,
		[]string{tag.ID}); err != nil {
		t.Fatalf("set scene tag: %v", err)
	}
	if err := database.ReplaceGroupScenes(ctx, group.ID, []string{scenes[1].ID, scenes[0].ID}); err != nil {
		t.Fatalf("replace ordered group scenes: %v", err)
	}
	marker, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scenes[0].ID, Title: "Highlight", StartMS: 1_000, EndMS: int64Pointer(2_500),
		TagIDs: []string{tag.ID}, EditionTimings: func() []storage.SceneMarkerEditionTiming {
			graph, graphErr := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
			if graphErr != nil {
				t.Fatalf("read marker edition timelines: %v", graphErr)
			}
			return []storage.SceneMarkerEditionTiming{
				{EditionID: graph.Editions[0].Edition.ID, StartMS: 1_000, EndMS: int64Pointer(2_500)},
				{EditionID: graph.Editions[1].Edition.ID, StartMS: 500, EndMS: int64Pointer(2_000)},
			}
		}(),
	})
	if err != nil {
		t.Fatalf("create ranged marker: %v", err)
	}
	timingStarts := map[int64]bool{}
	for _, timing := range marker.EditionTimings {
		timingStarts[timing.StartMS] = true
	}
	if marker.EndMS == nil || *marker.EndMS != 2_500 || len(marker.Tags) != 1 || len(marker.EditionTimings) != 2 ||
		!timingStarts[1_000] || !timingStarts[500] {
		t.Fatalf("marker range/tags did not round-trip: %#v", marker)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatalf("read mixed-duration marker graph: %v", err)
	}
	tooLate := int64(57_000)
	if _, err := database.UpdateSceneMarker(ctx, marker.ID, storage.UpdateSceneMarkerParams{
		EditionTimings: &[]storage.SceneMarkerEditionTiming{{EditionID: graph.Editions[0].Edition.ID,
			StartMS: tooLate}}}); !errors.Is(err, storage.ErrSceneMarkerInvalid) {
		t.Fatalf("marker timing beyond the shortest same-edition presentation was accepted: %v", err)
	}
	tagGraph, err := database.GetCatalogEntityGraph(ctx, tag.ID)
	if err != nil || tagGraph.SceneCount != 1 || tagGraph.MarkerCount != 1 || len(tagGraph.Scenes) != 1 ||
		len(tagGraph.Markers) != 1 || tagGraph.Markers[0].ID != marker.ID {
		t.Fatalf("tag-to-marker-scene navigation/count is inconsistent: %#v, %v", tagGraph, err)
	}

	performerGraph, err := database.GetCatalogEntityGraph(ctx, performers[0].ID)
	if err != nil || performerGraph.SceneCount != 1 || len(performerGraph.Scenes) != 1 {
		t.Fatalf("performer reverse navigation/count is inconsistent: %#v, %v", performerGraph, err)
	}
	studioGraph, err := database.GetCatalogEntityGraph(ctx, childStudio.ID)
	if err != nil || studioGraph.Parent == nil || studioGraph.Parent.ID != studio.ID {
		t.Fatalf("studio hierarchy did not round-trip: %#v, %v", studioGraph, err)
	}
	parentGraph, err := database.GetCatalogEntityGraph(ctx, studio.ID)
	if err != nil || len(parentGraph.Children) != 1 || parentGraph.Children[0].ID != childStudio.ID ||
		parentGraph.Children[0].SceneCount != 1 || parentGraph.Children[0].ArtworkState != "missing" {
		t.Fatalf("studio children must include their scene counts and artwork state: %#v, %v", parentGraph, err)
	}
	groupGraph, err := database.GetCatalogEntityGraph(ctx, group.ID)
	if err != nil || len(groupGraph.Scenes) != 2 || groupGraph.Scenes[0].ID != scenes[1].ID ||
		groupGraph.Scenes[1].ID != scenes[0].ID {
		t.Fatalf("ordered group navigation did not round-trip: %#v, %v", groupGraph, err)
	}
	sceneGroups, err := database.ListSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityGroup)
	if err != nil || len(sceneGroups) != 1 || sceneGroups[0].ID != group.ID {
		t.Fatalf("scene-to-group navigation did not round-trip: %#v, %v", sceneGroups, err)
	}

	merged, err := database.MergeCatalogEntities(ctx, performers[0].ID, performers[1].ID,
		"operator_confirmed_duplicate")
	if err != nil {
		t.Fatalf("merge performer identities: %v", err)
	}
	if merged.SceneCount != 1 || len(merged.Aliases) != 1 || len(merged.Claims) != 1 {
		t.Fatalf("merge lost relationships, aliases, or claims: %#v", merged)
	}
	if _, err := database.GetCatalogEntityGraph(ctx, performers[1].ID); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
		t.Fatalf("merged source still resolves independently: %v", err)
	}
	canonicalID, err := database.ResolveMergedCatalogEntity(ctx, library.ID, performers[1].ID)
	if err != nil || canonicalID != performers[0].ID {
		t.Fatalf("merged identity did not resolve to destination: %q, %v", canonicalID, err)
	}
	if err := database.DeleteCatalogEntity(ctx, tag.ID); !errors.Is(err, storage.ErrCatalogEntityInUse) {
		t.Fatalf("referenced tag deletion was not rejected safely: %v", err)
	}
}

func TestStudioMergeByEvidenceKeepsBothProvidersAndRejectsDifferentSites(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 2)
	ctx := context.Background()
	create := func(name, namespace, id, site string) storage.CatalogEntity {
		t.Helper()
		entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: storage.CatalogEntityStudio, Name: name,
			Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: namespace, ExternalID: id}},
			Claims: []storage.CreateMetadataClaimParams{{Field: "urls", Provider: namespace, ProviderVersion: "1",
				ValueJSON: json.RawMessage(`[{"url":"` + site + `"}]`), EvidenceJSON: json.RawMessage(`{}`),
				Confidence: 1, Authority: 50, ObservedAt: time.Now().UTC()}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return entity
	}
	destination := create("VirtualRealFilm", "stashdb", "vrp-stash", "https://virtualrealfilm.com/")
	// Names compare on the shared match key: spacing differs from
	// "VirtualRealFilm", so this one is a different name and needs an
	// operator's generic merge.
	spaced := create("Virtual Real Film", "fansdb", "vrp-fans", "https://virtualrealfilm.com")
	if _, err := database.MergeStudiosByEvidence(ctx, destination.ID, spaced.ID); !errors.Is(err, storage.ErrCatalogRelationshipInvalid) {
		t.Fatalf("names different on the match key were merged by website: %v", err)
	}
	source := create("VIRTUALREALFILM", "theporndb", "vrp-tpdb", "https://virtualrealfilm.com")
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityStudio, []string{destination.ID}); err != nil {
		t.Fatal(err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[1].ID, storage.CatalogEntityStudio, []string{source.ID}); err != nil {
		t.Fatal(err)
	}
	merged, err := database.MergeStudiosByEvidence(ctx, destination.ID, source.ID)
	if err != nil || merged.SceneCount != 2 || len(merged.Aliases) != 2 {
		t.Fatalf("studio merge lost scenes or provider IDs: %#v, %v", merged, err)
	}
	for _, expected := range []struct{ namespace, id string }{{"stashdb", "vrp-stash"}, {"theporndb", "vrp-tpdb"}} {
		resolved, resolveErr := database.ResolveCatalogEntityAlias(ctx, library.ID, expected.namespace, expected.id)
		if resolveErr != nil || resolved != destination.ID {
			t.Fatalf("merged provider %s alias = %q, %v", expected.namespace, resolved, resolveErr)
		}
	}
	first := create("Fennel.XXX", "stashdb", "family-stash", "https://fennel.test")
	second := create("Fennel XXX", "theporndb", "family-tpdb", "https://newsense.test")
	if _, err := database.MergeStudiosByEvidence(ctx, first.ID, second.ID); !errors.Is(err, storage.ErrCatalogRelationshipInvalid) {
		t.Fatalf("different websites were merged: %v", err)
	}
}

func TestCatalogEntityRejectsCrossLibraryCyclesKindsAndInvalidMarkerRanges(t *testing.T) {
	t.Parallel()
	database, firstLibrary, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	secondLibrary, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Other entity catalog"})
	if err != nil {
		t.Fatalf("create second library: %v", err)
	}
	parent, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: firstLibrary.ID, Kind: storage.CatalogEntityTag, Name: "Parent",
	})
	if err != nil {
		t.Fatalf("create parent tag: %v", err)
	}
	child, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: firstLibrary.ID, Kind: storage.CatalogEntityTag, Name: "Child", ParentID: parent.ID,
	})
	if err != nil {
		t.Fatalf("create child tag: %v", err)
	}
	if _, err := database.UpdateCatalogEntity(ctx, parent.ID, storage.UpdateCatalogEntityParams{ParentID: &child.ID}); !errors.Is(err, storage.ErrCatalogHierarchyCycle) {
		t.Fatalf("tag hierarchy cycle was accepted: %v", err)
	}
	foreign, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: secondLibrary.ID, Kind: storage.CatalogEntityPerformer, Name: "Foreign",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "shared-provider", ExternalID: "shared-id"}},
	})
	if err != nil {
		t.Fatalf("create foreign performer: %v", err)
	}
	if _, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: firstLibrary.ID, Kind: storage.CatalogEntityPerformer, Name: "Local alias owner",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "shared-provider", ExternalID: "shared-id"}},
	}); err != nil {
		t.Fatalf("same provider alias should be reusable in another library: %v", err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer,
		[]string{foreign.ID}); !errors.Is(err, storage.ErrCatalogRelationshipInvalid) {
		t.Fatalf("cross-library relationship was accepted: %v", err)
	}
	if _, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: firstLibrary.ID, Kind: storage.CatalogEntityPerformer, Name: "Invalid parent", ParentID: parent.ID,
	}); !errors.Is(err, storage.ErrCatalogRelationshipInvalid) {
		t.Fatalf("performer hierarchy was accepted: %v", err)
	}
	end := int64(999)
	if _, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scenes[0].ID, Title: "Backwards", StartMS: 1_000, EndMS: &end,
	}); !errors.Is(err, storage.ErrSceneMarkerInvalid) {
		t.Fatalf("invalid marker range was accepted: %v", err)
	}
	tooManyTags := make([]string, 201)
	for index := range tooManyTags {
		tooManyTags[index] = fmt.Sprintf("tag-%03d", index)
	}
	if _, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scenes[0].ID, Title: "Too many tags", StartMS: 1_000, TagIDs: tooManyTags,
	}); !errors.Is(err, storage.ErrSceneMarkerInvalid) {
		t.Fatalf("unbounded marker tags were accepted: %v", err)
	}
}

func TestCatalogEntityDeepHierarchyStaysNavigableAndReferencedNodesCannotBeDeleted(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	var parent storage.CatalogEntity
	chain := make([]storage.CatalogEntity, 0, 128)
	for depth := range 128 {
		params := storage.CreateCatalogEntityParams{
			LibraryID: library.ID,
			Kind:      storage.CatalogEntityTag,
			Name:      fmt.Sprintf("Nested tag %03d", depth),
		}
		if depth > 0 {
			params.ParentID = parent.ID
		}
		created, err := database.CreateCatalogEntity(ctx, params)
		if err != nil {
			t.Fatalf("create nested tag %d: %v", depth, err)
		}
		if depth > 0 {
			parentGraph, graphErr := database.GetCatalogEntityGraph(ctx, parent.ID)
			if graphErr != nil || len(parentGraph.Children) != 1 || parentGraph.Children[0].ID != created.ID {
				t.Fatalf("nested tag %d lost child navigation: %#v, %v", depth, parentGraph, graphErr)
			}
		}
		parent = created
		chain = append(chain, created)
	}
	leafGraph, err := database.GetCatalogEntityGraph(ctx, parent.ID)
	if err != nil || leafGraph.Parent == nil {
		t.Fatalf("deep hierarchy leaf lost parent navigation: %#v, %v", leafGraph, err)
	}
	if err := database.DeleteCatalogEntity(ctx, leafGraph.Parent.ID); !errors.Is(err, storage.ErrCatalogEntityInUse) {
		t.Fatalf("referenced deep hierarchy node deletion was not rejected: %v", err)
	}
	if _, err := database.MergeCatalogEntities(ctx, chain[2].ID, chain[0].ID, "invalid ancestor merge"); !errors.Is(err, storage.ErrCatalogHierarchyCycle) {
		t.Fatalf("ancestor merge was allowed to create a hierarchy cycle: %v", err)
	}
}

func TestCatalogEntityAndMarkerPagesAreBoundedAndStable(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	for index := range 5 {
		if _, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: fmt.Sprintf("Page tag %d", index),
		}); err != nil {
			t.Fatalf("create paged tag: %v", err)
		}
		if _, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
			SceneID: scenes[0].ID, Title: fmt.Sprintf("Marker %d", index), StartMS: int64(index * 1000),
		}); err != nil {
			t.Fatalf("create paged marker: %v", err)
		}
	}
	firstEntities, err := database.ListCatalogEntitiesPage(ctx, storage.ListCatalogEntitiesPageParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Limit: 2,
	})
	if err != nil || !firstEntities.HasMore || len(firstEntities.Items) != 2 {
		t.Fatalf("first entity page is not bounded: %#v, %v", firstEntities, err)
	}
	lastEntity := firstEntities.Items[len(firstEntities.Items)-1]
	secondEntities, err := database.ListCatalogEntitiesPage(ctx, storage.ListCatalogEntitiesPageParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, AfterCreatedAt: lastEntity.CreatedAt,
		AfterID: lastEntity.ID, Limit: 2,
	})
	if err != nil || len(secondEntities.Items) != 2 || secondEntities.Items[0].ID == firstEntities.Items[0].ID {
		t.Fatalf("entity keyset page did not advance: %#v, %v", secondEntities, err)
	}
	filteredEntities, err := database.ListCatalogEntitiesPage(ctx, storage.ListCatalogEntitiesPageParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Query: "TAG 3", Limit: 2,
	})
	if err != nil || filteredEntities.Total != 1 || len(filteredEntities.Items) != 1 || filteredEntities.Items[0].Name != "Page tag 3" {
		t.Fatalf("entity name query was not applied before pagination: %#v, %v", filteredEntities, err)
	}
	firstMarkers, err := database.ListSceneMarkersPage(ctx, storage.ListSceneMarkersPageParams{
		SceneID: scenes[0].ID, Limit: 2,
	})
	if err != nil || !firstMarkers.HasMore || len(firstMarkers.Items) != 2 {
		t.Fatalf("first marker page is not bounded: %#v, %v", firstMarkers, err)
	}
	lastMarker := firstMarkers.Items[len(firstMarkers.Items)-1]
	secondMarkers, err := database.ListSceneMarkersPage(ctx, storage.ListSceneMarkersPageParams{
		SceneID: scenes[0].ID, AfterStartMS: lastMarker.StartMS, AfterID: lastMarker.ID, HasCursor: true, Limit: 2,
	})
	if err != nil || len(secondMarkers.Items) != 2 || secondMarkers.Items[0].ID == firstMarkers.Items[0].ID {
		t.Fatalf("marker keyset page did not advance: %#v, %v", secondMarkers, err)
	}
}

func TestCatalogEntityAndMarkerBulkCRUDIsAtomic(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	created, err := database.BulkCreateCatalogEntities(ctx, []storage.CreateCatalogEntityParams{
		{LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Bulk one"},
		{LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Bulk two"},
	})
	if err != nil || len(created) != 2 {
		t.Fatalf("bulk create catalog identities: %#v, %v", created, err)
	}
	firstName, secondName := "Bulk one updated", "Bulk two updated"
	updated, err := database.BulkUpdateCatalogEntities(ctx, []storage.CatalogEntityUpdate{
		{ID: created[0].ID, Params: storage.UpdateCatalogEntityParams{Name: &firstName}},
		{ID: created[1].ID, Params: storage.UpdateCatalogEntityParams{Name: &secondName}},
	})
	if err != nil || updated[0].Name != firstName || updated[1].Name != secondName {
		t.Fatalf("bulk update catalog identities: %#v, %v", updated, err)
	}
	if err := database.BulkDeleteCatalogEntities(ctx, []string{created[0].ID, created[1].ID}); err != nil {
		t.Fatalf("bulk delete catalog identities: %v", err)
	}
	for _, entity := range created {
		if _, err := database.GetCatalogEntityGraph(ctx, entity.ID); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
			t.Fatalf("bulk-deleted catalog identity still resolves: %v", err)
		}
	}
	for _, parentFirst := range []bool{true, false} {
		parent, createErr := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: fmt.Sprintf("Bulk parent %t", parentFirst),
		})
		if createErr != nil {
			t.Fatalf("create bulk hierarchy parent: %v", createErr)
		}
		child, createErr := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: fmt.Sprintf("Bulk child %t", parentFirst), ParentID: parent.ID,
		})
		if createErr != nil {
			t.Fatalf("create bulk hierarchy child: %v", createErr)
		}
		ids := []string{child.ID, parent.ID}
		if parentFirst {
			ids = []string{parent.ID, child.ID}
		}
		if err := database.BulkDeleteCatalogEntities(ctx, ids); err != nil {
			t.Fatalf("bulk hierarchy deletion depends on input order %v: %v", ids, err)
		}
	}

	markers, err := database.BulkCreateSceneMarkers(ctx, []storage.CreateSceneMarkerParams{
		{SceneID: scenes[0].ID, Title: "Bulk marker one", StartMS: 100},
		{SceneID: scenes[0].ID, Title: "Bulk marker two", StartMS: 200},
	})
	if err != nil || len(markers) != 2 {
		t.Fatalf("bulk create markers: %#v, %v", markers, err)
	}
	markerOne, markerTwo := "Marker one updated", "Marker two updated"
	updatedMarkers, err := database.BulkUpdateSceneMarkers(ctx, []storage.SceneMarkerUpdate{
		{ID: markers[0].ID, Params: storage.UpdateSceneMarkerParams{Title: &markerOne}},
		{ID: markers[1].ID, Params: storage.UpdateSceneMarkerParams{Title: &markerTwo}},
	})
	if err != nil || updatedMarkers[0].Title != markerOne || updatedMarkers[1].Title != markerTwo {
		t.Fatalf("bulk update markers: %#v, %v", updatedMarkers, err)
	}
	if err := database.BulkDeleteSceneMarkers(ctx, []string{markers[0].ID, markers[1].ID}); err != nil {
		t.Fatalf("bulk delete markers: %v", err)
	}
	if _, err := database.GetSceneMarker(ctx, markers[0].ID); !errors.Is(err, storage.ErrSceneMarkerNotFound) {
		t.Fatalf("bulk-deleted marker still resolves: %v", err)
	}
}

func TestCatalogEntityGraphCollectionsAreBoundedWithTotalCounts(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	aliases := make([]storage.CreateCatalogEntityAliasParams, 205)
	claims := make([]storage.CreateMetadataClaimParams, 205)
	for index := range 205 {
		aliases[index] = storage.CreateCatalogEntityAliasParams{Namespace: "bounded", ExternalID: fmt.Sprintf("alias-%03d", index)}
		claims[index] = storage.CreateMetadataClaimParams{
			Field: fmt.Sprintf("field-%03d", index), ValueJSON: json.RawMessage(`"value"`), Provider: "fixture",
			ProviderVersion: "1", EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 1, ObservedAt: time.Now().UTC(),
		}
	}
	parent, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Bounded parent", Aliases: aliases, Claims: claims,
	})
	if err != nil {
		t.Fatalf("create bounded graph parent: %v", err)
	}
	children := make([]storage.CreateCatalogEntityParams, 205)
	for index := range children {
		children[index] = storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: fmt.Sprintf("Bounded child %03d", index), ParentID: parent.ID,
		}
	}
	if _, err := database.BulkCreateCatalogEntities(ctx, children); err != nil {
		t.Fatalf("create bounded graph children: %v", err)
	}
	graph, err := database.GetCatalogEntityGraph(ctx, parent.ID)
	if err != nil || graph.ChildCount != 205 || len(graph.Children) != 200 || graph.AliasCount != 205 ||
		len(graph.Aliases) != 200 || graph.ClaimCount != 205 || len(graph.Claims) != 200 {
		t.Fatalf("catalog graph collections are not bounded with truthful counts: %#v, %v", graph, err)
	}
}

func TestCatalogEntityMergeCanBeSeparated(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 2)
	ctx := context.Background()
	destination, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "6ft Phenomenon",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "stash-phenomenon"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "6ft Phenom",
		Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "theporndb", ExternalID: "tpdb-phenom"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[0].ID, storage.CatalogEntityPerformer, []string{destination.ID, source.ID}); err != nil {
		t.Fatal(err)
	}
	if err := database.SetSceneCatalogEntities(ctx, scenes[1].ID, storage.CatalogEntityPerformer, []string{source.ID}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.MergeCatalogEntities(ctx, destination.ID, source.ID, "same person"); err != nil {
		t.Fatalf("merge: %v", err)
	}
	merges, err := database.ListCatalogEntityMerges(ctx, destination.ID)
	if err != nil || len(merges) != 1 || merges[0].SourceName != "6ft Phenom" {
		t.Fatalf("merge was not listed for reversal: %#v %v", merges, err)
	}
	if _, err := database.UnmergeCatalogEntity(ctx, destination.ID); err != nil {
		t.Fatalf("unmerge: %v", err)
	}
	restored, err := database.GetCatalogEntityGraph(ctx, source.ID)
	if err != nil || restored.Entity.Name != "6ft Phenom" || len(restored.Aliases) != 1 ||
		restored.Aliases[0].Namespace != "theporndb" {
		t.Fatalf("source identity was not restored: %#v %v", restored, err)
	}
	kept, err := database.GetCatalogEntityGraph(ctx, destination.ID)
	if err != nil || kept.SceneCount != 1 {
		t.Fatalf("shared scene did not stay on the destination: %#v %v", kept, err)
	}
	if restored.SceneCount != 2 {
		t.Fatalf("both scenes were not restored to the source: %#v", restored)
	}
	if _, err := database.ResolveMergedCatalogEntity(ctx, library.ID, source.ID); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
		t.Fatalf("separated identity still redirects: %v", err)
	}
}

func createEntityTestCatalog(t *testing.T, sceneCount int) (*storage.Database, storage.Library, []storage.Scene) {
	t.Helper()
	database := storagetest.Open(t)
	library, scenes := seedEntityTestCatalog(t, database, sceneCount)
	return database, library, scenes
}

func seedEntityTestCatalog(t *testing.T, database *storage.Database, sceneCount int) (storage.Library, []storage.Scene) {
	t.Helper()
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Entity catalog"})
	if err != nil {
		t.Fatalf("create entity library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Entity source", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatalf("create entity source: %v", err)
	}
	now := time.Now().UTC()
	scenes := make([]storage.Scene, 0, sceneCount)
	for index := range sceneCount {
		path := strings.Repeat("scene", index+1) + ".mp4"
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
			LibraryID: library.ID, SourceID: source.ID, RelativePath: path,
			SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: int64(index + 1),
			ModifiedAt: now, ObservedAt: now,
		}}); err != nil {
			t.Fatalf("commit entity scene blob: %v", err)
		}
		locations, listErr := database.ListFileLocations(ctx, library.ID)
		if listErr != nil {
			t.Fatalf("list entity scene blob: %v", listErr)
		}
		graph, createErr := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: library.ID, Title: "Scene " + path,
			Editions: []storage.CreateEditionParams{
				{Name: "Original", Presentations: []storage.CreatePresentationParams{
					{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
						FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{
							BlobID: locations[len(locations)-1].BlobID, Label: "1080p", DurationMS: 60_000}}},
					{Kind: "vr", Projection: "equirectangular", StereoLayout: "side_by_side", EyeOrder: "left_first",
						FlatViewMode: "viewport", Renditions: []storage.CreateRenditionParams{{
							BlobID: locations[len(locations)-1].BlobID, Label: "VR", DurationMS: 55_000}}},
				}},
				{Name: "Alternate cut", Presentations: []storage.CreatePresentationParams{{
					Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
					FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{
						BlobID: locations[len(locations)-1].BlobID, Label: "Alternate", DurationMS: 55_000}},
				}}},
			},
		})
		if createErr != nil {
			t.Fatalf("create entity scene graph: %v", createErr)
		}
		scenes = append(scenes, graph.Scene)
	}
	return library, scenes
}

func int64Pointer(value int64) *int64 { return &value }
