package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// contentRefreshFixture is a library with a gender provider, for the rule v2
// refresh tests.
type contentRefreshFixture struct {
	t        *testing.T
	database *Database
	library  Library
	source   LibrarySource
	provider MetadataProvider
	files    int
}

func newContentRefreshFixture(t *testing.T) *contentRefreshFixture {
	t.Helper()
	ctx := context.Background()
	database := openUpgraded(t)
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Refresh"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library.ID, Name: "Media",
		Kind: LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "profiles", Name: "Profiles", Version: "1", AllowedFields: []string{"gender"}})
	if err != nil {
		t.Fatal(err)
	}
	return &contentRefreshFixture{t: t, database: database, library: library, source: source, provider: provider}
}

func (fixture *contentRefreshFixture) entity(kind CatalogEntityKind, name string) CatalogEntity {
	fixture.t.Helper()
	created, err := fixture.database.CreateCatalogEntity(context.Background(), CreateCatalogEntityParams{
		LibraryID: fixture.library.ID, Kind: kind, Name: name})
	if err != nil {
		fixture.t.Fatal(err)
	}
	return created
}

func (fixture *contentRefreshFixture) claim(performer CatalogEntity, gender string) {
	fixture.t.Helper()
	encoded, _ := json.Marshal(gender)
	if _, err := fixture.database.AccumulateMetadataClaims(context.Background(), fixture.provider.ID, performer.ID,
		[]ProviderMetadataClaim{{Field: "gender", ValueJSON: encoded, EvidenceJSON: json.RawMessage(`{}`),
			Confidence: 1, Authority: 100, ObservedAt: time.Now().UTC()}}); err != nil {
		fixture.t.Fatal(err)
	}
}

// scene creates a flat scene with one presentation and links entities.
func (fixture *contentRefreshFixture) scene(name string, entities ...CatalogEntity) CanonicalSceneGraph {
	fixture.t.Helper()
	ctx := context.Background()
	fixture.files++
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(ctx, []ObservedFile{{LibraryID: fixture.library.ID,
		SourceID: fixture.source.ID, RelativePath: name + ".mp4", SHA256: fmt.Sprintf("%064x", fixture.files),
		Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
		fixture.t.Fatal(err)
	}
	locations, err := fixture.database.ListFileLocations(ctx, fixture.library.ID)
	if err != nil {
		fixture.t.Fatal(err)
	}
	var blobID string
	for _, location := range locations {
		if location.RelativePath == name+".mp4" {
			blobID = location.BlobID
		}
	}
	graph, err := fixture.database.CreateCanonicalSceneGraph(ctx, CreateCanonicalSceneGraphParams{
		LibraryID: fixture.library.ID, Title: name,
		Editions: []CreateEditionParams{{Name: "Original", Presentations: []CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "native", Renditions: []CreateRenditionParams{{BlobID: blobID, Label: "1080p", DurationMS: 60_000}},
		}}}},
	})
	if err != nil {
		fixture.t.Fatal(err)
	}
	fixture.link(graph.Scene.ID, entities...)
	return graph
}

func (fixture *contentRefreshFixture) link(sceneID string, entities ...CatalogEntity) {
	fixture.t.Helper()
	byKind := map[CatalogEntityKind][]string{CatalogEntityPerformer: {}, CatalogEntityTag: {}}
	for _, entity := range entities {
		byKind[entity.Kind] = append(byKind[entity.Kind], entity.ID)
	}
	for kind, ids := range byKind {
		if err := fixture.database.SetSceneCatalogEntities(context.Background(), sceneID, kind, ids); err != nil {
			fixture.t.Fatal(err)
		}
	}
}

func (fixture *contentRefreshFixture) refresh() {
	fixture.t.Helper()
	if err := fixture.database.RefreshContentCategoriesNow(context.Background()); err != nil {
		fixture.t.Fatal(err)
	}
}

// categories is the scene's stored categories, after a refresh.
func (fixture *contentRefreshFixture) categories(sceneID string) contentcategory.Mask {
	fixture.t.Helper()
	fixture.refresh()
	var mask int64
	if err := fixture.database.sql.QueryRowContext(context.Background(), fixture.database.bind(`SELECT content_categories
		FROM scenes WHERE id=?`), sceneID).Scan(&mask); err != nil {
		fixture.t.Fatal(err)
	}
	return contentcategory.Mask(mask)
}

// member is the performer's scene count under a category and video choice,
// after a refresh.
func (fixture *contentRefreshFixture) member(performer CatalogEntity, category contentcategory.Category,
	video string) int64 {
	fixture.t.Helper()
	fixture.refresh()
	categoryBit, format := membershipChoice(category, video)
	var count int64
	if err := fixture.database.sql.QueryRowContext(context.Background(), fixture.database.bind(`SELECT COALESCE(SUM(scenes),0)
		FROM performer_content_memberships WHERE performer_id=? AND category=? AND video=?`), performer.ID, categoryBit,
		format).Scan(&count); err != nil {
		fixture.t.Fatal(err)
	}
	// The performer's stored choices, which the directory filters by, agree with the count.
	var listed bool
	if err := fixture.database.sql.QueryRowContext(context.Background(), fixture.database.bind(`SELECT
		(content_choices & CAST(? AS INTEGER))<>0 FROM catalog_entities WHERE id=?`), contentChoiceBit(categoryBit, format),
		performer.ID).Scan(&listed); err != nil {
		fixture.t.Fatal(err)
	}
	if listed != (count > 0) {
		fixture.t.Fatalf("%s's stored choice %q/%q lists it: %v, with %d scenes", performer.Name, category, video, listed, count)
	}
	return count
}

// run writes with SQL directly, as a write path without a public method
// would.
func (fixture *contentRefreshFixture) run(query string, args ...any) {
	fixture.t.Helper()
	if _, err := fixture.database.sql.ExecContext(context.Background(), fixture.database.bind(query), args...); err != nil {
		fixture.t.Fatal(err)
	}
}

var (
	straightBit = contentcategory.Straight.Bit()
	gayBit      = contentcategory.Gay.Bit()
	transBit    = contentcategory.Trans.Bit()
)

// Every write that can change a stored value queues
// it, and a refresh brings the stored categories and memberships up to
// date: gender claims and overrides (set and cleared), performer and tag
// links, tag renames, presentation formats, scene merges and unmerges, and
// performer merges and unmerges.
func TestEveryWriteRefreshesTheStoredCategories(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	man := fixture.entity(CatalogEntityPerformer, "Man")
	fixture.claim(man, "MALE")
	other := fixture.entity(CatalogEntityPerformer, "Other")
	gay := fixture.entity(CatalogEntityTag, "Gay")
	plain := fixture.entity(CatalogEntityTag, "Plain")

	duo := fixture.scene("duo", woman, man)
	if got := fixture.categories(duo.Scene.ID); got != straightBit {
		t.Fatalf("a woman and a man = %b, want Straight", got)
	}
	if got := fixture.member(woman, contentcategory.Straight, "flat"); got != 1 {
		t.Fatalf("the woman's straight flat scenes = %d, want 1", got)
	}

	// A gender claim: the unknown performer's claim decides a scene.
	pair := fixture.scene("pair", woman, other)
	if got := fixture.categories(pair.Scene.ID); got != straightBit {
		t.Fatalf("a woman and an unknown performer = %b, want Straight (the fallback)", got)
	}
	fixture.claim(other, "FEMALE")
	if got := fixture.categories(pair.Scene.ID); got != gayBit {
		t.Fatalf("after the claim, two women = %b, want Gay", got)
	}

	// An override wins, and clearing it restores the claim.
	if _, _, err := fixture.database.SetMetadataOverride(ctx, SetMetadataOverrideParams{EntityID: man.ID, Field: "gender",
		ValueJSON: json.RawMessage(`"Transgender Female"`), Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	if got := fixture.categories(duo.Scene.ID); got != transBit {
		t.Fatalf("after the override, a woman and a trans woman = %b, want Trans", got)
	}
	if got := fixture.member(woman, contentcategory.Trans, ""); got != 1 {
		t.Fatalf("the woman's trans scenes after the override = %d, want 1", got)
	}
	if _, err := fixture.database.ClearMetadataOverride(ctx, man.ID, "gender", "admin"); err != nil {
		t.Fatal(err)
	}
	if got := fixture.categories(duo.Scene.ID); got != straightBit {
		t.Fatalf("after clearing the override = %b, want Straight", got)
	}

	// Links: a performer and a tag added and removed.
	solo := fixture.scene("solo", man)
	if got := fixture.categories(solo.Scene.ID); got != straightBit {
		t.Fatalf("a solo man = %b, want Straight only (rule v3)", got)
	}
	fixture.link(solo.Scene.ID, man, other)
	if got := fixture.categories(solo.Scene.ID); got != straightBit {
		t.Fatalf("a man and a woman = %b, want Straight", got)
	}
	if got := fixture.member(other, contentcategory.Straight, ""); got != 1 {
		t.Fatalf("the added performer's straight scenes = %d, want 1", got)
	}
	untitled := fixture.scene("untitled", plain)
	if got := fixture.categories(untitled.Scene.ID); got != 0 {
		t.Fatalf("no performers and no category tag = %b, want All only", got)
	}
	fixture.link(untitled.Scene.ID, plain, gay)
	if got := fixture.categories(untitled.Scene.ID); got != gayBit {
		t.Fatalf("after adding the Gay tag = %b, want Gay", got)
	}
	fixture.link(untitled.Scene.ID, plain)
	if got := fixture.categories(untitled.Scene.ID); got != 0 {
		t.Fatalf("after removing the Gay tag = %b, want All only", got)
	}

	// A tag rename.
	renamed := "Trans"
	if _, err := fixture.database.UpdateCatalogEntity(ctx, plain.ID, UpdateCatalogEntityParams{Name: &renamed}); err != nil {
		t.Fatal(err)
	}
	if got := fixture.categories(untitled.Scene.ID); got != transBit {
		t.Fatalf("after renaming its tag to Trans = %b, want Trans", got)
	}

	// A presentation's format.
	if got := fixture.member(woman, contentcategory.All, "vr"); got != 0 {
		t.Fatalf("the woman's VR scenes = %d, want 0", got)
	}
	fixture.run(`UPDATE presentations SET projection='equirectangular',stereo_layout='side_by_side'
		WHERE id=?`, duo.Editions[0].Presentations[0].Presentation.ID)
	if got := fixture.member(woman, contentcategory.Straight, "vr"); got != 1 {
		t.Fatalf("the woman's straight VR scenes after the projection = %d, want 1", got)
	}

	// A scene merge and its undoing.
	fixture.run(`INSERT INTO scene_identity_merges (source_scene_id,canonical_scene_id,namespace,external_id,merged_at)
		VALUES (?,?,'stashdb','cat',?)`, pair.Scene.ID, duo.Scene.ID, formatTime(time.Now().UTC()))
	if got := fixture.member(other, contentcategory.Gay, ""); got != 0 {
		t.Fatalf("the performer's gay scenes once its only one is merged away = %d, want 0", got)
	}
	fixture.run(`DELETE FROM scene_identity_merges WHERE source_scene_id=?`, pair.Scene.ID)
	if got := fixture.member(other, contentcategory.Gay, ""); got != 1 {
		t.Fatalf("the performer's gay scenes once the merge is undone = %d, want 1", got)
	}

	// A performer merge and its undoing.
	before := fixture.member(woman, contentcategory.All, "")
	if _, err := fixture.database.MergeCatalogEntities(ctx, woman.ID, other.ID, "duplicate"); err != nil {
		t.Fatal(err)
	}
	if got := fixture.member(woman, contentcategory.All, ""); got != 3 {
		t.Fatalf("the merged performer's scenes = %d, want 3 (had %d)", got, before)
	}
	if _, err := fixture.database.UnmergeCatalogEntity(ctx, woman.ID); err != nil {
		t.Fatal(err)
	}
	if got := fixture.member(woman, contentcategory.All, ""); got != before {
		t.Fatalf("the performer's scenes once unmerged = %d, want %d", got, before)
	}
}

// A gender claim of a provider whose claims expire stops winning
// with no write; the sweep finds it, and the refresh resolves it again.
func TestAnExpiredGenderClaimIsResolvedAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	accepted := time.Now().UTC()
	tmdb, err := fixture.database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: fixture.library.ID,
		Key: "tmdb", Name: "TMDB", Version: "v3", Adapter: MetadataProviderAdapterTMDB,
		ContentProfile: MetadataContentProfileGeneral, Endpoint: "https://api.themoviedb.org/3",
		SecretReference: "VELVET_METADATA_TMDB_TOKEN", AllowedFields: []string{"external_alias", "name", "gender"},
		RequestBudget: 20, TermsAcceptedAt: &accepted})
	if err != nil {
		t.Fatal(err)
	}
	performer := fixture.entity(CatalogEntityPerformer, "Expiring")
	observed := time.Now().UTC().AddDate(0, -5, -27)
	if _, err := fixture.database.AccumulateMetadataClaims(ctx, tmdb.ID, performer.ID, []ProviderMetadataClaim{{
		Field: "gender", ValueJSON: json.RawMessage(`"FEMALE"`), EvidenceJSON: json.RawMessage(`{}`), Confidence: 1,
		Authority: 100, ObservedAt: observed}}); err != nil {
		t.Fatal(err)
	}
	partner := fixture.entity(CatalogEntityPerformer, "Partner")
	fixture.claim(partner, "FEMALE")
	pair := fixture.scene("pair", performer, partner)
	if got := fixture.categories(pair.Scene.ID); got != gayBit {
		t.Fatalf("two women = %b, want Gay", got)
	}
	// Seven days later the claim, six months old, has expired.
	later := time.Now().UTC().AddDate(0, 0, 7)
	fixture.database.claimClock = func() time.Time { return later }
	if got := fixture.categories(pair.Scene.ID); got != straightBit {
		t.Fatalf("once the claim expired, a woman and an unknown performer = %b, want Straight (the fallback)", got)
	}
	var gender string
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT content_gender FROM catalog_entities
		WHERE id=?`), performer.ID).Scan(&gender); err != nil || gender != "" {
		t.Fatalf("stored gender once expired = %q, %v; want none", gender, err)
	}
}

func TestContentGenderExpirySweepAdvancesInThreeMinuteSteps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	db := fixture.database
	start := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	now := start
	db.claimClock = func() time.Time { return now }
	sweep := func(at time.Time) string {
		t.Helper()
		now = at
		if err := db.sweepExpiredContentGenders(ctx); err != nil {
			t.Fatal(err)
		}
		var cutoff string
		if err := db.sql.QueryRowContext(ctx, `SELECT swept_until FROM content_category_expiry_sweeps`).Scan(&cutoff); err != nil {
			t.Fatal(err)
		}
		return cutoff
	}
	first := sweep(start)
	for _, elapsed := range []time.Duration{time.Second, time.Minute, 179 * time.Second} {
		if got := sweep(start.Add(elapsed)); got != first {
			t.Fatalf("after %v: sweep moved from %s to %s", elapsed, first, got)
		}
	}
	if got := sweep(start.Add(3 * time.Minute)); got != "2026-05-19T12:03:00" {
		t.Fatalf("sweep after three minutes = %s", got)
	}
}

// The directory pages over snapshots keyed by the catalog generation, so a
// refresh that changes a stored value (a gender, a scene's categories or formats, a membership)
// advances it, even when no catalog write did (a claim that expired, a presentation's format
// written directly). A refresh that changes nothing leaves it, so a drained queue does not churn
// every cached directory page.
func TestARefreshThatChangesStoredValuesAdvancesTheCatalogGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	accepted := time.Now().UTC()
	tmdb, err := fixture.database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: fixture.library.ID,
		Key: "tmdb", Name: "TMDB", Version: "v3", Adapter: MetadataProviderAdapterTMDB,
		ContentProfile: MetadataContentProfileGeneral, Endpoint: "https://api.themoviedb.org/3",
		SecretReference: "VELVET_METADATA_TMDB_TOKEN", AllowedFields: []string{"external_alias", "name", "gender"},
		RequestBudget: 20, TermsAcceptedAt: &accepted})
	if err != nil {
		t.Fatal(err)
	}
	performer := fixture.entity(CatalogEntityPerformer, "Expiring")
	if _, err := fixture.database.AccumulateMetadataClaims(ctx, tmdb.ID, performer.ID, []ProviderMetadataClaim{{
		Field: "gender", ValueJSON: json.RawMessage(`"FEMALE"`), EvidenceJSON: json.RawMessage(`{}`), Confidence: 1,
		Authority: 100, ObservedAt: time.Now().UTC().AddDate(0, -5, -27)}}); err != nil {
		t.Fatal(err)
	}
	solo := fixture.scene("solo", performer)
	fixture.refresh()
	generation := func() int64 {
		t.Helper()
		value, err := fixture.database.CatalogChangeGeneration(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}

	settled := generation()
	fixture.refresh()
	if got := generation(); got != settled {
		t.Fatalf("a refresh with nothing queued moved the generation from %d to %d", settled, got)
	}

	// The claim expires with no write: the gender, the scene and the membership change.
	later := time.Now().UTC().AddDate(0, 0, 7)
	fixture.database.claimClock = func() time.Time { return later }
	if got := fixture.member(performer, contentcategory.Gay, ""); got != 0 {
		t.Fatalf("the expired solo performer's gay scenes = %d, want 0", got)
	}
	expired := generation()
	if expired <= settled {
		t.Fatalf("the refresh after the claim expired left the generation at %d", expired)
	}

	// A presentation's format written directly: the scene's formats and the membership change.
	fixture.run(`UPDATE presentations SET projection='equirectangular',stereo_layout='side_by_side'
		WHERE id=?`, solo.Editions[0].Presentations[0].Presentation.ID)
	if got := fixture.member(performer, contentcategory.Straight, "vr"); got != 1 {
		t.Fatalf("the performer's straight VR scenes = %d, want 1", got)
	}
	if got := generation(); got <= expired {
		t.Fatalf("the refresh after the format change left the generation at %d", got)
	}
}

// The backfill fills the membership table and rewrites every scene's stored values in
// one drain, and until PostgreSQL's statistics see them the performer directory plans a
// sequential scan (47 ms instead of 1 ms at a large library's scale). So once the queues are empty after
// a large drain, the refresh analyzes the tables it wrote; a small drain leaves that to
// autovacuum.
func TestALargeDrainAnalyzesTheTablesItWrote(t *testing.T) {
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	analyzed := func() int64 {
		t.Helper()
		var count int64
		if err := fixture.database.sql.QueryRowContext(ctx, `SELECT COALESCE(SUM(analyze_count),0)
			FROM pg_stat_user_tables WHERE relname IN ('performer_content_memberships','scenes')`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	// Building the search indexes analyzed scenes; the fixture waited for that.
	before := analyzed()
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	fixture.scene("first", woman)
	fixture.refresh()
	if got := analyzed() - before; got != 0 {
		t.Fatalf("a small drain analyzed %d times; it is autovacuum's", got)
	}
	previous := contentCategoryAnalyzeChurn
	contentCategoryAnalyzeChurn = 10
	t.Cleanup(func() { contentCategoryAnalyzeChurn = previous })
	for index := 0; index < 4; index++ {
		fixture.scene(fmt.Sprintf("more %d", index), woman)
	}
	fixture.refresh()
	if got := analyzed() - before; got != 2 {
		t.Fatalf("after a drain past the bound the two tables were analyzed %d times, want 2", got)
	}
}

// refreshEveryContentCategory queues every scene and performer and drains the queues: for a
// fixture written with triggers off (session_replication_role = replica), whose writes queued
// nothing.
func refreshEveryContentCategory(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := database.enqueueContentCategoryBackfillTx(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatal(err)
	}
}
