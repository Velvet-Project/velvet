package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/recommendations"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestContentCategoryFilter(t *testing.T) {
	t.Parallel()
	runContentCategoryContract(t, storagetest.Open(t))
}

// refreshContentCategories drains storage's rule v2 queues, where storage
// stores the rule's values; a rule v1 store has none to drain.
func refreshContentCategories(t *testing.T, database *storage.Database) {
	t.Helper()
	if refresher, ok := any(database).(interface {
		RefreshContentCategoriesNow(context.Context) error
	}); ok {
		if err := refresher.RefreshContentCategoriesNow(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// runContentCategoryContract checks the content category rule v2:
// scene browse pages, recommendation candidates (library,
// favorites and performer contexts) and the performer directory. Every
// category selects the scenes its rule decides, and a performer is listed
// under a category only with a scene in it.
func runContentCategoryContract(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Content category"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Content category media", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "profiles", Name: "Profiles", Version: "1", AllowedFields: []string{"gender"},
	})
	if err != nil {
		t.Fatal(err)
	}
	entity := func(kind storage.CatalogEntityKind, name string) storage.CatalogEntity {
		t.Helper()
		created, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: kind, Name: name})
		if err != nil {
			t.Fatalf("create %s %s: %v", kind, name, err)
		}
		return created
	}
	gender := func(performer storage.CatalogEntity, value string) {
		t.Helper()
		encoded, _ := json.Marshal(value)
		if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, performer.ID, []storage.ProviderMetadataClaim{{
			Field: "gender", ValueJSON: encoded, EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 100,
			ObservedAt: time.Now().UTC(),
		}}); err != nil {
			t.Fatal(err)
		}
	}
	override := func(performer storage.CatalogEntity, value string) {
		t.Helper()
		encoded, _ := json.Marshal(value)
		if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{
			EntityID: performer.ID, Field: "gender", ValueJSON: encoded, Actor: "operator",
		}); err != nil {
			t.Fatal(err)
		}
	}

	bigTits := entity(storage.CatalogEntityTag, "Big Tits")
	cumming := entity(storage.CatalogEntityTag, "Cumming")
	gay := entity(storage.CatalogEntityTag, "Gay")
	straight := entity(storage.CatalogEntityTag, "Straight (MF)")
	trans := entity(storage.CatalogEntityTag, "Trans")
	studio := entity(storage.CatalogEntityStudio, "Studio")
	female := entity(storage.CatalogEntityPerformer, "Female performer")
	gender(female, "FEMALE")
	male := entity(storage.CatalogEntityPerformer, "Male performer")
	gender(male, "Male")
	secondMale := entity(storage.CatalogEntityPerformer, "Second male performer")
	gender(secondMale, "MALE")
	transFemale := entity(storage.CatalogEntityPerformer, "Trans performer")
	gender(transFemale, "TRANSGENDER_FEMALE")
	// An active override wins over the provider claim.
	overridden := entity(storage.CatalogEntityPerformer, "Overridden performer")
	gender(overridden, "FEMALE")
	override(overridden, "Transgender Male")
	corrected := entity(storage.CatalogEntityPerformer, "Corrected performer")
	gender(corrected, "TRANSGENDER_FEMALE")
	override(corrected, "Female")
	nonBinary := entity(storage.CatalogEntityPerformer, "Non-binary performer")
	gender(nonBinary, "non-binary")
	unknown := entity(storage.CatalogEntityPerformer, "Unknown performer")

	now := time.Now().UTC()
	titles := map[string]string{}
	index := 0
	createScene := func(name string, performers, tags []storage.CatalogEntity) {
		t.Helper()
		index++
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
			LibraryID: library.ID, SourceID: source.ID, RelativePath: name + ".mp4",
			SHA256: fmt.Sprintf("%064x", index), Size: 100, ModifiedAt: now, ObservedAt: now,
		}}); err != nil {
			t.Fatalf("observe %s: %v", name, err)
		}
		locations, err := database.ListFileLocations(ctx, library.ID)
		if err != nil {
			t.Fatal(err)
		}
		var blobID string
		for _, location := range locations {
			if location.RelativePath == name+".mp4" {
				blobID = location.BlobID
			}
		}
		graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: library.ID, Title: name,
			Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
				Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
				FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: blobID, Label: "1080p", DurationMS: 60_000}},
			}}}},
		})
		if err != nil {
			t.Fatalf("create scene %s: %v", name, err)
		}
		for kind, linked := range map[storage.CatalogEntityKind][]storage.CatalogEntity{
			storage.CatalogEntityPerformer: performers, storage.CatalogEntityTag: tags,
			storage.CatalogEntityStudio: {studio},
		} {
			ids := []string{}
			for _, value := range linked {
				ids = append(ids, value.ID)
			}
			if err := database.SetSceneCatalogEntities(ctx, graph.Scene.ID, kind, ids); err != nil {
				t.Fatalf("link %s on %s: %v", kind, name, err)
			}
		}
		titles[graph.Scene.ID] = name
	}
	for number := 1; number <= 4; number++ {
		createScene(fmt.Sprintf("plain-%d", number), []storage.CatalogEntity{female, male, corrected, nonBinary, unknown},
			[]storage.CatalogEntity{bigTits, cumming})
	}
	createScene("gay-1", []storage.CatalogEntity{male}, []storage.CatalogEntity{gay, bigTits})
	createScene("gay-2", []storage.CatalogEntity{male, secondMale}, []storage.CatalogEntity{gay})
	createScene("straight-1", []storage.CatalogEntity{female, male}, []storage.CatalogEntity{straight, bigTits})
	createScene("straight-2", []storage.CatalogEntity{female, male}, []storage.CatalogEntity{straight})
	createScene("trans-tag", []storage.CatalogEntity{female}, []storage.CatalogEntity{trans})
	createScene("trans-performer", []storage.CatalogEntity{transFemale, male}, []storage.CatalogEntity{bigTits})
	createScene("override-performer", []storage.CatalogEntity{overridden}, []storage.CatalogEntity{cumming})
	createScene("no-performers", nil, []storage.CatalogEntity{cumming})
	refreshContentCategories(t, database)

	// The genders decide (overrides win): the plain scenes have a woman, a
	// man and a non-binary performer (Straight and Trans); a solo man or a
	// solo woman is Straight only whatever the tags say (rule v3); two men
	// are Gay; a woman and a man are Straight. A scene without performers or
	// a category tag is in All only.
	plain := []string{"plain-1", "plain-2", "plain-3", "plain-4"}
	visible := map[contentcategory.Category][]string{
		contentcategory.All: slices.Concat(plain, []string{"gay-1", "gay-2", "straight-1", "straight-2", "trans-tag",
			"trans-performer", "override-performer", "no-performers"}),
		contentcategory.Straight: slices.Concat(plain, []string{"gay-1", "straight-1", "straight-2", "trans-tag"}),
		contentcategory.Gay:      {"gay-2"},
		contentcategory.Trans:    slices.Concat(plain, []string{"trans-performer", "override-performer"}),
	}
	sorted := func(values []string) []string {
		result := slices.Clone(values)
		sort.Strings(result)
		return result
	}
	categories := []contentcategory.Category{contentcategory.All, contentcategory.Straight, contentcategory.Gay, contentcategory.Trans}

	// Browse: every page but the last is full, the keyset cursor walks the
	// whole filtered list in order, and the total counts the filtered list.
	for _, category := range categories {
		want := sorted(visible[category])
		for _, sortKey := range []string{"created_at", "title", "duration"} {
			params := storage.ListScenesPageParams{LibraryID: library.ID, Sort: sortKey, Direction: "desc", Limit: 2, Category: category}
			seen := []string{}
			for page := 0; page < 20; page++ {
				result, err := database.ListScenesPage(ctx, params)
				if err != nil {
					t.Fatalf("%s %s page %d: %v", category, sortKey, page, err)
				}
				if result.Total != int64(len(want)) {
					t.Fatalf("%s %s total = %d, want %d", category, sortKey, result.Total, len(want))
				}
				if result.HasMore && len(result.Items) != params.Limit {
					t.Fatalf("%s %s page %d has %d items before the end", category, sortKey, page, len(result.Items))
				}
				for _, scene := range result.Items {
					seen = append(seen, scene.Title)
				}
				if !result.HasMore {
					break
				}
				last := result.Items[len(result.Items)-1]
				params.AfterID = last.ID
				params.AfterValue = map[string]string{"created_at": last.CreatedAt.Format(time.RFC3339Nano),
					"title": strings.ToLower(last.Title), "duration": fmt.Sprint(last.DurationMS)}[sortKey]
			}
			if got := sorted(seen); !slices.Equal(got, want) || len(seen) != len(want) {
				t.Fatalf("%s %s browse = %v, want %v", category, sortKey, seen, want)
			}
		}
	}
	if _, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 2, Category: "bi"}); !errors.Is(err, storage.ErrInvalidCanonicalGraph) {
		t.Fatalf("unknown category: %v, want ErrInvalidCanonicalGraph", err)
	}

	// Library candidates: every source applies the category, so the recent
	// source (bounded at 128) returns exactly the visible scenes.
	for _, category := range categories {
		snapshot, err := database.RecommendationCandidates(ctx, storage.RecommendationQuery{LibraryID: library.ID, Seed: "stable", Category: category})
		if err != nil {
			t.Fatalf("%s candidates: %v", category, err)
		}
		got := []string{}
		for _, scene := range snapshot.Scenes {
			got = append(got, scene.Title)
		}
		if want := sorted(visible[category]); !slices.Equal(sorted(got), want) {
			t.Fatalf("%s candidates = %v, want %v", category, sorted(got), want)
		}
		favorites, err := database.RecommendationCandidates(ctx, storage.RecommendationQuery{LibraryID: library.ID, Seed: "stable",
			Category: category, EntityIDs: []string{male.ID}})
		if err != nil {
			t.Fatalf("%s favorite candidates: %v", category, err)
		}
		// The favorites source returns exactly the visible scenes that feature
		// the favorite performer.
		gotFavorites := []string{}
		for _, scene := range favorites.Scenes {
			if slices.Contains(favorites.Sources[scene.ID], "favorites") {
				gotFavorites = append(gotFavorites, scene.Title)
			}
		}
		wantFavorites := []string{}
		for _, title := range visible[category] {
			if title != "trans-tag" && title != "override-performer" && title != "no-performers" {
				wantFavorites = append(wantFavorites, title)
			}
		}
		if !slices.Equal(sorted(gotFavorites), sorted(wantFavorites)) {
			t.Fatalf("%s favorites = %v, want %v", category, sorted(gotFavorites), sorted(wantFavorites))
		}
	}

	// Performer context: the context comes from all of the performer's
	// scenes, and the category drops hidden candidates.
	for _, category := range categories {
		snapshot, err := database.RecommendationCandidates(ctx, storage.RecommendationQuery{LibraryID: library.ID,
			PerformerID: female.ID, Seed: "stable", Category: category})
		if err != nil {
			t.Fatalf("%s performer candidates: %v", category, err)
		}
		got := []string{}
		for _, scene := range snapshot.Scenes {
			got = append(got, scene.Title)
		}
		want := []string{}
		for _, title := range visible[category] {
			// Scenes featuring the performer never qualify.
			if !strings.HasPrefix(title, "plain-") && !strings.HasPrefix(title, "straight-") && title != "trans-tag" {
				want = append(want, title)
			}
		}
		if !slices.Equal(sorted(got), sorted(want)) {
			t.Fatalf("%s performer candidates = %v, want %v", category, sorted(got), sorted(want))
		}
	}

	// Service paging: the pages of one category concatenate to its ranking,
	// and a cursor is invalid under any other category.
	service := recommendations.New(database)
	cursors := map[contentcategory.Category]string{}
	for _, category := range categories {
		request := recommendations.Request{LibraryID: library.ID, Seed: "stable", Limit: 100, Category: category}
		full, err := service.List(ctx, request)
		if err != nil {
			t.Fatalf("%s list: %v", category, err)
		}
		ranked := []string{}
		for _, item := range full.Items {
			ranked = append(ranked, item.Scene.Title)
		}
		request.Limit = 3
		paged := []string{}
		for page := 0; ; page++ {
			result, err := service.List(ctx, request)
			if err != nil {
				t.Fatalf("%s page %d: %v", category, page, err)
			}
			if result.NextCursor != nil && len(result.Items) != request.Limit {
				t.Fatalf("%s page %d has %d items before the end", category, page, len(result.Items))
			}
			for _, item := range result.Items {
				paged = append(paged, item.Scene.Title)
			}
			if result.NextCursor == nil {
				break
			}
			if page == 0 {
				cursors[category] = *result.NextCursor
			}
			request.Cursor = *result.NextCursor
		}
		if !slices.Equal(paged, ranked) {
			t.Fatalf("%s pages = %v, want %v", category, paged, ranked)
		}
	}
	for from, cursor := range cursors {
		for _, to := range categories {
			_, err := service.List(ctx, recommendations.Request{LibraryID: library.ID, Seed: "stable", Limit: 3, Category: to, Cursor: cursor})
			if to == from && err != nil {
				t.Fatalf("%s cursor under its own category: %v", from, err)
			}
			if to != from && !errors.Is(err, recommendations.ErrInvalid) {
				t.Fatalf("%s cursor under %q: %v, want ErrInvalid", from, to, err)
			}
		}
	}
	if _, err := service.List(ctx, recommendations.Request{LibraryID: library.ID, SceneID: "x", Limit: 3, Category: contentcategory.Straight}); !errors.Is(err, recommendations.ErrInvalid) {
		t.Fatalf("related scenes with a category: %v, want ErrInvalid", err)
	}

	// Performer directory: a performer is listed under a category with a
	// scene in it, whatever their own gender.
	directory := map[contentcategory.Category][]string{
		contentcategory.All: {"Corrected performer", "Female performer", "Male performer", "Non-binary performer",
			"Overridden performer", "Second male performer", "Trans performer", "Unknown performer"},
		contentcategory.Straight: {"Corrected performer", "Female performer", "Male performer", "Non-binary performer",
			"Unknown performer"},
		contentcategory.Gay: {"Male performer", "Second male performer"},
		contentcategory.Trans: {"Corrected performer", "Female performer", "Male performer", "Non-binary performer",
			"Overridden performer", "Trans performer", "Unknown performer"},
	}
	for _, category := range categories {
		items, err := database.ListCatalogEntityDirectoryFiltered(ctx, library.ID, storage.CatalogEntityPerformer,
			storage.EntityDirectoryFilters{Category: category})
		if err != nil {
			t.Fatalf("%s directory: %v", category, err)
		}
		names := []string{}
		for _, item := range items {
			names = append(names, item.Name)
		}
		if !slices.Equal(names, directory[category]) {
			t.Fatalf("%s directory = %v, want %v", category, names, directory[category])
		}
	}
	if _, err := database.ListCatalogEntityDirectoryFiltered(ctx, library.ID, storage.CatalogEntityTag,
		storage.EntityDirectoryFilters{Category: contentcategory.Straight}); !errors.Is(err, storage.ErrCatalogEntityInvalid) {
		t.Fatalf("tag directory with a category: %v, want ErrCatalogEntityInvalid", err)
	}

	// A rename writes the new name's categories, and its scenes follow: the
	// scene without performers, tagged "Cumming" (no category), is Gay once
	// the tag is "MM"; the scenes whose genders decide do not move.
	renamed := "MM"
	if _, err := database.UpdateCatalogEntity(ctx, cumming.ID, storage.UpdateCatalogEntityParams{Name: &renamed}); err != nil {
		t.Fatal(err)
	}
	refreshContentCategories(t, database)
	page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 50, Category: contentcategory.Gay})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, scene := range page.Items {
		got = append(got, scene.Title)
	}
	if want := []string{"gay-2", "no-performers"}; !slices.Equal(sorted(got), want) {
		t.Fatalf("after renaming a tag to MM, gay browse = %v, want %v", sorted(got), want)
	}

	// Each candidate source applies the category before its bound. 130 hidden
	// scenes, newer than three visible ones, fill the recent (128), favorites
	// (96) and per-entity related (24) bounds unfiltered, so without the
	// category the visible scenes reach none of those sources, and with it
	// they reach all of them. The bulk performers' genders are unknown, so
	// the tags decide: the hidden scenes are Gay, the visible ones Straight.
	focus := entity(storage.CatalogEntityPerformer, "Bulk focus")
	favorite := entity(storage.CatalogEntityPerformer, "Bulk favorite")
	bulkCostar := entity(storage.CatalogEntityPerformer, "Bulk co-star")
	createScene("bulk-focus-seed", []storage.CatalogEntity{focus, bulkCostar}, nil)
	bulkVisible := []string{"bulk-visible-1", "bulk-visible-2", "bulk-visible-3"}
	for _, title := range bulkVisible {
		createScene(title, []storage.CatalogEntity{favorite, bulkCostar}, nil)
	}
	for number := range 130 {
		createScene(fmt.Sprintf("bulk-hidden-%03d", number), []storage.CatalogEntity{favorite, bulkCostar}, []storage.CatalogEntity{gay})
	}
	refreshContentCategories(t, database)
	sourcesOf := func(category contentcategory.Category, query storage.RecommendationQuery) map[string][]string {
		t.Helper()
		query.LibraryID, query.Seed, query.Category = library.ID, "stable", category
		snapshot, err := database.RecommendationCandidates(ctx, query)
		if err != nil {
			t.Fatalf("%s bounded candidates: %v", category, err)
		}
		result := map[string][]string{}
		for _, scene := range snapshot.Scenes {
			if category == contentcategory.Straight && strings.HasPrefix(scene.Title, "bulk-hidden-") {
				t.Fatalf("straight candidates returned hidden scene %s", scene.Title)
			}
			result[scene.Title] = snapshot.Sources[scene.ID]
		}
		return result
	}
	for _, check := range []struct {
		source string
		query  storage.RecommendationQuery
	}{
		{"recent", storage.RecommendationQuery{}},
		{"favorites", storage.RecommendationQuery{EntityIDs: []string{favorite.ID}}},
		{"related", storage.RecommendationQuery{PerformerID: focus.ID}},
	} {
		all := sourcesOf(contentcategory.All, check.query)
		straight := sourcesOf(contentcategory.Straight, check.query)
		for _, title := range bulkVisible {
			if slices.Contains(all[title], check.source) {
				t.Fatalf("%s: without a category %s reached the %s source, so its bound is not exhausted", check.source, title, check.source)
			}
			if !slices.Contains(straight[title], check.source) {
				t.Fatalf("%s: straight did not reach %s through the %s source: %v", check.source, title, check.source, straight[title])
			}
		}
	}
}
