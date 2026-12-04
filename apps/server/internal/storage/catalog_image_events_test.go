package storage_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestCatalogImageEventsCarryOnlyBoundedCanonicalIdentifiers(t *testing.T) {
	t.Parallel()
	database, library, source := createImageCatalogFixture(t)
	ctx := context.Background()
	blobID := addImageBlob(t, database, library.ID, source.ID, 91)
	image, err := database.CreateCatalogImage(ctx, storage.CreateCatalogImageParams{LibraryID: library.ID,
		BlobID: blobID, IdentityNamespace: "sha256", IdentityKey: "event-image", Title: "Event image"})
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	events, err := database.ListPendingCatalogEvents(ctx, 100)
	if err != nil {
		t.Fatalf("list catalog events: %v", err)
	}
	found := false
	for _, event := range events {
		if event.OrderingKey != "catalog.images" {
			continue
		}
		var payload struct {
			Operation string   `json:"operation"`
			LibraryID string   `json:"libraryId"`
			ImageIDs  []string `json:"imageIds"`
		}
		if json.Unmarshal(event.Payload, &payload) != nil || payload.Operation != "create" ||
			payload.LibraryID != library.ID || len(payload.ImageIDs) != 1 || payload.ImageIDs[0] != image.ID {
			t.Fatalf("image event did not carry canonical bounded identifiers: %s", event.Payload)
		}
		if string(event.Payload) == "" || strings.Contains(string(event.Payload), source.Locator) ||
			strings.Contains(string(event.Payload), "event-image") {
			t.Fatalf("image event leaked storage or source identity: %s", event.Payload)
		}
		found = true
	}
	if !found {
		t.Fatal("canonical image event was not queued transactionally")
	}
}
