package extensionvector_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensionvector"
)

func TestSQLiteStoreMovesANamespaceWithItsVectors(t *testing.T) {
	store, err := extensionvector.NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	const legacy, current = "app.velvet.people-identification", "app.velvetproject.people-identification"
	model := extensionvector.Model{Name: "fixture", Version: "v1", Recipe: "aligned-v1", Dimension: 3}
	if err := store.Prepare(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertReference(ctx, legacy, model, extensionvector.Reference{ID: "a-front",
		PerformerID: "performer-a", Vector: []float32{1, 0, 0}}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.RenameNamespace(ctx, legacy, current); err != nil {
			t.Fatalf("move namespace: %v", err)
		}
	}
	if _, err := store.Search(ctx, legacy, model, []float32{1, 0, 0}, 1, 1); !errors.Is(err, extensionvector.ErrNotPrepared) {
		t.Fatalf("the legacy namespace stayed open: %v", err)
	}
	if err := store.Prepare(ctx, current); err != nil {
		t.Fatal(err)
	}
	result, err := store.Search(ctx, current, model, []float32{1, 0, 0}, 1, 1)
	if err != nil || len(result) != 1 || result[0].ReferenceID != "a-front" {
		t.Fatalf("vectors did not move: %#v %v", result, err)
	}
	if err := store.Prepare(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	if result, err := store.Search(ctx, legacy, model, []float32{1, 0, 0}, 1, 1); err != nil || len(result) != 0 {
		t.Fatalf("the legacy namespace kept vectors: %#v %v", result, err)
	}
	if err := store.RenameNamespace(ctx, current, "com.example.plugin"); !errors.Is(err, extensionvector.ErrInvalid) {
		t.Fatalf("moved to a third-party namespace: %v", err)
	}
}
