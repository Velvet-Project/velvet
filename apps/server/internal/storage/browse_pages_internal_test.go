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
	exec(`UPDATE catalog_images SET title='Renamed' WHERE id='pic'`)
	var n int
	if err := db.sql.QueryRowContext(ctx, `SELECT count(*) FROM browse_page_changes WHERE kind='image'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("metadata invalidated membership: %d %v", n, err)
	}
	exec(`DELETE FROM catalog_images WHERE id='pic'`)
	check(0)
}
