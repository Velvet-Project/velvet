package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestProviderGalleryImportRechecksClaimedIdentityApproval(t *testing.T) {
	t.Parallel()
	for _, kind := range []CatalogEntityKind{CatalogEntityPerformer, CatalogEntityStudio} {
		for _, decision := range []string{MetadataMatchUnmatched, MetadataMatchKeepSeparate} {
			for _, unavailable := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/unavailable=%t", kind, decision, unavailable), func(t *testing.T) {
					ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
					defer cancel()
					database, provider, target, params := galleryApprovalFixture(t, ctx, kind, nil)
					candidate := MetadataMatchCandidateInput{ExternalID: params.EntityExternalID,
						DisplayName: "Candidate", EvidenceJSON: json.RawMessage(`{}`)}
					candidates, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, target.ID, string(kind),
						[]MetadataMatchCandidateInput{candidate}, time.Now().UTC())
					if err != nil || len(candidates) != 1 {
						t.Fatalf("create candidate: %+v, %v", candidates, err)
					}
					if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID, MetadataMatchMatched, "operator"); err != nil {
						t.Fatal(err)
					}
					// Use the real queue and claim. Only downloading is replaced by valid,
					// tiny file metadata at the persistence boundary.
					identityField := "performerExternalId"
					if kind == CatalogEntityStudio {
						identityField = "studioExternalId"
					}
					encoded, err := json.Marshal(map[string]any{identityField: params.EntityExternalID,
						"galleryExternalId": params.GalleryExternalID, "title": params.Title,
						"images": []map[string]any{{"externalId": "image-1", "url": "https://images.invalid/1.jpg", "rights": "licensed"}}})
					if err != nil {
						t.Fatal(err)
					}
					if err := database.EnqueueProviderImagePull(ctx, ProviderImagePull{ProviderID: provider.ID,
						EntityID: target.ID, EntityKind: string(kind), Actor: "system:metadata-refresh", ImageSetJSON: encoded}); err != nil {
						t.Fatal(err)
					}
					claimed, err := database.ClaimDueProviderImagePulls(ctx, time.Now().Add(time.Second), 1, time.Minute)
					if err != nil || len(claimed) != 1 {
						t.Fatalf("claim approved pull: %+v, %v", claimed, err)
					}
					if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID, decision, "operator"); err != nil {
						t.Fatal(err)
					}
					if unavailable {
						candidate.Unavailable = true
						if _, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, target.ID, string(kind),
							[]MetadataMatchCandidateInput{candidate}, time.Now().UTC()); err != nil {
							t.Fatal(err)
						}
					}
					if kind == CatalogEntityPerformer && decision == MetadataMatchKeepSeparate && !unavailable {
						// A separately accepted claim can still carry an alias. It
						// cannot override this identity's saved negative decision.
						if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, target.ID, []ProviderMetadataClaim{{
							Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"stashdb","externalId":"identity-1"}`),
							EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, ObservedAt: time.Now().UTC(),
						}}); err != nil {
							t.Fatal(err)
						}
					}
					var imageSet map[string]json.RawMessage
					if err := json.Unmarshal(claimed[0].ImageSetJSON, &imageSet); err != nil {
						t.Fatal(err)
					}
					params.ProviderID, params.EntityID, params.EntityKind = claimed[0].ProviderID, claimed[0].EntityID, claimed[0].EntityKind
					for field, destination := range map[string]*string{identityField: &params.EntityExternalID,
						"galleryExternalId": &params.GalleryExternalID, "title": &params.Title} {
						if err := json.Unmarshal(imageSet[field], destination); err != nil {
							t.Fatal(err)
						}
					}
					manualModes := []bool{false}
					if kind == CatalogEntityPerformer && decision == MetadataMatchKeepSeparate && !unavailable {
						manualModes = append(manualModes, true)
					}
					for _, manual := range manualModes {
						params.ManualPull = manual
						if _, err := database.ImportProviderGallery(ctx, params); !errors.Is(err, ErrMetadataClaimInvalid) {
							t.Errorf("claimed rejected identity imported (manual=%t): %v", manual, err)
						}
					}
					// No prior equivalent gallery exists: denial must leave no new
					// primary relationship or refresh enrollment, nor partial imports.
					for _, table := range []string{"library_sources", "media_blobs", "file_locations", "catalog_images",
						"catalog_galleries", "gallery_catalog_entities", "image_catalog_entities", "metadata_provider_refresh_targets"} {
						var count int
						if err := database.sql.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count); err != nil {
							t.Fatal(err)
						}
						if count != 0 {
							t.Errorf("rejected import persisted %s rows: %d", table, count)
						}
					}
					// The exact same payload succeeds after a fresh, available match.
					candidate.Unavailable = false
					if _, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, target.ID, string(kind),
						[]MetadataMatchCandidateInput{candidate}, time.Now().UTC()); err != nil {
						t.Fatal(err)
					}
					if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID, MetadataMatchMatched, "operator"); err != nil {
						t.Fatal(err)
					}
					params.ManualPull = false
					gallery, err := database.ImportProviderGallery(ctx, params)
					related := gallery.Relationships
					if len(gallery.Items) == 1 {
						// A studio's images are its logo and a stash-box
						// performer's are its portraits, never a gallery.
						related = gallery.Items[0].Image.Relationships
					}
					if err != nil || len(related) != 1 || related[0].ID != target.ID {
						t.Fatalf("fresh approval did not import relationship: %+v, %v", gallery, err)
					}
					if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID, decision, "operator"); err != nil {
						t.Fatal(err)
					}
					if gallery.ID == "" {
						image, err := database.GetCatalogImage(ctx, provider.LibraryID, gallery.Items[0].Image.ID)
						if err != nil || len(image.Relationships) != 1 || image.Relationships[0].ID != target.ID {
							t.Fatalf("later rejection removed historical %s image: %+v, %v", kind, image, err)
						}
						return
					}
					retained, err := database.GetCatalogGallery(ctx, provider.LibraryID, gallery.ID)
					if err != nil || len(retained.Items) != 1 || len(retained.Relationships) != 1 || retained.Relationships[0].ID != target.ID {
						t.Fatalf("later rejection removed historical gallery: %+v, %v", retained, err)
					}
				})
			}
		}
	}
}

func TestProviderGalleryImportRequiresExactCurrentIdentity(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, namespace, externalID string
		manual, allowed             bool
		unavailableMatch            bool
	}{
		{name: "unreviewed"},
		{name: "unavailable matched", unavailableMatch: true},
		{name: "still linked", namespace: "stashdb", externalID: "identity-1", allowed: true},
		{name: "different external ID", namespace: "stashdb", externalID: "identity-2"},
		{name: "different provider namespace", namespace: "another-provider", externalID: "identity-1"},
		{name: "manual still linked", namespace: "stashdb", externalID: "identity-1", manual: true, allowed: true},
		{name: "manual legacy link", namespace: "stash-box:metadata.invalid:performer", externalID: "identity-1", manual: true, allowed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			var aliases []CreateCatalogEntityAliasParams
			if test.namespace != "" {
				aliases = []CreateCatalogEntityAliasParams{{Namespace: test.namespace, ExternalID: test.externalID}}
			}
			database, provider, target, params := galleryApprovalFixture(t, ctx, CatalogEntityPerformer, aliases)
			if test.unavailableMatch {
				candidate := MetadataMatchCandidateInput{ExternalID: params.EntityExternalID, DisplayName: "Candidate", EvidenceJSON: json.RawMessage(`{}`)}
				candidates, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, target.ID, string(target.Kind),
					[]MetadataMatchCandidateInput{candidate}, time.Now().UTC())
				if err != nil || len(candidates) != 1 {
					t.Fatalf("create candidate: %+v, %v", candidates, err)
				}
				if _, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID, MetadataMatchMatched, "operator"); err != nil {
					t.Fatal(err)
				}
				candidate.Unavailable = true
				if _, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, target.ID, string(target.Kind),
					[]MetadataMatchCandidateInput{candidate}, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
			}
			params.ManualPull = test.manual
			if test.manual {
				if _, err := database.UpdateMetadataProviderPolicy(ctx, provider.ID, UpdateMetadataProviderPolicyParams{
					OutboundEnabled: true, AutoGalleryPull: false, ContentProfile: MetadataContentProfileAdult}, "operator"); err != nil {
					t.Fatal(err)
				}
			}
			gallery, err := database.ImportProviderGallery(ctx, params)
			if !test.allowed {
				if !errors.Is(err, ErrMetadataClaimInvalid) {
					t.Fatalf("import without exact approval: %v", err)
				}
				return
			}
			related := gallery.Relationships
			if gallery.ID == "" && len(gallery.Items) == 1 {
				// A stash-box performer's portraits are never a gallery.
				related = gallery.Items[0].Image.Relationships
			}
			if err != nil || len(related) != 1 || related[0].ID != target.ID {
				t.Fatalf("current link did not authorize import: %+v, %v", gallery, err)
			}
		})
	}
}

// A studio a Stash import linked on the provider's endpoint is linked for
// every gallery pull; a performer's endpoint link still
// counts only for an explicit pull.
func TestProviderStudioGalleryAcceptsTheEndpointImportLink(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, namespace string
		kind            CatalogEntityKind
		allowed         bool
	}{
		{name: "studio import link", namespace: "stash-box:metadata.invalid:studio", kind: CatalogEntityStudio, allowed: true},
		{name: "studio import link elsewhere", namespace: "stash-box:other.invalid:studio", kind: CatalogEntityStudio},
		{name: "performer import link outside a pull", namespace: "stash-box:metadata.invalid:performer", kind: CatalogEntityPerformer},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			database, _, target, params := galleryApprovalFixture(t, ctx, test.kind,
				[]CreateCatalogEntityAliasParams{{Namespace: test.namespace, ExternalID: "identity-1"}})
			gallery, err := database.ImportProviderGallery(ctx, params)
			if !test.allowed {
				if !errors.Is(err, ErrMetadataClaimInvalid) {
					t.Fatalf("import without a link: %v", err)
				}
				return
			}
			// A studio's images are its logo, never a gallery.
			if err != nil || len(gallery.Items) != 1 || len(gallery.Items[0].Image.Relationships) != 1 ||
				gallery.Items[0].Image.Relationships[0].ID != target.ID {
				t.Fatalf("the import link did not authorize the gallery: %+v, %v", gallery, err)
			}
		})
	}
}

func galleryApprovalFixture(t *testing.T, ctx context.Context, kind CatalogEntityKind,
	aliases []CreateCatalogEntityAliasParams) (*Database, MetadataProvider, CatalogEntity, ProviderGalleryImport) {
	t.Helper()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Gallery approval"})
	if err != nil {
		t.Fatal(err)
	}
	target, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: kind, Name: "Gallery target", Aliases: aliases})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "stashdb", Name: "Gallery provider", Version: "1", Adapter: MetadataProviderAdapterStashBox,
		Endpoint: "https://metadata.invalid/graphql", AllowedFields: []string{"external_alias", "performer_image_set", "studio_image_set"},
		ImageHosts: []string{"images.invalid"}, ContentProfile: MetadataContentProfileAdult})
	if err != nil {
		t.Fatal(err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID, UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: MetadataContentProfileAdult}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	return database, provider, target, ProviderGalleryImport{ProviderID: provider.ID, EntityKind: string(kind), EntityID: target.ID,
		EntityExternalID: "identity-1", GalleryExternalID: "gallery-1", Title: "Provider gallery", SourceRoot: t.TempDir(),
		ObservedAt: time.Now().UTC(), Files: []ProviderGalleryFile{{ExternalID: "image-1", RelativePath: "image.jpg",
			SHA256: strings.Repeat("a", 64), Size: 10, Rights: "licensed"}}}
}

func TestProviderGalleryReimportKeepsUnchangedDates(t *testing.T) {
	ctx := context.Background()
	db, _, _, params := galleryApprovalFixture(t, ctx, CatalogEntityPerformer, []CreateCatalogEntityAliasParams{{Namespace: "stashdb", ExternalID: "identity-1"}})
	read := func() (string, string, string) {
		t.Helper()
		if _, err := db.ImportProviderGallery(ctx, params); err != nil {
			t.Fatal(err)
		}
		var image, file, observed string
		if err := db.sql.QueryRowContext(ctx, `SELECT i.updated_at,l.updated_at,l.observed_at FROM catalog_images i JOIN file_locations l ON l.blob_id=i.blob_id`).Scan(&image, &file, &observed); err != nil {
			t.Fatal(err)
		}
		return image, file, observed
	}
	image, file, observed := read()
	params.ObservedAt = params.ObservedAt.Add(time.Second)
	if i, f, o := read(); i != image || f != file || o == observed {
		t.Fatalf("repeat changed metadata or missed observation: %s %s %s", i, f, o)
	}
	params.Files[0].Width = 640
	params.Files[0].Height = 480
	params.ObservedAt = params.ObservedAt.Add(time.Second)
	if i, f, _ := read(); i == image || f != file {
		t.Fatalf("changed dimensions should update only image: %s %s", i, f)
	}
}
