package storage

import (
	"slices"
	"testing"
	"time"
)

// whileDrainHeld runs write and then read while another connection holds the search refresh lock,
// as the background refresh does while it drains a batch, and lets the lock go only once read
// waits on it (or has returned). It returns what read found.
func (fixture *searchInternalFixture) whileDrainHeld(write func(), read func() []string) []string {
	fixture.t.Helper()
	holder, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		fixture.t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(fixture.ctx, `SELECT pg_advisory_xact_lock($1)`, searchDirtyLockKey); err != nil {
		fixture.t.Fatal(err)
	}
	// The batch already took what was queued; the write queues after it.
	write()
	found := make(chan []string, 1)
	go func() { found <- read() }()
	for {
		select {
		case got := <-found:
			_ = holder.Commit()
			return got
		default:
		}
		var waiting bool
		// A bigint advisory key is its high and low 32 bits as classid and objid.
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks
			WHERE locktype='advisory' AND NOT granted AND objsubid=1
			AND classid=($1::bigint >> 32)::oid AND objid=($1::bigint & 4294967295)::oid
			AND database=(SELECT oid FROM pg_database WHERE datname=current_database()))`, searchDirtyLockKey).
			Scan(&waiting); err != nil {
			fixture.t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err := holder.Commit(); err != nil {
		fixture.t.Fatal(err)
	}
	return <-found
}

// A search reads its own writes even while the background refresh holds the queue: it waits for
// that batch, then drains what the batch did not take.
func TestSearchReadsItsWritesWhileTheBackgroundRefreshDrains(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.scene("scene-a", "Harbor walk")
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	rename := func(title string) func() {
		return func() { fixture.run(`UPDATE scenes SET title=? WHERE id='scene-a'`, title) }
	}
	for _, sort := range []string{"name", DiscoverySortRelevance} {
		title := "Lighthouse " + sort
		got := fixture.whileDrainHeld(rename(title), func() []string {
			return fixture.search(SearchCatalogParams{Query: title, Sort: sort})
		})
		if !slices.Equal(got, []string{"scene-a"}) {
			t.Errorf("catalog search by %s after a rename: %v", sort, got)
		}
	}

	// A performer's new name reaches its scenes' documents through the entity queue.
	fixture.entity("performer-a", "performer", "Ines Halden")
	fixture.link("scene-a", "performer-a")
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	got := fixture.whileDrainHeld(func() {
		fixture.run(`UPDATE catalog_entities SET name='Ines Varga', name_key='ines varga' WHERE id='performer-a'`)
	}, func() []string {
		return fixture.search(SearchCatalogParams{Query: "varga"})
	})
	if !slices.Equal(got, []string{"scene-a"}) {
		t.Errorf("catalog search after a performer rename: %v", got)
	}

	got = fixture.whileDrainHeld(rename("Marina dawn"), func() []string {
		page, err := fixture.database.ListScenesPage(fixture.ctx, ListScenesPageParams{
			LibraryID: defaultLibraryID, Query: "marina", Limit: 10})
		if err != nil {
			t.Error(err)
			return nil
		}
		ids := []string{}
		for _, scene := range page.Items {
			ids = append(ids, scene.ID)
		}
		return ids
	})
	if !slices.Equal(got, []string{"scene-a"}) {
		t.Errorf("scene list query after a rename: %v", got)
	}

	// The description filter reads the documents with no query and in every query mode.
	for _, params := range []SearchCatalogParams{{}, {Query: "marina", QueryMode: "prefix"}} {
		params.DescriptionState = "present"
		description := "A quiet " + params.QueryMode + " morning"
		got := fixture.whileDrainHeld(func() { fixture.describe("scene-a", description) }, func() []string {
			return fixture.search(params)
		})
		if !slices.Equal(got, []string{"scene-a"}) {
			t.Errorf("description filter, query %q in %q mode: %v", params.Query, params.QueryMode, got)
		}
		fixture.describe("scene-a", "")
		if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
			t.Fatal(err)
		}
	}
}

// A search waits on a running drain only so long: past the bound it reads the documents as they are.
// Unbounded, it would wait here until the test ends.
func TestSearchStopsWaitingOnALongRefresh(t *testing.T) {
	t.Parallel()
	fixture := newSearchInternalFixture(t)
	fixture.database.searchReads.total = 50 * time.Millisecond
	fixture.scene("scene-a", "Harbor walk")
	if _, err := fixture.database.RefreshSearchDocuments(fixture.ctx, 10); err != nil {
		t.Fatal(err)
	}
	holder, err := fixture.database.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback() }()
	if _, err := holder.ExecContext(fixture.ctx, `SELECT pg_advisory_xact_lock($1)`, searchDirtyLockKey); err != nil {
		t.Fatal(err)
	}
	fixture.run(`UPDATE scenes SET title='Lighthouse walk' WHERE id='scene-a'`)
	if got := fixture.search(SearchCatalogParams{Query: "harbor"}); !slices.Equal(got, []string{"scene-a"}) {
		t.Fatalf("search under a held refresh: %v, want the document as it was", got)
	}
}
