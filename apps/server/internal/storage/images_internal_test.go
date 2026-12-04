package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestImageGalleryEvidenceIsLibraryScopedAndRemovedWithItsTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatalf("open image evidence database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Images"})
	if err != nil {
		t.Fatalf("create image library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Images", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatalf("create image source: %v", err)
	}
	digest := sha256.Sum256([]byte("image evidence bytes"))
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "evidence.jpg", SHA256: hex.EncodeToString(digest[:]), Size: int64(len("image evidence bytes")),
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("inventory image evidence bytes: %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list image evidence location: %#v, %v", locations, err)
	}
	otherLibrary, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Other"})
	if err != nil {
		t.Fatalf("create other library: %v", err)
	}
	foreignEntity, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
		LibraryID: otherLibrary.ID, Kind: CatalogEntityTag, Name: "Foreign"})
	if err != nil {
		t.Fatalf("create foreign entity: %v", err)
	}
	_, err = database.CreateCatalogImage(ctx, CreateCatalogImageParams{LibraryID: library.ID,
		BlobID: locations[0].BlobID, IdentityNamespace: "manual", IdentityKey: "foreign",
		Title: "Foreign", Evidence: []RelationshipEvidence{{Namespace: "provider", ExternalID: "foreign",
			EvidenceJSON: json.RawMessage(`{}`), ResolvedEntityID: foreignEntity.ID}}})
	if !errors.Is(err, ErrCatalogRelationshipInvalid) {
		t.Fatalf("cross-library evidence entity was accepted: %v", err)
	}
	image, err := database.CreateCatalogImage(ctx, CreateCatalogImageParams{LibraryID: library.ID,
		BlobID: locations[0].BlobID, IdentityNamespace: "manual", IdentityKey: "local", Title: "Local",
		Evidence: []RelationshipEvidence{{Namespace: "provider", ExternalID: "image", EvidenceJSON: json.RawMessage(`{}`)}}})
	if err != nil {
		t.Fatalf("create local image evidence: %v", err)
	}
	gallery, err := database.CreateCatalogGallery(ctx, CreateCatalogGalleryParams{LibraryID: library.ID,
		IdentityNamespace: "manual", IdentityKey: "gallery", Name: "Gallery", Kind: GalleryManual,
		OriginDigest: strings.Repeat("a", 64), CoverImageID: image.ID,
		Items:    []GalleryItemInput{{ImageID: image.ID, Position: 0}},
		Evidence: []RelationshipEvidence{{Namespace: "provider", ExternalID: "gallery", EvidenceJSON: json.RawMessage(`{}`)}}})
	if err != nil {
		t.Fatalf("create local gallery evidence: %v", err)
	}
	if err := database.DeleteCatalogGallery(ctx, library.ID, gallery.ID); err != nil {
		t.Fatalf("delete gallery evidence target: %v", err)
	}
	if err := database.DeleteCatalogImage(ctx, library.ID, image.ID, false); err != nil {
		t.Fatalf("delete image evidence target: %v", err)
	}
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_relationship_evidence
		WHERE target_id IN (?,?)`), image.ID, gallery.ID).Scan(&count); err != nil {
		t.Fatalf("count orphaned relationship evidence: %v", err)
	}
	if count != 0 {
		t.Fatalf("catalog deletion retained %d relationship evidence rows", count)
	}
}
