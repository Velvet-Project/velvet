package storage_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/recommendations"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// TestPerformerRecommendations checks performer-context retrieval and
// its ranked, paged service output.
func TestPerformerRecommendations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storagetest.Config(t))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	newLibrary := func(name string) (storage.Library, storage.LibrarySource) {
		t.Helper()
		library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: name})
		if err != nil {
			t.Fatalf("create library: %v", err)
		}
		source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
			LibraryID: library.ID, Name: name + " media", Kind: storage.LibrarySourceKindFilesystem,
			Locator: t.TempDir(), Enabled: true,
		})
		if err != nil {
			t.Fatalf("create source: %v", err)
		}
		return library, source
	}
	library, source := newLibrary("Performer recommendations")
	other, _ := newLibrary("Other library")
	entity := func(libraryID string, kind storage.CatalogEntityKind, name string) storage.CatalogEntity {
		t.Helper()
		created, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: libraryID, Kind: kind, Name: name})
		if err != nil {
			t.Fatalf("create %s %s: %v", kind, name, err)
		}
		return created
	}
	focus := entity(library.ID, storage.CatalogEntityPerformer, "Focus")
	costar := entity(library.ID, storage.CatalogEntityPerformer, "Co-star")
	stranger := entity(library.ID, storage.CatalogEntityPerformer, "Stranger")
	studio := entity(library.ID, storage.CatalogEntityStudio, "Shared studio")
	otherStudio := entity(library.ID, storage.CatalogEntityStudio, "Other studio")
	tag := entity(library.ID, storage.CatalogEntityTag, "Shared tag")
	lonely := entity(library.ID, storage.CatalogEntityPerformer, "No scenes")
	foreign := entity(other.ID, storage.CatalogEntityPerformer, "Foreign performer")

	now := time.Now().UTC()
	sceneIDs := map[string]string{}
	createScene := func(index int, name string, performers, studios, tags []storage.CatalogEntity) {
		t.Helper()
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
			LibraryID: library.ID, SourceID: source.ID, RelativePath: name + ".mp4",
			SHA256: strings.Repeat(fmt.Sprintf("%x", index), 64), Size: 100, ModifiedAt: now, ObservedAt: now,
		}}); err != nil {
			t.Fatalf("observe %s: %v", name, err)
		}
		locations, err := database.ListFileLocations(ctx, library.ID)
		if err != nil {
			t.Fatalf("list locations: %v", err)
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
			storage.CatalogEntityPerformer: performers, storage.CatalogEntityStudio: studios, storage.CatalogEntityTag: tags,
		} {
			ids := []string{}
			for _, value := range linked {
				ids = append(ids, value.ID)
			}
			if err := database.SetSceneCatalogEntities(ctx, graph.Scene.ID, kind, ids); err != nil {
				t.Fatalf("link %s on %s: %v", kind, name, err)
			}
		}
		sceneIDs[name] = graph.Scene.ID
	}
	none := []storage.CatalogEntity{}
	createScene(1, "seed-one", []storage.CatalogEntity{focus, costar}, []storage.CatalogEntity{studio}, []storage.CatalogEntity{tag})
	createScene(2, "seed-two", []storage.CatalogEntity{focus, costar}, none, []storage.CatalogEntity{tag})
	createScene(3, "all-shared", []storage.CatalogEntity{costar}, []storage.CatalogEntity{studio}, []storage.CatalogEntity{tag})
	createScene(4, "tag-only", none, none, []storage.CatalogEntity{tag})
	createScene(5, "studio-only", none, []storage.CatalogEntity{studio}, none)
	createScene(6, "own-with-costar", []storage.CatalogEntity{focus, costar}, []storage.CatalogEntity{studio}, none)
	createScene(7, "unrelated", []storage.CatalogEntity{stranger}, []storage.CatalogEntity{otherStudio}, none)

	snapshot, err := database.RecommendationCandidates(ctx, storage.RecommendationQuery{LibraryID: library.ID, PerformerID: focus.ID, Seed: "stable"})
	if err != nil {
		t.Fatalf("performer candidates: %v", err)
	}
	names := func(values []storage.SceneEntitySummary) []string {
		result := []string{}
		for _, value := range values {
			result = append(result, value.Name)
		}
		return result
	}
	if snapshot.Context == nil || !reflect.DeepEqual(names(snapshot.Context.Performers), []string{"Co-star"}) ||
		!reflect.DeepEqual(names(snapshot.Context.Studios), []string{"Shared studio"}) ||
		!reflect.DeepEqual(names(snapshot.Context.Tags), []string{"Shared tag"}) {
		t.Fatalf("performer context must aggregate the performer's scenes, without the performer: %#v", snapshot.Context)
	}
	if snapshot.TagFrequency[tag.ID] != 4 {
		t.Fatalf("tag frequency = %d, want 4", snapshot.TagFrequency[tag.ID])
	}
	for _, scene := range snapshot.Scenes {
		for _, performer := range scene.Performers {
			if performer.ID == focus.ID {
				t.Fatalf("candidate %s features the performer", scene.Title)
			}
		}
		if !reflect.DeepEqual(snapshot.Sources[scene.ID], []string{"related"}) {
			t.Fatalf("candidate %s sources = %v, want only related", scene.Title, snapshot.Sources[scene.ID])
		}
	}

	service := recommendations.New(database)
	request := recommendations.Request{LibraryID: library.ID, PerformerID: focus.ID, Seed: "stable", Limit: 100}
	full, err := service.List(ctx, request)
	if err != nil {
		t.Fatalf("list performer recommendations: %v", err)
	}
	titles := []string{}
	for _, item := range full.Items {
		titles = append(titles, item.Scene.Title)
		if len(item.Reasons) == 0 || !strings.HasPrefix(item.Reasons[0].Code, "shared_") {
			t.Fatalf("%s is unexplained: %#v", item.Scene.Title, item.Reasons)
		}
	}
	if want := []string{"all-shared", "tag-only", "studio-only"}; !reflect.DeepEqual(titles, want) {
		t.Fatalf("ranked titles = %v, want %v", titles, want)
	}
	codes := []string{}
	for _, reason := range full.Items[0].Reasons {
		codes = append(codes, reason.Code)
	}
	if want := []string{"shared_performers", "shared_studios", "shared_tags"}; !slices.Equal(codes, want) {
		t.Fatalf("top reasons = %v, want %v", codes, want)
	}
	if full.NextCursor != nil || full.Diagnostics.Fallback {
		t.Fatalf("single page must end and report no fallback: %#v", full.Diagnostics)
	}

	request.Limit = 1
	paged := []string{}
	var secondCursor string
	for page := 0; ; page++ {
		result, err := service.List(ctx, request)
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		for _, item := range result.Items {
			paged = append(paged, item.Scene.Title)
		}
		if result.NextCursor == nil {
			break
		}
		if page == 0 {
			secondCursor = *result.NextCursor
		}
		request.Cursor = *result.NextCursor
	}
	if !reflect.DeepEqual(paged, titles) {
		t.Fatalf("pages concatenate to %v, want %v", paged, titles)
	}
	if _, err := service.List(ctx, recommendations.Request{LibraryID: library.ID, PerformerID: costar.ID, Seed: "stable", Limit: 1, Cursor: secondCursor}); !errors.Is(err, recommendations.ErrInvalid) {
		t.Fatalf("cursor reused for another performer: %v, want ErrInvalid", err)
	}
	if _, err := service.List(ctx, recommendations.Request{LibraryID: library.ID, SceneID: sceneIDs["seed-one"], Seed: "stable", Limit: 1, Cursor: secondCursor}); !errors.Is(err, recommendations.ErrInvalid) {
		t.Fatalf("performer cursor reused for a scene: %v, want ErrInvalid", err)
	}
	if _, err := database.UpdateScene(ctx, sceneIDs["tag-only"], storage.UpdateSceneParams{Title: "tag-only renamed", Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.List(ctx, recommendations.Request{LibraryID: library.ID, PerformerID: focus.ID, Seed: "stable", Limit: 1, Cursor: secondCursor}); !errors.Is(err, recommendations.ErrChanged) {
		t.Fatalf("changed catalog: %v, want ErrChanged", err)
	}

	empty, err := service.List(ctx, recommendations.Request{LibraryID: library.ID, PerformerID: lonely.ID, Limit: 60})
	if err != nil || len(empty.Items) != 0 || empty.NextCursor != nil {
		t.Fatalf("performer without scenes must get an empty page, not padding: %#v %v", empty.Items, err)
	}
	for name, id := range map[string]string{"tag": tag.ID, "studio": studio.ID, "foreign performer": foreign.ID, "missing": "missing"} {
		if _, err := database.RecommendationCandidates(ctx, storage.RecommendationQuery{LibraryID: library.ID, PerformerID: id}); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
			t.Fatalf("%s context: %v, want ErrCatalogEntityNotFound", name, err)
		}
	}
	if _, err := database.RecommendationCandidates(ctx, storage.RecommendationQuery{LibraryID: "missing", PerformerID: focus.ID}); !errors.Is(err, storage.ErrLibraryNotFound) {
		t.Fatalf("missing library: %v, want ErrLibraryNotFound", err)
	}
}
