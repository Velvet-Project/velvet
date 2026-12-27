package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// indexBuildFixture has one search index less than Core wants, and an open write that holds up its build.
type indexBuildFixture struct {
	*searchInternalFixture
	writer *sql.Tx
	built  chan error
	// first is the index the build began with; one that starts again has another.
	first uint32
}

// newIndexBuildFixture starts the preparation of the search indexes and returns once its CREATE INDEX CONCURRENTLY holds
// the scenes table and waits, at its beginning, for the open write. Near its end the build lists the snapshots it waits
// for, so an ANALYZE only meets it when that began to wait before.
func newIndexBuildFixture(t *testing.T, prepare ...func(*Database)) *indexBuildFixture {
	t.Helper()
	fixture := &indexBuildFixture{searchInternalFixture: newSearchInternalFixture(t), built: make(chan error, 1)}
	fixture.scene("scene-a", "Harbor")
	if err := fixture.database.RefreshContentCategoriesNow(fixture.ctx); err != nil {
		t.Fatal(err)
	}
	fixture.run(`DROP INDEX scenes_title_trgm_idx`)
	writer, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Rollback() })
	if _, err := writer.ExecContext(fixture.ctx, `UPDATE scenes SET updated_at=updated_at`); err != nil {
		t.Fatal(err)
	}
	fixture.writer = writer
	for _, change := range prepare {
		change(fixture.database)
	}
	go func() { fixture.built <- fixture.database.prepareSearchMatching(fixture.ctx) }()
	fixture.waitFor("CREATE INDEX CONCURRENTLY", nil)
	fixture.first, _ = fixture.index()
	return fixture
}

// waitFor returns once a statement that starts with text, a regular expression, waits for a lock, or done has a result.
func (fixture *searchInternalFixture) waitFor(text string, done chan error) {
	fixture.t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-fixture.t.Context().Done():
			fixture.t.Fatalf("%s never waited: %v", text, fixture.t.Context().Err())
		case <-ticker.C:
		}
		if len(done) > 0 {
			return
		}
		var waits bool
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock' AND query ~ ('^('||$1||')'))`, text).Scan(&waits); err != nil {
			fixture.t.Fatal(err)
		}
		if waits {
			return
		}
	}
}

func (fixture *indexBuildFixture) index() (id uint32, valid bool) {
	fixture.t.Helper()
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT indexrelid::bigint,indisvalid FROM pg_index
		WHERE indexrelid=to_regclass('scenes_title_trgm_idx')`).Scan(&id, &valid); err != nil {
		fixture.t.Fatalf("the index: %v", err)
	}
	return id, valid
}

// wantBuilt wants the build done with a valid index in the same run, at its first try or at a later one.
func (fixture *indexBuildFixture) wantBuilt(again bool) {
	fixture.t.Helper()
	if err := <-fixture.built; err != nil {
		fixture.t.Errorf("prepare the search indexes: %v", err)
	}
	if id, valid := fixture.index(); !valid || (id != fixture.first) != again {
		fixture.t.Errorf("the index is valid: %t, built again: %t, want %t", valid, id != fixture.first, again)
	}
}

// analyzes is how often scenes and the two membership tables of the content categories were analyzed.
func (fixture *searchInternalFixture) analyzes() (counts [3]int) {
	fixture.t.Helper()
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT pg_stat_get_analyze_count('scenes'::regclass),
		pg_stat_get_analyze_count('performer_content_memberships'::regclass),
		pg_stat_get_analyze_count('studio_content_memberships'::regclass)`).Scan(&counts[0], &counts[1], &counts[2]); err != nil {
		fixture.t.Fatal(err)
	}
	return counts
}

// wantNoWait wants the refresh done without its ANALYZE waiting for a table that something else holds.
func (fixture *searchInternalFixture) wantNoWait(refreshed chan error) bool {
	fixture.t.Helper()
	fixture.waitFor("ANALYZE|LOCK TABLE", refreshed)
	if len(refreshed) == 0 {
		fixture.t.Error("the ANALYZE of the refresh waits for a table that is held")
		return false
	}
	return true
}

// wantAnalyzes runs two passes of the refresh and wants each table analyzed that often in them.
func (fixture *searchInternalFixture) wantAnalyzes(when string, want [3]int) {
	fixture.t.Helper()
	before := fixture.analyzes()
	for range 2 {
		refreshed := make(chan error, 1)
		go func() { refreshed <- fixture.database.RefreshContentCategoriesNow(fixture.ctx) }()
		if !fixture.wantNoWait(refreshed) {
			fixture.t.FailNow()
		}
		if err := <-refreshed; err != nil {
			fixture.t.Fatalf("%s: %v", when, err)
		}
	}
	got := fixture.analyzes()
	for table := range got {
		got[table] -= before[table]
	}
	if got != want {
		fixture.t.Errorf("%s: scenes and the memberships were analyzed %v times, want %v", when, got, want)
	}
}

// pastAnalyzePause lets the pause of a table that was held pass.
func (fixture *searchInternalFixture) pastAnalyzePause() {
	later := time.Now().Add(contentCategoryAnalyzePause)
	fixture.database.contentCategoryAnalyze.clock = func() time.Time { return later }
}

// Core's own ANALYZE never waits for a table whose index is being built: the build waits for its snapshot, and both would
// wait for each other. It is made up for at a later pass.
func TestContentCategoryAnalyzeNeverMeetsAnIndexBuild(t *testing.T) {
	t.Parallel()
	fixture := newIndexBuildFixture(t)
	fixture.database.contentCategoryChurn.Store(contentCategoryAnalyzeChurn)
	refreshed := make(chan error, 1)
	go func() { refreshed <- fixture.database.RefreshContentCategoriesNow(fixture.ctx) }()
	fixture.wantNoWait(refreshed)
	if err := fixture.writer.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-refreshed; err != nil {
		t.Errorf("refresh during the build: %v", err)
	}
	fixture.wantBuilt(false)
	fixture.pastAnalyzePause()
	fixture.wantAnalyzes("after the build", [3]int{1, 0, 0})
}

// A table something else holds, an autovacuum say, is analyzed once it is free, and only once. It is tried again only
// after a pause, and the others do not wait for it.
func TestAHeldTableIsAnalyzedOnceItIsFree(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.wantAnalyzes("before a large drain", [3]int{0, 0, 0})
	holder, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(fixture.ctx, `LOCK TABLE scenes IN SHARE UPDATE EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	fixture.database.contentCategoryChurn.Store(contentCategoryAnalyzeChurn)
	fixture.wantAnalyzes("while scenes is held", [3]int{0, 1, 1})
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	fixture.wantAnalyzes("within the pause", [3]int{0, 0, 0})
	fixture.database.contentCategoryChurn.Store(contentCategoryAnalyzeChurn)
	fixture.wantAnalyzes("after another large drain within the pause", [3]int{0, 1, 1})
	fixture.pastAnalyzePause()
	fixture.wantAnalyzes("after the pause", [3]int{1, 0, 0})
}

// Time limits an operator set on the database or the role do not stop a build, which would leave its index invalid.
func TestTimeLimitsDoNotStopAnIndexBuild(t *testing.T) {
	t.Parallel()
	fixture := newIndexBuildFixture(t, func(database *Database) {
		config, err := pgx.ParseConfig(database.dsn)
		if err != nil {
			t.Fatal(err)
		}
		config.RuntimeParams["lock_timeout"], config.RuntimeParams["statement_timeout"] = "1s", "1s"
		_ = database.searchSetup.Close()
		database.searchSetup = stdlib.OpenDB(*config)
		database.searchSetup.SetMaxIdleConns(0)
	})
	if _, err := fixture.writer.ExecContext(fixture.ctx, `SELECT pg_sleep(1.5)`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.writer.Commit(); err != nil {
		t.Fatal(err)
	}
	fixture.wantBuilt(false)
}

// A build that loses a deadlock to somebody else's ANALYZE starts again in the same run. That ANALYZE never looks for a
// deadlock itself here, as when it began to wait long before the build did.
func TestALostIndexBuildStartsAgain(t *testing.T) {
	previous := indexBuildPause
	indexBuildPause = 10 * time.Millisecond
	t.Cleanup(func() { indexBuildPause = previous })
	fixture := newIndexBuildFixture(t)
	analyzed := make(chan error, 1)
	go func() {
		conn, err := fixture.database.sql.Conn(fixture.ctx)
		if err == nil {
			defer conn.Close()
			if _, err = conn.ExecContext(fixture.ctx, `SET deadlock_timeout='1h'`); err == nil {
				_, err = conn.ExecContext(fixture.ctx, `ANALYZE scenes`)
				_, _ = conn.ExecContext(fixture.ctx, `RESET deadlock_timeout`)
			}
		}
		analyzed <- err
	}()
	fixture.waitFor("ANALYZE", analyzed)
	if err := fixture.writer.Commit(); err != nil {
		t.Fatal(err)
	}
	fixture.wantBuilt(true)
	if err := <-analyzed; err != nil {
		t.Errorf("analyze: %v", err)
	}
}

// A search index that is missing, or that a stopped build left invalid, changes no result. The next server to start
// builds it again by itself.
func TestSearchIsTheSameWithoutAnIndexAndTheNextStartBuildsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSearchInternalFixture(t)
	now := formatTime(time.Now().UTC())
	for index, title := range []string{"Harbor morning", "Harbor evening", "Lantern 100%", "A quiet lantern"} {
		id := fmt.Sprintf("item-%d", index)
		fixture.scene(id, title)
		fixture.run(`INSERT INTO catalog_images (id,library_id,blob_sha256,identity_namespace,identity_key,title,description,width,height,created_at,updated_at)
			VALUES (?,?,'','test',?,?,?,1,1,?,?)`, id, defaultLibraryID, "key "+id, title, "seen from the pier", now, now)
		fixture.run(`INSERT INTO scene_markers (id,scene_id,title,start_ms,created_at,updated_at) VALUES (?,?,?,0,?,?)`, id, id, title, now, now)
	}
	if err := fixture.database.MaintainBrowsePages(ctx); err != nil {
		t.Fatal(err)
	}
	results := func(database *Database) string {
		t.Helper()
		found := ""
		for _, kind := range []DiscoveryKind{DiscoveryScene, DiscoveryImage, DiscoveryMarker} {
			for _, mode := range []string{"contains", "prefix", "equals"} {
				for _, query := range []string{"harbor", "Harbor evening", "lantern", "100%", "pier", "key item-1", "absent"} {
					page, err := database.SearchCatalog(ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Kinds: []DiscoveryKind{kind},
						Query: query, QueryMode: mode, Limit: 10})
					if err != nil {
						t.Fatal(err)
					}
					found += fmt.Sprintf("%s %s %q:", kind, mode, query)
					for _, item := range page.Items {
						found += " " + item.ID
					}
					found += "\n"
				}
			}
		}
		return found
	}
	valid := func(database *Database) (count int) {
		t.Helper()
		if err := database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_index WHERE indisvalid AND indexrelid::regclass::text LIKE '%_trgm_idx'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	want, all := results(fixture.database), valid(fixture.database)
	if strings.Count(want, "item-") < 20 {
		t.Fatalf("too few results to compare:\n%s", want)
	}
	for _, state := range []struct{ name, change string }{{"missing", `DROP INDEX `}, {"invalid", `UPDATE pg_index SET indisvalid=FALSE WHERE indexrelid=`}} {
		for _, index := range catalogTrigramIndexes {
			if state.name == "missing" {
				fixture.run(state.change + index.name)
			} else {
				fixture.run(state.change + `'` + index.name + `'::regclass`)
			}
		}
		if got := valid(fixture.database); got != all-len(catalogTrigramIndexes) {
			t.Fatalf("%s: %d valid indexes", state.name, got)
		}
		if got := results(fixture.database); got != want {
			t.Errorf("%s: results\n%s\nwant\n%s", state.name, got, want)
		}
		next, err := Open(ctx, Config{DSN: fixture.database.dsn})
		if err != nil {
			t.Fatal(err)
		}
		if err := next.AwaitSearchMatching(ctx); err != nil {
			t.Fatal(err)
		}
		if got := valid(next); got != all {
			t.Errorf("%s: %d of %d indexes valid after the next start", state.name, got, all)
		}
		if got := results(next); got != want {
			t.Errorf("%s, built again: results\n%s\nwant\n%s", state.name, got, want)
		}
		if err := next.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
