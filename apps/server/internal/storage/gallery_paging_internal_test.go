package storage

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A large import can put a run of provider portraits ahead of every browsable
// gallery. Hiding the next 2,500 sets also forces the blocked-page fallback.
func TestGalleryPagesAfterArtworkAndLongBlockRun(t *testing.T) {
	ctx := context.Background()
	db, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.sql.ExecContext(ctx, db.bind(q), args...); err != nil {
			t.Fatal(err)
		}
	}
	stamp := formatTime(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	exec(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
 VALUES ('hidden',?,'tag','Hidden','hidden','',?,?)`, defaultLibraryID, stamp, stamp)
	artwork := 100000
	if testing.Short() {
		artwork = 100
	}
	// One timestamp exercises the descending ID tie-break across both pages.
	exec(`INSERT INTO catalog_galleries (id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,created_at,updated_at,provider_content_role)
 SELECT id,?,'test',id,id,'','manual','',?,?,CASE WHEN n>2600 THEN 'artwork' ELSE '' END
 FROM (SELECT n, lpad(n::text,8,'0') id FROM generate_series(1,?::int) n) s`, defaultLibraryID, stamp, stamp, artwork+2600)
	exec(`INSERT INTO gallery_catalog_entities (gallery_id,entity_id) SELECT lpad(n::text,8,'0'),'hidden' FROM generate_series(101,2600) n`)
	exec("ANALYZE catalog_galleries")
	exec("ANALYZE gallery_catalog_entities")
	for _, tc := range []struct {
		blocks ContentBlocks
		total  int
	}{{ContentBlocks{}, 2600}, {ContentBlocks{EntityIDs: []string{"hidden"}}, 100}} {
		var after time.Time
		var id string
		for offset := 0; offset < 100; offset += 50 {
			start := time.Now()
			page, err := db.ListAllowedCatalogGalleries(ctx, defaultLibraryID, after, id, 50, "", tc.blocks)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("artwork=%d blocked=%d offset=%d elapsed=%v", artwork, 2600-tc.total, offset, time.Since(start))
			if len(page.Items) != 50 || page.Total != int64(tc.total) || page.HasMore != (offset+50 < tc.total) {
				t.Fatalf("offset %d: length %d total %d more %t", offset, len(page.Items), page.Total, page.HasMore)
			}
			for i, g := range page.Items {
				if want := fmt.Sprintf("%08d", tc.total-offset-i); g.ID != want {
					t.Fatalf("at %d: got %s want %s", offset+i, g.ID, want)
				}
				after, id = g.CreatedAt, g.ID
			}
		}
	}
}
