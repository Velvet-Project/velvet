package storage_test

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestTMDBReclassificationKeepsProvenanceButHidesClaimsAndBlocksStaleWork(t *testing.T) {
	t.Parallel()
	db := storagetest.Open(t)
	f := newSceneClaimFixture(t, db)
	film := f.scene("A film")
	provider := f.tmdbProvider("plugin-tmdb")
	now := time.Now().UTC()
	f.claim(provider, film, sceneClaim{"description", `"Film synopsis"`, 10, 1, now})
	candidates := []storage.MetadataMatchCandidateInput{{ExternalID: "123", DisplayName: "Movie", EvidenceJSON: json.RawMessage(`{}`)}}
	pending, err := db.UpsertMetadataMatchCandidates(f.ctx, provider.ID, film.ID, "scene", candidates, now)
	if err != nil || len(pending) != 1 {
		t.Fatalf("seed review: %v %#v", err, pending)
	}
	update := func(kind, want string) {
		t.Helper()
		graph, err := db.UpdateScene(f.ctx, film.ID, storage.UpdateSceneParams{Title: film.Title, ContentTypeOverride: &kind, Actor: "operator"})
		if err != nil || graph.Scene.Description != want {
			t.Fatalf("set %s: description=%q, err=%v", kind, graph.Scene.Description, err)
		}
	}
	update("scene", "")
	if err := db.AccumulateSceneMetadataClaims(f.ctx, provider.ID, film.ID, []storage.ProviderMetadataClaim{{
		Field: "description", ValueJSON: json.RawMessage(`"Late answer"`), EvidenceJSON: json.RawMessage(`{}`), Authority: 10, Confidence: 1, ObservedAt: now,
	}}); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("late answer: %v", err)
	}
	if _, err := db.UpsertMetadataMatchCandidates(f.ctx, provider.ID, film.ID, "scene", candidates, now); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("late candidates: %v", err)
	}
	if items, err := db.ListMetadataMatchCandidates(f.ctx, provider.ID, film.ID, "", 10); err != nil || len(items) > 0 {
		t.Fatalf("non-film review: %v %#v", err, items)
	}
	if _, err := db.DecideMetadataMatchCandidate(f.ctx, storage.MetadataMatchDecisionParams{ProviderID: provider.ID, CandidateID: pending[0].ID, Decision: storage.MetadataMatchMatched, Actor: "operator"}); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("stale match: %v", err)
	}
	update("inherit", "Film synopsis")
}

func TestTMDBArtworkRequiresCurrentFilmAndExactCredit(t *testing.T) {
	t.Parallel()
	db := storagetest.Open(t)
	f := newSceneClaimFixture(t, db)
	film := f.scene("Example")
	other := f.scene("Another")
	now := time.Now().UTC()
	provider, err := db.CreateMetadataProvider(f.ctx, storage.CreateMetadataProviderParams{
		LibraryID: f.library.ID, Key: "plugin-tmdb", Name: "Movie metadata", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTMDBPluginID,
		ContentProfile: storage.MetadataContentProfileGeneral, TermsAcceptedAt: &now, Endpoint: "https://api.themoviedb.org/3",
		AllowedFields: []string{"external_alias", "performers", "studio", "scene_image_set", "tmdb_people_artwork", "backdrop_path"},
		ImageHosts:    []string{"image.tmdb.org"}, HostApprovals: []string{"image.tmdb.org"},
	})
	if err != nil {
		t.Fatal(err)
	}
	provider, err = db.UpdateMetadataProviderPolicy(f.ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
		OutboundEnabled: true, AutoGalleryPull: true, ContentProfile: storage.MetadataContentProfileGeneral,
	}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	f.claim(provider, film,
		sceneClaim{"external_alias", `{"namespace":"plugin-tmdb","externalId":"10"}`, 50, 1, now},
		sceneClaim{"performers", `[{"performer":{"id":"20","name":"Actor","namespace":"plugin-tmdb:person"}}]`, 50, 1, now},
		sceneClaim{"studio", `{"id":"20","name":"Production","namespace":"plugin-tmdb:company"}`, 50, 1, now},
	)
	f.claim(provider, other, sceneClaim{"external_alias", `{"namespace":"plugin-tmdb","externalId":"11"}`, 50, 1, now})
	resolve := func(filmID, kind string) string {
		t.Helper()
		id, err := db.TMDBCreditTarget(f.ctx, provider.ID, filmID, kind, "20")
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	actor, company := resolve(film.ID, "performer"), resolve(film.ID, "studio")
	if actor == "" || company == "" || actor == company || resolve(other.ID, "performer") != "" {
		t.Fatalf("unexpected credit identities %q, %q", actor, company)
	}
	artwork := func(kind, id, externalID string) storage.ProviderGalleryImport {
		digest := f.digest()
		galleryID := kind + ":" + externalID + ":images"
		if kind == "scene" {
			galleryID = externalID + ":images"
		}
		return storage.ProviderGalleryImport{ProviderID: provider.ID, EntityKind: kind, EntityID: id, EntityExternalID: externalID,
			FilmID: film.ID, GalleryExternalID: galleryID, Title: "Artwork", SourceRoot: "/data/images/plugin-tmdb", ObservedAt: now,
			Files: []storage.ProviderGalleryFile{{ExternalID: digest, RelativePath: id + "/" + providerStorageSegmentForTest(galleryID) + "/" + digest + ".jpg", SHA256: digest, Size: 10, Rights: "licensed", Attribution: "TMDB"}}}
	}
	poster := artwork("scene", film.ID, "10")
	poster.SceneExternalID = "10"
	portrait := artwork("performer", actor, "20")
	logo := artwork("studio", company, "20")
	for _, params := range []storage.ProviderGalleryImport{poster, portrait, logo} {
		gallery, err := db.ImportProviderGallery(f.ctx, params)
		if err != nil || len(gallery.Items) != 1 || (params.EntityKind != "scene" && gallery.ID != "") {
			t.Fatalf("%s artwork: items=%d gallery=%q err=%v", params.EntityKind, len(gallery.Items), gallery.ID, err)
		}
		original := gallery.Items[0].Image.ID
		next := artwork(params.EntityKind, params.EntityID, params.EntityExternalID)
		next.SceneExternalID = params.SceneExternalID
		for range 2 {
			refreshed, err := db.ImportProviderGallery(f.ctx, next)
			if err != nil || len(refreshed.Items) != 2 || refreshed.ID != gallery.ID ||
				refreshed.Items[0].Image.BlobSHA256 != next.Files[0].SHA256 || refreshed.Items[1].Image.ID != original {
				t.Fatalf("%s refresh did not keep the original behind the new artwork: %+v, %v", params.EntityKind, refreshed.Items, err)
			}
			location, err := db.ResolveImageOriginal(f.ctx, f.library.ID, original)
			if err != nil || location.RelativePath != params.Files[0].RelativePath {
				t.Fatalf("%s original unavailable after refresh: %+v, %v", params.EntityKind, location, err)
			}
			gallery = refreshed
		}
		if params.EntityKind == "scene" {
			// A manual removal is not a prior member to restore on refresh.
			keep := []storage.GalleryItemInput{{ImageID: gallery.Items[0].Image.ID, Position: 0}}
			if _, err := db.UpdateCatalogGallery(f.ctx, f.library.ID, gallery.ID, storage.UpdateCatalogGalleryParams{Items: &keep}); err != nil {
				t.Fatal(err)
			}
			refreshed, err := db.ImportProviderGallery(f.ctx, next)
			if err != nil || len(refreshed.Items) != 1 || refreshed.Items[0].Image.ID != keep[0].ImageID {
				t.Fatalf("refresh restored manually removed film artwork: %+v, %v", refreshed.Items, err)
			}
		}
	}
	invalid := func(params storage.ProviderGalleryImport) {
		t.Helper()
		if _, err := db.ImportProviderGallery(f.ctx, params); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
			t.Fatalf("unexpected %s import result %v", params.EntityKind, err)
		}
	}
	mismatch := portrait
	mismatch.FilmID = other.ID
	invalid(mismatch)
	wrong := poster
	wrong.SceneExternalID = "11"
	invalid(wrong)
	if _, err := db.SetMetadataProviderHostApprovals(f.ctx, provider.ID, nil, "operator"); err != nil {
		t.Fatal(err)
	}
	if resolve(film.ID, "performer") != "" {
		t.Fatal("revoked image host still allowed a portrait")
	}
	invalid(poster)
	invalid(portrait)
	if _, err := db.SetMetadataProviderHostApprovals(f.ctx, provider.ID, []string{"image.tmdb.org"}, "operator"); err != nil {
		t.Fatal(err)
	}
	if resolve(film.ID, "performer") != actor {
		t.Fatal("restored image host did not restore portrait access")
	}
	kind := "scene"
	if _, err := db.UpdateScene(f.ctx, film.ID, storage.UpdateSceneParams{Title: film.Title, ContentTypeOverride: &kind, Actor: "operator"}); err != nil {
		t.Fatal(err)
	}
	if resolve(film.ID, "performer") != "" {
		t.Fatal("reclassified title still allowed artwork")
	}
	invalid(poster)
	invalid(portrait)
	invalid(logo)
}

func TestTMDBFilmTagsShareCanonicalNamesAndRespectManualLinks(t *testing.T) {
	t.Parallel()
	db := storagetest.Open(t)
	f := newSceneClaimFixture(t, db)
	film := f.scene("Example")
	now := time.Now().UTC()
	provider, err := db.CreateMetadataProvider(f.ctx, storage.CreateMetadataProviderParams{
		LibraryID: f.library.ID, Key: "film-metadata", Name: "Movie metadata", Version: "1",
		Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTMDBPluginID,
		ContentProfile: storage.MetadataContentProfileGeneral, TermsAcceptedAt: &now, Endpoint: "https://api.themoviedb.org/3",
		AllowedFields: []string{"external_alias", "tags"},
	})
	if err != nil {
		t.Fatal(err)
	}
	tag := func(name string) storage.CatalogEntity {
		t.Helper()
		entity, err := db.CreateCatalogEntity(f.ctx, storage.CreateCatalogEntityParams{LibraryID: f.library.ID, Kind: storage.CatalogEntityTag, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return entity
	}
	manual, drama := tag("My collection"), tag("Drama")
	if err := db.SetSceneCatalogEntities(f.ctx, film.ID, storage.CatalogEntityTag, []string{manual.ID}); err != nil {
		t.Fatal(err)
	}
	const tags = `[{"namespace":"film-metadata:genre","id":"10","name":"Drama"},
 {"namespace":"film-metadata:keyword","id":"11","name":"DRAMA"},
 {"namespace":"film-metadata:keyword","id":"10","name":"Travel"}]`
	reject := func(value string) {
		t.Helper()
		err := db.AccumulateSceneMetadataClaims(f.ctx, provider.ID, film.ID, []storage.ProviderMetadataClaim{{
			Field: "tags", ValueJSON: json.RawMessage(value), EvidenceJSON: json.RawMessage(`{}`), Authority: 50, Confidence: 1, ObservedAt: now.Add(time.Hour),
		}})
		if !errors.Is(err, storage.ErrMetadataClaimInvalid) {
			t.Fatalf("invalid film tag accepted: %s, %v", value, err)
		}
	}
	reject(tags) // The film has no matching movie ID yet.
	f.claim(provider, film, sceneClaim{"tags", tags, 50, 1, now}, sceneClaim{"external_alias", `{"namespace":"film-metadata","externalId":"42"}`, 50, 1, now})
	for _, invalid := range []string{
		`[{"id":"10","name":"Travel","namespace":"film-metadata:person"}]`,
		`[{"id":"10","name":"Travel","namespace":"other:keyword"}]`,
		`[{"id":"10","name":"Travel"}]`,
		`[{"id":"0","name":"Travel","namespace":"film-metadata:genre"}]`,
		`[{"id":"abc","name":"Travel","namespace":"film-metadata:keyword"}]`,
	} {
		reject(invalid)
	}
	alias := func(namespace, externalID string) string {
		t.Helper()
		id, err := db.ResolveCatalogEntityAlias(f.ctx, f.library.ID, "film-metadata:"+namespace, externalID)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	if alias("genre", "10") != drama.ID || alias("keyword", "11") != drama.ID || alias("keyword", "10") == drama.ID {
		t.Fatal("incorrect genre and keyword aliases")
	}
	check := func(count int) {
		t.Helper()
		linked, err := db.ListSceneCatalogEntities(f.ctx, film.ID, storage.CatalogEntityTag)
		if err != nil || len(linked) != count || linked[0].ID != manual.ID {
			t.Fatalf("unexpected tags: %#v %v", linked, err)
		}
	}
	check(3)
	if err := db.SetSceneCatalogEntities(f.ctx, film.ID, storage.CatalogEntityTag, []string{manual.ID, drama.ID}); err != nil {
		t.Fatal(err)
	}
	f.claim(provider, film, sceneClaim{"tags", tags, 50, 1, now.Add(time.Minute)})
	check(2)
	kind := "scene"
	if _, err := db.UpdateScene(f.ctx, film.ID, storage.UpdateSceneParams{Title: film.Title, ContentTypeOverride: &kind, Actor: "operator"}); err != nil {
		t.Fatal(err)
	}
	reject(tags)
}
