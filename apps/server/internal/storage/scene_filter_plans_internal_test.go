package storage

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// openSkewedScenes loads 200 default-library scenes where tag "common" is on 60%, "some" on 10%
// and "rare" on one, with a studio on a quarter of them. It returns the scenes newest first.
func openSkewedScenes(t *testing.T, ctx context.Context) (*Database, string, []string) {
	t.Helper()
	config := upgradeTestConfig(t)
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.AwaitSearchMatching(ctx); err != nil {
		t.Fatal(err)
	}
	loadQueryPlanFixture(t, ctx, database, 222, true)
	const stamp = "2026-01-01T00:00:00Z"
	for _, entity := range [][2]string{{"common", "tag"}, {"some", "tag"}, {"rare", "tag"}, {"studio", "studio"}} {
		if _, err := database.sql.ExecContext(ctx, `INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
			VALUES ($1,$2,$3,$1,$1,'',$4,$4)`, entity[0], defaultLibraryID, entity[1], stamp); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := database.sql.QueryContext(ctx, `SELECT id FROM scenes WHERE library_id=$1 ORDER BY created_at DESC,id DESC`, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	var scenes []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		scenes = append(scenes, id)
	}
	if err := rows.Err(); err != nil || len(scenes) != 200 {
		t.Fatalf("fixture has %d scenes, %v", len(scenes), err)
	}
	for index, id := range scenes {
		for entity, linked := range map[string]bool{"common": index%5 < 3, "some": index%10 == 0, "rare": index == 60, "studio": index%4 == 0} {
			if !linked {
				continue
			}
			if _, err := database.sql.ExecContext(ctx, `INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES ($1,$2,1)`, id, entity); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := database.sql.ExecContext(ctx, `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	return database, config.DSN, scenes
}

// walkScenes reads every page and checks each one's total.
func walkScenes(ctx context.Context, database *Database, params ListScenesPageParams) ([]string, int64, error) {
	var ids []string
	for first := int64(-1); ; {
		page, err := database.ListScenesPage(ctx, params)
		if err != nil {
			return nil, 0, err
		}
		if first < 0 {
			first = page.Total
		} else if page.Total != first && !params.PageCountOnly {
			return nil, 0, fmt.Errorf("total changed from %d to %d", first, page.Total)
		}
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		if !page.HasMore {
			return ids, first, nil
		}
		last := page.Items[len(page.Items)-1]
		params.AfterID = last.ID
		switch params.Sort {
		case "title", SceneSortReleaseDate:
			params.AfterValue = page.LastSortValue
		case "duration":
			params.AfterValue = fmt.Sprint(last.DurationMS)
		case "updated_at":
			params.AfterValue = formatTime(last.UpdatedAt)
		default:
			params.AfterValue = formatTime(last.CreatedAt)
		}
	}
}

func withDSNOption(t *testing.T, dsn, key, value string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := parsed.Query()
	query.Set(key, value)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

var skewedFilters = []struct {
	name   string
	params ListScenesPageParams
	keep   func(index int) bool
}{
	{"common tag", ListScenesPageParams{TagIDs: []string{"common"}}, func(i int) bool { return i%5 < 3 }},
	{"rare tag", ListScenesPageParams{TagIDs: []string{"rare"}}, func(i int) bool { return i == 60 }},
	{"unknown tag", ListScenesPageParams{TagIDs: []string{"absent"}}, func(int) bool { return false }},
	{"studio", ListScenesPageParams{StudioIDs: []string{"studio"}}, func(i int) bool { return i%4 == 0 }},
	{"any tag", ListScenesPageParams{AnyTagIDs: []string{"some", "rare"}}, func(i int) bool { return i%10 == 0 }},
	{"any studio", ListScenesPageParams{AnyStudioIDs: []string{"studio"}}, func(i int) bool { return i%4 == 0 }},
	{"tag and studio", ListScenesPageParams{TagIDs: []string{"common"}, StudioIDs: []string{"studio"}},
		func(i int) bool { return i%5 < 3 && i%4 == 0 }},
	{"tag without another", ListScenesPageParams{TagIDs: []string{"common"}, ExcludeTagIDs: []string{"some"}},
		func(i int) bool { return i%5 < 3 && i%10 != 0 }},
}

// Every page and count matches the fixture and a connection whose DSN picks another pgx mode, for
// each statement shape: stored members, classified, untyped and headset links.
func TestEntityFilteredScenePagesMatchEveryPlanMode(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, dsn, scenes := openSkewedScenes(t, ctx)
	others := map[string]*Database{}
	for name, option := range map[string][2]string{
		"exec": {"default_query_exec_mode", "exec"}, "no descriptions": {"description_cache_capacity", "0"},
	} {
		other, err := Open(ctx, Config{DSN: withDSNOption(t, dsn, option[0], option[1])})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = other.Close() })
		others[name] = other
	}
	for _, filter := range skewedFilters {
		var want []string
		for index, id := range scenes {
			if filter.keep(index) {
				want = append(want, id)
			}
		}
		for _, kind := range []string{"", "unclassified"} {
			for _, sort := range []string{"created_at", "updated_at", "title", "duration", SceneSortReleaseDate} {
				params := filter.params
				params.LibraryID, params.ContentType, params.Sort, params.Limit = defaultLibraryID, kind, sort, 37
				got, total, err := walkScenes(ctx, database, params)
				if err != nil {
					t.Fatalf("%s %q %s: %v", filter.name, kind, sort, err)
				}
				if total != int64(len(want)) {
					t.Errorf("%s %q %s: total %d, want %d", filter.name, kind, sort, total, len(want))
				}
				if sort == "created_at" && !slices.Equal(got, want) {
					t.Errorf("%s %q: pages differ from the fixture", filter.name, kind)
				}
				for name, other := range others {
					again, otherTotal, err := walkScenes(ctx, other, params)
					if err != nil || otherTotal != total || !slices.Equal(again, got) {
						t.Errorf("%s %q %s with %s: %d scenes of %d, want %d, %v", filter.name, kind, sort, name, len(again), otherTotal, len(got), err)
					}
				}
			}
		}
	}
	// Films and scenes read stored membership; the film fallback replaces an argument by position.
	if _, err := database.sql.ExecContext(ctx, `UPDATE scenes SET content_type_override='film' WHERE id=ANY($1)`, scenes[:100]); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"film", "scene"} {
		params := ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: kind, TagIDs: []string{"common"}, Limit: 37}
		want := 60
		if kind == "scene" {
			want = 0
		}
		for name, reader := range map[string]*Database{"default": database, "exec": others["exec"]} {
			got, total, err := walkScenes(ctx, reader, params)
			if err != nil || len(got) != want || total != int64(want) {
				t.Errorf("%s with %s: %d scenes of %d, want %d, %v", kind, name, len(got), total, want, err)
			}
		}
	}
}

// preparedPlans returns the generic plan count of each named statement on the only connection.
func preparedPlans(t *testing.T, ctx context.Context, database *Database) map[string]int64 {
	t.Helper()
	rows, err := database.sql.QueryContext(ctx, `SELECT statement,generic_plans FROM pg_prepared_statements`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	plans := map[string]int64{}
	for rows.Next() {
		var statement string
		var generic int64
		if err := rows.Scan(&statement, &generic); err != nil {
			t.Fatal(err)
		}
		plans[statement] = generic
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return plans
}

// A named statement can settle on a generic plan, so an entity filter must never be in one. An
// unfiltered read, and the summaries of a filtered page, stay cached.
func TestOnlyEntityFilteredScenePagesSkipCachedPlans(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _, _ := openSkewedScenes(t, ctx)
	database.sql.SetMaxOpenConns(1)
	read := func(params ListScenesPageParams) {
		t.Helper()
		params.LibraryID, params.Limit = defaultLibraryID, 50
		for range 8 {
			if _, err := database.ListScenesPage(ctx, params); err != nil {
				t.Fatal(err)
			}
		}
	}
	const entityFilter = "JOIN catalog_entities ent ON ent.id=rel.entity_id"
	for _, filter := range skewedFilters {
		for _, kind := range []string{"", "scene", "film", "unclassified"} {
			params := filter.params
			params.ContentType = kind
			read(params)
			params.Sort = SceneSortReleaseDate
			read(params)
		}
		links := filter.params
		links.LinksOnly, links.AvailableOnly, links.PageCountOnly = true, true, true
		read(links)
	}
	for statement := range preparedPlans(t, ctx, database) {
		if strings.Contains(statement, entityFilter) {
			t.Fatalf("an entity filter was cached: %.120s", statement)
		}
	}
	read(ListScenesPageParams{ContentType: "scene"})
	read(ListScenesPageParams{ContentType: "scene", Sort: "title"})
	var count, keys bool
	for statement, generic := range preparedPlans(t, ctx, database) {
		if strings.HasPrefix(statement, "SELECT COUNT(*) FROM browse_page_members") {
			count = generic > 0
		}
		if strings.HasPrefix(statement, "SELECT scene.id,LOWER(scene.title)::text FROM scenes scene") {
			keys = generic > 0
		}
	}
	if !count || !keys {
		t.Fatalf("unfiltered reads left the cached plan: count %v, keys %v", count, keys)
	}
}

// Session settings stay as they were on a pooled connection after a filtered read succeeds, fails
// or is canceled, and the pool keeps working.
func TestEntityFilteredScenePagesLeaveNoSessionSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _, _ := openSkewedScenes(t, ctx)
	database.sql.SetMaxOpenConns(1)
	settings := func() string {
		t.Helper()
		var result string
		if err := database.sql.QueryRowContext(ctx, `SELECT string_agg(name||'='||setting,' ' ORDER BY name) FROM pg_settings
			WHERE source='session' OR name IN ('plan_cache_mode','max_parallel_workers_per_gather','random_page_cost')`).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	want := settings()
	if !strings.Contains(want, "plan_cache_mode=auto") {
		t.Fatalf("unexpected settings %s", want)
	}
	// The page cost stays the server's: an operator tunes it for the disk, and a low one makes a
	// cold disk read a tag's scenes one by one.
	if _, err := database.sql.ExecContext(ctx, `SET random_page_cost = 3.5`); err != nil {
		t.Fatal(err)
	}
	tx, err := database.sceneFilterTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var workers, pageCost string
	err = tx.QueryRowContext(ctx, `SELECT current_setting('max_parallel_workers_per_gather'),current_setting('random_page_cost')`).Scan(&workers, &pageCost)
	if rollbackErr := tx.Rollback(); err != nil || rollbackErr != nil || workers != "0" || pageCost != "3.5" {
		t.Fatalf("filtered page settings: %s workers, page cost %s, %v, %v", workers, pageCost, err, rollbackErr)
	}
	if _, err := database.sql.ExecContext(ctx, `RESET random_page_cost`); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"", "scene", "unclassified"} {
		params := ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: kind, TagIDs: []string{"common"}, Limit: 50}
		succeed := func(after string) {
			t.Helper()
			page, err := database.ListScenesPage(ctx, params)
			if err != nil || kind != "scene" && page.Total != 120 {
				t.Fatalf("%q read after %s: total %d, %v", kind, after, page.Total, err)
			}
			if got := settings(); got != want {
				t.Fatalf("%q settings after %s: %s, want %s", kind, after, got, want)
			}
		}
		succeed("success")

		rename := func(from, to string) {
			t.Helper()
			if _, err := database.sql.ExecContext(ctx, `ALTER TABLE `+from+` RENAME TO `+to); err != nil {
				t.Fatal(err)
			}
		}
		rename("scene_entity_relationships", "hidden_relationships")
		_, err := database.ListScenesPage(ctx, params)
		rename("hidden_relationships", "scene_entity_relationships")
		if err == nil {
			t.Fatalf("%q read without its table succeeded", kind)
		}
		if got := settings(); got != want {
			t.Fatalf("%q settings after an error: %s, want %s", kind, got, want)
		}
		succeed("an error")

		// The searchSetup pool is a second connection, whose lock the read waits on until canceled.
		blocker, err := database.searchSetup.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := blocker.ExecContext(ctx, `LOCK TABLE scene_entity_relationships IN ACCESS EXCLUSIVE MODE`); err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
		_, err = database.ListScenesPage(canceled, params)
		cancel()
		if rollbackErr := blocker.Rollback(); rollbackErr != nil {
			t.Fatal(rollbackErr)
		}
		if err == nil || canceled.Err() == nil {
			t.Fatalf("%q read was not canceled: %v", kind, err)
		}
		succeed("a cancellation")
	}
}
