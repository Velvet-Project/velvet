package storage

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// slowRefresh makes every refresh of scene documents run until it is canceled, and count its attempts in a
// sequence, which keeps counting when a transaction rolls back. It returns how to read the count and how to
// restore the refresh.
func (fixture *searchInternalFixture) slowRefresh() (attempts func() int, restore func()) {
	fixture.t.Helper()
	fixture.run(`CREATE SEQUENCE refresh_attempts`)
	fixture.run(`ALTER FUNCTION velvet_search_refresh_scenes(VARCHAR[]) RENAME TO kept_refresh_scenes`)
	fixture.run(`CREATE FUNCTION velvet_search_refresh_scenes(ids VARCHAR[]) RETURNS void LANGUAGE plpgsql AS $$
		BEGIN PERFORM nextval('refresh_attempts'); PERFORM pg_sleep(86400); END $$`)
	return func() (count int) {
			if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT CASE WHEN is_called THEN last_value ELSE 0 END
			FROM refresh_attempts`).Scan(&count); err != nil {
				fixture.t.Fatal(err)
			}
			return count
		}, func() {
			fixture.run(`DROP FUNCTION velvet_search_refresh_scenes(VARCHAR[])`)
			fixture.run(`ALTER FUNCTION kept_refresh_scenes(VARCHAR[]) RENAME TO velvet_search_refresh_scenes`)
		}
}

func (fixture *searchInternalFixture) queued() (count int) {
	fixture.t.Helper()
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT (SELECT COUNT(*) FROM scene_search_dirty)
		+ (SELECT COUNT(*) FROM entity_search_dirty)`).Scan(&count); err != nil {
		fixture.t.Fatal(err)
	}
	return count
}

func (fixture *searchInternalFixture) wantPage(query string, want ...string) {
	fixture.t.Helper()
	if got, err := fixture.scenePage(query); err != nil || !slices.Equal(got, want) {
		fixture.t.Errorf("%q found %v (%v), want %v", query, got, err, want)
	}
}

// A refresh that outlasts the limit stops inside PostgreSQL: the search answers from the documents as they
// were, nothing runs on, no queued row is lost, and the same connection serves the next statement without
// the limit. Without a limit the search would never return.
func TestSearchStopsItsRefreshInPostgreSQL(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Harbor walk")
	fixture.documents()
	attempts, restore := fixture.slowRefresh()
	fixture.run(`UPDATE scenes SET title='Lantern walk' WHERE id='scene-a'`)
	queued := fixture.queued()
	fixture.database.searchReads.total, fixture.database.searchReads.retry = time.Second, 0
	fixture.database.sql.SetMaxOpenConns(1)
	backend := func() (pid int, timeout string) {
		t.Helper()
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT pg_backend_pid(), current_setting('statement_timeout')`).
			Scan(&pid, &timeout); err != nil {
			t.Fatal(err)
		}
		return pid, timeout
	}
	before, _ := backend()
	fixture.wantPage("harbor", "scene-a")
	if got := fixture.search(SearchCatalogParams{Query: "harbor"}); !slices.Equal(got, []string{"scene-a"}) {
		t.Errorf("catalog search: %v, want the document as it was", got)
	}
	if got := attempts(); got != 2 {
		t.Errorf("two searches ran the refresh %d times", got)
	}
	// One connection serves everything here, so an abandoned statement would have needed another one.
	after, timeout := backend()
	if after != before || timeout != "0" {
		t.Errorf("the connection changed from %d to %d, or kept the limit %q", before, after, timeout)
	}
	if got := fixture.queued(); got != queued {
		t.Errorf("%d rows queued, want %d", got, queued)
	}
	restore()
	fixture.database.searchReads.total = time.Hour
	fixture.wantPage("lantern", "scene-a")
	fixture.wantPage("harbor")
}

// After one search ran out of time the others leave the queue to the background refresh, which gets the
// lock and finishes; then searches refresh again.
func TestSearchesDoNotRepeatARefreshThatRanOutOfTime(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Harbor walk")
	fixture.documents()
	attempts, restore := fixture.slowRefresh()
	fixture.run(`UPDATE scenes SET title='Lantern walk' WHERE id='scene-a'`)
	fixture.database.searchReads.total, fixture.database.searchReads.retry = time.Second, time.Hour
	for range 5 {
		fixture.wantPage("harbor", "scene-a")
	}
	if got := attempts(); got != 1 {
		t.Errorf("five searches started the same work %d times", got)
	}
	// A second server learns it for itself, once.
	other, err := Open(fixture.ctx, Config{DSN: fixture.database.dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	other.searchReads = fixture.database.searchReads
	for range 5 {
		if _, err := other.ListScenesPage(fixture.ctx, ListScenesPageParams{LibraryID: defaultLibraryID, Query: "harbor", Limit: 5}); err != nil {
			t.Fatal(err)
		}
	}
	if got := attempts(); got > 2 {
		t.Errorf("searches on two servers started the same work %d times", got)
	}
	restore()
	// Neither pause keeps the background refresh out. It finds the queue empty and ends its server's pause.
	if taken, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 25); err != nil || taken == 0 {
		t.Fatalf("the background refresh took %d rows: %v", taken, err)
	}
	fixture.wantPage("lantern", "scene-a")
	fixture.database.searchReads.total = time.Hour
	fixture.run(`UPDATE scenes SET title='Beacon walk' WHERE id='scene-a'`)
	fixture.wantPage("beacon", "scene-a")
}

// A search refreshes a queue up to the bound, in several batches, and does not touch a longer one.
func TestSearchLeavesALongQueueAlone(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.run(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) SELECT 'scene-'||n, ?, 'Harbor',
		'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(1,?::int) n`, defaultLibraryID, defaultSearchReadLimits.queue+1)
	fixture.documents()
	rename := func(title string, scenes int) {
		fixture.run(`UPDATE scenes SET title=? WHERE id IN (SELECT 'scene-'||n FROM generate_series(1,?::int) n)`, title, scenes)
		if got := fixture.queued(); got != scenes {
			t.Fatalf("%d rows queued, want %d", got, scenes)
		}
	}
	found := func(query string) int64 {
		t.Helper()
		page, err := fixture.database.ListScenesPage(fixture.ctx, ListScenesPageParams{LibraryID: defaultLibraryID, Query: query, Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		return page.Total
	}
	rename("Lantern", defaultSearchReadLimits.queue)
	if got := found("lantern"); got != int64(defaultSearchReadLimits.queue) || fixture.queued() != 0 {
		t.Errorf("found %d renamed scenes, %d still queued", got, fixture.queued())
	}
	rename("Beacon", defaultSearchReadLimits.queue+1)
	attempts, restore := fixture.slowRefresh()
	if got := found("beacon"); got != 0 {
		t.Errorf("found %d scenes of a queue past the bound", got)
	}
	if got := fixture.search(SearchCatalogParams{Query: "lantern"}); len(got) == 0 {
		t.Error("catalog search lost the documents as they were")
	}
	if got := attempts(); got != 0 {
		t.Errorf("searches started a refresh past the bound %d times", got)
	}
	// It does not wait for the lock either: here it is held until after the searches, which have no time limit.
	holder, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(fixture.ctx, `SELECT pg_advisory_xact_lock($1)`, searchDirtyLockKey); err != nil {
		t.Fatal(err)
	}
	if got := found("harbor"); got != 1 {
		t.Errorf("a search under a running refresh found %d scenes", got)
	}
	if got := fixture.search(SearchCatalogParams{Query: "lantern"}); len(got) == 0 {
		t.Error("a catalog search under a running refresh lost the documents as they were")
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	restore()
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 25); err != nil {
		t.Fatal(err)
	}
	if got := found("beacon"); got != int64(defaultSearchReadLimits.queue+1) {
		t.Errorf("found %d scenes after the background refresh", got)
	}
}

// Searches that never pause do not hold up the background refresh: every batch of a long queue gets the
// lock, and the queue empties.
func TestTheQueueShrinksUnderConstantSearching(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	const scenes = 3 * searchDirtyBatch
	fixture.run(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) SELECT 'scene-'||n, ?, 'Harbor',
		'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(1,?::int) n`, defaultLibraryID, scenes)
	stop := make(chan struct{})
	var searching sync.WaitGroup
	for range 4 {
		searching.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := fixture.database.ListScenesPage(fixture.ctx, ListScenesPageParams{LibraryID: defaultLibraryID,
					Query: "harbor", Limit: 5}); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for fixture.queued() > 0 {
		long := fixture.queued() > defaultSearchReadLimits.queue
		taken, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 1)
		if err != nil {
			t.Fatal(err)
		}
		if long && taken == 0 {
			t.Error("a search held the lock while the queue was long")
		}
	}
	close(stop)
	searching.Wait()
	fixture.wantSearchCount("harbor", scenes)
}

func (fixture *searchInternalFixture) wantSearchCount(query string, want int64) {
	fixture.t.Helper()
	page, err := fixture.database.ListScenesPage(fixture.ctx, ListScenesPageParams{LibraryID: defaultLibraryID, Query: query, Limit: 1})
	if err != nil || page.Total != want {
		fixture.t.Errorf("%q found %d scenes (%v), want %d", query, page.Total, err, want)
	}
}

// A client that goes away ends its search with its own error, and does not stop the others from refreshing.
func TestACanceledSearchReportsItsCancellation(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Harbor walk")
	holder, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(fixture.ctx, `SELECT pg_advisory_xact_lock($1)`, searchDirtyLockKey); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(fixture.ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := fixture.database.ListScenesPage(ctx, ListScenesPageParams{LibraryID: defaultLibraryID, Query: "harbor", Limit: 5})
		done <- err
	}()
	if fixture.returnedOrBlocked(holder, done) {
		t.Fatalf("the search did not wait for the refresh: %v", <-done)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("the canceled search returned %v", err)
	}
	if err := holder.Rollback(); err != nil {
		t.Fatal(err)
	}
	fixture.wantPage("harbor", "scene-a")
}

// Documents that are out of date only change what a text matches. What may be shown, and what is shown, is
// read from the live rows: the library, merges, deletions, categories, blocked items, kinds and names.
func TestOldSearchDocumentsNeverShowWhatIsNoLongerAllowed(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.run(`INSERT INTO libraries (id,name,name_key,created_at,updated_at) VALUES ('other-library','Other','other',
		'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	straight, gay := int64(contentcategory.Straight.Bit()), int64(contentcategory.Gay.Bit())
	scenes := []string{"kept", "renamed", "deleted", "merged", "moved", "recategorized", "newly-blocked", "blocked-tag", "blocked-studio", "blocked-scene"}
	for _, id := range scenes {
		fixture.scene(id, "Harbor "+id)
	}
	fixture.run(`UPDATE scenes SET content_categories=?`, straight)
	for id, kind := range map[string]string{"performer-kept": "performer", "performer-gone": "performer", "performer-moved": "performer",
		"performer-other": "performer", "performer-blocked": "performer", "performer-now-tag": "performer",
		"tag-blocked": "tag", "studio-blocked": "studio"} {
		fixture.entity(id, kind, "Harbor "+id)
	}
	fixture.run(`UPDATE catalog_entities SET content_choices=?`, contentChoiceBit(straight, 0))
	fixture.documents()

	// Everything below stays queued: the searches may not refresh a single row.
	fixture.database.searchReads.queue = 0
	fixture.run(`UPDATE scenes SET title='Lantern' WHERE id='renamed'`)
	fixture.run(`DELETE FROM scenes WHERE id='deleted'`)
	tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.database.mergeSceneIdentityTx(fixture.ctx, tx, "merged", "kept", "test", "id"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	fixture.run(`UPDATE scenes SET library_id='other-library' WHERE id='moved'`)
	fixture.run(`UPDATE scenes SET content_categories=? WHERE id='recategorized'`, gay)
	fixture.link("newly-blocked", "performer-blocked")
	fixture.link("blocked-tag", "tag-blocked")
	fixture.link("blocked-studio", "studio-blocked")
	fixture.run(`UPDATE catalog_entities SET name='Lantern', name_key='lantern' WHERE id='performer-kept'`)
	fixture.run(`DELETE FROM catalog_entities WHERE id='performer-gone'`)
	fixture.run(`UPDATE catalog_entities SET library_id='other-library' WHERE id='performer-moved'`)
	fixture.run(`UPDATE catalog_entities SET content_choices=? WHERE id='performer-other'`, contentChoiceBit(gay, 0))
	fixture.run(`UPDATE catalog_entities SET kind='tag' WHERE id='performer-now-tag'`)
	if fixture.queued() == 0 {
		t.Fatal("nothing is queued")
	}

	params := SearchCatalogParams{LibraryID: defaultLibraryID, Query: "harbor", Category: contentcategory.Straight, Limit: 50,
		Kinds:           []DiscoveryKind{DiscoveryScene, DiscoveryPerformer},
		ExcludeSceneIDs: []string{"blocked-scene"}, ExcludePerformerIDs: []string{"performer-blocked"},
		ExcludeTagIDs: []string{"tag-blocked"}, ExcludeStudioIDs: []string{"studio-blocked"}}
	for _, sort := range []string{DiscoverySortRelevance, "name"} {
		params.Sort = sort
		page, err := fixture.database.SearchCatalog(fixture.ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		for _, item := range page.Items {
			got[item.ID] = item.Title
		}
		// The renamed ones still match their old text, and show their new names.
		want := map[string]string{"kept": "Harbor kept", "renamed": "Lantern", "performer-kept": "Lantern"}
		if len(got) != len(want) || got["kept"] != want["kept"] || got["renamed"] != want["renamed"] ||
			got["performer-kept"] != want["performer-kept"] {
			t.Errorf("by %s: %v, want %v", sort, got, want)
		}
		total := int64(0)
		for _, count := range page.Counts {
			total += count.Total
		}
		if total != int64(len(want)) {
			t.Errorf("by %s: counted %d results, want %d", sort, total, len(want))
		}
	}
	page, err := fixture.database.ListScenesPage(fixture.ctx, ListScenesPageParams{LibraryID: defaultLibraryID, Query: "harbor",
		Category: contentcategory.Straight, ExcludeSceneIDs: params.ExcludeSceneIDs, ExcludePerformerIDs: params.ExcludePerformerIDs,
		ExcludeTagIDs: params.ExcludeTagIDs, ExcludeStudioIDs: params.ExcludeStudioIDs, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	titles := []string{}
	for _, scene := range page.Items {
		titles = append(titles, scene.ID+"="+scene.Title)
	}
	slices.Sort(titles)
	if want := []string{"kept=Harbor kept", "renamed=Lantern"}; !slices.Equal(titles, want) || page.Total != 2 {
		t.Errorf("scene page: %v of %d, want %v", titles, page.Total, want)
	}
	if fixture.queued() == 0 {
		t.Error("a search refreshed the queue, so the documents were not old")
	}
}
