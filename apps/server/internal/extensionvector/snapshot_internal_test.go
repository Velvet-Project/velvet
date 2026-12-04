package extensionvector

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
)

func TestSQLiteSnapshotImportRollsBackWithoutReplacingLiveNamespace(t *testing.T) {
	store, err := NewSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	namespace := "app.velvetproject.people-identification"
	model := Model{Name: "fixture", Version: "v1", Recipe: "aligned-v1", Dimension: 2}
	if err := store.Prepare(ctx, namespace); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertReference(ctx, namespace, model,
		Reference{ID: "old-reference", PerformerID: "old-performer", Vector: []float32{1, 0}}); err != nil {
		t.Fatal(err)
	}
	database, err := store.database(namespace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `CREATE TRIGGER reject_restored_reference BEFORE INSERT ON vector_references
		WHEN NEW.reference_id='fail-reference' BEGIN SELECT RAISE(ABORT, 'injected restore failure'); END`); err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(namespaceSnapshot{Version: vectorSnapshotVersion, Models: []modelSnapshot{{Model: model,
		References: []Reference{{ID: "fail-reference", PerformerID: "new-performer", Vector: []float32{0, 1}}}}}})
	if err := store.ImportNamespace(ctx, namespace, bytes.NewReader(payload)); err == nil {
		t.Fatal("injected restore failure was accepted")
	}
	results, err := store.Search(ctx, namespace, model, []float32{1, 0}, 2, 2)
	if err != nil || len(results) != 1 || results[0].ReferenceID != "old-reference" {
		t.Fatalf("failed restore replaced live vectors: results=%#v err=%v", results, err)
	}
}

func TestSnapshotWriterRejectsAnArtifactImportWouldReject(t *testing.T) {
	destination := &bytes.Buffer{}
	writer := &snapshotBoundWriter{destination: destination, written: maximumSnapshotBytes - 1}
	if _, err := writer.Write([]byte("xx")); err == nil || destination.Len() != 0 {
		t.Fatalf("oversized snapshot was partially published: bytes=%d err=%v", destination.Len(), err)
	}
}
