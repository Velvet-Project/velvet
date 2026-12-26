package storage

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// duringRefresh runs read while change is not committed yet, ends change once read has returned or
// waits on a lock, and returns read's error.
func (fixture *searchInternalFixture) duringRefresh(change func(*sql.Tx) error, commit bool, read func() error) error {
	fixture.t.Helper()
	tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		fixture.t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := change(tx); err != nil {
		fixture.t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- read() }()
	fixture.returnedOrBlocked(tx, done)
	finish := tx.Rollback
	if commit {
		finish = tx.Commit
	}
	if err := finish(); err != nil {
		fixture.t.Fatal(err)
	}
	return <-done
}

// returnedOrBlocked waits until the operation behind done returns (true), or waits on a lock holder
// has (false). It leaves the result in done, which needs room for it.
func (fixture *searchInternalFixture) returnedOrBlocked(holder *sql.Tx, done chan error) bool {
	fixture.t.Helper()
	ctx := fixture.t.Context()
	var pid int
	if err := holder.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		fixture.t.Fatal(err)
	}
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			done <- err
			return true
		case <-ctx.Done():
			fixture.t.Fatal(ctx.Err())
		case <-ticker.C:
			var blocked bool
			if err := fixture.database.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
				WHERE datname=current_database() AND wait_event_type='Lock' AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
				fixture.t.Fatal(err)
			}
			if blocked {
				return false
			}
		}
	}
}

func (fixture *searchInternalFixture) deleting(table string, ids ...string) func(*sql.Tx) error {
	return func(tx *sql.Tx) error {
		for _, id := range ids {
			if _, err := tx.ExecContext(fixture.ctx, `DELETE FROM `+table+` WHERE id=$1`, id); err != nil {
				return err
			}
		}
		return nil
	}
}

// scenePage is the scene page's text filter.
func (fixture *searchInternalFixture) scenePage(query string) ([]string, error) {
	page, err := fixture.database.ListScenesPage(fixture.ctx, ListScenesPageParams{LibraryID: defaultLibraryID, Query: query, Limit: 50})
	ids := []string{}
	for _, scene := range page.Items {
		ids = append(ids, scene.ID)
	}
	slices.Sort(ids)
	return ids, err
}

// wantSearch drains the queues and checks what "harbor" finds, that only live rows have documents
// and that nothing stays queued.
func (fixture *searchInternalFixture) wantSearch(name string, want ...string) {
	fixture.t.Helper()
	fixture.documents()
	if got, err := fixture.scenePage("harbor"); err != nil || !slices.Equal(got, want) {
		fixture.t.Errorf("%s: found %v (%v), want %v", name, got, err, want)
	}
	var orphans, missing, queued int
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT
		(SELECT COUNT(*) FROM scene_search_documents WHERE scene_id NOT IN (SELECT id FROM scenes)) +
		(SELECT COUNT(*) FROM entity_search_names WHERE entity_id NOT IN (SELECT id FROM catalog_entities)),
		(SELECT COUNT(*) FROM scenes WHERE id NOT IN (SELECT scene_id FROM scene_search_documents)) +
		(SELECT COUNT(*) FROM catalog_entities WHERE id NOT IN (SELECT entity_id FROM entity_search_names)),
		(SELECT COUNT(*) FROM scene_search_dirty) + (SELECT COUNT(*) FROM entity_search_dirty)`).
		Scan(&orphans, &missing, &queued); err != nil {
		fixture.t.Fatal(err)
	}
	if orphans != 0 || missing != 0 || queued != 0 {
		fixture.t.Errorf("%s: %d documents without a row, %d rows without a document, %d queued", name, orphans, missing, queued)
	}
}

// Every reader and the background refresh leave out a scene or a tag that is deleted while its
// document is refreshed, whether or not it had a document, and still take the others.
func TestSearchRefreshLeavesOutWhatIsDeletedMeanwhile(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	for _, reader := range []struct {
		name string
		read func() error
	}{
		{"scene page", func() error { _, err := fixture.scenePage("harbor"); return err }},
		{"catalog search", func() error {
			_, err := fixture.database.SearchCatalog(fixture.ctx, SearchCatalogParams{LibraryID: defaultLibraryID,
				Query: "harbor", Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryTag}, Limit: 10})
			return err
		}},
		{"background refresh", func() error { _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 25); return err }},
	} {
		for _, documented := range []bool{false, true} {
			name := fmt.Sprintf("%s, documented %v", reader.name, documented)
			fixture.run(`DELETE FROM scenes`)
			fixture.scene("scene-a", "Harbor one")
			fixture.scene("scene-b", "Harbor two")
			if documented {
				fixture.documents()
				fixture.run(`UPDATE scenes SET title=title||' dusk'`)
			}
			if err := fixture.duringRefresh(fixture.deleting("scenes", "scene-a"), true, reader.read); err != nil {
				t.Errorf("%s, scene deleted: %v", name, err)
			}
			fixture.wantSearch(name, "scene-b")

			fixture.entity("tag-a", "tag", "Harbor tag")
			if documented {
				fixture.documents()
				fixture.run(`UPDATE catalog_entities SET name='Harbor tag dusk' WHERE id='tag-a'`)
			}
			if err := fixture.duringRefresh(fixture.deleting("catalog_entities", "tag-a"), true, reader.read); err != nil {
				t.Errorf("%s, tag deleted: %v", name, err)
			}
			fixture.wantSearch(name, "scene-b")
		}
	}
}

// More scenes than a batch holds are being deleted: the search still finds the scene queued behind them.
func TestSearchRefreshPassesManyScenesBeingDeleted(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.run(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		SELECT 'gone-'||n, ?, 'Harbor '||n, '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM generate_series(1,?::int) n`,
		defaultLibraryID, 2*defaultSearchReadLimits.batch+1)
	fixture.scene("scene-kept", "Harbor kept")
	var got []string
	if err := fixture.duringRefresh(func(tx *sql.Tx) error {
		_, err := tx.ExecContext(fixture.ctx, `DELETE FROM scenes WHERE id LIKE 'gone-%'`)
		return err
	}, true, func() (err error) { got, err = fixture.scenePage("harbor"); return err }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"scene-kept"}) {
		t.Errorf("search during the delete found %v", got)
	}
	fixture.wantSearch("after the delete", "scene-kept")
}

// A transaction deletes two scenes it did not update, the second one while the refresh runs: the refresh
// skips the first, so neither side deadlocks.
func TestSearchRefreshDoesNotDeadlockWithADelete(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Harbor one")
	fixture.scene("scene-b", "Harbor two")
	fixture.scene("scene-c", "Harbor three")
	fixture.documents()
	fixture.run(`UPDATE scenes SET title=title||' dusk'`)
	tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err := fixture.deleting("scenes", "scene-b")(tx); err != nil {
		t.Fatal(err)
	}
	read := make(chan error, 1)
	go func() { _, err := fixture.scenePage("harbor"); read <- err }()
	// The search skips scene-b and returns. One that waited for it would hold scene-a's document now.
	fixture.returnedOrBlocked(tx, read)
	if err := fixture.deleting("scenes", "scene-a")(tx); err != nil {
		t.Errorf("delete: %v", err)
	} else if err := tx.Commit(); err != nil {
		t.Error(err)
	}
	if err := <-read; err != nil {
		t.Errorf("search: %v", err)
	}
	fixture.wantSearch("after the delete", "scene-c")
}

// A row that its transaction updated and then deleted is waited for, not skipped, so the refresh can
// lose a deadlock with that delete: it runs again. The delete never looks for a deadlock itself here.
func TestSearchRefreshRunsAgainAfterADeadlock(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	for _, reader := range []struct {
		name string
		read func() error
	}{
		{"search", func() error { _, err := fixture.scenePage("harbor"); return err }},
		{"background refresh", func() error { _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 25); return err }},
	} {
		fixture.run(`DELETE FROM scenes`)
		fixture.documents()
		fixture.scene("scene-a", "Harbor one")
		fixture.scene("scene-b", "Harbor two")
		fixture.scene("scene-c", "Harbor three")
		tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		for _, statement := range []string{`SET LOCAL deadlock_timeout='1h'`, `UPDATE scenes SET updated_at=updated_at WHERE id='scene-b'`,
			`DELETE FROM scenes WHERE id='scene-b'`} {
			if _, err := tx.ExecContext(fixture.ctx, statement); err != nil {
				t.Fatal(err)
			}
		}
		read := make(chan error, 1)
		go func() { read <- reader.read() }()
		if fixture.returnedOrBlocked(tx, read) {
			t.Fatalf("%s returned without waiting for the delete: %v", reader.name, <-read)
		}
		if err := fixture.deleting("scenes", "scene-a")(tx); err != nil {
			t.Fatalf("%s: delete: %v", reader.name, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-read; err != nil {
			t.Errorf("%s: %v", reader.name, err)
		}
		fixture.wantSearch(reader.name, "scene-c")
	}
}

// The time limit also covers a search's second batch, here the one that reaches the row being deleted. What
// the first batch refreshed is kept.
func TestSearchBoundsEveryBatchItRefreshes(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.database.searchReads.total = 3 * time.Second
	fixture.run(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
		SELECT 'scene-'||n, ?, 'Lantern', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z' FROM generate_series(1,?::int) n`,
		defaultLibraryID, defaultSearchReadLimits.batch)
	fixture.scene("scene-last", "Harbor")
	tx, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(fixture.ctx, `UPDATE scenes SET updated_at=updated_at WHERE id='scene-last'`); err != nil {
		t.Fatal(err)
	}
	if err := fixture.deleting("scenes", "scene-last")(tx); err != nil {
		t.Fatal(err)
	}
	page, err := fixture.database.ListScenesPage(fixture.ctx, ListScenesPageParams{LibraryID: defaultLibraryID, Query: "lantern", Limit: 10})
	if err != nil || len(page.Items) != 10 {
		t.Errorf("search found %d scenes: %v", len(page.Items), err)
	}
}

// A refresh that keeps losing deadlocks stops after a few attempts: the search reads what is indexed
// and the queue is kept. Another error is not tried again and still fails the search.
func TestSearchRefreshAttemptsAreBounded(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Harbor one")
	fixture.documents()
	fixture.run(`UPDATE scenes SET title='Lantern' WHERE id='scene-a'`)
	fixture.run(`CREATE SEQUENCE refresh_attempts`)
	attempts := func(code string, search func() error) int {
		t.Helper()
		fixture.run(`ALTER SEQUENCE refresh_attempts RESTART`)
		// A sequence keeps counting when its transaction rolls back.
		fixture.run(`CREATE OR REPLACE FUNCTION velvet_search_refresh_scenes(ids VARCHAR[]) RETURNS void LANGUAGE plpgsql AS $$
			BEGIN PERFORM nextval('refresh_attempts'); RAISE EXCEPTION 'refused' USING ERRCODE='` + code + `'; END $$`)
		err := search()
		if failed := err != nil; failed != (code != "40P01") {
			t.Errorf("search with %s: %v", code, err)
		}
		var count int
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT nextval('refresh_attempts')-1`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	search := func() error {
		got, err := fixture.scenePage("harbor")
		if err == nil && !slices.Equal(got, []string{"scene-a"}) {
			t.Errorf("search read %v, want the document as it was", got)
		}
		return err
	}
	if got := attempts("40P01", search); got != 1+searchDeadlockRetries {
		t.Errorf("a deadlock ran the batch %d times", got)
	}
	if got := attempts("23503", search); got != 1 {
		t.Errorf("another error ran the batch %d times", got)
	}
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 25); err == nil {
		t.Error("the background refresh hid its error")
	}
	var queued int
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT COUNT(*) FROM scene_search_dirty`).Scan(&queued); err != nil || queued == 0 {
		t.Errorf("%d scenes queued (%v), want the renamed one", queued, err)
	}
}

func TestSearchRefreshKeepsWhatADeleteLeaves(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Harbor one")
	fixture.scene("scene-b", "Harbor two")
	read := func() error { _, err := fixture.scenePage("harbor"); return err }

	if err := fixture.duringRefresh(fixture.deleting("scenes", "scene-a"), false, read); err != nil {
		t.Errorf("delete that rolls back: %v", err)
	}
	fixture.wantSearch("delete that rolls back", "scene-a", "scene-b")

	if err := fixture.duringRefresh(func(tx *sql.Tx) error {
		if err := fixture.deleting("scenes", "scene-a")(tx); err != nil {
			return err
		}
		_, err := tx.ExecContext(fixture.ctx, `INSERT INTO scenes (id,library_id,title,created_at,updated_at)
			SELECT 'scene-a', library_id, 'Harbor again', created_at, updated_at FROM scenes WHERE id='scene-b'`)
		return err
	}, true, read); err != nil {
		t.Errorf("delete and re-create: %v", err)
	}
	fixture.wantSearch("delete and re-create", "scene-a", "scene-b")
	if document := fixture.documents()["scene-a"]; !strings.Contains(document, "harbor again") {
		t.Errorf("re-created scene's document: %q", document)
	}

	// A merged tag is deleted and its scenes move to the tag that stays.
	fixture.entity("tag-a", "tag", "Lantern")
	fixture.entity("tag-b", "tag", "Beacon")
	fixture.link("scene-a", "tag-a")
	if err := fixture.duringRefresh(func(tx *sql.Tx) error {
		return fixture.database.mergeCatalogEntitiesTx(fixture.ctx, tx, "tag-b", "tag-a", "same tag")
	}, true, read); err != nil {
		t.Errorf("tag merge: %v", err)
	}
	fixture.wantSearch("tag merge", "scene-a", "scene-b")
	if got, err := fixture.scenePage("beacon"); err != nil || !slices.Equal(got, []string{"scene-a"}) {
		t.Errorf("search by the kept tag: %v (%v)", got, err)
	}

	// A merged scene keeps its row and its document; the page lists the scene it merged into.
	fixture.run(`UPDATE scenes SET title=title||' dusk'`)
	if err := fixture.duringRefresh(func(tx *sql.Tx) error {
		return fixture.database.mergeSceneIdentityTx(fixture.ctx, tx, "scene-a", "scene-b", "test", "combine")
	}, true, read); err != nil {
		t.Errorf("scene merge: %v", err)
	}
	fixture.wantSearch("scene merge", "scene-b")
}

// The content category refresh locks the scenes it decides; a search still reads what was written
// to them before it. Not parallel: it sets a test seam.
func TestSearchReadsAWriteWhileTheSceneIsCategorized(t *testing.T) {
	fixture := newSearchInternalFixture(t)
	for _, documented := range []bool{false, true} {
		title := fmt.Sprintf("Harbor %v", documented)
		if documented {
			fixture.run(`UPDATE scenes SET title=? WHERE id='scene-a'`, title)
		} else {
			fixture.scene("scene-a", title)
		}
		fixture.run(`INSERT INTO content_category_dirty_scenes (scene_id) VALUES ('scene-a') ON CONFLICT DO NOTHING`)
		searched := false
		contentCategoryBeforeSceneWrite = func() {
			if searched {
				return
			}
			searched = true
			if got, err := fixture.scenePage(title); err != nil || !slices.Equal(got, []string{"scene-a"}) {
				t.Errorf("search, documented %v: %v (%v)", documented, got, err)
			}
		}
		err := fixture.database.RefreshContentCategoriesNow(fixture.ctx)
		contentCategoryBeforeSceneWrite = nil
		if err != nil || !searched {
			t.Fatalf("category refresh: %v, searched %v", err, searched)
		}
	}
}

// Searches, the background refresh, renames and deletes run at once: nothing fails, and a scene
// that stays is in every search. A delete of several scenes can still lose a deadlock with a refresh
// that waits for a scene updated after its snapshot; it is then repeated.
func TestSearchWhileScenesAreDeleted(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-kept", "Harbor kept")
	ctx, cancel := context.WithTimeout(fixture.ctx, 3*time.Second)
	defer cancel()
	var group sync.WaitGroup
	var searches, deletes, canceled atomic.Int64
	loop := func(name string, run func(round int) error) {
		group.Go(func() {
			for round := 0; ctx.Err() == nil; round++ {
				if err := run(round); err != nil {
					t.Errorf("%s: %v", name, err)
					return
				}
			}
		})
	}
	exec := func(query string, args ...any) error {
		_, err := fixture.database.sql.ExecContext(fixture.ctx, query, args...)
		return err
	}
	for worker := range 3 {
		loop("write", func(round int) error {
			prefix := fmt.Sprintf("s%d-%d-", worker, round)
			if err := exec(`INSERT INTO scenes (id,library_id,title,created_at,updated_at)
				SELECT $1||n, library_id, 'Harbor '||n, created_at, updated_at FROM scenes, generate_series(1,5) n
				WHERE id='scene-kept'`, prefix); err != nil {
				return err
			}
			if err := exec(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
				SELECT $1||'tag', library_id, 'tag', 'Harbor '||$1, $1, '', created_at, updated_at FROM scenes
				WHERE id='scene-kept'`, prefix); err != nil {
				return err
			}
			if err := exec(`UPDATE scenes SET title=title||' dusk' WHERE id LIKE $1||'%'`, prefix); err != nil {
				return err
			}
			err := exec(`DELETE FROM scenes WHERE id LIKE $1||'%'`, prefix)
			for ; deadlockDetected(err); err = exec(`DELETE FROM scenes WHERE id LIKE $1||'%'`, prefix) {
				canceled.Add(1)
			}
			if err != nil {
				return err
			}
			deletes.Add(1)
			return exec(`DELETE FROM catalog_entities WHERE id=$1||'tag'`, prefix)
		})
		loop("scene page", func(int) error {
			got, err := fixture.scenePage("harbor kept")
			if err == nil && !slices.Equal(got, []string{"scene-kept"}) {
				err = fmt.Errorf("found %v", got)
			}
			searches.Add(1)
			return err
		})
	}
	loop("background refresh", func(int) error {
		_, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 25)
		return err
	})
	group.Wait()
	t.Logf("%d searches, %d rounds of deletes, %d deletes repeated after a deadlock", searches.Load(), deletes.Load(), canceled.Load())
	fixture.wantSearch("after the run", "scene-kept")
}
