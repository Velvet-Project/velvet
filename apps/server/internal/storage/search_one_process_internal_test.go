package storage

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/jackc/pgx/v5"
)

// suggestedKinds are what clients ask for while someone types.
var suggestedKinds = []DiscoveryKind{DiscoveryTag, DiscoveryScene, DiscoveryPerformer, DiscoveryStudio}

// Only a text search of scenes alone runs in one process from the start. Any other, suggestions among them, may use
// workers without a shared hash table.
func TestOnlySceneSearchesRunInOneProcess(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	const target = "00000000-0000-4000-8000-0000000000a1"
	fixture.scene(target, "Harbor dawn")
	fixture.documents()
	database, trace := tracedDatabase(t, fixture.database)
	scenes, suggested := []DiscoveryKind{DiscoveryScene}, suggestedKinds
	for name, test := range map[string]struct {
		alone  bool
		params SearchCatalogParams
	}{
		"scenes":                      {true, SearchCatalogParams{Query: "harbor", Kinds: scenes}},
		"one letter":                  {true, SearchCatalogParams{Query: "h", Kinds: scenes}},
		"two words":                   {true, SearchCatalogParams{Query: "harbor dawn", Kinds: scenes}},
		"by name":                     {true, SearchCatalogParams{Query: "harbor", Kinds: scenes, Sort: "name"}},
		"title starts with":           {true, SearchCatalogParams{Query: "harbor", Kinds: scenes, QueryMode: "prefix"}},
		"in a category":               {true, SearchCatalogParams{Query: "harbor", Kinds: scenes, Category: contentcategory.Straight}},
		"without a blocked tag":       {true, SearchCatalogParams{Query: "harbor", Kinds: scenes, ExcludeTagIDs: []string{"tag-1"}}},
		"without a blocked scene":     {true, SearchCatalogParams{Query: "harbor", Kinds: scenes, ExcludeSceneIDs: []string{"scene-1"}}},
		"without a blocked performer": {true, SearchCatalogParams{Query: "harbor", Kinds: scenes, ExcludePerformerIDs: []string{"performer-1"}}},
		"suggestions":                 {false, SearchCatalogParams{Query: "harbor", Kinds: suggested, PerKindLimit: 6}},
		"all kinds":                   {false, SearchCatalogParams{Query: "harbor"}},
		"a few of all kinds":          {false, SearchCatalogParams{Query: "harbor", PerKindLimit: 6}},
		"the suggested kinds in full": {false, SearchCatalogParams{Query: "harbor", Kinds: suggested}},
		"scenes and performers":       {false, SearchCatalogParams{Query: "harbor", Kinds: suggested[1:3], PerKindLimit: 6}},
		"scenes and performers, all":  {false, SearchCatalogParams{Query: "harbor", Kinds: suggested[1:3]}},
		"markers and scenes":          {false, SearchCatalogParams{Query: "harbor", Kinds: []DiscoveryKind{DiscoveryMarker, DiscoveryScene}}},
		"performers":                  {false, SearchCatalogParams{Query: "harbor", Kinds: suggested[2:3]}},
		"one scene with a word":       {false, SearchCatalogParams{Query: "harbor", TargetID: target, Kinds: scenes}},
		"all scenes":                  {false, SearchCatalogParams{Kinds: scenes}},
	} {
		trace.statements = nil
		params := test.params
		params.LibraryID, params.Limit = defaultLibraryID, 24
		if _, err := database.SearchCatalog(fixture.ctx, params); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		sent := func(setting string) bool {
			return slices.ContainsFunc(trace.statements, func(statement pgx.TraceQueryStartData) bool { return statement.SQL == setting })
		}
		if alone := sent(sceneFilterSettingsSQL); alone != test.alone {
			t.Errorf("%s: in one process %v, want %v", name, alone, test.alone)
		}
		if workers := sent("SET LOCAL enable_parallel_hash = off"); workers != (params.Query != "" && !test.alone) {
			t.Errorf("%s: workers without a shared hash table %v", name, workers)
		}
	}
}

// A scene search never uses a plan for any word, suggestions still do. Neither leaves a setting behind, and both are
// repeated once, only once, should they run out of shared memory.
func TestSceneSearchesArePlannedForTheirWords(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		remembered int64 // Of seven searches, those by a plan for any word.
		params     SearchCatalogParams
	}{
		"scenes":      {0, SearchCatalogParams{Kinds: []DiscoveryKind{DiscoveryScene}, Limit: 10}},
		"suggestions": {7, SearchCatalogParams{Kinds: suggestedKinds, PerKindLimit: 6, Limit: 24}},
	} {
		t.Run(name, func(t *testing.T) {
			params := test.params
			fixture := newSearchInternalFixture(t)
			fixture.scene("scene-a", "Harbor dawn")
			fixture.documents()
			fixture.database.sql.SetMaxOpenConns(1)
			fixture.run("SET max_parallel_workers_per_gather = 2")
			fixture.run("SET plan_cache_mode = force_generic_plan")
			ctx, cancel := context.WithTimeout(fixture.ctx, 20*time.Second)
			defer cancel()
			params.LibraryID, params.Query, params.Category = defaultLibraryID, "harbor", contentcategory.All
			search := func() error {
				t.Helper()
				page, err := fixture.database.SearchCatalog(ctx, params)
				if err == nil && (len(page.Items) != 1 || page.Items[0].ID != "scene-a") {
					t.Fatalf("found %+v", page.Items)
				}
				return err
			}
			for range 7 {
				if err := search(); err != nil {
					t.Fatal(err)
				}
			}
			searches := 0
			for statement, generic := range preparedPlans(t, ctx, fixture.database) {
				if strings.Contains(statement, "'scene' AS kind") {
					searches++
					if generic != test.remembered {
						t.Errorf("%d searches used a plan for any word, want %d", generic, test.remembered)
					}
				}
			}
			if searches != 1 {
				t.Errorf("%d search statements seen, want 1", searches)
			}
			var workers, mode string
			if err := fixture.database.sql.QueryRowContext(ctx, `SELECT current_setting('max_parallel_workers_per_gather'),current_setting('plan_cache_mode')`).
				Scan(&workers, &mode); err != nil || workers != "2" || mode != "force_generic_plan" {
				t.Errorf("after the searches: workers %s, plans %s, %v", workers, mode, err)
			}
			// The first try fails, then both.
			fixture.run("CREATE TEMP SEQUENCE tries")
			fixture.run("CREATE TEMP TABLE fails AS SELECT 1 AS until")
			fixture.run(`CREATE FUNCTION pg_temp.shared_memory() RETURNS boolean LANGUAGE plpgsql AS $$
				BEGIN
					IF nextval('pg_temp.tries') <= (SELECT until FROM pg_temp.fails) THEN
						RAISE EXCEPTION USING ERRCODE = '53100', MESSAGE = 'could not resize shared memory segment';
					END IF;
					RETURN TRUE;
				END $$`)
			fixture.run(`CREATE TEMP VIEW scene_search_documents AS SELECT * FROM public.scene_search_documents WHERE pg_temp.shared_memory()`)
			if err := search(); err != nil {
				t.Fatalf("not repeated: %v", err)
			}
			fixture.run("UPDATE pg_temp.fails SET until = 1000")
			fixture.run("ALTER SEQUENCE pg_temp.tries RESTART")
			if err := search(); err == nil || !strings.Contains(err.Error(), "shared memory segment") {
				t.Fatalf("the second failure was not returned: %v", err)
			}
			var tries int
			if err := fixture.database.sql.QueryRowContext(ctx, "SELECT last_value FROM pg_temp.tries").Scan(&tries); err != nil || tries != 2 {
				t.Errorf("tried %d times, want 2, %v", tries, err)
			}
		})
	}
}

// Later pages run like the first, by score and by name.
func TestLaterPagesOfASceneSearchRunInOneProcess(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	want := []string{"scene-a", "scene-b", "scene-c"}
	for index, id := range want {
		fixture.scene(id, "Harbor "+[]string{"dawn", "dusk", "night"}[index])
	}
	fixture.documents()
	fixture.database.sql.SetMaxOpenConns(1)
	fixture.run("SET max_parallel_workers_per_gather = 2")
	// A page read any other way finds nothing.
	fixture.run(`CREATE TEMP VIEW scenes AS SELECT * FROM public.scenes WHERE current_setting('max_parallel_workers_per_gather') = '0'
		AND current_setting('plan_cache_mode') = 'force_custom_plan'`)
	ctx, cancel := context.WithTimeout(fixture.ctx, 20*time.Second)
	defer cancel()
	for _, sort := range []string{DiscoverySortRelevance, "name"} {
		params := SearchCatalogParams{LibraryID: defaultLibraryID, Query: "harbor", Kinds: []DiscoveryKind{DiscoveryScene}, Sort: sort, Limit: 1,
			Category: contentcategory.All}
		found := []string{}
		for more := true; more && len(found) < 4; {
			page, err := fixture.database.SearchCatalog(ctx, params)
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Items) == 0 {
				break
			}
			last := page.Items[len(page.Items)-1]
			found, more = append(found, last.ID), page.HasMore
			params.HasCursor, params.AfterScore, params.AfterValue, params.AfterKind, params.AfterID = true, last.Score, last.SortValue, last.Kind, last.ID
		}
		if !slices.Equal(found, want) {
			t.Errorf("by %s: pages %v, want %v", sort, found, want)
		}
	}
}

// Neither a canceled nor a failed search leaves its settings on the connection.
func TestStoppedSearchesLeaveNoSetting(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Harbor dawn")
	fixture.documents()
	fixture.database.sql.SetMaxOpenConns(1)
	fixture.run("SET max_parallel_workers_per_gather = 2")
	fixture.run("SET plan_cache_mode = force_generic_plan")
	// Raised by the server, so that the connection lives on.
	for state, text := range map[string]string{"57014": "test search canceled", "22012": "test search failed"} {
		fixture.run(`CREATE OR REPLACE FUNCTION pg_temp.stop_search() RETURNS boolean LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION USING ERRCODE = '` + state + `', MESSAGE = '` + text + `'; END $$`)
		fixture.run(`CREATE OR REPLACE TEMP VIEW scene_search_documents AS SELECT * FROM public.scene_search_documents WHERE pg_temp.stop_search()`)
		for name, params := range map[string]SearchCatalogParams{
			"scenes":      {Kinds: []DiscoveryKind{DiscoveryScene}, Limit: 10},
			"suggestions": {Kinds: suggestedKinds, PerKindLimit: 6, Limit: 24},
		} {
			params.LibraryID, params.Query, params.Category = defaultLibraryID, "harbor", contentcategory.All
			ctx, cancel := context.WithTimeout(fixture.ctx, 20*time.Second)
			if _, err := fixture.database.SearchCatalog(ctx, params); err == nil || !strings.Contains(err.Error(), text) {
				t.Fatalf("%s: got %v, want %q", name, err, text)
			}
			var workers, mode, view string
			err := fixture.database.sql.QueryRowContext(ctx, `SELECT current_setting('max_parallel_workers_per_gather'),current_setting('plan_cache_mode'),
				COALESCE(to_regclass('pg_temp.scene_search_documents')::text,'')`).Scan(&workers, &mode, &view)
			cancel()
			if err != nil || workers != "2" || mode != "force_generic_plan" || view == "" {
				t.Errorf("%s, %s: workers %s, plans %s, same connection %v, %v", name, text, workers, mode, view != "", err)
			}
		}
	}
}
