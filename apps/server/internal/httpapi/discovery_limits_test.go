package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// limitedSearch is a library whose search for "Card" finds a film with every card field and a performer, answered by a
// handler with short time limits. A test holds up single reads by locking their tables.
type limitedSearch struct {
	t         *testing.T
	conn      *pgx.Conn
	routes    http.Handler
	url       string
	film      storage.Scene
	performer storage.CatalogEntity
	libraryID string
	policies  *latePolicies
}

// latePolicies answers a page's first question, which kinds it may search, and then keeps the next ones waiting while
// late is set.
type latePolicies struct {
	*storage.Database
	late  atomic.Bool
	asked atomic.Int64
}

func (policies *latePolicies) ResolveClientPolicy(ctx context.Context, params storage.ClientPolicyContext) (storage.EffectiveClientPolicy, error) {
	// Images and galleries are asked about before the search.
	if policies.late.Load() && policies.asked.Add(1) > 2 {
		<-ctx.Done()
		return storage.EffectiveClientPolicy{}, ctx.Err()
	}
	return policies.Database.ResolveClientPolicy(ctx, params)
}

func newLimitedSearch(t *testing.T, search, extras, policy time.Duration) limitedSearch {
	t.Helper()
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	database, dsn := storagetest.OpenDSN(t)
	library, scene := seedHTTPCatalogFixture(t, database)
	film, date := "film", "2024-05-06"
	_, err := database.UpdateScene(ctx, scene.ID, storage.UpdateSceneParams{Title: "Card Film", Actor: "test",
		ContentTypeOverride: &film, SceneMetadataPatch: storage.SceneMetadataPatch{ReleaseDate: &date}})
	must(err)
	fixture := limitedSearch{t: t, film: scene, libraryID: library.ID, url: "/api/v1/libraries/" + library.ID + "/search?q=Card&limit=50"}
	for kind, name := range map[storage.CatalogEntityKind]string{storage.CatalogEntityPerformer: "Card Performer",
		storage.CatalogEntityStudio: "Card Studio"} {
		entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID, Kind: kind, Name: name})
		must(err)
		must(database.SetSceneCatalogEntities(ctx, scene.ID, kind, []string{entity.ID}))
		if kind == storage.CatalogEntityPerformer {
			fixture.performer = entity
		}
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scene.ID)
	must(err)
	rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
	asset, job, _, err := database.RequestSeekAsset(ctx, library.ID, rendition.BlobID, "search-card-preview",
		storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: rendition.ID, Width: 320, Height: 180, DurationMS: 2000})
	must(err)
	_, err = (instantGeneratedAssetRunner{database: database}).Run(ctx, asset.ID, job.ID)
	must(err)
	fixture.conn, err = pgx.Connect(ctx, dsn)
	must(err)
	t.Cleanup(func() { _ = fixture.conn.Close(ctx) })
	// A provider has another date than the owner.
	fixture.exec(`INSERT INTO metadata_providers (id,library_id,provider_key,name,provider_version,endpoint,secret_reference,
		allowed_fields_json,enabled,outbound_enabled,include_drafts,include_fingerprints,timeout_ms,max_retries,
		max_result_bytes,created_at,updated_at,adapter_kind,plugin_id) VALUES ('provider',$1,'provider','Provider','1',
		'https://example.invalid','','[]',true,true,false,false,1000,0,1000,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','plugin','limits')`, library.ID)
	fixture.exec(`INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,
		evidence_digest,confidence,authority,observed_at,created_at) VALUES ('claim',$1,'provider','release_date','"1999-09-09"','{}',
		'claim',1,50,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, scene.ID)
	// The preview serves as the ready cover too.
	fixture.exec(`INSERT INTO catalog_artwork_bindings (library_id,target_kind,target_id,role,asset_id,recipe_version,selected_by,created_at,updated_at)
		VALUES ($1,'scene',$2,'cover',$3,'test','person','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')
		ON CONFLICT (library_id,target_kind,target_id,role) DO UPDATE SET asset_id=excluded.asset_id`, library.ID, scene.ID, asset.ID)
	fixture.policies = &latePolicies{Database: database}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Discovery: database, ClientPolicies: fixture.policies,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"}}}})
	handler.SetSearchLimitsForTest(search, extras, policy)
	fixture.routes = handler.Routes()
	if card := searchItem(t, fixture.answer(http.StatusOK, false), scene.ID); card["previewUrl"] == nil || card["artworkUrl"] == nil ||
		card["studioName"] != "Card Studio" || card["releaseDate"] != date || card["contentType"] != "film" {
		t.Fatalf("the fixture's own card is not complete: %#v", card)
	}
	return fixture
}

func (fixture limitedSearch) exec(query string, arguments ...any) {
	fixture.t.Helper()
	if _, err := fixture.conn.Exec(context.Background(), query, arguments...); err != nil {
		fixture.t.Fatal(err)
	}
}

// holding runs do while reads of the tables wait.
func (fixture limitedSearch) holding(tables string, do func()) {
	fixture.t.Helper()
	fixture.exec("BEGIN")
	fixture.exec("LOCK TABLE " + tables + " IN ACCESS EXCLUSIVE MODE")
	do()
	fixture.exec("ROLLBACK")
}

// answer searches and checks the status and that only an answer short of something says no-store.
func (fixture limitedSearch) answer(want int, short bool) map[string]any {
	fixture.t.Helper()
	response := httptest.NewRecorder()
	fixture.routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fixture.url, nil))
	if response.Code != want {
		fixture.t.Fatalf("search answered %d, want %d: %s", response.Code, want, response.Body.String())
	}
	if noStore := response.Header().Get("Cache-Control") == "no-store"; noStore != short {
		fixture.t.Fatalf("no-store = %t, want %t", noStore, short)
	}
	body := map[string]any{}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		fixture.t.Fatal(err)
	}
	if want == http.StatusServiceUnavailable {
		if code := body["error"].(map[string]any)["code"]; code != "search_timeout" || response.Header().Get("Retry-After") == "" || body["items"] != nil {
			fixture.t.Fatalf("a search out of time answered %v, retry %q", body, response.Header().Get("Retry-After"))
		}
	}
	return body
}

func TestSearchAnswersWithoutLateExtras(t *testing.T) {
	t.Parallel()
	const extras = 400 * time.Millisecond
	fixture := newLimitedSearch(t, 20*time.Second, extras, 2*time.Second)
	fixture.holding("generated_asset_renditions", func() {
		start := time.Now()
		page := fixture.answer(http.StatusOK, true)
		if took := time.Since(start); took < extras || took > extras+3*time.Second {
			t.Errorf("the answer took %v with %v for its extras", took, extras)
		}
		card := searchItem(t, page, fixture.film.ID)
		if card["title"] != "Card Film" || card["contentType"] != "film" || card["studioName"] != "Card Studio" ||
			card["releaseDate"] != "2024-05-06" || card["artworkUrl"] == nil || card["previewUrl"] != nil {
			t.Errorf("card without its late preview = %#v", card)
		}
		if performer := searchItem(t, page, fixture.performer.ID); performer["sceneCount"] != float64(1) {
			t.Errorf("performer beside a late preview = %#v", performer)
		}
		// The late read is over in PostgreSQL too, not only here.
		active, deadline := 1, time.Now().Add(3*time.Second)
		for active > 0 && time.Now().Before(deadline) {
			// The lock's transaction would go on seeing its first look.
			fixture.exec(`SELECT pg_stat_clear_snapshot()`)
			if err := fixture.conn.QueryRow(context.Background(), `SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname=current_database() AND pid<>pg_backend_pid() AND state='active' AND backend_type='client backend'`).Scan(&active); err != nil {
				t.Fatal(err)
			}
			time.Sleep(10 * time.Millisecond)
		}
		if active > 0 {
			t.Errorf("%d statements still run after the answer", active)
		}
	})
	// No count is better than a wrong 0, and a date never comes without the owner's word on it.
	fixture.holding("scene_entity_relationships,scene_metadata_overrides", func() {
		page := fixture.answer(http.StatusOK, true)
		if performer := searchItem(t, page, fixture.performer.ID); performer["title"] != "Card Performer" || performer["sceneCount"] != nil {
			t.Errorf("performer without a count = %#v", performer)
		}
		if card := searchItem(t, page, fixture.film.ID); card["contentType"] != "film" || card["releaseDate"] != nil || card["studioName"] != nil {
			t.Errorf("film without its text = %#v", card)
		}
	})
	fixture.holding("scene_metadata_overrides", func() {
		if card := searchItem(t, fixture.answer(http.StatusOK, true), fixture.film.ID); card["releaseDate"] != nil {
			t.Errorf("a release date without its override = %#v", card)
		}
	})
	// The next search is complete again.
	if card := searchItem(t, fixture.answer(http.StatusOK, false), fixture.film.ID); card["previewUrl"] == nil || card["releaseDate"] == nil {
		t.Errorf("card after the delay = %#v", card)
	}
}

// The extras have their own time, however long the types before them took.
func TestSearchExtrasStartAfterTheTypes(t *testing.T) {
	t.Parallel()
	const extras = 600 * time.Millisecond
	fixture := newLimitedSearch(t, 20*time.Second, extras, 2*time.Second)
	fixture.exec("BEGIN")
	fixture.exec("LOCK TABLE library_sources IN ACCESS EXCLUSIVE MODE")
	released := make(chan error, 1)
	time.AfterFunc(extras+400*time.Millisecond, func() {
		_, err := fixture.conn.Exec(context.Background(), "ROLLBACK")
		released <- err
	})
	start := time.Now()
	card := searchItem(t, fixture.answer(http.StatusOK, false), fixture.film.ID)
	if err := <-released; err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < extras {
		t.Fatalf("the types were not late: %v", took)
	}
	if card["previewUrl"] == nil || card["artworkUrl"] == nil || card["releaseDate"] == nil {
		t.Errorf("card after late types = %#v", card)
	}
}

// What a person may see is decided whether or not the extras arrive.
func TestSearchWithLateExtrasKeepsItsRules(t *testing.T) {
	t.Parallel()
	fixture := newLimitedSearch(t, 20*time.Second, 300*time.Millisecond, 300*time.Millisecond)
	imagery := func(page map[string]any) {
		t.Helper()
		for _, item := range page["items"].([]any) {
			if card := item.(map[string]any); card["artworkUrl"] != nil || card["previewUrl"] != nil {
				t.Errorf("a card shows imagery it may not: %#v", card)
			}
		}
		if card := searchItem(t, page, fixture.film.ID); card["contentType"] != "film" {
			t.Errorf("film = %#v", card)
		}
	}
	// A policy that can't be read in time allows no image.
	fixture.policies.late.Store(true)
	imagery(fixture.answer(http.StatusOK, true))
	fixture.policies.late.Store(false)
	fixture.exec(`INSERT INTO client_policy_scopes (environment,scope_kind,scope_id,policy_json,revision,created_at,updated_at)
		VALUES ('production','library',$1,'{"imagesAllowed":false}',1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, fixture.libraryID)
	imagery(fixture.answer(http.StatusOK, false))
	fixture.holding("generated_asset_renditions", func() {
		imagery(fixture.answer(http.StatusOK, true))
		blocked := fixture
		blocked.url += "&excludeSceneId=" + fixture.film.ID
		for _, item := range blocked.answer(http.StatusOK, false)["items"].([]any) {
			if item.(map[string]any)["id"] == fixture.film.ID {
				t.Error("a blocked scene was found")
			}
		}
	})
}

// A search that runs out of time says so. It never looks as if there were no matches, not even of one kind.
func TestSearchOutOfTimeIsAnError(t *testing.T) {
	t.Parallel()
	fixture := newLimitedSearch(t, 400*time.Millisecond, 5*time.Second, 2*time.Second)
	// Scenes, performers, the type that tells a film from a scene, and the policy on what may be searched.
	for _, tables := range []string{"scene_search_documents", "catalog_entities", "library_sources", "client_policy_scopes"} {
		fixture.holding(tables, func() { fixture.answer(http.StatusServiceUnavailable, true) })
	}
	searchItem(t, fixture.answer(http.StatusOK, false), fixture.film.ID)

	// A person who leaves is no timeout.
	fixture.holding("scene_search_documents", func() {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(100*time.Millisecond, cancel)
		response := httptest.NewRecorder()
		fixture.routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, fixture.url, nil).WithContext(ctx))
		if response.Code != 499 {
			t.Errorf("a canceled search answered %d: %s", response.Code, response.Body.String())
		}
	})
	// Neither is a failing database, in the search or in the extras.
	for _, table := range []string{"generated_asset_renditions", "scene_search_documents"} {
		fixture.exec("ALTER TABLE " + table + " RENAME TO gone")
		fixture.answer(http.StatusInternalServerError, false)
		fixture.exec("ALTER TABLE gone RENAME TO " + table)
	}
}
