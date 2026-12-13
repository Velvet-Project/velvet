package storage_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestCatalogDiscoverySearchCountsPaginationAndStatistics(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 2)
	ctx := context.Background()
	performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Alex Example",
		Description: "Featured performer",
	})
	if err != nil {
		t.Fatalf("create discovery performer: %v", err)
	}
	if _, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: scenes[0].ID, Title: "Opening highlight", StartMS: 1_000,
	}); err != nil {
		t.Fatalf("create discovery marker: %v", err)
	}

	page, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Query: "example", Kinds: []storage.DiscoveryKind{
			storage.DiscoveryScene, storage.DiscoveryPerformer, storage.DiscoveryMarker,
		}, Sort: "name", Direction: "asc", Limit: 10,
	})
	if err != nil {
		t.Fatalf("search discovery catalog: %v", err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != performer.ID || page.Items[0].Kind != storage.DiscoveryPerformer {
		t.Fatalf("unexpected discovery result: %#v", page)
	}
	if len(page.Counts) != 1 || page.Counts[0].Kind != storage.DiscoveryPerformer || page.Counts[0].Total != 1 {
		t.Fatalf("unexpected discovery counts: %#v", page.Counts)
	}
	exactTarget, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, TargetID: performer.ID,
		Kinds: []storage.DiscoveryKind{storage.DiscoveryPerformer}, Limit: 10,
	})
	if err != nil || len(exactTarget.Items) != 1 || exactTarget.Items[0].ID != performer.ID {
		t.Fatalf("target discovery filter failed: %#v, %v", exactTarget, err)
	}

	first, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryScene},
		Sort: "name", Direction: "asc", Limit: 1,
	})
	if err != nil || len(first.Items) != 1 || !first.HasMore {
		t.Fatalf("first discovery page: %#v, %v", first, err)
	}
	second, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryScene},
		Sort: "name", Direction: "asc", Limit: 1, HasCursor: true,
		AfterValue: first.Items[0].SortValue, AfterKind: first.Items[0].Kind, AfterID: first.Items[0].ID,
	})
	if err != nil || len(second.Items) != 1 || second.Items[0].ID == first.Items[0].ID {
		t.Fatalf("second discovery page: %#v, %v", second, err)
	}
	createdPage, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryScene},
		Sort: "created_at", Direction: "asc", Limit: 1,
	})
	if err != nil || len(createdPage.Items) != 1 || createdPage.Items[0].SortValue == "" {
		t.Fatalf("created-time discovery page: %#v, %v", createdPage, err)
	}
	if _, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryScene},
		Sort: "created_at", Direction: "asc", Limit: 1, HasCursor: true,
		AfterValue: createdPage.Items[0].SortValue, AfterKind: createdPage.Items[0].Kind,
		AfterID: createdPage.Items[0].ID,
	}); err != nil {
		t.Fatalf("created-time discovery cursor: %v", err)
	}

	stats, err := database.GetCatalogStatistics(ctx, library.ID)
	if err != nil {
		t.Fatalf("get discovery statistics: %v", err)
	}
	if stats.Scenes != 2 || stats.Editions != 4 || stats.Presentations != 6 || stats.Renditions != 6 ||
		stats.Blobs != 2 || stats.Locations != 2 || stats.AvailableLocations != 2 || stats.AvailableBytes != 3 ||
		stats.Performers != 1 || stats.Markers != 1 {
		t.Fatalf("unexpected catalog statistics: %#v", stats)
	}
}

func TestCatalogDiscoveryTreatsSearchWildcardsLiterallyAndRejectsInvalidCursors(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	for _, query := range []string{"%", "_", "!"} {
		page, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
			LibraryID: library.ID, Query: query, Kinds: []storage.DiscoveryKind{storage.DiscoveryScene},
			Limit: 10,
		})
		if err != nil || len(page.Items) != 0 {
			t.Fatalf("wildcard %q was not literal: %#v, %v", query, page, err)
		}
	}
	if _, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryScene}, Limit: 10,
		HasCursor: true, AfterKind: storage.DiscoveryScene, AfterID: "scene",
	}); err == nil {
		t.Fatal("accepted an incomplete discovery cursor")
	}
	if _, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryTag}, Limit: 10,
		IncludeDescendants: true,
	}); err == nil {
		t.Fatal("accepted descendant expansion without a hierarchy root")
	}
	if _, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, TargetID: "not-a-uuid",
		Kinds: []storage.DiscoveryKind{storage.DiscoveryScene}, Limit: 10,
	}); err == nil {
		t.Fatal("accepted an invalid discovery target identifier")
	}
}

func TestCatalogDiscoveryModifiersNullsAndHierarchyExpansion(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	parent, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Genre",
	})
	if err != nil {
		t.Fatalf("create hierarchy root: %v", err)
	}
	child, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "Genre Noir",
		Description: "Dark catalog", ParentID: parent.ID,
	})
	if err != nil {
		t.Fatalf("create hierarchy child: %v", err)
	}

	exact, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Query: "Genre", QueryMode: "equals", DescriptionState: "missing",
		Kinds: []storage.DiscoveryKind{storage.DiscoveryTag}, Sort: "name", Direction: "asc", Limit: 10,
	})
	if err != nil || len(exact.Items) != 1 || exact.Items[0].ID != parent.ID {
		t.Fatalf("exact/null discovery filter failed: %#v, %v", exact, err)
	}

	expanded, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, ParentID: parent.ID, IncludeDescendants: true,
		DescriptionState: "present", Kinds: []storage.DiscoveryKind{storage.DiscoveryTag},
		Sort: "name", Direction: "asc", Limit: 10,
	})
	if err != nil || len(expanded.Items) != 1 || expanded.Items[0].ID != child.ID {
		t.Fatalf("hierarchy discovery filter failed: %#v, %v", expanded, err)
	}
}

func TestCatalogDiscoveryCoversEntityMediaAndPhysicalKindsWithStableSorting(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	for _, entity := range []struct {
		kind storage.CatalogEntityKind
		name string
	}{{storage.CatalogEntityStudio, "North Studio"}, {storage.CatalogEntityGroup, "North Collection"}} {
		if _, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: entity.kind, Name: entity.name,
		}); err != nil {
			t.Fatalf("create %s discovery entity: %v", entity.kind, err)
		}
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) == 0 {
		t.Fatalf("list discovery file locations: %#v, %v", locations, err)
	}
	imageBlobID := addImageBlob(t, database, library.ID, locations[0].SourceID, 77)
	image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{
		LibraryID: library.ID, BlobID: imageBlobID, IdentityNamespace: "test",
		IdentityKey: "north-image", Title: "North Image", Description: "Still",
	})
	if err != nil {
		t.Fatalf("create discovery image: %v", err)
	}
	if _, err := database.CreateCatalogGallery(ctx, storage.CreateCatalogGalleryParams{
		LibraryID: library.ID, IdentityNamespace: "test", IdentityKey: "north-gallery",
		Name: "North Gallery", Description: "Frames", Kind: storage.GalleryManual,
		OriginDigest: strings.Repeat("a", 64), CoverImageID: image.ID,
		Items: []storage.GalleryItemInput{{ImageID: image.ID, Position: 0}},
	}); err != nil {
		t.Fatalf("create discovery gallery: %v", err)
	}

	page, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Query: "North", QueryMode: "prefix",
		Kinds: []storage.DiscoveryKind{storage.DiscoveryImage, storage.DiscoveryGallery,
			storage.DiscoveryStudio, storage.DiscoveryGroup}, Sort: "updated_at", Direction: "desc", Limit: 20,
	})
	if err != nil || len(page.Items) != 4 || len(page.Counts) != 4 {
		t.Fatalf("cross-kind prefix discovery failed: %#v, %v", page, err)
	}
	for index := 1; index < len(page.Items); index++ {
		previous, current := page.Items[index-1], page.Items[index]
		if previous.SortValue < current.SortValue ||
			(previous.SortValue == current.SortValue && previous.Kind < current.Kind) {
			t.Fatalf("descending tie-break order is unstable: %#v", page.Items)
		}
	}
	physical, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryFile},
		Sort: "name", Direction: "asc", Limit: 10,
	})
	if err != nil || len(physical.Items) != 2 || physical.Counts[0].Total != 2 {
		t.Fatalf("physical file discovery failed: %#v, %v", physical, err)
	}
	firstPage, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryImage,
			storage.DiscoveryGallery, storage.DiscoveryStudio, storage.DiscoveryGroup},
		Sort: "updated_at", Direction: "desc", Limit: 1,
	})
	if err != nil || len(firstPage.Items) != 1 || !firstPage.HasMore {
		t.Fatalf("first descending tie page failed: %#v, %v", firstPage, err)
	}
	secondPage, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryImage,
			storage.DiscoveryGallery, storage.DiscoveryStudio, storage.DiscoveryGroup},
		Sort: "updated_at", Direction: "desc", Limit: 1, HasCursor: true,
		AfterValue: firstPage.Items[0].SortValue, AfterKind: firstPage.Items[0].Kind,
		AfterID: firstPage.Items[0].ID,
	})
	if err != nil || len(secondPage.Items) != 1 || secondPage.Items[0].ID == firstPage.Items[0].ID {
		t.Fatalf("descending tie cursor failed: first=%#v second=%#v err=%v", firstPage, secondPage, err)
	}
	if len(firstPage.Counts) != 4 || !slices.Equal(firstPage.Counts, secondPage.Counts) {
		t.Fatalf("cursor changed totals: %v / %v", firstPage.Counts, secondPage.Counts)
	}
	empty, err := database.SearchCatalog(ctx, storage.SearchCatalogParams{
		LibraryID: library.ID, Kinds: []storage.DiscoveryKind{storage.DiscoveryImage, storage.DiscoveryGallery, storage.DiscoveryStudio, storage.DiscoveryGroup},
		Sort: "updated_at", Direction: "desc", Limit: 1, HasCursor: true, AfterValue: "0001-01-01T00:00:00Z", AfterKind: storage.DiscoveryImage, AfterID: firstPage.Items[0].ID,
	})
	if err != nil || len(empty.Items) != 0 || !slices.Equal(firstPage.Counts, empty.Counts) {
		t.Fatalf("end cursor should retain exact counts: %#v, %v", empty, err)
	}

}
