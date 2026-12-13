package storage

import (
	"context"
	"testing"
	"time"
)

func TestBrowseImageVisibilityTracksAlbumChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.sql.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want int) {
		t.Helper()
		found, err := db.SearchCatalog(ctx, SearchCatalogParams{
			LibraryID: defaultLibraryID, Kinds: []DiscoveryKind{DiscoveryImage, DiscoveryFile},
			Sort: "name", Direction: "asc", Limit: 24,
		})
		if err != nil || len(found.Items) != want || (want > 0 && (found.Items[0].ID != "pic" || len(found.Counts) != 1 || found.Counts[0].Total != int64(want))) {
			t.Fatalf("discovery: want %d visible images, got %#v, %v", want, found, err)
		}
		var pending bool
		if err := db.sql.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM browse_page_changes WHERE kind='image')`).Scan(&pending); err != nil || pending {
			t.Fatalf("discovery did not commit image membership: pending=%v err=%v", pending, err)
		}
		page, err := db.ListCatalogImages(ctx, defaultLibraryID, time.Time{}, "", 24)
		if err != nil || page.Total != int64(want) || len(page.Items) != want {
			t.Fatalf("images: want %d got %d, %v", want, page.Total, err)
		}
	}
	check(0)
	now := formatTime(time.Now().UTC())
	exec(`INSERT INTO catalog_images(id,library_id,blob_sha256,identity_namespace,identity_key,title,description,width,height,created_at,updated_at)
 VALUES ('pic',$1,'','test','pic','Picture','',1,1,$2,$2)`, defaultLibraryID, now)
	check(1)
	exec(`INSERT INTO catalog_galleries(id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,created_at,updated_at,provider_content_role)
 VALUES ('album',$1,'test','album','Album','','folder','',$2,$2,'artwork')`, defaultLibraryID, now)
	exec(`INSERT INTO gallery_items(gallery_id,image_id,position) VALUES('album','pic',0)`)
	check(0)
	exec(`UPDATE catalog_galleries SET provider_content_role='photo_set' WHERE id='album'`)
	// A refresh acknowledges only changes visible in its own snapshot.
	tx, err := db.browseSnapshot(ctx, "image")
	if err != nil || tx == nil {
		t.Fatalf("snapshot: %v", err)
	}
	defer tx.Rollback()
	// A second reader must wait for the projection instead of immediately
	// dispatching a full visibility scan. It must still respect cancellation.
	waiting, cancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer cancel()
	second, waitErr := db.browseSnapshot(waiting, "image")
	if second != nil {
		second.Rollback()
	}
	if waiting.Err() == nil || waitErr == nil || second != nil {
		t.Fatalf("competing refresh bypassed wait: %v", waitErr)
	}
	exec(`UPDATE catalog_galleries SET provider_content_role='artwork' WHERE id='album'`)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check(0)
	exec(`DELETE FROM gallery_items WHERE gallery_id='album'`)
	check(1)
	exec(`UPDATE catalog_images SET description='Revised' WHERE id='pic'`)
	var n int
	if err := db.sql.QueryRowContext(ctx, `SELECT count(*) FROM browse_page_changes WHERE kind='image'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("metadata invalidated membership: %d %v", n, err)
	}
	exec(`UPDATE catalog_images SET updated_at='2026-01-01T00:00:00Z' WHERE id='pic'`)
	dates, err := db.SearchCatalog(ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Kinds: []DiscoveryKind{DiscoveryImage}, Sort: "updated_at", Direction: "desc", ResultMode: "items", Limit: 1})
	if err != nil || len(dates.Items) != 1 || dates.Items[0].SortValue != "2026-01-01T00:00:00Z" {
		t.Fatalf("updated date %+v: %v", dates, err)
	}
	exec(`UPDATE catalog_images SET title='Renamed' WHERE id='pic'`)
	check(1)
	var name string
	if err := db.sql.QueryRowContext(ctx, `SELECT image_name FROM browse_page_members WHERE kind='image' AND id='pic'`).Scan(&name); err != nil || name != "renamed" {
		t.Fatalf("renamed key %q: %v", name, err)
	}
	exec(`DELETE FROM catalog_images WHERE id='pic'`)
	check(0)
}

func TestDurableBrowsePagesShareFilmAndSceneChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var logged int
	if err := db.sql.QueryRowContext(ctx, `SELECT count(*) FROM pg_class WHERE oid IN
 ('browse_page_members'::regclass,'browse_page_ready'::regclass,'browse_page_changes'::regclass)
 AND relpersistence='p'`).Scan(&logged); err != nil || logged != 3 {
		t.Fatalf("durable browse tables: %d, %v", logged, err)
	}
	if _, err = db.sql.ExecContext(ctx, `INSERT INTO scenes(id,library_id,title,created_at,updated_at,content_type_override)
 VALUES('one',$1,'One',$2,$2,'film')`, defaultLibraryID, formatTime(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	check := func(kind string) {
		t.Helper()
		if err := db.MaintainBrowsePages(ctx); err != nil {
			t.Fatal(err)
		}
		var actual string
		var pending, ready int
		if err := db.sql.QueryRowContext(ctx, `SELECT kind,(SELECT count(*) FROM browse_page_changes),
 (SELECT count(*) FROM browse_page_ready) FROM browse_page_members WHERE id='one'`).Scan(&actual, &pending, &ready); err != nil || actual != kind || pending != 0 || ready != 2 {
			t.Fatalf("after maintenance kind=%q pending=%d ready=%d err=%v", actual, pending, ready, err)
		}
		for _, filter := range []string{"film", "scene"} {
			page, err := db.ListScenesPage(ctx, ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: filter, Limit: 24})
			var want int64
			if filter == kind {
				want = 1
			}
			if err != nil || page.Total != want || int64(len(page.Items)) != want {
				t.Fatalf("%s page got %d want %d: %v", filter, page.Total, want, err)
			}
		}
	}
	check("film")
	for _, kind := range []string{"scene", "film"} {
		if _, err := db.sql.ExecContext(ctx, `UPDATE scenes SET content_type_override=$1 WHERE id='one'`, kind); err != nil {
			t.Fatal(err)
		}
		check(kind)
	}
}

func TestCatalogVisibility(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	check := func(library string, scenes, films bool) {
		t.Helper()
		got, err := db.CatalogVisibility(ctx, library)
		if err != nil || got != (CatalogVisibility{Scenes: scenes, Films: films}) {
			t.Fatalf("visibility %+v, %v, want scenes=%t films=%t", got, err, scenes, films)
		}
	}
	check(defaultLibraryID, false, false)
	if _, err := db.sql.ExecContext(ctx, `INSERT INTO scenes(id,library_id,title,created_at,updated_at,content_type_override)
 VALUES('one',$1,'One',$2,$2,'film'),('two',$1,'Two',$2,$2,'scene')`, defaultLibraryID, formatTime(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	tx, err := db.browseSnapshot(ctx, "scene")
	if err != nil || tx == nil {
		t.Fatalf("snapshot: %v", err)
	}
	defer tx.Rollback()
	pending, err := db.CatalogVisibility(ctx, defaultLibraryID)
	if err != nil || !pending.Pending || !pending.Scenes || !pending.Films {
		t.Fatalf("busy: %+v %v", pending, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	check(defaultLibraryID, true, true)
	check("other", false, false)
	if _, err := db.sql.ExecContext(ctx, `UPDATE scenes SET content_type_override='film' WHERE id='two'`); err != nil {
		t.Fatal(err)
	}
	check(defaultLibraryID, false, true)
}
