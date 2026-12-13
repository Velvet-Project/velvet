package storage

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDiscoveryNamePageTiesAndLongPaths(t *testing.T) {
	f := newSearchInternalFixture(t)
	f.scene("s", "Alpha")
	f.entity("e", "performer", "alpha")
	now := formatTime(time.Now().UTC())
	f.run(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) VALUES ('blob-source',?,1,?)`, strings.Repeat("f", 64), now)
	f.run(`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,created_at,updated_at) VALUES ('source','Source','source','filesystem','/media','media',TRUE,?,?)`, now, now)
	for id, path := range map[string]string{"a": "Alpha", "b": "ALPHA", "c": "b" + strings.Repeat("x", 3000), "d": "Omega"} {
		f.run(`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,updated_at) VALUES (?,?,'source','blob-source',?,?,1,?,?,?,?)`, id, defaultLibraryID, path, id, now, now, now, now)
	}
	check := func(direction string, want string) {
		t.Helper()
		p := SearchCatalogParams{LibraryID: defaultLibraryID, Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryPerformer, DiscoveryFile}, Limit: 1, Direction: direction}
		for i := 0; i <= len(want); i++ {
			page, err := f.database.SearchCatalog(f.ctx, p)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Contains(page.Counts, DiscoveryCount{Kind: DiscoveryFile, Total: 4}) || page.HasMore != (i+1 < len(want)) {
				t.Fatalf("page %d counts %v more %v", i, page.Counts, page.HasMore)
			}
			if i == len(want) {
				if len(page.Items) != 0 {
					t.Fatal("unexpected extra item")
				}
				break
			}
			if len(page.Items) != 1 || page.Items[0].ID != want[i:i+1] {
				t.Fatalf("%s page %d wanted %s got %v", direction, i, want[i:i+1], page.Items)
			}
			item := page.Items[0]
			p.HasCursor, p.AfterValue, p.AfterKind, p.AfterID = true, item.SortValue, item.Kind, item.ID
		}
	}
	check("asc", "abescd")
	check("desc", "dcseba")
	f.run("UPDATE file_locations SET relative_path='Zulu' WHERE id='c'")
	check("asc", "abesdc")
}

func TestDiscoveryMarkerCountsFollowSceneScope(t *testing.T) {
	f := newSearchInternalFixture(t)
	now := formatTime(time.Now().UTC())
	add := func(id, scene string) {
		f.run(`INSERT INTO scene_markers (id,scene_id,title,start_ms,created_at,updated_at) VALUES (?,?,'Marker',0,?,?)`, id, scene, now, now)
	}
	p := SearchCatalogParams{LibraryID: defaultLibraryID, Kinds: []DiscoveryKind{DiscoveryMarker}, Limit: 1}
	check := func(want int64) {
		t.Helper()
		page, err := f.database.SearchCatalog(f.ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		if want == 0 {
			if len(page.Counts) != 0 || len(page.Items) != 0 || page.HasMore {
				t.Fatalf("expected empty page, got %+v", page)
			}
			return
		}
		if !slices.Equal(page.Counts, []DiscoveryCount{{Kind: DiscoveryMarker, Total: want}}) || len(page.Items) != 1 || page.HasMore != (want > 1) {
			t.Fatalf("want %d markers, got %+v", want, page)
		}
	}
	check(0)
	f.scene("one", "One")
	f.scene("two", "Two")
	add("a", "one")
	add("b", "two")
	check(2)
	p.ExcludeSceneIDs = []string{"one"}
	check(1)
	p.ExcludeSceneIDs = nil
	p.Category = "straight"
	check(0)
	p.Category = ""
	p.LibraryID = "other"
	f.run(`INSERT INTO libraries(id,name,name_key,created_at,updated_at) VALUES ('other','Other','other',?,?)`, now, now)
	check(0)
	f.run(`INSERT INTO scenes(id,library_id,title,created_at,updated_at) VALUES ('three','other','Three',?,?)`, now, now)
	add("c", "three")
	check(1)
	p.LibraryID = defaultLibraryID
	check(2)
	f.run("DELETE FROM scenes WHERE id='one'")
	check(1)
}

func TestDiscoveryBrowseDatePagesAndIndependentCounts(t *testing.T) {
	f := newSearchInternalFixture(t)
	f.scene("a", "Zulu")
	f.scene("b", "Alpha")
	f.entity("e", "performer", "Echo")
	f.run(`UPDATE scenes SET created_at='2020-01-01T00:00:00Z',updated_at='2021-01-01T00:00:00Z'`)
	f.run(`UPDATE catalog_entities SET created_at='2020-01-01T00:00:00Z',updated_at='2022-01-01T00:00:00Z',description='Biography'`)
	for _, sort := range []string{"name", "created_at", "updated_at"} {
		for _, direction := range []string{"asc", "desc"} {
			for _, description := range []string{"any", "present", "missing"} {
				p := SearchCatalogParams{LibraryID: defaultLibraryID, Sort: sort, Direction: direction, DescriptionState: description, Limit: 1}
				read := func(mode string) DiscoveryPage {
					t.Helper()
					p.ResultMode = mode
					page, err := f.database.SearchCatalog(f.ctx, p)
					if err != nil {
						t.Fatal(err)
					}
					return page
				}
				totals := read("counts")
				if len(totals.Items) != 0 || totals.HasMore {
					t.Fatal("counts returned a page")
				}
				var got string
				for i := 0; i < 4; i++ {
					both, items := read("both"), read("items")
					if !slices.Equal(both.Counts, totals.Counts) || len(items.Counts) != 0 || !slices.Equal(items.Items, both.Items) || items.HasMore != both.HasMore {
						t.Fatalf("split mismatch: %+v %+v %+v", both, items, totals)
					}
					if len(items.Items) == 0 {
						break
					}
					item := items.Items[0]
					got += item.ID
					if !items.HasMore {
						break
					}
					p.HasCursor, p.AfterValue, p.AfterKind, p.AfterID = true, item.SortValue, item.Kind, item.ID
				}
				want := map[string]string{"name": "bea", "created_at": "eab", "updated_at": "abe"}[sort]
				if description == "present" {
					want = "e"
				} else if description == "missing" {
					want = strings.ReplaceAll(want, "e", "")
				}
				if direction == "desc" {
					b := []byte(want)
					slices.Reverse(b)
					want = string(b)
				}
				if got != want {
					t.Fatalf("%s %s %s got %q want %q", sort, direction, description, got, want)
				}
			}
		}
	}
}

func TestDiscoveryGalleryNamesTrackVisibility(t *testing.T) {
	f := newSearchInternalFixture(t)
	now := formatTime(time.Now().UTC())
	f.run(`INSERT INTO catalog_galleries(id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,created_at,updated_at)
 VALUES ('g',?,'test','one','Album','','manual',?,?,?)`, defaultLibraryID, strings.Repeat("a", 64), now, now)
	check := func(want string) {
		t.Helper()
		var got string
		if err := f.database.sql.QueryRowContext(f.ctx, `SELECT COALESCE(string_agg(sort_name,','),'') FROM discovery_gallery_names WHERE id='g'`).Scan(&got); err != nil || got != want {
			t.Fatalf("gallery name %q, want %q: %v", got, want, err)
		}
	}
	check("album")
	f.run(`UPDATE catalog_galleries SET name='Second' WHERE id='g'`)
	check("second")
	f.run(`UPDATE catalog_galleries SET provider_content_role='artwork' WHERE id='g'`)
	check("")
	f.run(`UPDATE catalog_galleries SET provider_content_role='photo_set',gallery_kind='folder' WHERE id='g'`)
	check("")
	f.run(`UPDATE catalog_galleries SET gallery_kind='manual' WHERE id='g'`)
	check("second")
	f.run(`DELETE FROM catalog_galleries WHERE id='g'`)
	check("")
}
