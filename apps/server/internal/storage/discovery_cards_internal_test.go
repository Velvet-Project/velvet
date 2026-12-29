package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

type discoveryCardsFixture struct {
	database   *Database
	library    Library
	scenes     []Scene
	performers []CatalogEntity
	studio     CatalogEntity
	tags       []CatalogEntity
}

func newDiscoveryCardsFixture(t *testing.T, dsn string, sceneCount, performerCount int) discoveryCardsFixture {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Search cards"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	files := make([]ObservedFile, sceneCount)
	for index := range files {
		files[index] = ObservedFile{LibraryID: library.ID, SourceID: source.ID, RelativePath: fmt.Sprintf("%03d.mp4", index),
			SHA256: fmt.Sprintf("%064x", index+1), Size: 1, ModifiedAt: now, ObservedAt: now, SkipInspection: true}
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatal(err)
	}
	fixture := discoveryCardsFixture{database: database, library: library}
	create := func(kind CatalogEntityKind, name string) CatalogEntity {
		entity, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: library.ID, Kind: kind, Name: name})
		if err != nil {
			t.Fatal(err)
		}
		return entity
	}
	fixture.studio = create(CatalogEntityStudio, "Card Studio")
	for index := range 3 {
		fixture.tags = append(fixture.tags, create(CatalogEntityTag, fmt.Sprintf("Card tag %d", index)))
	}
	for index := range performerCount {
		fixture.performers = append(fixture.performers, create(CatalogEntityPerformer, fmt.Sprintf("Card performer %02d", index)))
	}
	for index, location := range locations {
		graph, err := database.CreateCanonicalSceneGraph(ctx, CreateCanonicalSceneGraphParams{LibraryID: library.ID,
			Title: fmt.Sprintf("Card scene %02d", index), Editions: []CreateEditionParams{{Name: "Original",
				Presentations: []CreatePresentationParams{{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono",
					EyeOrder: "not_applicable", FlatViewMode: "native", Renditions: []CreateRenditionParams{{
						BlobID: location.BlobID, Label: "1080p", Container: "mp4", VideoCodec: "h264", AudioCodec: "aac",
						Width: 1920, Height: 1080, Bitrate: 8_000_000, DurationMS: 60_000}}}}}}})
		if err != nil {
			t.Fatal(err)
		}
		scene := graph.Scene
		if err := database.SetSceneCatalogEntities(ctx, scene.ID, CatalogEntityStudio, []string{fixture.studio.ID}); err != nil {
			t.Fatal(err)
		}
		cast := []string{fixture.performers[index%performerCount].ID}
		if err := database.SetSceneCatalogEntities(ctx, scene.ID, CatalogEntityPerformer, cast); err != nil {
			t.Fatal(err)
		}
		fixture.scenes = append(fixture.scenes, scene)
	}
	if _, _, err := database.SetMetadataOverride(ctx, SetMetadataOverrideParams{EntityID: fixture.performers[0].ID,
		Field: "gender", Actor: "test", ValueJSON: json.RawMessage(`"FEMALE"`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO scene_metadata_overrides
		(scene_id,field_name,value_json,updated_at) VALUES (?,?,?,?)`), fixture.scenes[0].ID, "releaseDate",
		`"2024-05-06"`, formatTime(now)); err != nil {
		t.Fatal(err)
	}
	// Ready cover and portrait artwork, bound directly.
	for _, bound := range []struct{ kind, id, role string }{
		{"scene", fixture.scenes[0].ID, "cover"}, {"performer", fixture.performers[0].ID, "portrait"},
	} {
		assetID, err := newUUIDv7()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO generated_assets (id,library_id,blob_id,
			asset_type,generator_version,parameters_json,identity_digest,status,attempt_count,created_at,updated_at)
			VALUES (?,?,?,'thumbnail','test','{}',?,'ready',1,?,?)`), assetID, library.ID, locations[0].BlobID,
			assetID, formatTime(now), formatTime(now)); err != nil {
			t.Fatal(err)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO catalog_artwork_bindings
			(library_id,target_kind,target_id,role,asset_id,recipe_version,selected_by,created_at,updated_at)
			VALUES (?,?,?,?,?,'test','person',?,?)`), library.ID, bound.kind, bound.id, bound.role, assetID,
			formatTime(now), formatTime(now)); err != nil {
			t.Fatal(err)
		}
	}
	return fixture
}

// results is a search page of the last scenes and performers (the first ones
// have ready artwork), the studio and the tags.
func (fixture discoveryCardsFixture) results(scenes, performers int) []DiscoveryResult {
	results := []DiscoveryResult{{Kind: DiscoveryStudio, ID: fixture.studio.ID}}
	for _, tag := range fixture.tags {
		results = append(results, DiscoveryResult{Kind: DiscoveryTag, ID: tag.ID})
	}
	for _, scene := range fixture.scenes[len(fixture.scenes)-scenes:] {
		results = append(results, DiscoveryResult{Kind: DiscoveryScene, ID: scene.ID})
	}
	for _, performer := range fixture.performers[len(fixture.performers)-performers:] {
		results = append(results, DiscoveryResult{Kind: DiscoveryPerformer, ID: performer.ID})
	}
	return results
}

// unhurried gives the extras of a card all the time they take.
func unhurried() (context.Context, context.CancelFunc) {
	return context.WithCancel(context.Background())
}

func TestDiscoveryCardsReadWhatTheListsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newDiscoveryCardsFixture(t, testDSN(t), 6, 4)
	fixture.addHistory(t, 4)
	results := append(fixture.results(6, 4), DiscoveryResult{Kind: DiscoveryImage, ID: "an-image"})
	cards, _, err := fixture.database.DiscoveryCards(ctx, unhurried, fixture.library.ID, results)
	if err != nil || len(cards) != len(results) {
		t.Fatalf("cards = %d, %v", len(cards), err)
	}
	sceneIDs := make([]string, len(fixture.scenes))
	for index, scene := range fixture.scenes {
		sceneIDs[index] = scene.ID
	}
	listed, err := fixture.database.ListScenesPage(ctx, ListScenesPageParams{LibraryID: fixture.library.ID,
		Limit: 50, SceneIDs: sceneIDs})
	if err != nil {
		t.Fatal(err)
	}
	listedScenes := map[string]Scene{}
	for _, scene := range listed.Items {
		listedScenes[scene.ID] = scene
	}
	listedEntities := map[string]CatalogEntity{}
	for _, kind := range []CatalogEntityKind{CatalogEntityPerformer, CatalogEntityStudio, CatalogEntityTag} {
		page, err := fixture.database.ListCatalogEntitiesPage(ctx, ListCatalogEntitiesPageParams{
			LibraryID: fixture.library.ID, Kind: kind, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		for _, entity := range page.Items {
			listedEntities[entity.ID] = entity
		}
	}
	for index, result := range results {
		card := cards[index]
		switch {
		case index == len(results)-1:
			if card.Entity != nil || card.Scene != nil {
				t.Fatalf("%s %s got a card: %#v", result.Kind, result.ID, card)
			}
		case result.Kind == DiscoveryScene:
			want := listedScenes[result.ID]
			if card.Scene == nil || card.Scene.ArtworkAssetID != want.ArtworkAssetID ||
				card.Scene.ArtworkState != want.ArtworkState || card.Scene.PreviewState != want.PreviewState ||
				card.Scene.PreviewAssetID != want.PreviewAssetID || card.Scene.ReleaseDate != want.ReleaseDate ||
				want.PreviewState != "ready" || want.ReleaseDate == "" || !reflect.DeepEqual(card.Scene.PreviewSource, want.PreviewSource) ||
				len(card.Scene.Studios) != 1 || card.Scene.Studios[0] != want.Studios[0] {
				t.Fatalf("scene card %#v, list %#v", card.Scene, want)
			}
		default:
			want := listedEntities[result.ID]
			if card.Entity == nil || card.Entity.SceneCount != want.SceneCount ||
				card.Entity.ArtworkAssetID != want.ArtworkAssetID || card.Entity.ArtworkState != want.ArtworkState ||
				card.Entity.SourceImageID != want.SourceImageID {
				t.Fatalf("%s card %#v, list %#v", result.Kind, card.Entity, want)
			}
		}
	}
	first, performer := cards[len(fixture.tags)+1], cards[len(fixture.tags)+1+6]
	if first.Scene.ReleaseDate != "2024-05-06" || first.Scene.ArtworkState != "ready" ||
		first.Scene.Studios[0].Name != "Card Studio" {
		t.Fatalf("first scene card = %#v", first.Scene)
	}
	if performer.Gender != "FEMALE" || performer.Entity.ArtworkState != "ready" || performer.Entity.SceneCount != 2 {
		t.Fatalf("first performer card = %#v, %q", performer.Entity, performer.Gender)
	}
	if other := cards[len(fixture.tags)+1+7]; other.Gender != "" || other.Entity.SceneCount != 2 {
		t.Fatalf("performer without gender = %#v, %q", other.Entity, other.Gender)
	}
	if studio := cards[0]; studio.Entity.SceneCount != 6 || studio.Gender != "" {
		t.Fatalf("studio card = %#v", studio)
	}
}

// addHistory gives every scene versions of each claim field from two providers and versions of its preview and seek
// manifest, as metadata runs and changed recipes leave them.
func (fixture discoveryCardsFixture) addHistory(t *testing.T, versions int) {
	t.Helper()
	exec := func(query string, arguments ...any) {
		t.Helper()
		if _, err := fixture.database.sql.Exec(query, arguments...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO metadata_providers (id,library_id,provider_key,name,provider_version,endpoint,secret_reference,
		allowed_fields_json,enabled,outbound_enabled,include_drafts,include_fingerprints,timeout_ms,max_retries,
		max_result_bytes,created_at,updated_at,adapter_kind,plugin_id)
		SELECT 'history-'||k,$1,'history-'||k,'History','1','https://example.invalid','','[]',true,true,false,false,1000,0,
		1000,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','plugin','history.'||k FROM generate_series(1,2) k`, fixture.library.ID)
	exec(`INSERT INTO scene_provider_metadata_claims (id,scene_id,provider_id,field_name,value_json,evidence_json,
		evidence_digest,confidence,authority,observed_at,created_at)
		SELECT md5(s.id||k||f||v),s.id,'history-'||k,f,CASE f WHEN 'urls' THEN '["https://example.invalid/'||v||'"]'
			ELSE '"20'||10+k||'-01-'||lpad(v::text,2,'0')||'"' END,'{}',md5(s.id||k||f||v),1,50+k,
		'2026-01-'||lpad(v::text,2,'0')||'T00:00:00Z','2026-01-01T00:00:00Z'
		FROM scenes s,generate_series(1,2) k,generate_series(1,$1::int) v,
		unnest(ARRAY['details','release_date','code','director','urls','title','tags']) f`, versions)
	exec(`INSERT INTO generated_assets (id,library_id,blob_id,asset_type,generator_version,parameters_json,identity_digest,
		status,attempt_count,created_at,updated_at)
		SELECT md5(r.id||t||v),$1,r.blob_id,t,'old','{}',md5(r.id||t||v),'ready',1,
		'2026-01-'||lpad(v::text,2,'0')||'T00:00:00Z','2026-01-01T00:00:00Z'
		FROM renditions r,generate_series(1,$2::int) v,unnest(ARRAY['preview','vtt']) t`, fixture.library.ID, versions)
	exec(`INSERT INTO generated_asset_renditions (asset_id,rendition_id)
		SELECT md5(r.id||t||v),r.id FROM renditions r,generate_series(1,$1::int) v,unnest(ARRAY['preview','vtt']) t`, versions)
	exec(`ANALYZE`)
}

// statementRecorder keeps the statements that run through a pool.
type statementRecorder struct {
	sync.Mutex
	statements []pgx.TraceQueryStartData
}

func (recorder *statementRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	recorder.Lock()
	defer recorder.Unlock()
	recorder.statements = append(recorder.statements, data)
	return ctx
}

func (*statementRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// rowsRead runs a statement again and returns how many rows it fetched from each table, repeated ones included, and
// how many by each kind of scan.
func rowsRead(t *testing.T, conn *pgx.Conn, statement pgx.TraceQueryStartData) map[string]float64 {
	t.Helper()
	var encoded []byte
	if err := conn.QueryRow(context.Background(), "EXPLAIN (ANALYZE,FORMAT JSON) "+statement.SQL, statement.Args...).
		Scan(&encoded); err != nil {
		t.Fatal(err)
	}
	var plans []map[string]any
	if err := json.Unmarshal(encoded, &plans); err != nil {
		t.Fatal(err)
	}
	read := map[string]float64{}
	var visit func(node map[string]any)
	visit = func(node map[string]any) {
		number := func(key string) float64 { value, _ := node[key].(float64); return value }
		if table, scanned := node["Relation Name"].(string); scanned {
			rows := number("Actual Loops") *
				(number("Actual Rows") + number("Rows Removed by Filter") + number("Rows Removed by Index Recheck"))
			read[table] += rows
			read[node["Node Type"].(string)+" "+table] += rows
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			visit(child.(map[string]any))
		}
	}
	visit(plans[0]["Plan"].(map[string]any))
	return read
}

// rowsReadBy runs a read and returns how many rows its statements fetched from each table, repeated ones included. On a
// large library every one of them is a page to fetch.
func (fixture discoveryCardsFixture) rowsReadBy(t *testing.T, dsn string, read func(*Database) error) map[string]float64 {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	// The tables are small here; a large library never scans them whole.
	config.RuntimeParams["enable_seqscan"] = "off"
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	recorder := new(statementRecorder)
	traced := config.Copy()
	traced.Tracer = recorder
	pool, original := stdlib.OpenDB(*traced), fixture.database.sql
	fixture.database.sql = pool
	defer func() {
		fixture.database.sql = original
		_ = pool.Close()
	}()
	if err := read(fixture.database); err != nil {
		t.Fatal(err)
	}
	total := map[string]float64{}
	for _, statement := range recorder.statements {
		if strings.HasPrefix(statement.SQL, "SELECT") || strings.HasPrefix(statement.SQL, "WITH") {
			for table, rows := range rowsRead(t, conn, statement) {
				total[table] += rows
			}
		}
	}
	return total
}

// A card shows only the release date of what metadata providers sent, so claims of other fields cost it nothing.
func TestDiscoveryCardsReadNoOtherClaims(t *testing.T) {
	t.Parallel()
	dsn := testDSN(t)
	fixture := newDiscoveryCardsFixture(t, dsn, 12, 1)
	fixture.addHistory(t, 4)
	measure := func() float64 {
		return fixture.rowsReadBy(t, dsn, func(database *Database) error {
			_, _, err := database.DiscoveryCards(context.Background(), unhurried, fixture.library.ID, fixture.results(12, 0))
			return err
		})["scene_provider_metadata_claims"]
	}
	all := measure()
	if _, err := fixture.database.sql.Exec(`DELETE FROM scene_provider_metadata_claims WHERE field_name<>'release_date'`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.sql.Exec(`VACUUM ANALYZE scene_provider_metadata_claims`); err != nil {
		t.Fatal(err)
	}
	if dates := measure(); all != dates || dates == 0 {
		t.Fatalf("cards read %v claim rows, and %v when only release dates have claims", all, dates)
	}
}

// A page reads each observation of its fields once, however many there are, and with the scan that fetches pages ahead.
func TestSceneProviderClaimsAreReadOnce(t *testing.T) {
	t.Parallel()
	const scenes, versions = 12, 10
	dsn := testDSN(t)
	fixture := newDiscoveryCardsFixture(t, dsn, scenes, 1)
	fixture.addHistory(t, versions)
	for _, page := range []int{scenes, 1} {
		pageDSN := dsn
		if page == 1 {
			// A scene's details. With random reads this cheap a plain index scan wins wherever the query allows it.
			pageDSN += "&random_page_cost=0.8"
		}
		got := fixture.rowsReadBy(t, pageDSN, func(database *Database) error {
			return database.hydrateSceneMetadata(context.Background(), append([]Scene{}, fixture.scenes[:page]...))
		})
		if want := float64(page * 2 * versions * 5); got["scene_provider_metadata_claims"] != want ||
			got["Bitmap Heap Scan scene_provider_metadata_claims"] != want {
			t.Errorf("%d scenes read %v, want their %v observations once by a bitmap scan", page, got, want)
		}
	}
}

// A page reads each version of the assets it shows once, and a card only those of its preview, with the scans that
// fetch pages ahead.
func TestScenePreviewAssetsAreReadOnce(t *testing.T) {
	t.Parallel()
	const scenes, versions = 12, 10
	dsn := testDSN(t)
	fixture := newDiscoveryCardsFixture(t, dsn, scenes, 1)
	fixture.addHistory(t, versions)
	for want, types := range map[float64][]string{
		scenes * versions * 2: {"preview", "vtt", string(SeekAssetStereoPreview)},
		scenes * versions:     {"preview"},
	} {
		got := fixture.rowsReadBy(t, dsn, func(database *Database) error {
			return database.hydrateSceneAssets(context.Background(), append([]Scene{}, fixture.scenes...), types...)
		})
		if got["generated_assets"] != want || got["Bitmap Heap Scan generated_assets"] != want ||
			got["Bitmap Heap Scan generated_asset_renditions"] != got["generated_asset_renditions"] {
			t.Errorf("a page read %v for %v, want their %v versions once by bitmap scans", got, types, want)
		}
	}
}

func TestOutOfTimeIsOnlyThePassedDeadline(t *testing.T) {
	t.Parallel()
	past, cancelPast := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancelPast()
	ahead, cancelAhead := context.WithTimeout(context.Background(), time.Hour)
	defer cancelAhead()
	gone, leave := context.WithCancel(context.Background())
	leave()
	for name, cut := range map[string]error{"deadline": context.DeadlineExceeded, "transaction": sql.ErrTxDone,
		"canceled query": &pgconn.PgError{Code: "57014"}} {
		wrapped := fmt.Errorf("read covers: %w", cut)
		if !OutOfTime(past, wrapped) || OutOfTime(ahead, wrapped) || OutOfTime(gone, wrapped) {
			t.Errorf("%s: after the deadline %t, before it %t, for a reader who left %t", name,
				OutOfTime(past, wrapped), OutOfTime(ahead, wrapped), OutOfTime(gone, wrapped))
		}
	}
	if OutOfTime(past, &pgconn.PgError{Code: "42P01"}) || OutOfTime(past, nil) {
		t.Error("a missing table is no lack of time")
	}
}

// A read that fails halfway leaves nothing behind, in slices neither, and takes nothing from the reads before it.
func TestAFailedCardReadLeavesNothing(t *testing.T) {
	t.Parallel()
	cut := errors.New("cut off")
	scenes := []Scene{{ID: "a", LibraryID: "library", ContentType: "film"}, {ID: "b", LibraryID: "library", ContentType: "scene"}}
	studios := []SceneEntitySummary{{ID: "studio", Name: "Studio"}}
	reached := false
	err := inTurn([]cardRead[Scene]{
		{func() error {
			for index := range scenes {
				scenes[index].Studios = studios
			}
			return nil
		}, func(kept, row *Scene) { kept.Studios = row.Studios }},
		{func() error {
			scenes[0].ReleaseDate = "2024-05-06"
			scenes[0].URLs = append(scenes[0].URLs, "https://example.invalid")
			scenes[0].CustomFields = map[string]string{"half": "read"}
			return cut
		}, func(kept, row *Scene) { kept.ReleaseDate = row.ReleaseDate }},
		{func() error { reached = true; return nil }, func(_, _ *Scene) {}},
	}, scenes, func(row *Scene) Scene {
		return Scene{ID: row.ID, LibraryID: row.LibraryID, ContentType: row.ContentType}
	})
	want := []Scene{{ID: "a", LibraryID: "library", ContentType: "film", Studios: studios},
		{ID: "b", LibraryID: "library", ContentType: "scene", Studios: studios}}
	if !errors.Is(err, cut) || reached || !reflect.DeepEqual(scenes, want) {
		t.Fatalf("after a failed read: %v, next read reached %t, scenes %#v", err, reached, scenes)
	}
}

// Extras that run out of time are left out a whole read at a time, and hold no connection once the cards are back.
func TestDiscoveryCardsLeaveLateExtrasOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newDiscoveryCardsFixture(t, testDSN(t), 6, 4)
	fixture.addHistory(t, 2)
	lock, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	// Release dates have been read from the claims when their overrides turn out to be late.
	if _, err := lock.Exec(`LOCK TABLE scene_metadata_overrides, catalog_artwork_bindings IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"covers", "dates"} {
		if step == "dates" {
			if err := lock.Rollback(); err != nil {
				t.Fatal(err)
			}
			if lock, err = fixture.database.sql.BeginTx(ctx, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := lock.Exec(`LOCK TABLE scene_metadata_overrides IN ACCESS EXCLUSIVE MODE`); err != nil {
				t.Fatal(err)
			}
		}
		cards, complete, err := fixture.database.DiscoveryCards(ctx, func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(ctx, 300*time.Millisecond)
		}, fixture.library.ID, fixture.results(6, 4))
		if err != nil || complete || len(cards) != len(fixture.results(6, 4)) {
			t.Fatalf("%s: %d cards, complete %t, %v", step, len(cards), complete, err)
		}
		// Only the lock itself is still out.
		if used := fixture.database.sql.Stats().InUse; used != 1 {
			t.Errorf("%s: %d connections in use after the cards, want 1", step, used)
		}
		for _, card := range cards {
			if card.Scene != nil && (card.Scene.ReleaseDate != "" || card.Scene.PreviewAssetID != "" || card.Scene.ContentType == "") {
				t.Errorf("%s: scene card = %#v", step, card.Scene)
			}
			if card.Scene != nil && ((len(card.Scene.Studios) == 1) != (step == "dates") || (card.Scene.ArtworkState != "") != (step == "dates")) {
				t.Errorf("%s: studios = %v, cover %q", step, card.Scene.Studios, card.Scene.ArtworkState)
			}
			if card.Entity != nil && card.Entity.Kind == CatalogEntityStudio && card.Entity.SceneCount != 6 {
				t.Errorf("%s: the finished count of the studio is %d, want 6", step, card.Entity.SceneCount)
			}
			if card.Entity != nil && (card.Uncounted || (step == "covers" && card.Entity.ArtworkState != "")) {
				t.Errorf("%s: entity card = %#v, uncounted %t", step, card.Entity, card.Uncounted)
			}
		}
	}
	// The person who left gets no page at all.
	gone, leave := context.WithCancel(ctx)
	leave()
	if _, _, err := fixture.database.DiscoveryCards(gone, func() (context.Context, context.CancelFunc) { return gone, leave }, fixture.library.ID, fixture.results(6, 4)); !errors.Is(err, context.Canceled) {
		t.Errorf("cards for a reader who left: %v", err)
	}
}

// discoveryStatementCounter counts statements across concurrent reads.
type discoveryStatementCounter struct{ atomic.Int64 }

func (count *discoveryStatementCounter) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	count.Add(1)
	return ctx
}

func (*discoveryStatementCounter) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The cards of a 6-result page and a 52-result page take the same number of
// statements: each kind is read in one batch, never per result.
func TestDiscoveryCardsTakeAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testDSN(t)
	fixture := newDiscoveryCardsFixture(t, dsn, 30, 18)
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	count := new(discoveryStatementCounter)
	config.Tracer = count
	pool := stdlib.OpenDB(*config)
	original := fixture.database.sql
	fixture.database.sql = pool
	t.Cleanup(func() {
		fixture.database.sql = original
		_ = pool.Close()
	})
	measure := func(results []DiscoveryResult) int {
		count.Store(0)
		cards, _, err := fixture.database.DiscoveryCards(ctx, unhurried, fixture.library.ID, results)
		if err != nil || len(cards) != len(results) {
			t.Fatalf("cards = %d, %v", len(cards), err)
		}
		return int(count.Load())
	}
	measure(fixture.results(1, 1)) // warm any per-process reads
	small, large := measure(fixture.results(1, 1)), measure(fixture.results(30, 18))
	if small != large || large > 16 {
		t.Fatalf("cards took %d statements for 6 results and %d for 52, want the same and at most 16", small, large)
	}
	t.Logf("cards take %d statements for any page size", large)
	if scenesOnly := measure(fixture.results(30, 0)[len(fixture.tags)+1:]); scenesOnly >= large {
		t.Fatalf("a scene-only page took %d statements, want fewer than %d", scenesOnly, large)
	}
}
