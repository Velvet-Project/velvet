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
