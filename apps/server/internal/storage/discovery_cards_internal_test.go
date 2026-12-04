package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

func TestDiscoveryCardsReadWhatTheListsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newDiscoveryCardsFixture(t, testDSN(t), 6, 4)
	results := append(fixture.results(6, 4), DiscoveryResult{Kind: DiscoveryImage, ID: "an-image"})
	cards, err := fixture.database.DiscoveryCards(ctx, fixture.library.ID, results)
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
		cards, err := fixture.database.DiscoveryCards(ctx, fixture.library.ID, results)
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
