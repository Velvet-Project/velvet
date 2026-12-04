package storage_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Popular performers carry long provider image lists. A list over the general
// 16 KiB claim limit must not reject the whole profile it arrives with.
func TestLargeProviderImageSetsAreAccepted(t *testing.T) {
	t.Parallel()
	database, library, _ := createEntityTestCatalog(t, 0)
	ctx := context.Background()
	entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Popular performer"})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "image-heavy", Name: "Image heavy", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin,
		PluginID: "app.velvetproject.metadata.images", AllowedFields: []string{"name", "images", "performer_image_set"}})
	if err != nil {
		t.Fatal(err)
	}
	images := make([]string, 0, 200)
	for index := 0; index < 200; index++ {
		images = append(images, fmt.Sprintf(`{"id":"image-%03d","url":"https://images.example/performers/%03d/%s.jpg","width":1000,"height":1500}`,
			index, index, strings.Repeat("x", 40)))
	}
	list := "[" + strings.Join(images, ",") + "]"
	if len(list) <= 16<<10 {
		t.Fatalf("fixture must exceed the general claim limit, got %d bytes", len(list))
	}
	observed := time.Now().UTC()
	claims := []storage.ProviderMetadataClaim{
		{Field: "name", ValueJSON: json.RawMessage(`"Popular performer"`), EvidenceJSON: json.RawMessage(`{}`),
			Confidence: 0.9, Authority: 40, ObservedAt: observed},
		{Field: "images", ValueJSON: json.RawMessage(list), EvidenceJSON: json.RawMessage(`{}`),
			Confidence: 0.9, Authority: 40, ObservedAt: observed},
		{Field: "performer_image_set", ValueJSON: json.RawMessage(`{"performerExternalId":"remote","images":` + list + `}`),
			EvidenceJSON: json.RawMessage(`{}`), Confidence: 0.9, Authority: 40, ObservedAt: observed},
	}
	if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, entity.ID, claims); err != nil {
		t.Fatalf("a long image list rejected the profile: %v", err)
	}
}
