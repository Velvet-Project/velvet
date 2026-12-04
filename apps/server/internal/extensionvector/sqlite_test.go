package extensionvector_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensionvector"
)

func TestSQLiteStoreCreatesNoNamespaceBeforeExplicitPrepare(t *testing.T) {
	root := t.TempDir()
	store, err := extensionvector.NewSQLiteStore(root)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	if err := store.Probe(context.Background()); err != nil {
		t.Fatalf("probe bundled sqlite-vec runtime: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "namespaces")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("store probe created namespace before activation: %v", err)
	}
	if err := store.Prepare(context.Background(), "app.velvetproject.people-identification"); err != nil {
		t.Fatalf("prepare namespace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "namespaces")); err != nil {
		t.Fatalf("prepared namespace missing: %v", err)
	}
}

func TestSQLiteStoreSearchesCentroidsThenReranksReferences(t *testing.T) {
	store, err := extensionvector.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	ctx := context.Background()
	namespace := "app.velvetproject.people-identification"
	model := extensionvector.Model{Name: "fixture", Version: "v1", Recipe: "aligned-v1", Dimension: 3}
	if err := store.Prepare(ctx, namespace); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	for _, reference := range []extensionvector.Reference{
		{ID: "a-front", PerformerID: "performer-a", Vector: []float32{1, 0, 0}},
		{ID: "a-side", PerformerID: "performer-a", Vector: []float32{.8, .2, 0}},
		{ID: "b-front", PerformerID: "performer-b", Vector: []float32{0, 1, 0}},
		{ID: "c-front", PerformerID: "performer-c", Vector: []float32{0, 0, 1}},
	} {
		if err := store.UpsertReference(ctx, namespace, model, reference); err != nil {
			t.Fatalf("upsert %s: %v", reference.ID, err)
		}
	}
	result, err := store.Search(ctx, namespace, model, []float32{.95, .05, 0}, 2, 4)
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if len(result) != 3 || result[0].PerformerID != "performer-a" || result[0].ReferenceID != "a-front" ||
		result[0].Score <= result[1].Score || result[1].Score <= result[2].Score {
		t.Fatalf("unexpected reranked result: %#v", result)
	}
}

func TestSQLiteStoreIsolatesModelsAndTombstonesImmediately(t *testing.T) {
	store, _ := extensionvector.NewSQLiteStore(t.TempDir())
	ctx := context.Background()
	namespace := "app.velvetproject.people-identification"
	_ = store.Prepare(ctx, namespace)
	v1 := extensionvector.Model{Name: "fixture", Version: "v1", Recipe: "r1", Dimension: 2}
	v2 := extensionvector.Model{Name: "fixture", Version: "v2", Recipe: "r2", Dimension: 2}
	if err := store.UpsertReference(ctx, namespace, v1, extensionvector.Reference{ID: "reference", PerformerID: "performer", Vector: []float32{1, 0}}); err != nil {
		t.Fatalf("upsert v1: %v", err)
	}
	if results, err := store.Search(ctx, namespace, v2, []float32{1, 0}, 1, 1); err != nil || len(results) != 0 {
		t.Fatalf("model versions mixed: results=%#v err=%v", results, err)
	}
	if err := store.TombstoneReference(ctx, namespace, v1, "reference"); err != nil {
		t.Fatalf("tombstone: %v", err)
	}
	if results, err := store.Search(ctx, namespace, v1, []float32{1, 0}, 1, 1); err != nil || len(results) != 0 {
		t.Fatalf("tombstoned reference remained searchable: results=%#v err=%v", results, err)
	}
	removed, remaining, err := store.Compact(ctx, namespace, "compact-1", 100)
	if err != nil || removed != 1 || remaining {
		t.Fatalf("bounded compaction did not remove the tombstone: removed=%d remaining=%v err=%v", removed, remaining, err)
	}
	replayedRemoved, replayedRemaining, err := store.Compact(ctx, namespace, "compact-1", 100)
	if err != nil || replayedRemoved != removed || replayedRemaining != remaining {
		t.Fatalf("compaction retry was not request-idempotent: removed=%d remaining=%v err=%v",
			replayedRemoved, replayedRemaining, err)
	}
}

func TestSQLiteStoreReassignsReferenceWithoutLeavingOldCentroidAndDeletesNamespace(t *testing.T) {
	root := t.TempDir()
	store, _ := extensionvector.NewSQLiteStore(root)
	ctx := context.Background()
	namespace := "app.velvetproject.people-identification"
	model := extensionvector.Model{Name: "fixture", Version: "v1", Recipe: "r1", Dimension: 2}
	if err := store.Prepare(ctx, namespace); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertReference(ctx, namespace, model, extensionvector.Reference{
		ID: "reference", PerformerID: "performer-a", Vector: []float32{1, 0}}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertReference(ctx, namespace, model, extensionvector.Reference{
		ID: "reference", PerformerID: "performer-b", Vector: []float32{0, 1}}); err != nil {
		t.Fatal(err)
	}
	results, err := store.Search(ctx, namespace, model, []float32{1, 0}, 2, 4)
	if err != nil || len(results) != 1 || results[0].PerformerID != "performer-b" {
		t.Fatalf("reference reassignment left a stale centroid: %#v err=%v", results, err)
	}
	if err := store.DeleteNamespace(ctx, namespace); err != nil {
		t.Fatalf("delete namespace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "namespaces")); err != nil {
		t.Fatalf("namespace root should remain bounded and reusable: %v", err)
	}
	if _, err := store.Search(ctx, namespace, model, []float32{1, 0}, 1, 1); !errors.Is(err, extensionvector.ErrNotPrepared) {
		t.Fatalf("deleted namespace remained addressable: %v", err)
	}
}
