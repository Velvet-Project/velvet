package storage_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// A provider ID's alias detail names an image already imported from that
// exact provider record: the image whose relationship evidence
// names the ID for this entity, under the provider's active ownership. Images
// that name only this record win over shared ones, then the newest. Nothing
// is fetched from the provider.
func TestProviderAliasDetailsNameAnImageImportedFromThatRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storagetest.Config(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Alias images"})
	if err != nil {
		t.Fatal(err)
	}
	entity := func(kind storage.CatalogEntityKind, name string, ids ...string) storage.CatalogEntity {
		t.Helper()
		aliases := []storage.CreateCatalogEntityAliasParams{}
		for _, id := range ids {
			aliases = append(aliases, storage.CreateCatalogEntityAliasParams{Namespace: "stashdb", ExternalID: id})
		}
		created, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: kind, Name: name, Aliases: aliases})
		if err != nil {
			t.Fatal(err)
		}
		return created
	}
	performer := entity(storage.CatalogEntityPerformer, "Tinna", "p-1", "p-0")
	coPerformer := entity(storage.CatalogEntityPerformer, "Co-performer", "p-2")
	studio := entity(storage.CatalogEntityStudio, "Velvet Studio", "s-1")
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		Adapter: storage.MetadataProviderAdapterStashBox, Endpoint: "https://metadata.invalid/graphql",
		AllowedFields: []string{"external_alias", "performer_image_set", "studio_image_set"},
		ImageHosts:    []string{"images.invalid"}, ContentProfile: storage.MetadataContentProfileAdult})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileAdult}, "operator"); err != nil {
		t.Fatal(err)
	}
	approve := func(target storage.CatalogEntity, externalID string) {
		t.Helper()
		candidates, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, target.ID, string(target.Kind),
			[]storage.MetadataMatchCandidateInput{{ExternalID: externalID, DisplayName: target.Name, EvidenceJSON: []byte(`{}`)}},
			time.Now().UTC())
		if err != nil || len(candidates) != 1 {
			t.Fatalf("seed candidate: %+v %v", candidates, err)
		}
		if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID, storage.MetadataMatchMatched, "approver"); err != nil {
			t.Fatal(err)
		}
	}
	approve(performer, "p-1")
	approve(coPerformer, "p-2")
	approve(studio, "s-1")
	root := t.TempDir()
	pull := func(target storage.CatalogEntity, externalID, gallery, image, digest string, related ...string) string {
		t.Helper()
		imported, err := database.ImportProviderGallery(ctx, storage.ProviderGalleryImport{ProviderID: provider.ID,
			EntityID: target.ID, EntityKind: string(target.Kind), EntityExternalID: externalID,
			GalleryExternalID: gallery, Title: "Provider gallery", SourceRoot: root, ObservedAt: time.Now().UTC(),
			RelatedPerformerExternalIDs: related,
			Files: []storage.ProviderGalleryFile{{ExternalID: image, RelativePath: image + ".jpg",
				SHA256: strings.Repeat(digest, 64), Size: 10, Rights: "licensed"}}})
		if err != nil || len(imported.Items) != 1 {
			t.Fatalf("import %s: %+v %v", gallery, imported, err)
		}
		return imported.Items[0].Image.ID
	}
	solo := pull(performer, "p-1", "g-solo", "i-solo", "a")
	// Newer, but a group image from the co-performer's gallery that also names p-1.
	group := pull(coPerformer, "p-2", "g-group", "i-group", "b", "p-1")
	logo := pull(studio, "s-1", "g-logo", "i-logo", "c")

	imageOf := func(details storage.ProviderAliasDetails, externalID string) string {
		t.Helper()
		for _, detail := range details.Items {
			if detail.ExternalID == externalID {
				return detail.ImageID
			}
		}
		t.Fatalf("no detail for %s: %+v", externalID, details.Items)
		return ""
	}
	details, err := database.CatalogEntityAliasDetails(ctx, performer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := imageOf(details, "p-1"); got != solo {
		t.Fatalf("p-1 image = %q, want the solo image %q (group image %q)", got, solo, group)
	}
	if got := imageOf(details, "p-0"); got != "" {
		t.Fatalf("an ID with no imported image names %q", got)
	}
	coDetails, err := database.CatalogEntityAliasDetails(ctx, coPerformer.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := imageOf(coDetails, "p-2"); got != group {
		t.Fatalf("p-2 image = %q, want its own gallery's image %q", got, group)
	}
	studioDetails, err := database.CatalogEntityAliasDetails(ctx, studio.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := imageOf(studioDetails, "s-1"); got != logo {
		t.Fatalf("s-1 image = %q, want the imported logo %q", got, logo)
	}
}
