package storage

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// walkWatchedScenes reads a whole list page by page and checks that its total never moves.
func walkWatchedScenes(t *testing.T, db *Database, params ListScenesPageParams) ([]string, int64) {
	t.Helper()
	ids, total := []string{}, int64(-1)
	for range 100 {
		page, err := db.ListScenesPage(t.Context(), params)
		if err != nil {
			t.Fatal(err)
		}
		if total >= 0 && page.Total != total {
			t.Fatalf("the total moved from %d to %d", total, page.Total)
		}
		total = page.Total
		read := make([]string, len(page.Items))
		for index, item := range page.Items {
			read[index] = item.ID
		}
		edge, key := Scene{}, page.LastSortValue
		if len(page.Items) > 0 {
			edge = page.Items[len(page.Items)-1]
		}
		if params.Before {
			ids = append(read, ids...)
			if len(page.Items) > 0 {
				edge, key = page.Items[0], page.FirstSortValue
			}
		} else {
			ids = append(ids, read...)
		}
		if !page.HasMore {
			return ids, total
		}
		params.AfterID = edge.ID
		switch params.Sort {
		case "title", SceneSortReleaseDate:
			params.AfterValue = key
		case "updated_at":
			params.AfterValue = formatTime(edge.UpdatedAt)
		case "duration":
			params.AfterValue = strconv.FormatInt(edge.DurationMS, 10)
		default:
			params.AfterValue = formatTime(edge.CreatedAt)
		}
	}
	t.Fatal("the list has no end")
	return nil, 0
}

func TestListsWithoutWatchedScenesMatchPlainFiltering(t *testing.T) {
	t.Parallel()
	fixture := newLengthFixture(t)
	fixture.seed(280)
	db := fixture.db
	// Two files in three are there, and one in three stands upright.
	fixture.run(`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,updated_at)
		SELECT 'l'||r.id,s.library_id,'source',r.blob_id,r.id||'.mp4',lpad(right(r.id,4),64,left(r.id,1)),1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'
		FROM renditions r JOIN presentations p ON p.id=r.presentation_id JOIN editions e ON e.id=p.edition_id JOIN scenes s ON s.id=e.scene_id WHERE right(r.id,4)::int%3<>0`)
	fixture.run(`UPDATE renditions SET width=1080,height=1920 WHERE right(id,4)::int%3=1`)
	all, _ := walkWatchedScenes(t, db, ListScenesPageParams{LibraryID: defaultLibraryID, Limit: 200, Sort: "created_at", Direction: "desc"})
	every := func(step, from int) (ids []string) {
		for index := from; index < len(all); index += step {
			ids = append(ids, all[index])
		}
		return ids
	}
	sets := map[string][]string{
		"the newest":         all[:60],
		"a third, twice":     append(every(3, 1), every(3, 1)...),
		"all":                all,
		"before a merge":     {"s0008"},
		"unknown and merged": {"gone", "s0008", all[5]},
	}
	shorter := int64(2_400_000)
	walks := 0
	for _, kind := range []string{"scene", "film", "", "unclassified"} {
		for _, sort := range []string{"created_at", "updated_at", "title", "duration", SceneSortReleaseDate} {
			for _, direction := range []string{"desc", "asc"} {
				for filter, change := range map[string]func(*ListScenesPageParams){
					"none": func(*ListScenesPageParams) {},
					"tag":  func(params *ListScenesPageParams) { params.TagIDs = []string{"tag"} },
					// Blocks and watched marks together, each with an ID from before a merge.
					"blocked tag and scenes": func(params *ListScenesPageParams) {
						params.ExcludeTagIDs, params.ExcludeSceneIDs = []string{"tag"}, append([]string{"s0008"}, all[60:75]...)
					},
					"upright": func(params *ListScenesPageParams) { params.Portrait = true },
					"blocked": func(params *ListScenesPageParams) { params.ExcludeSceneIDs, params.DurationMaxMS = all[2:9], &shorter },
				} {
					params := ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: kind, Sort: sort, Direction: direction, Limit: 200}
					change(&params)
					if params.Portrait && kind != "scene" {
						continue // Only scenes are listed as vertical videos.
					}
					plain, _ := walkWatchedScenes(t, db, params)
					if len(plain) == 0 {
						t.Fatalf("%q %s: nothing to compare", kind, filter)
					}
					for name, marks := range sets {
						hidden := marks
						if slices.Contains(marks, "s0008") {
							hidden = append(slices.Clone(marks), "s0009")
						}
						want := slices.DeleteFunc(slices.Clone(plain), func(id string) bool { return slices.Contains(hidden, id) })
						given := params
						given.WatchedSceneIDs, given.Limit = marks, 60
						before := slices.Clone(marks)
						got, total := walkWatchedScenes(t, db, given)
						if walks++; !slices.Equal(got, want) || total != int64(len(want)) {
							t.Fatalf("%q by %s %s, %s, watched %s: %d scenes and a total of %d, want %d", kind, sort, direction, filter, name, len(got), total, len(want))
						}
						if !slices.Equal(before, marks) {
							t.Fatal("the list changed marks another request may share")
						}
					}
				}
			}
		}
	}
	// Backward and with blocks, from a scene that has become watched since its page was shown.
	params := ListScenesPageParams{LibraryID: defaultLibraryID, Sort: "created_at", Direction: "desc", Limit: 25, ExcludeSceneIDs: all[30:41]}
	last, err := db.ListScenesPage(t.Context(), ListScenesPageParams{LibraryID: defaultLibraryID, Sort: "created_at", Direction: "asc", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	marks := append(every(4, 0), last.Items[0].ID)
	params.Before, params.AfterID, params.AfterValue, params.WatchedSceneIDs = true, last.Items[0].ID, formatTime(last.Items[0].CreatedAt), marks
	got, total := walkWatchedScenes(t, db, params)
	want := slices.DeleteFunc(slices.Clone(all), func(id string) bool { return slices.Contains(marks, id) || slices.Contains(all[30:41], id) })
	if !slices.Equal(got, want) || total != int64(len(want)) {
		t.Fatalf("backward: %d scenes and a total of %d, want %d", len(got), total, len(want))
	}
	t.Logf("%d lists agree with plain filtering", walks)
}

type guardTrace struct {
	statements []string
	pids       []uint32
}

func (trace *guardTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	trace.statements, trace.pids = append(trace.statements, data.SQL), append(trace.pids, conn.PgConn().PID())
	return ctx
}
func (*guardTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// Every statement with marks runs in a transaction that has set both settings first, and a list
// without marks sets neither.
func TestEveryListWithWatchedScenesSetsBothGuards(t *testing.T) {
	fixture := newLengthFixture(t)
	fixture.seed(60)
	db := fixture.db
	config, err := pgx.ParseConfig(db.dsn)
	if err != nil {
		t.Fatal(err)
	}
	trace := &guardTrace{}
	config.Tracer = trace
	plain := db.sql
	db.sql = stdlib.OpenDB(*config)
	t.Cleanup(func() { _ = db.sql.Close(); db.sql = plain })
	for _, kind := range []string{"scene", "film", "", "unclassified"} {
		for _, change := range []func(*ListScenesPageParams){
			func(*ListScenesPageParams) {},
			func(params *ListScenesPageParams) { params.TagIDs = []string{"tag"} },
			func(params *ListScenesPageParams) {
				params.ExcludeTagIDs, params.ExcludeSceneIDs = []string{"tag"}, []string{"s0003", "s0008"}
			},
			func(params *ListScenesPageParams) { params.Sort = "duration" },
			func(params *ListScenesPageParams) { params.Sort = SceneSortReleaseDate },
			func(params *ListScenesPageParams) { params.Sort = "title" },
			func(params *ListScenesPageParams) { params.Portrait, params.ContentType = true, "scene" },
			func(params *ListScenesPageParams) { // The headset's short list, which has no content type.
				params.ContentType = ""
				params.AvailableOnly, params.PageCountOnly, params.LinksOnly = true, true, true
			},
		} {
			for _, marks := range [][]string{nil, {"s0001", "s0002"}} {
				trace.statements, trace.pids = nil, nil
				params := ListScenesPageParams{LibraryID: defaultLibraryID, Limit: 20, ContentType: kind, WatchedSceneIDs: marks}
				change(&params)
				if _, err := db.ListScenesPage(t.Context(), params); err != nil {
					t.Fatal(err)
				}
				guarded, hiding := map[uint32]bool{}, 0
				for index, statement := range trace.statements {
					switch pid := trace.pids[index]; {
					case statement == watchedSettingsSQL:
						guarded[pid] = true
					case strings.HasPrefix(strings.ToLower(statement), "commit"), strings.HasPrefix(strings.ToLower(statement), "rollback"):
						guarded[pid] = false
					case statement == mergedMarksSQL, strings.Contains(statement, "NOT IN (SELECT unnest("):
						if hiding++; !guarded[pid] {
							t.Fatalf("%q: a statement with marks runs without its settings: %.200s", kind, statement)
						}
					}
				}
				if (hiding > 0) != (marks != nil) || marks == nil && slices.Contains(trace.statements, watchedSettingsSQL) {
					t.Fatalf("%q with %d marks: %d statements carry them", kind, len(marks), hiding)
				}
			}
		}
	}
}

// The settings are what keeps a list fast on a server with little working memory, or one that reuses
// plans. Each guard is removed once to show that this test would notice.
func TestWatchedScenesAreAlwaysHashed(t *testing.T) {
	fixture := newLengthFixture(t)
	fixture.seed(60)
	marks := make(watchedScenes, 45000)
	for index := range marks {
		marks[index] = fmt.Sprintf("%08x-0000-4000-8000-000000000000", index)
	}
	condition, args := marks.condition("scene")
	explain := func(settings func(*sql.Tx)) (string, string) {
		t.Helper()
		tx, err := fixture.db.sql.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		if _, err := tx.ExecContext(t.Context(), `SET LOCAL work_mem = '64kB'; SET LOCAL plan_cache_mode = force_generic_plan`); err != nil {
			t.Fatal(err)
		}
		settings(tx)
		rows, err := tx.QueryContext(t.Context(), fixture.db.bind(`EXPLAIN SELECT COUNT(*) FROM scenes scene WHERE TRUE`+condition), args...)
		if err != nil {
			t.Fatal(err)
		}
		plan := []string{}
		for rows.Next() {
			var line string
			if err := rows.Scan(&line); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, line)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		_ = rows.Close()
		var mode string
		if err := tx.QueryRowContext(t.Context(), `SHOW plan_cache_mode`).Scan(&mode); err != nil {
			t.Fatal(err)
		}
		return strings.Join(plan, "\n"), mode
	}
	plan, mode := explain(func(tx *sql.Tx) {
		if err := marks.settings(t.Context(), tx); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(plan, "hashed SubPlan") || mode != "force_custom_plan" {
		t.Fatalf("marks are compared one by one, or the plan is reused (%s):\n%s", mode, plan)
	}
	unguarded, _ := explain(func(tx *sql.Tx) {
		if _, err := tx.ExecContext(t.Context(), `SET LOCAL plan_cache_mode = force_custom_plan`); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(unguarded, "hashed SubPlan") {
		t.Fatalf("this test no longer shows what the working memory is for:\n%s", unguarded)
	}
	// An operator's larger setting stays.
	tx, err := fixture.db.sql.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(t.Context(), `SET LOCAL work_mem = '64MB'`); err != nil {
		t.Fatal(err)
	}
	if err := marks.settings(t.Context(), tx); err != nil {
		t.Fatal(err)
	}
	var memory string
	if err := tx.QueryRowContext(t.Context(), `SHOW work_mem`).Scan(&memory); err != nil || memory != "64MB" {
		t.Fatal(memory, err)
	}
}

func TestSceneIDsOfAMergedScene(t *testing.T) {
	fixture := newLengthFixture(t)
	fixture.seed(20)
	for id, want := range map[string][]string{"s0008": {"s0008", "s0009"}, "s0009": {"s0008", "s0009"}, "s0001": {"s0001"}, "gone": {"gone"}} {
		if ids, err := fixture.db.SceneIDsOf(t.Context(), id); err != nil || !slices.Equal(ids, want) {
			t.Fatal(id, ids, err)
		}
	}
}

func TestSceneLengthOfAMergedScene(t *testing.T) {
	fixture := newLengthFixture(t)
	fixture.seed(20)
	length := func(id string) time.Duration {
		t.Helper()
		length, err := fixture.db.SceneLength(t.Context(), id)
		if err != nil {
			t.Fatal(id, err)
		}
		return length
	}
	if length("s0008") <= 0 || length("s0009") != length("s0008") || length("gone") != 0 {
		t.Fatal(length("s0008"), length("s0009"), length("gone"))
	}
}

func TestOnlyTheSimpleProtocolPutsValuesIntoStatements(t *testing.T) {
	dsn := testDSN(t)
	for mode, want := range map[string]bool{"": true, "exec": true, "cache_describe": true, "simple_protocol": false} {
		given := dsn
		if mode != "" {
			given += "&default_query_exec_mode=" + mode
		}
		db, err := openDatabase(t.Context(), Config{DSN: given})
		if err != nil {
			t.Fatal(mode, err)
		}
		if got := db.KeepsValuesOutOfStatements(); got != want {
			t.Errorf("%q: %t", mode, got)
		}
		_ = db.Close()
	}
}

// A page looks at its next few scenes for blocks one by one, and joins everything blocked when that is not enough. Those
// few must be unwatched ones: someone who has watched the newest scenes would otherwise need the join on every page.
func TestWatchedScenesStayOutBeforeTheBlocks(t *testing.T) {
	fixture := newLengthFixture(t)
	fixture.seed(280)
	db, ctx := fixture.db, t.Context()
	traced, trace := tracedDatabase(t, db)
	for _, sort := range []string{"created_at", "updated_at", "title", "duration", SceneSortReleaseDate} {
		for _, kind := range []string{"", "scene"} {
			params := ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: kind, Sort: sort, Direction: "desc", Limit: 5}
			all, _ := walkWatchedScenes(t, db, ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: kind, Sort: sort, Direction: "desc", Limit: 200})
			for name, test := range map[string]struct {
				watched, blocked int
				joins            bool
			}{"behind many watched scenes": {watched: 60, blocked: 1}, "and a run of blocked ones": {watched: 60, blocked: 40, joins: true}} {
				params.WatchedSceneIDs, params.ExcludeSceneIDs = all[:test.watched], all[test.watched:test.watched+test.blocked]
				trace.statements = nil
				page, err := traced.ListScenesPage(ctx, params)
				if err != nil {
					t.Fatal(err)
				}
				got := []string{}
				for _, item := range page.Items {
					got = append(got, item.ID)
				}
				if rest := all[test.watched+test.blocked:]; !slices.Equal(got, rest[:5]) || page.Total != int64(len(rest)) {
					t.Fatalf("%q by %s, %s: %v of %d, want %v of %d", kind, sort, name, got, page.Total, rest[:5], len(rest))
				}
				if kind == "" || sort != "created_at" {
					// The plan is the same question for every list; two of them answer it.
					if kind != "" || sort != "title" {
						continue
					}
				}
				carried := 0
				for _, statement := range slices.Clone(trace.statements) {
					marks := strings.Count(statement.SQL, "NOT IN (SELECT unnest(")
					if marks == 0 {
						continue
					}
					carried++
					lines, err := db.readIDs(ctx, db.sql, "EXPLAIN (ANALYZE, COSTS OFF, TIMING OFF, SUMMARY OFF) "+statement.SQL, statement.Args)
					if err != nil {
						t.Fatal(err)
					}
					plan := strings.Join(lines, "\n")
					if hashed := strings.Count(plan, "hashed SubPlan"); hashed < marks || !strings.Contains(plan, "Full Join") {
						t.Errorf("%q by %s, %s: %d of %d conditions are hashed, or the join is gone\n%s", kind, sort, name, hashed, marks, plan)
					}
					// An unused join still appears in the plan, but nothing blocked is read for it.
					if page := strings.Contains(statement.SQL, "hidden_run"); page && strings.Contains(plan, "ProjectSet (never executed)") == test.joins {
						t.Errorf("%q by %s, %s: everything blocked is read: want %t\n%s", kind, sort, name, test.joins, plan)
					}
				}
				if carried != 2 {
					t.Errorf("%q by %s, %s: %d statements carry the marks, want the total and the page", kind, sort, name, carried)
				}
			}
		}
	}
}
