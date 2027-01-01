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

func TestTMDBMovieMatchCombinesFilmVersionsOnly(t *testing.T) {
	t.Parallel()
	db := storagetest.Open(t)
	f := newSceneClaimFixture(t, db)
	provider := f.tmdbProvider("plugin-tmdb")
	first := f.sceneVersion("Film 4K", storage.CreateRenditionParams{Label: "4K", Width: 3840, Height: 2160, DurationMS: 5400000})
	second := f.sceneVersion("Film 1080p", storage.CreateRenditionParams{Label: "1080p", Width: 1920, Height: 1080, DurationMS: 5401000})
	now := time.Now().UTC()
	f.claim(provider, first, sceneClaim{"external_alias", `{"namespace":"plugin-tmdb","externalId":"123"}`, 50, 1, now})
	match := func(id string) error {
		t.Helper()
		items, err := db.UpsertMetadataMatchCandidates(f.ctx, provider.ID, id, "scene", []storage.MetadataMatchCandidateInput{{ExternalID: "123", DisplayName: "Film", EvidenceJSON: json.RawMessage(`{}`)}}, now)
		if err != nil || len(items) != 1 || items[0].MatchedEntityID != first.ID {
			t.Fatalf("candidate: %v %#v", err, items)
		}
		decided, err := db.ReviewMetadataMatchCandidate(f.ctx, provider.ID, items[0].ID, storage.MetadataMatchMatched, "operator")
		if err == nil && decided.MatchedEntityID != first.ID {
			t.Fatalf("review did not return the canonical film: %q", decided.MatchedEntityID)
		}
		return err
	}
	if err := db.AccumulateSceneMetadataClaims(f.ctx, provider.ID, second.ID, []storage.ProviderMetadataClaim{{Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"plugin-tmdb","externalId":"123"}`), EvidenceJSON: json.RawMessage(`{}`), Authority: 50, Confidence: 1, ObservedAt: now}}); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("title-only collision: %v", err)
	}
	if err := match(second.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{first.ID, second.ID} {
		graph, err := db.GetCanonicalSceneGraph(f.ctx, id)
		if err != nil || graph.Scene.ID != first.ID || len(graph.Editions) != 2 {
			t.Fatalf("expected both versions under the original film: %v", err)
		}
		a, b := graph.Editions[0].Presentations[0].Renditions[0], graph.Editions[1].Presentations[0].Renditions[0]
		if a.Rendition.Height != 2160 || b.Rendition.Height != 1080 || a.Rendition.BlobID == b.Rendition.BlobID || a.Rendition.ID == b.Rendition.ID {
			t.Fatal("lost a film version")
		}
	}
	summaries, err := db.ListSceneSummaries(f.ctx, []string{first.ID, second.ID}, []string{first.LibraryID})
	if err != nil || len(summaries) != 1 || summaries[0].VersionCount != 2 {
		t.Fatalf("expected one card with two versions: %v %#v", err, summaries)
	}
	films, err := db.ListFilmSignatures(f.ctx, first.LibraryID, 5001)
	if err != nil || len(films) != 1 || len(films[0].Renditions) != 2 {
		t.Fatalf("film scan: %v %#v", err, films)
	}
	cut := f.sceneVersion("Longer cut", storage.CreateRenditionParams{Label: "1080p", Width: 1920, Height: 1080, DurationMS: 6000000})
	if err := db.AccumulateSceneMetadataClaims(f.ctx, provider.ID, cut.ID, []storage.ProviderMetadataClaim{{Field: "external_alias", FilmLookupID: "123", ValueJSON: json.RawMessage(`{"namespace":"plugin-tmdb","externalId":"123"}`), EvidenceJSON: json.RawMessage(`{}`), Authority: 50, Confidence: 1, ObservedAt: now}}); !errors.Is(err, storage.ErrFilmCutReview) {
		t.Fatalf("different cut was not sent for review: %v", err)
	}
	known := f.scene("Another encode with a movie ID")
	if err := db.AccumulateSceneMetadataClaims(f.ctx, provider.ID, known.ID, []storage.ProviderMetadataClaim{{Field: "external_alias", FilmLookupID: "123", ValueJSON: json.RawMessage(`{"namespace":"plugin-tmdb","externalId":"123"}`), EvidenceJSON: json.RawMessage(`{}`), Authority: 50, Confidence: 1, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if graph, err := db.GetCanonicalSceneGraph(f.ctx, known.ID); err != nil || graph.Scene.ID != first.ID || len(graph.Editions) != 3 {
		t.Fatalf("known movie ID did not combine: %v", err)
	}
	separate := f.scene("Different cut")
	pair, err := db.UpsertDedupeCandidate(f.ctx, storage.UpsertDedupeCandidateParams{
		LibraryID: first.LibraryID, LeftSceneID: separate.ID, RightSceneID: first.ID, SuggestedRelationship: storage.DedupeRelationshipAlternateEncode, Score: 0.91,
		Evidence: []storage.DedupeEvidenceInput{{Kind: storage.DedupeEvidencePerceptualVideo, Algorithm: "velvet-video-phash", AlgorithmVersion: "1", Score: 0.94, ObservationsJSON: json.RawMessage(`{"distance":4}`), ObservedAt: now}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = db.ReviewDedupeCandidate(f.ctx, pair.ID, storage.ReviewDedupeCandidateParams{Decision: storage.DedupeDecisionKeepSeparate, Classification: storage.DedupeRelationshipEdition, EvidenceRevision: pair.EvidenceRevision, Actor: "owner", Reason: "Keep this cut apart"})
	if err != nil {
		t.Fatal(err)
	}
	if err := match(separate.ID); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("overrode keep separate: %v", err)
	}
	different := f.scene("Film 4K")
	f.claim(provider, different, sceneClaim{"external_alias", `{"namespace":"plugin-tmdb","externalId":"456"}`, 50, 1, now})
	if err := match(different.ID); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("conflicting movie ID: %v", err)
	}
	kind := "scene"
	if _, err := db.UpdateScene(f.ctx, first.ID, storage.UpdateSceneParams{Title: first.Title, ContentTypeOverride: &kind, Actor: "operator"}); err != nil {
		t.Fatal(err)
	}
	if err := match(f.scene("New copy").ID); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("non-film owner: %v", err)
	}
}

func TestTMDBPerformerRefreshAndMatchOwnership(t *testing.T) {
	db := storagetest.Open(t)
	f := newSceneClaimFixture(t, db)
	now := time.Now().UTC()
	p, err := db.CreateMetadataProvider(f.ctx, storage.CreateMetadataProviderParams{LibraryID: f.library.ID, Key: "movies", Name: "TMDB", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTMDBPluginID, ContentProfile: storage.MetadataContentProfileGeneral, TermsAcceptedAt: &now, Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"external_alias", "name", "overview"}})
	if err != nil {
		t.Fatal(err)
	}
	create := func(kind storage.CatalogEntityKind, name string) string {
		t.Helper()
		entity, err := db.CreateCatalogEntity(f.ctx, storage.CreateCatalogEntityParams{LibraryID: f.library.ID, Kind: kind, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return entity.ID
	}
	original, err := db.CreateCatalogEntity(f.ctx, storage.CreateCatalogEntityParams{
		LibraryID: f.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Actor A",
		Claims: []storage.CreateMetadataClaimParams{{Field: "name", Provider: "local", ValueJSON: json.RawMessage(`"Local name"`), EvidenceJSON: json.RawMessage(`{}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a, b := original.ID, create(storage.CatalogEntityPerformer, "Actor B")
	studio := create(storage.CatalogEntityStudio, "Studio")
	_, err = db.UpdateMetadataProviderPolicy(f.ctx, p.ID, storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileGeneral}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.QueueLibraryMetadataRefresh(f.ctx, storage.LibraryMetadataRefresh{LibraryID: f.library.ID, Actor: "operator", Scope: storage.MetadataRefreshAll, ProviderIDs: []string{p.ID}}); err != nil {
		t.Fatal(err)
	}
	due, err := db.ListDueMetadataProviderRefreshTargetsFor(f.ctx, now.Add(time.Minute), 50, true)
	if err != nil || len(due) != 2 || due[0].EntityKind != "performer" || due[1].EntityKind != "performer" {
		t.Fatalf("people due: %+v %v", due, err)
	}
	propose := func(id, kind, external string) ([]storage.MetadataMatchCandidate, error) {
		return db.UpsertMetadataMatchCandidates(f.ctx, p.ID, id, kind, []storage.MetadataMatchCandidateInput{{ExternalID: external, DisplayName: "Actor", EvidenceJSON: json.RawMessage(`{}`)}}, now)
	}
	if _, err := propose(studio, "studio", "22"); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("studio %v", err)
	}
	if _, err := propose(a, "performer", "tv:22"); !errors.Is(err, storage.ErrMetadataClaimInvalid) {
		t.Fatalf("invalid person %v", err)
	}
	candidate := func(id string) storage.MetadataMatchCandidate {
		t.Helper()
		items, err := propose(id, "performer", "22")
		if err != nil || len(items) != 1 {
			t.Fatalf("propose: %v %v", items, err)
		}
		return items[0]
	}
	review := func(item storage.MetadataMatchCandidate, decision string) error {
		_, err := db.ReviewMetadataMatchCandidate(f.ctx, p.ID, item.ID, decision, "operator")
		return err
	}
	first := candidate(a)
	if err = review(first, storage.MetadataMatchMatched); err != nil {
		t.Fatal(err)
	}
	alternatives, err := propose(a, "performer", "33")
	if err != nil {
		t.Fatal(err)
	}
	var other storage.MetadataMatchCandidate
	for _, item := range alternatives {
		if item.ExternalID == "33" {
			other = item
		}
	}
	if err := review(other, storage.MetadataMatchMatched); !errors.Is(err, storage.ErrTMDBPersonConflict) {
		t.Fatalf("second person attached to the same performer: %v", err)
	}
	claims := []storage.ProviderMetadataClaim{
		{Field: "external_alias", ValueJSON: json.RawMessage(`{"namespace":"movies:person","externalId":"22"}`), EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 50, ObservedAt: now},
		{Field: "name", ValueJSON: json.RawMessage(`"Wrong name"`), EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 50, ObservedAt: now},
		{Field: "overview", ValueJSON: json.RawMessage(`"Wrong bio"`), EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 50, ObservedAt: now},
	}
	if _, err = db.AccumulateMetadataClaims(f.ctx, p.ID, a, claims); err != nil {
		t.Fatalf("refresh %v", err)
	}
	second := candidate(b)
	if second.MatchedEntityID != a {
		t.Fatalf("missing owner: %+v", second)
	}
	if err := review(second, storage.MetadataMatchMatched); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("identity taken: %v", err)
	}
	if err := review(second, storage.MetadataMatchKeepSeparate); err != nil {
		t.Fatal(err)
	}
	if next := candidate(b); next.Status != storage.MetadataMatchKeepSeparate {
		t.Fatalf("reopened decision: %+v", next)
	}
	if err := review(first, storage.MetadataMatchUnmatched); err != nil {
		t.Fatal(err)
	}
	if _, err = db.AccumulateMetadataClaims(f.ctx, p.ID, a, claims); !errors.Is(err, storage.ErrMetadataMatchOwned) {
		t.Fatalf("stale refresh after unlink: %v", err)
	}
	if got, err := db.ListMetadataClaims(f.ctx, a, "name"); err != nil || len(got) != 1 || got[0].Provider != "local" {
		t.Fatalf("unlink must retain only the local name: %v %v", got, err)
	}
	for _, field := range []string{"overview", "external_alias"} {
		if got, err := db.ListMetadataClaims(f.ctx, a, field); err != nil || len(got) != 0 {
			t.Fatalf("stale %s after unlink: %v %v", field, got, err)
		}
	}
	if err := review(other, storage.MetadataMatchMatched); err != nil {
		t.Fatalf("second person should be available after unlink: %v", err)
	}
}

func TestTMDBNewPerformersUseConfiguredRefreshPolicy(t *testing.T) {
	for _, policy := range []string{storage.MetadataRefreshPolicyFull, storage.MetadataRefreshPolicyOnInterest} {
		t.Run(policy, func(t *testing.T) {
			db := storagetest.Open(t)
			f := newSceneClaimFixture(t, db)
			now := time.Now().UTC()
			provider, err := db.CreateMetadataProvider(f.ctx, storage.CreateMetadataProviderParams{
				LibraryID: f.library.ID, Key: "tmdb", Name: "TMDB", Version: "1", Adapter: storage.MetadataProviderAdapterPlugin,
				PluginID: storage.MetadataTMDBPluginID, ContentProfile: storage.MetadataContentProfileGeneral, TermsAcceptedAt: &now,
				Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"external_alias", "name", "overview"}, RefreshPolicy: policy,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.UpdateMetadataProviderPolicy(f.ctx, provider.ID, storage.UpdateMetadataProviderPolicyParams{
				OutboundEnabled: true, ContentProfile: storage.MetadataContentProfileGeneral}, "operator"); err != nil {
				t.Fatal(err)
			}
			create := func(kind storage.CatalogEntityKind) string {
				t.Helper()
				e, err := db.CreateCatalogEntity(f.ctx, storage.CreateCatalogEntityParams{LibraryID: f.library.ID, Kind: kind, Name: string(kind)})
				if err != nil {
					t.Fatal(err)
				}
				return e.ID
			}
			person, studio := create(storage.CatalogEntityPerformer), create(storage.CatalogEntityStudio)
			check := func(at time.Time, count int) []storage.MetadataProviderRefreshTarget {
				t.Helper()
				due, err := db.ListDueMetadataProviderRefreshTargetsFor(f.ctx, at, 50, true)
				if err != nil || len(due) != count || (count > 0 && (due[0].ProviderID != provider.ID || due[0].EntityID != person || due[0].Purpose != "person_search")) {
					t.Fatalf("expected %d due: %+v %v", count, due, err)
				}
				return due
			}
			sweep := func() {
				t.Helper()
				if _, err := db.QueueLibraryMetadataRefresh(f.ctx, storage.LibraryMetadataRefresh{LibraryID: f.library.ID, Actor: "operator", Scope: storage.MetadataRefreshAll, ProviderIDs: []string{provider.ID}}); err != nil {
					t.Fatal(err)
				}
			}
			start := now.Add(time.Minute)
			if policy == storage.MetadataRefreshPolicyOnInterest {
				check(start, 0)
				if err := db.RecordMetadataInterest(f.ctx, []string{person, studio}, now); err != nil {
					t.Fatal(err)
				}
				check(start, 0)
				sweep()
			}
			target := check(start, 1)[0]
			if err := db.MarkMetadataProviderRefreshScheduled(f.ctx, target, start); err != nil {
				t.Fatal(err)
			}
			later := start.Add(72 * time.Hour)
			check(later, 0)
			// A rate limit may defer the same attempt, without making it periodic.
			target.DueAt = start.Add(time.Hour)
			if err := db.DeferMetadataProviderRefresh(f.ctx, target); err != nil {
				t.Fatal(err)
			}
			check(start, 0)
			if err := db.MarkMetadataProviderRefreshScheduled(f.ctx, check(target.DueAt, 1)[0], target.DueAt); err != nil {
				t.Fatal(err)
			}
			check(later, 0)
			sweep()
			check(later, 1)

			// A cast import already linked by ID can keep refreshing under Full.
			linked, err := db.CreateCatalogEntity(f.ctx, storage.CreateCatalogEntityParams{
				LibraryID: f.library.ID, Kind: storage.CatalogEntityPerformer, Name: "Actor",
				Aliases: []storage.CreateCatalogEntityAliasParams{{Namespace: "tmdb:person", ExternalID: "123"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			sweep()
			due, err := db.ListDueMetadataProviderRefreshTargetsFor(f.ctx, start, 50, true)
			if err != nil || len(due) != 2 {
				t.Fatalf("explicit refresh with a linked person: %+v %v", due, err)
			}
			for _, item := range due {
				if err := db.MarkMetadataProviderRefreshScheduled(f.ctx, item, start); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.RecordMetadataInterest(f.ctx, []string{linked.ID, person}, later); err != nil {
				t.Fatal(err)
			}
			if policy == storage.MetadataRefreshPolicyOnInterest {
				check(later, 0)
			} else if due, err := db.ListDueMetadataProviderRefreshTargetsFor(f.ctx, later, 50, true); err != nil || len(due) != 1 || due[0].EntityID != linked.ID || due[0].Purpose != "recurring" {
				t.Fatalf("only linked IDs may recur: %+v %v", due, err)
			}
		})
	}
}
