package storage_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// Account Scope lookups. Core filters person-scoped answers by the
// library each named scene or catalog entity belongs to. The lookups answer a
// whole page in one bulk read: ids that name nothing are simply absent, and a
// merged-away entity still reports its library, as CatalogEntityLibrary does.

func TestAccountScopeLookups(t *testing.T) {
	t.Parallel()
	runAccountScopeLookups(t, storagetest.Open(t))
}

func runAccountScopeLookups(t *testing.T, database *storage.Database) {
	ctx := context.Background()
	first, second := newSceneClaimFixture(t, database), newSceneClaimFixture(t, database)
	sceneA, sceneB := first.scene("first library scene"), second.scene("second library scene")
	entity := func(fixture sceneClaimFixture, kind storage.CatalogEntityKind, name string) storage.CatalogEntity {
		t.Helper()
		created, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: fixture.library.ID,
			Kind: kind, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	performerA := entity(first, storage.CatalogEntityPerformer, "First performer")
	studioB := entity(second, storage.CatalogEntityStudio, "Second studio")
	survivor, merged := entity(first, storage.CatalogEntityTag, "Survivor"), entity(first, storage.CatalogEntityTag, "Merged")
	if _, err := database.MergeCatalogEntities(ctx, survivor.ID, merged.ID, "duplicate"); err != nil {
		t.Fatal(err)
	}

	t.Run("scenes report their library and missing ids are absent", func(t *testing.T) {
		got, err := database.SceneLibraries(ctx, []string{sceneA.ID, sceneB.ID, "missing-scene", sceneA.ID, ""})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{sceneA.ID: first.library.ID, sceneB.ID: second.library.ID}
		expectLibraries(t, got, want)
	})

	t.Run("entities report their library, including merged-away identities", func(t *testing.T) {
		got, err := database.CatalogEntityLibraries(ctx, []string{performerA.ID, studioB.ID, merged.ID, "missing-entity", ""})
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]string{performerA.ID: first.library.ID, studioB.ID: second.library.ID, merged.ID: first.library.ID}
		expectLibraries(t, got, want)
	})

	t.Run("an empty request reads nothing", func(t *testing.T) {
		scenes, err := database.SceneLibraries(ctx, nil)
		if err != nil || len(scenes) != 0 {
			t.Fatalf("scenes: %v %v", scenes, err)
		}
		entities, err := database.CatalogEntityLibraries(ctx, nil)
		if err != nil || len(entities) != 0 {
			t.Fatalf("entities: %v %v", entities, err)
		}
	})

	t.Run("a request larger than one batch is answered whole", func(t *testing.T) {
		ids := make([]string, 0, 1201)
		for index := range 1200 {
			ids = append(ids, fmt.Sprintf("absent-%04d", index))
		}
		ids = append(ids, sceneB.ID)
		got, err := database.SceneLibraries(ctx, ids)
		if err != nil {
			t.Fatal(err)
		}
		expectLibraries(t, got, map[string]string{sceneB.ID: second.library.ID})
		entityIDs := append(ids[:1200:1200], studioB.ID)
		entities, err := database.CatalogEntityLibraries(ctx, entityIDs)
		if err != nil {
			t.Fatal(err)
		}
		expectLibraries(t, entities, map[string]string{studioB.ID: second.library.ID})
	})
}

func expectLibraries(t *testing.T, got, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for id, library := range want {
		if got[id] != library {
			t.Fatalf("%s: got library %q, want %q (all: %v)", id, got[id], library, got)
		}
	}
}

// Saved clips keep the scene id they were saved under; Core answers each one
// under the scene it now reads as. CanonicalSceneIDs resolves a whole page:
// a merged-away scene to its canonical scene (through a chain of merges), and
// every other id to itself.
func TestCanonicalSceneIDsFollowSceneIdentityMerges(t *testing.T) {
	t.Parallel()
	database := storagetest.Open(t)
	ctx := context.Background()
	fixture := newSceneClaimFixture(t, database)
	survivor, merged, mergedLater, untouched :=
		fixture.scene("survivor"), fixture.scene("merged"), fixture.scene("merged later"), fixture.scene("untouched")
	alias := func(scene storage.Scene, externalID string) {
		t.Helper()
		aliases := []storage.CreateExternalAliasParams{{Namespace: "stashdb", ExternalID: externalID}}
		if _, err := database.UpdateScene(ctx, scene.ID, storage.UpdateSceneParams{Title: scene.Title, Aliases: &aliases}); err != nil {
			t.Fatal(err)
		}
	}
	// merged takes an identity survivor already holds, so it merges into
	// survivor; mergedLater first merges into a scene that is itself merged
	// into survivor afterwards.
	alias(survivor, "identity-1")
	alias(merged, "identity-1")
	intermediate := fixture.scene("intermediate")
	alias(intermediate, "identity-2")
	alias(mergedLater, "identity-2")
	alias(intermediate, "identity-1")

	got, err := database.CanonicalSceneIDs(ctx, []string{merged.ID, mergedLater.ID, intermediate.ID, survivor.ID,
		untouched.ID, "missing-scene", merged.ID, ""})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{merged.ID: survivor.ID, mergedLater.ID: survivor.ID, intermediate.ID: survivor.ID,
		survivor.ID: survivor.ID, untouched.ID: untouched.ID, "missing-scene": "missing-scene"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for id, canonical := range want {
		if got[id] != canonical {
			t.Fatalf("%s: got %q, want %q (all: %v)", id, got[id], canonical, got)
		}
	}
	// The single-scene redirect agrees: the merged scene opens as survivor.
	graph, err := database.GetCanonicalSceneGraph(ctx, mergedLater.ID)
	if err != nil || graph.Scene.ID != survivor.ID {
		t.Fatalf("the merged scene must open as the survivor: %v %v", graph.Scene.ID, err)
	}
	playback, err := database.GetPlaybackSceneGraph(ctx, mergedLater.ID)
	if err != nil || playback.Scene.ID != survivor.ID || playback.Scene.LibraryID != graph.Scene.LibraryID || !reflect.DeepEqual(playback.Editions, graph.Editions) {
		t.Fatalf("playback must get the survivor's library and complete rendition hierarchy: %v %v", playback.Scene.ID, err)
	}
	if _, err := database.GetPlaybackSceneGraph(ctx, "missing-scene"); !errors.Is(err, storage.ErrSceneNotFound) {
		t.Fatalf("missing playback scene: %v", err)
	}
	if empty, err := database.CanonicalSceneIDs(ctx, nil); err != nil || len(empty) != 0 {
		t.Fatalf("an empty request reads nothing: %v %v", empty, err)
	}
}
