package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// directoryLimitPerformer is one performer of the limited-directory fixture.
// Names, creation times, scene counts and birth dates each order the
// performers differently, so a sort that fell back to another order fails.
type directoryLimitPerformer struct {
	id, name     string
	createdMin   int // minutes after the fixture's base time
	flat, vr     int // scenes with only a flat or only a VR presentation
	birth        string
	gender       string
	galleryImage string
}

var directoryLimitPerformers = []directoryLimitPerformer{
	{"pa", "Alpha", 5, 0, 0, "1990-01-01", "FEMALE", ""},
	{"pb", "Bravo", 2, 3, 0, "", "FEMALE", "image-b"},
	{"pc", "Charlie", 8, 1, 1, "1985-06-01", "TRANSGENDER_FEMALE", "image-c"},
	{"pd", "Delta", 1, 0, 2, "2000-01-01", "MALE", ""},
	{"pe", "Echo", 7, 2, 0, "1995-01-01", "FEMALE", "image-e"},
	{"pf", "Foxtrot", 3, 0, 0, "1980-01-01", "", ""},
	{"pg", "Golf", 6, 1, 1, "", "TRANSGENDER_MALE", ""},
	{"pc2", "Hotel", 4, 2, 0, "1975-01-01", "FEMALE", ""},
}

func loadDirectoryLimitFixture(t *testing.T, ctx context.Context, database *Database) {
	t.Helper()
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: defaultLibraryID, Key: "profiles", Name: "Profiles", Version: "1",
		AllowedFields: []string{"gender", "birth_date"},
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `SET LOCAL session_replication_role = replica`); err != nil {
		t.Fatal(err)
	}
	put := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, database.bind(query), args...); err != nil {
			t.Fatalf("%s: %v", query[:min(len(query), 60)], err)
		}
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	scene := 0
	for _, performer := range directoryLimitPerformers {
		created := formatTime(base.Add(time.Duration(performer.createdMin) * time.Minute))
		put(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
			VALUES (?,?,'performer',?,?,'',?,?)`, performer.id, defaultLibraryID, performer.name,
			strings.ToLower(performer.name), created, created)
		for index := range performer.flat + performer.vr {
			scene++
			id := fmt.Sprintf("scene-%03d", scene)
			projection := "rectilinear"
			if index >= performer.flat {
				projection = "equirectangular_180"
			}
			put(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`,
				id, defaultLibraryID, id, created, created)
			put(`INSERT INTO editions (id,scene_id,position,name,created_at) VALUES (?,?,0,'',?)`, "e"+id, id, created)
			put(`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,eye_order,lens_profile,flat_view_mode,created_at)
				VALUES (?,?,0,'video',?,0,0,'mono','','','',?)`, "q"+id, "e"+id, projection, created)
			put(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,0)`, id, performer.id)
		}
		if performer.galleryImage != "" {
			put(`INSERT INTO gallery_catalog_entities (gallery_id,entity_id) VALUES (?,?)`, "g"+performer.id, performer.id)
			put(`INSERT INTO gallery_items (gallery_id,image_id,position) VALUES (?,?,0)`, "g"+performer.id, performer.galleryImage)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, performer := range directoryLimitPerformers {
		claims := []ProviderMetadataClaim{}
		for field, value := range map[string]string{"gender": performer.gender, "birth_date": performer.birth} {
			if value == "" {
				continue
			}
			encoded, _ := json.Marshal(value)
			claims = append(claims, ProviderMetadataClaim{Field: field, ValueJSON: encoded,
				EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 100, ObservedAt: time.Now().UTC()})
		}
		if len(claims) == 0 {
			continue
		}
		if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, performer.id, claims); err != nil {
			t.Fatal(err)
		}
	}
	// The rows above were written with triggers off, so their stored categories are
	// computed here.
	refreshEveryContentCategory(t, ctx, database)
}

// TestEntityDirectoryLimit checks the limited directory read on
// both databases: every sort returns the expected first rows, the content
// category and the video filter apply before the limit, total stays the
// filtered count, and the returned rows carry their own scene counts and
// artwork.
func TestEntityDirectoryLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	loadDirectoryLimitFixture(t, ctx, database)
	read := func(filters EntityDirectoryFilters) CatalogEntityDirectoryPage {
		t.Helper()
		page, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatalf("%+v: %v", filters, err)
		}
		return page
	}
	ids := func(page CatalogEntityDirectoryPage) []string {
		values := []string{}
		for _, entity := range page.Items {
			values = append(values, entity.ID)
		}
		return values
	}

	// Straight (rule v2) lists the performers with a Straight scene: every scene here
	// is solo, so the women and the man with scenes (Bravo, Delta, Echo and Hotel). Charlie and Golf
	// are trans; Alpha and Foxtrot have no scene. Four performers, in a different order for every
	// sort.
	for _, tc := range []struct {
		sort, direction string
		want            []string
	}{
		{"name", "asc", []string{"pb", "pd", "pe"}},
		{"name", "desc", []string{"pc2", "pe", "pd"}},
		{"created_at", "asc", []string{"pd", "pb", "pc2"}},
		{"created_at", "desc", []string{"pe", "pc2", "pb"}},
		// Ties break by name, then ID, in either direction. Hotel's ID (pc2)
		// sorts before Delta's and Echo's, so an ID tie-break fails here.
		{"sceneCount", "desc", []string{"pb", "pd", "pe"}},
		{"sceneCount", "asc", []string{"pd", "pe", "pc2"}},
		// A missing birth date resolves to null, after every date ascending.
		{"birth_date", "asc", []string{"pc2", "pe", "pd"}},
		{"birth_date", "desc", []string{"pb", "pd", "pe"}},
	} {
		filters := EntityDirectoryFilters{Sort: tc.sort, Direction: tc.direction, Category: contentcategory.Straight}
		whole := read(filters)
		filters.Limit = 3
		page := read(filters)
		if got := ids(page); !slices.Equal(got, tc.want) || page.Total != 4 {
			t.Fatalf("%s %s limit 3 = %v total %d, want %v total 4", tc.sort, tc.direction, got, page.Total, tc.want)
		}
		if whole.Total != 4 || !slices.Equal(ids(whole)[:3], tc.want) {
			t.Fatalf("%s %s whole directory = %v total %d", tc.sort, tc.direction, ids(whole), whole.Total)
		}
	}

	// Only the returned rows are hydrated, each with its own values: under a category, its count of
	// scenes the category lists.
	page := read(EntityDirectoryFilters{Sort: "created_at", Direction: "desc", Category: contentcategory.Straight, Limit: 3})
	for index, want := range []struct {
		id         string
		sceneCount int64
		image      string
	}{{"pe", 2, "image-e"}, {"pc2", 2, ""}, {"pb", 3, "image-b"}} {
		got := page.Items[index]
		if got.ID != want.id || got.SceneCount != want.sceneCount || got.SourceImageID != want.image || got.ArtworkState != "missing" {
			t.Fatalf("hydrated row %d = %+v, want %+v", index, got, want)
		}
	}

	// The video filter matches before the limit: Alpha and Bravo come
	// first by name but have no VR scene.
	for _, tc := range []struct {
		filters EntityDirectoryFilters
		want    []string
		counts  []int64
		total   int64
	}{
		{EntityDirectoryFilters{Sort: "name", Direction: "asc", Video: "vr", Limit: 2}, []string{"pc", "pd"}, []int64{1, 2}, 3},
		{EntityDirectoryFilters{Sort: "sceneCount", Direction: "desc", Video: "vr", Limit: 2}, []string{"pd", "pc"}, []int64{2, 1}, 3},
		{EntityDirectoryFilters{Sort: "name", Direction: "asc", Video: "flat", Limit: 2}, []string{"pb", "pc"}, []int64{3, 1}, 5},
		{EntityDirectoryFilters{Sort: "name", Direction: "asc", Video: "vr", Category: contentcategory.Straight, Limit: 2}, []string{"pd"}, []int64{2}, 1},
	} {
		page := read(tc.filters)
		counts := []int64{}
		for _, entity := range page.Items {
			counts = append(counts, entity.SceneCount)
		}
		if !slices.Equal(ids(page), tc.want) || !slices.Equal(counts, tc.counts) || page.Total != tc.total {
			t.Fatalf("%+v = %v counts %v total %d, want %v %v total %d", tc.filters, ids(page), counts, page.Total,
				tc.want, tc.counts, tc.total)
		}
	}

	// Random: every row is in the filtered set, none twice, and over
	// several reads the page is not always the name-order prefix.
	straight := []string{"pb", "pd", "pe", "pc2"}
	reordered := false
	for range 10 {
		page := read(EntityDirectoryFilters{Sort: "random", Category: contentcategory.Straight, Limit: 3})
		got := ids(page)
		if len(got) != 3 || page.Total != 4 {
			t.Fatalf("random page = %v total %d", got, page.Total)
		}
		seen := map[string]bool{}
		for _, id := range got {
			if !slices.Contains(straight, id) || seen[id] {
				t.Fatalf("random page %v has %s outside the filtered set or twice", got, id)
			}
			seen[id] = true
		}
		if !slices.Equal(got, straight[:3]) {
			reordered = true
		}
	}
	if !reordered {
		t.Fatal("ten random pages were all the name-order prefix")
	}

	// A limit past the end returns everything; no limit is the whole
	// directory; a limit outside 1-500 is invalid.
	page = read(EntityDirectoryFilters{Sort: "name", Category: contentcategory.Straight, Limit: 500})
	if !slices.Equal(ids(page), straight) || page.Total != 4 {
		t.Fatalf("limit past the end = %v total %d", ids(page), page.Total)
	}
	page = read(EntityDirectoryFilters{})
	if len(page.Items) != len(directoryLimitPerformers) || page.Total != int64(len(directoryLimitPerformers)) {
		t.Fatalf("no limit = %v total %d", ids(page), page.Total)
	}
	for _, limit := range []int{-1, 501} {
		if _, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer,
			EntityDirectoryFilters{Limit: limit}); !errors.Is(err, ErrCatalogEntityInvalid) {
			t.Fatalf("limit %d: %v, want ErrCatalogEntityInvalid", limit, err)
		}
	}
}

// TestEntityDirectoryLimitPlanEvidence prints the PostgreSQL plan and timings
// of the home page's performer row on a 26,335-performer library:
// the whole directory under a content category, as the row read it before,
// against the newest 100 with the same category. It is evidence tooling and
// runs only when VELVET_PERF_PLANS=1.
func TestEntityDirectoryLimitPlanEvidence(t *testing.T) {
	t.Parallel()
	if os.Getenv("VELVET_PERF_PLANS") != "1" {
		t.Skip("set VELVET_PERF_PLANS=1 for the 26,335-performer directory plan fixture")
	}
	ctx := context.Background()
	database, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	provider, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{
		LibraryID: defaultLibraryID, Key: "profiles", Name: "Profiles", Version: "1", AllowedFields: []string{"gender"},
	})
	if err != nil {
		t.Fatal(err)
	}
	const performers, scenes = 26335, 120000
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{
		`SET LOCAL session_replication_role=replica`,
		// Creation times are shuffled against IDs and names; every 37th
		// performer is trans and every 5th has no gender claim.
		fmt.Sprintf(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
		SELECT 'performer-'||lpad(n::text,6,'0'),'%[1]s','performer','Performer '||n,'performer '||n,'',
		to_char(timestamp '2020-01-01' + ((n*7919)%%%[2]d) * interval '1 minute','YYYY-MM-DD"T"HH24:MI:SS"Z"'),
		'2026-01-01T00:00:00Z' FROM generate_series(0,%[2]d-1) n`, defaultLibraryID, performers),
		fmt.Sprintf(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at)
		SELECT 'claim-'||n,'performer-'||lpad(n::text,6,'0'),'gender',
		CASE WHEN n%%37=0 THEN '"TRANSGENDER_FEMALE"' WHEN n%%11=0 THEN '"MALE"' ELSE '"FEMALE"' END,
		'%[1]s','1','{}',1,100,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'
		FROM generate_series(0,%[2]d-1) n WHERE n%%5<>0`, provider.Key, performers),
		fmt.Sprintf(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		SELECT 'scene-'||n,'%s','Scene '||n,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(0,%d-1) n`,
			defaultLibraryID, scenes),
		fmt.Sprintf(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT 'scene-'||n,'performer-'||lpad(((n*31)%%%d)::text,6,'0'),0 FROM generate_series(0,%d-1) n`, performers, scenes),
		fmt.Sprintf(`INSERT INTO gallery_catalog_entities (gallery_id,entity_id)
		SELECT 'gallery-'||n,'performer-'||lpad(n::text,6,'0') FROM generate_series(0,%d-1) n WHERE n%%3=0`, performers),
		fmt.Sprintf(`INSERT INTO gallery_items (gallery_id,image_id,position)
		SELECT 'gallery-'||n,'image-'||n||'-'||i,i FROM generate_series(0,%d-1) n, generate_series(0,9) i WHERE n%%3=0`, performers),
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatalf("%s: %v", strings.TrimSpace(statement)[:min(len(strings.TrimSpace(statement)), 60)], err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	const samples = 7
	var before []CatalogEntity
	beforeCategory := medianDuration(t, samples, func() (err error) {
		before, err = database.ListCatalogEntityDirectoryFiltered(ctx, defaultLibraryID, CatalogEntityPerformer,
			EntityDirectoryFilters{Category: contentcategory.Straight})
		return err
	})
	beforeAll := medianDuration(t, samples, func() error {
		_, err := database.ListCatalogEntityDirectory(ctx, defaultLibraryID, CatalogEntityPerformer)
		return err
	})
	filters := EntityDirectoryFilters{Sort: "created_at", Direction: "desc", Category: contentcategory.Straight, Limit: 100}
	var after CatalogEntityDirectoryPage
	afterCategory := medianDuration(t, samples, func() (err error) {
		after, err = database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer, filters)
		return err
	})
	afterAll := medianDuration(t, samples, func() error {
		_, err := database.ListCatalogEntityDirectoryPage(ctx, defaultLibraryID, CatalogEntityPerformer,
			EntityDirectoryFilters{Sort: "created_at", Direction: "desc", Limit: 100})
		return err
	})
	if len(after.Items) != 100 || after.Total != int64(len(before)) {
		t.Fatalf("limited read = %d items, total %d; whole directory has %d", len(after.Items), after.Total, len(before))
	}
	query, countQuery, arguments, countArguments, err := database.entityDirectorySQL(defaultLibraryID, CatalogEntityPerformer, filters)
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	countOnly := medianDuration(t, samples, func() error {
		return database.sql.QueryRowContext(ctx, database.bind(countQuery), countArguments...).Scan(&total)
	})
	t.Logf("%d performers, %d with a gender claim, %d shown under straight", performers, performers-(performers+4)/5, len(before))
	t.Logf("before: whole directory category=straight median=%s (%d rows hydrated); no category median=%s",
		beforeCategory, len(before), beforeAll)
	t.Logf("after: created_at desc limit=100 category=straight median=%s (total %d, count alone %s); no category median=%s",
		afterCategory, after.Total, countOnly, afterAll)
	t.Logf("limited created_at query plan:\n%s", explainQuery(t, ctx, database, query, arguments...))
	t.Logf("count query plan:\n%s", explainQuery(t, ctx, database, countQuery, countArguments...))
}
