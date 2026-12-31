package storage

import (
	"fmt"
	"reflect"
	"testing"
)

// imageVisibilityFixture has 48 images named "harbor": local, managed only, in artwork, in a photo set, and mixed.
func imageVisibilityFixture(t *testing.T) *searchInternalFixture {
	t.Helper()
	fixture := newSearchInternalFixture(t)
	const at = `'2026-01-01T00:00:00Z'`
	fixture.run(`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,system_managed,created_at,updated_at)
		SELECT id,id,id,'filesystem',id,id,TRUE,id='managed',` + at + `,` + at + ` FROM unnest(ARRAY['local','managed','other']) id`)
	fixture.run(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) SELECT 'b'||i,md5(i||'')||md5(i||'x'),1,` + at + ` FROM generate_series(0,99) i`)
	fixture.run(`INSERT INTO catalog_galleries (id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,created_at,
		updated_at,provider_content_role) SELECT id,?,'test',id,id,'','provider','',`+at+`,`+at+`,CASE WHEN id LIKE 'art%' THEN 'artwork' ELSE 'photo_set' END
		FROM unnest(ARRAY['art-1','art-2','set-1','set-2']) id`, defaultLibraryID)
	fixture.run(`INSERT INTO catalog_images (id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,description,width,height,created_at,updated_at)
		SELECT 'i'||i,?,'b'||i,'','test','key-'||i,'Harbor '||i%5,'',1,1,`+at+`,`+at+` FROM generate_series(0,47) i`, defaultLibraryID)
	fixture.run(`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,updated_at)
		SELECT 'f'||i,?,CASE i%4 WHEN 0 THEN 'local' ELSE 'managed' END,'b'||i,'p'||i,'h'||i,1,`+at+`,`+at+`,`+at+`,`+at+` FROM generate_series(0,47) i`, defaultLibraryID)
	fixture.run(`INSERT INTO gallery_items (gallery_id,image_id,position)
		SELECT (ARRAY['art-1','art-2','set-1','set-2'])[1+i%4],'i'||i,i FROM generate_series(0,47) i WHERE i%6<>0`)
	fixture.entity("tag-1", "tag", "Pier")
	fixture.run(`INSERT INTO image_catalog_entities (image_id,entity_id) SELECT 'i'||i,'tag-1' FROM generate_series(0,47,3) i`)
	return fixture
}

// differing counts the images the search and the live rule disagree about, in one statement.
func (fixture *searchInternalFixture) differing() (count int) {
	fixture.t.Helper()
	if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT COUNT(*) FROM catalog_images ci
		WHERE (`+currentImageVisibilitySQL+`) IS DISTINCT FROM (`+imageVisibilitySQL+`)`).Scan(&count); err != nil {
		fixture.t.Fatal(err)
	}
	return count
}

func (fixture *searchInternalFixture) harborPages() (pages []DiscoveryPage) {
	fixture.t.Helper()
	for _, blocked := range [][]string{nil, {"tag-1"}} {
		page, err := fixture.database.SearchCatalog(fixture.ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Query: "harbor",
			Kinds: []DiscoveryKind{DiscoveryImage}, Limit: 200, ExcludeTagIDs: blocked})
		if err != nil {
			fixture.t.Fatal(err)
		}
		pages = append(pages, page)
	}
	return pages
}

func (fixture *searchInternalFixture) settle() {
	fixture.t.Helper()
	if err := fixture.database.MaintainBrowsePages(fixture.ctx); err != nil {
		fixture.t.Fatal(err)
	}
}

// Whatever change waits, a search shows the images the live rule shows, in the same order and number, with and without blocks.
func TestSearchedImagesAreVisibleAsTheLiveRuleSays(t *testing.T) {
	t.Parallel()
	fixture := imageVisibilityFixture(t)
	check := func(state string) {
		t.Helper()
		if count := fixture.differing(); count != 0 {
			t.Errorf("%s: %d images differ from the live rule", state, count)
		}
		waiting := fixture.harborPages()
		fixture.settle()
		if settled := fixture.harborPages(); !reflect.DeepEqual(waiting, settled) {
			t.Errorf("%s: the page changes once the change is stored:\n%+v\n%+v", state, waiting, settled)
		}
	}
	check("a list that was never built")
	const at = `'2026-01-02T00:00:00Z'`
	changes := []struct{ name, query string }{
		{"new image", `INSERT INTO catalog_images (id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,description,width,height,created_at,
			updated_at) SELECT 'n'||i,'` + defaultLibraryID + `','b'||(50+i),'','test','new-'||i,'Harbor new','',1,1,` + at + `,` + at + ` FROM generate_series(1,2) i`},
		{"managed file of a new image", `INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,
			created_at,updated_at) VALUES ('fn1','` + defaultLibraryID + `','managed','b51','pn1','hn1',1,` + at + `,` + at + `,` + at + `,` + at + `)`},
		{"deleted image", `DELETE FROM catalog_images WHERE id='i12'`},
		{"gallery turned into artwork", `UPDATE catalog_galleries SET provider_content_role='artwork' WHERE id='set-1'`},
		{"and back", `UPDATE catalog_galleries SET provider_content_role='photo_set' WHERE id='set-1'`},
		{"moved to another gallery", `UPDATE gallery_items SET gallery_id='set-2',position=position+100 WHERE gallery_id='art-2' AND position<20`},
		{"taken out of a gallery", `DELETE FROM gallery_items WHERE gallery_id='art-2'`},
		{"deleted gallery", `DELETE FROM catalog_galleries WHERE id='set-2'`},
		{"merged into another file", `UPDATE catalog_images SET blob_id='b8',updated_at=` + at + ` WHERE id IN ('i5','i6')`},
		{"file moved to a source of the library", `UPDATE file_locations SET source_id='other' WHERE id IN ('f9','f10')`},
		{"deleted file", `DELETE FROM file_locations WHERE id IN ('f8','f11')`},
		{"found in an archive", `INSERT INTO archive_image_locations (id,library_id,source_id,archive_location_id,archive_blob_id,member_blob_id,image_id,member_path,
			member_path_hash,size_bytes,position,available,observed_at,last_scan_id) VALUES ('a1','` + defaultLibraryID + `','local','f0','b0','b13','i13','m','m',1,0,TRUE,` + at + `,'s')`},
		{"new title", `UPDATE catalog_images SET title='Harbor again' WHERE id='i14'`},
		{"date only", `UPDATE catalog_images SET updated_at=` + at + ` WHERE id='i15'`},
		{"source turned managed", `UPDATE library_sources SET system_managed=TRUE WHERE id='local'`},
	}
	for _, change := range changes {
		fixture.run(change.query)
		var waiting int
		if err := fixture.database.sql.QueryRowContext(fixture.ctx, `SELECT COUNT(*) FROM browse_page_changes WHERE kind='image'`).Scan(&waiting); err != nil || waiting == 0 {
			t.Fatalf("%s: %d changes wait, %v", change.name, waiting, err)
		}
		check(change.name)
	}
}

// Only what a change waits for is checked live: a wrong stored row shows which of the two answered.
func TestSearchChecksOnlyWaitingImagesLive(t *testing.T) {
	t.Parallel()
	fixture := imageVisibilityFixture(t)
	fixture.settle()
	fixture.run(`DELETE FROM browse_page_members WHERE kind='image' AND id='i0'`)
	expect := func(state string, want int) {
		t.Helper()
		if count := fixture.differing(); count != want {
			t.Errorf("%s: %d images differ from the live rule, want %d", state, count, want)
		}
	}
	expect("nothing waits", 1)
	fixture.run(`UPDATE catalog_images SET updated_at='2026-01-02T00:00:00Z'`)
	expect("dates of all images wait", 1)
	fixture.run(`UPDATE catalog_images SET title='Harbor again' WHERE id='i20'`)
	expect("another image waits", 1)
	fixture.run(`UPDATE catalog_images SET title='Harbor again' WHERE id='i0'`)
	expect("the image itself waits", 0)
	fixture.run(`DELETE FROM browse_page_changes WHERE kind='image'`)
	wait := func(dependency, key string, count int) {
		fixture.run(`INSERT INTO browse_page_changes SELECT 'image',?::text,?::text||i FROM generate_series(1,?::int) i`, dependency, key, count)
	}
	wait("id", "x", 4096)
	expect("4,096 changes wait", 1)
	wait("id", "y", 1)
	expect("4,097 changes wait", 0)
	fixture.run(`DELETE FROM browse_page_changes WHERE kind='image'`)
	fixture.run(`INSERT INTO browse_page_changes VALUES ('image','reset','')`)
	expect("everything waits", 0)
	// One change that reaches more images than are looked up one by one.
	fixture.run(`DELETE FROM browse_page_changes WHERE kind='image'`)
	fixture.run(`INSERT INTO catalog_images (id,library_id,blob_id,blob_sha256,identity_namespace,identity_key,title,description,width,height,created_at,updated_at)
		SELECT 'm'||i,?,'b90','','test','many-'||i,'Many','',1,1,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(1,4097) i`, defaultLibraryID)
	fixture.settle()
	fixture.run(`DELETE FROM browse_page_members WHERE kind='image' AND id='i0'`)
	expect("the larger library is settled", 1)
	fixture.run(`INSERT INTO browse_page_changes VALUES ('image','blob','b90')`)
	expect("one change reaches 4,097 images", 0)
}

// One statement sees the list and the changes as of one moment, however writes and refreshes fall.
func TestSearchedImagesStayRightWhileTheListIsRefreshed(t *testing.T) {
	t.Parallel()
	fixture := imageVisibilityFixture(t)
	fixture.settle()
	done := make(chan error, 1)
	go func() {
		for round := range 60 {
			role := []string{"artwork", "photo_set"}[round%2]
			if _, err := fixture.database.sql.ExecContext(fixture.ctx, `UPDATE catalog_galleries SET provider_content_role=$1`, role); err != nil {
				done <- fmt.Errorf("round %d: %w", round, err)
				return
			}
			if err := fixture.database.MaintainBrowsePages(fixture.ctx); err != nil {
				done <- fmt.Errorf("round %d: %w", round, err)
				return
			}
		}
		done <- nil
	}()
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
			if count := fixture.differing(); count != 0 {
				t.Fatalf("%d images differ from the live rule", count)
			}
		}
	}
}

func TestCatalogStatisticsCombinesLocationCounts(t *testing.T) {
	t.Parallel()
	f := imageVisibilityFixture(t)
	f.run(`UPDATE file_locations SET available=FALSE WHERE id='f12'`)
	f.run(`INSERT INTO archive_image_locations (id,library_id,source_id,archive_location_id,archive_blob_id,member_blob_id,image_id,member_path,
		member_path_hash,size_bytes,position,available,observed_at,last_scan_id)
		VALUES ('a1',?,'local','f0','b0','b13','i13','m','m',99,0,TRUE,'2026-01-01T00:00:00Z','s')`, defaultLibraryID)
	stats, err := f.database.GetCatalogStatistics(f.ctx, defaultLibraryID)
	if err != nil {
		t.Fatal(err)
	}
	// The member shares a blob with a file. Only physical files add bytes.
	if stats.Blobs != 48 || stats.Locations != 49 || stats.AvailableLocations != 48 || stats.AvailableBytes != 47 || stats.Tags != 1 || stats.Studios != 0 {
		t.Fatalf("unexpected totals: %+v", stats)
	}
}
