package storage_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestImageExportBatchesMatchSingleImageReads(t *testing.T) {
	t.Parallel()
	assertImageExportMatchesSingleImageReads(t, storagetest.Open(t))
}

// Export order, relationship evidence and identities must equal a per-image
// read across a hydration-batch boundary, and another library's images with
// the same identities and shared blobs must not leak in.
func assertImageExportMatchesSingleImageReads(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	var libraries [2]storage.Library
	var sources [2]storage.LibrarySource
	for index := range libraries {
		library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: fmt.Sprintf("Export %d", index)})
		if err != nil {
			t.Fatal(err)
		}
		source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
			Name: fmt.Sprintf("Pictures %d", index), Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		libraries[index], sources[index] = library, source
	}
	performers := make([]storage.CatalogEntity, 3)
	for index := range performers {
		entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: libraries[0].ID,
			Kind: storage.CatalogEntityPerformer, Name: fmt.Sprintf("Performer %d", index)})
		if err != nil {
			t.Fatal(err)
		}
		performers[index] = entity
	}
	blobs, otherBlobs := map[int]string{}, map[int]string{}
	for index := range 7 {
		blobs[index] = addImageBlob(t, database, libraries[0].ID, sources[0].ID, index)
		otherBlobs[index] = addImageBlob(t, database, libraries[1].ID, sources[1].ID, index)
	}
	const imageCount = 230 // crosses the 200-image hydration batch
	for index := range imageCount {
		params := storage.CreateCatalogImageParams{LibraryID: libraries[0].ID, BlobID: blobs[index%7],
			IdentityNamespace: "archive", IdentityKey: fmt.Sprintf("page-%03d", index), Title: fmt.Sprintf("Page %d", index)}
		if index%3 == 0 {
			params.RelationshipIDs = []string{performers[index%len(performers)].ID}
		}
		if index%4 == 0 {
			params.Evidence = []storage.RelationshipEvidence{
				{Namespace: "external", ExternalID: fmt.Sprintf("tag-%d", index), EvidenceJSON: json.RawMessage(`{"label":"b"}`)},
				{Namespace: "external", ExternalID: fmt.Sprintf("studio-%d", index), EvidenceJSON: json.RawMessage(`{"label":"a"}`)},
			}
		}
		if _, err := database.CreateCatalogImage(ctx, params); err != nil {
			t.Fatalf("create image %d: %v", index, err)
		}
		if index < 5 {
			other := params
			other.LibraryID, other.BlobID, other.RelationshipIDs = libraries[1].ID, otherBlobs[index%7], nil
			if _, err := database.CreateCatalogImage(ctx, other); err != nil {
				t.Fatalf("create other-library image %d: %v", index, err)
			}
		}
	}
	exportStarted := time.Now()
	snapshot, err := database.ExportImageGalleryCatalog(ctx, libraries[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	exportElapsed := time.Since(exportStarted)
	singleStarted := time.Now()
	// Every exported image here is library media, so the visible listing
	// enumerates the same images in the export's created_at, id order.
	var want []storage.PortableImage
	for after, afterID := (time.Time{}), ""; ; {
		listed, err := database.ListCatalogImages(ctx, libraries[0].ID, after, afterID, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range listed.Items {
			image, err := database.GetCatalogImage(ctx, libraries[0].ID, item.ID)
			if err != nil {
				t.Fatal(err)
			}
			evidence := append([]storage.RelationshipEvidence(nil), image.Evidence...)
			for _, entity := range image.Relationships {
				evidence = append(evidence, storage.RelationshipEvidence{Namespace: "velvet-entity-id", ExternalID: entity.ID,
					ResolvedEntityID: entity.ID, EvidenceJSON: json.RawMessage(`{"origin":"velvet-export"}`)})
			}
			want = append(want, storage.PortableImage{IdentityNamespace: image.IdentityNamespace, IdentityKey: image.IdentityKey,
				BlobSHA256: image.BlobSHA256, Title: image.Title, Description: image.Description, CapturedAt: image.CapturedAt,
				RelationshipEvidence: evidence})
		}
		if !listed.HasMore {
			break
		}
		last := listed.Items[len(listed.Items)-1]
		after, afterID = last.CreatedAt, last.ID
	}
	t.Logf("export of %d images: %s batched; per-image reads of the same images: %s", len(want), exportElapsed, time.Since(singleStarted))
	// Inventoried image files add their own scanner-created images.
	if len(snapshot.Images) != len(want) || len(want) < imageCount {
		t.Fatalf("exported %d images, single reads %d, want at least %d", len(snapshot.Images), len(want), imageCount)
	}
	for index := range want {
		if !reflect.DeepEqual(snapshot.Images[index], want[index]) {
			t.Fatalf("image %d differs:\n got %#v\nwant %#v", index, snapshot.Images[index], want[index])
		}
	}
}
