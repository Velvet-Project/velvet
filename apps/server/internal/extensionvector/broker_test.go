package extensionvector_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/extensionvector"
)

// serve exposes the vector broker's operations through the capability mux,
// the only way extensions reach them.
func serve(t *testing.T, store extensionvector.Store) (*extensions.CapabilityMux, *extensionvector.Broker) {
	t.Helper()
	broker, err := extensionvector.NewBroker(store)
	if err != nil {
		t.Fatal(err)
	}
	mux := extensions.NewCapabilityMux()
	if err := mux.Register(extensions.BrokerVectorStoreOwn, broker.Operations()...); err != nil {
		t.Fatal(err)
	}
	return mux, broker
}

func TestVectorBrokerOwnsNamespaceAndBatchesSearch(t *testing.T) {
	store, _ := extensionvector.NewSQLiteStore(t.TempDir())
	defer store.Close()
	mux, _ := serve(t, store)
	model := extensionvector.Model{Name: "fixture", Version: "v1", Recipe: "aligned-v1", Dimension: 2}
	upsert, _ := json.Marshal(map[string]any{"model": model, "reference": extensionvector.Reference{
		ID: "reference-a", PerformerID: "performer-a", Vector: []float32{1, 0}}})
	if _, err := mux.Do(context.Background(), "app.velvetproject.people-identification",
		"upsert-a", extensions.BrokerVectorStoreOwn, "upsert-reference", upsert); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	search, _ := json.Marshal(map[string]any{"model": model, "queries": []extensionvector.SearchQuery{{
		ID: "face-a", Vector: []float32{1, 0}, PerformerLimit: 8, ResultLimit: 2}}})
	payload, err := mux.Do(context.Background(), "app.velvetproject.people-identification",
		"search-a", extensions.BrokerVectorStoreOwn, "search-batch", search)
	if err != nil || !json.Valid(payload) || !strings.Contains(string(payload), `"performer-a"`) {
		t.Fatalf("search: payload=%s err=%v", payload, err)
	}
}

func TestVectorBrokerProtectedSnapshotRestoresSearchableNamespace(t *testing.T) {
	store, _ := extensionvector.NewSQLiteStore(t.TempDir())
	defer store.Close()
	mux, broker := serve(t, store)
	ctx := context.Background()
	model := extensionvector.Model{Name: "fixture", Version: "v1", Recipe: "aligned-v1", Dimension: 2}
	upsert, _ := json.Marshal(map[string]any{"model": model, "reference": extensionvector.Reference{
		ID: "reference-a", PerformerID: "performer-a", Vector: []float32{1, 0}}})
	if _, err := mux.Do(ctx, "app.velvetproject.people-identification", "upsert-a", extensions.BrokerVectorStoreOwn,
		"upsert-reference", upsert); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	var snapshot bytes.Buffer
	if err := broker.ExportExtensionData(ctx, "app.velvetproject.people-identification", &snapshot); err != nil {
		t.Fatalf("export namespace: %v", err)
	}
	if err := broker.DeleteExtensionData(ctx, "app.velvetproject.people-identification"); err != nil {
		t.Fatalf("delete namespace: %v", err)
	}
	if err := broker.ImportExtensionData(ctx, "app.velvetproject.people-identification", bytes.NewReader(snapshot.Bytes())); err != nil {
		t.Fatalf("restore namespace: %v", err)
	}
	search, _ := json.Marshal(map[string]any{"model": model, "queries": []extensionvector.SearchQuery{{
		ID: "face-a", Vector: []float32{1, 0}, PerformerLimit: 8, ResultLimit: 2}}})
	payload, err := mux.Do(ctx, "app.velvetproject.people-identification", "search-a", extensions.BrokerVectorStoreOwn, "search-batch", search)
	if err != nil || !strings.Contains(string(payload), `"performer-a"`) {
		t.Fatalf("restored namespace is not searchable: payload=%s err=%v", payload, err)
	}
}

func TestVectorBrokerRejectsInvalidBatches(t *testing.T) {
	store, _ := extensionvector.NewSQLiteStore(t.TempDir())
	defer store.Close()
	mux, _ := serve(t, store)
	model := `{"name":"fixture","version":"v1","recipe":"r1","dimension":2}`
	for name, request := range map[string]struct {
		operation string
		payload   string
	}{
		"empty search":        {"search-batch", `{"model":` + model + `,"queries":[]}`},
		"unsafe query id":     {"search-batch", `{"model":` + model + `,"queries":[{"id":"../a","vector":[1,0]}]}`},
		"compact limit":       {"compact", `{"limit":0}`},
		"empty tombstones":    {"tombstone-batch", `{"items":[]}`},
		"duplicate tombstone": {"tombstone-batch", `{"items":[{"model":` + model + `,"referenceId":"a"},{"model":` + model + `,"referenceId":"a"}]}`},
	} {
		if _, err := mux.Do(context.Background(), "app.velvetproject.people-identification", "invalid",
			extensions.BrokerVectorStoreOwn, request.operation, json.RawMessage(request.payload)); !errors.Is(err, extensionvector.ErrInvalid) {
			t.Errorf("%s was accepted: %v", name, err)
		}
	}
}
