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
