package storage

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The large fixture is opt-in. Most files are non-video assets. Some video
// files appear in multiple locations, and a source has nested folder rules.
func TestContentTypeBrowseEvidence(t *testing.T) {
	if os.Getenv("VELVET_PERF_CONTENT_TYPES") != "1" {
		t.Skip("set VELVET_PERF_CONTENT_TYPES=1 for browse timings")
	}
	scenes, err := strconv.Atoi(os.Getenv("VELVET_PERF_SCENES"))
	if err != nil || scenes < 100 {
		scenes = 20000
	}
	files := scenes * 200 / 39
	ctx := context.Background()
	db, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	started := time.Now()
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, db.bind(stmt), args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`SET LOCAL session_replication_role = replica`)
	exec(`INSERT INTO library_sources(id,name,name_key,kind,locator,locator_hash,enabled,content_type,organization_json,created_at,updated_at)
 SELECT kind,kind,kind,'filesystem','/'||kind,kind,true,kind,CASE WHEN kind='film' THEN
 '{"folderRules":[{"folder":"supplements","contentType":"mixed"},{"folder":"supplements/clips","contentType":"scene"}]}' ELSE '{}' END,
 '2026-12-01T00:00:00Z','2026-12-01T00:00:00Z' FROM (VALUES ('film'),('scene'),('gallery')) AS src(kind)`)
	exec(`INSERT INTO scenes(id,library_id,title,created_at,updated_at,content_type_override)
 SELECT md5('s'||i),?,'Title '||i,'2026-12-01T00:00:00Z','2026-12-01T00:00:00Z',CASE WHEN i%197=0 THEN 'film' END FROM generate_series(1,?::integer) i`, defaultLibraryID, scenes)
	exec(`INSERT INTO editions(id,scene_id,position,name,created_at)
 SELECT md5('e'||i),md5('s'||i),0,'','2026-12-01T00:00:00Z' FROM generate_series(1,?::integer) i`, scenes)
	exec(`INSERT INTO presentations(id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,eye_order,lens_profile,flat_view_mode,created_at)
 SELECT md5('p'||i),md5('e'||i),0,'video','flat',0,0,'mono','','','','2026-12-01T00:00:00Z' FROM generate_series(1,?::integer) i`, scenes)
	exec(`INSERT INTO renditions(id,presentation_id,blob_id,position,label,container,video_codec,audio_codec,width,height,bitrate,duration_ms,created_at)
 SELECT md5('r'||i),md5('p'||i),md5('b'||i),0,'','mp4','h264','aac',1920,1080,1,60000,'2026-12-01T00:00:00Z' FROM generate_series(1,?::integer) i`, scenes)
	exec(`INSERT INTO file_locations(id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,updated_at)
 SELECT md5('l'||i),?,CASE WHEN i>?::integer THEN 'gallery' WHEN i>?::integer OR i%20=0 THEN 'film' ELSE 'scene' END,
 md5('b'||(CASE WHEN i>?::integer AND i<=?::integer THEN i-?::integer ELSE i END)),
 CASE WHEN i%400=0 THEN 'supplements/clips/' WHEN i%200=0 THEN 'supplements/' ELSE 'archive/' END || i || '.mp4', md5('h'||i),1000,
 '2026-12-01T00:00:00Z','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z' FROM generate_series(1,?::integer) i`, defaultLibraryID, scenes+scenes/100, scenes, scenes, scenes+scenes/100, scenes, files)
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := db.sql.ExecContext(ctx, "ANALYZE"); err != nil {
		t.Fatal(err)
	}
	t.Logf("loaded %d scenes and %d locations in %s", scenes, files, time.Since(started))
	// Run EXPLAIN under the same per-query parallelism as the browser.
	db.sql.SetMaxOpenConns(1)
	if _, err := db.sql.ExecContext(ctx, strings.Replace(serialClassificationSQL, "SET LOCAL", "SET", 1)); err != nil {
		t.Fatal(err)
	}
	old := `SELECT count(*) FROM scenes scene WHERE scene.library_id=? AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id) AND ` + sceneContentTypeSQL + `=?`
	t.Logf("correlated count:\n%s", explainQuery(t, ctx, db, old, defaultLibraryID, "film"))
	filtered := `scenes scene WHERE scene.library_id=? AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)`
	t.Logf("grouped count and keys:\n%s", explainQuery(t, ctx, db, classifiedScenePageSQL(filtered, "scene.created_at", "", "DESC", "", false), defaultLibraryID, defaultLibraryID, "film", 51))
	for _, kind := range []string{"film", "scene", "conflict", "unclassified"} {
		var total int64
		duration := medianDuration(t, 3, func() error {
			page, err := db.ListScenesPage(ctx, ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: kind, Limit: 50})
			if err != nil {
				return err
			}
			total = page.Total
			for _, item := range page.Items {
				if item.ContentType != kind {
					return fmt.Errorf("wanted %s got %s", kind, item.ContentType)
				}
			}
			return nil
		})
		t.Logf("%s browse, %d matches, median %s", kind, total, duration)
	}
}

// Compare filtered pages to the detail/summary resolver, including repeat sort
// keys, an empty last page and arbitrary files shared with another library.
func TestContentTypeBrowseMatchesSummaries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db, err := Open(ctx, upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	loadQueryPlanFixture(t, ctx, db, 12, true)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.sql.ExecContext(ctx, db.bind(query), args...); err != nil {
			t.Fatal(err)
		}
	}
	addSource := func(library, kind string, rules ...SourceFolderRule) string {
		t.Helper()
		s, err := db.CreateLibrarySource(ctx, CreateLibrarySourceParams{LibraryID: library, Name: library + kind, Kind: LibrarySourceKindFilesystem, Enabled: true, Locator: t.TempDir(), ContentType: kind, Organization: &SourceOrganization{FolderRules: rules}})
		if err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	films := addSource(defaultLibraryID, "mixed", SourceFolderRule{Folder: "features", ContentType: "film"}, SourceFolderRule{Folder: "features/clips", ContentType: "scene"}, SourceFolderRule{Folder: "features/skip", ContentType: "gallery"})
	clips := addSource(defaultLibraryID, "scene")
	foreign := addSource(perfSmallLibraryID, "scene")
	copyAt := func(index int, library, source, dir string) {
		t.Helper()
		file := fmt.Sprintf("%s/%d.mp4", dir, index)
		exec(`INSERT INTO file_locations(id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,updated_at)
   VALUES (?,?,?,?,?,?,1000,'2026-12-01T00:00:00Z','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z','2026-12-01T00:00:00Z')`,
			fmt.Sprintf("%d%s", index, dir), library, source, fmt.Sprintf("bs%07d", index), file, file)
	}
	for index := 0; index < 8; index++ {
		copyAt(index, defaultLibraryID, films, "features")
	}
	copyAt(0, perfSmallLibraryID, foreign, "foreign")
	copyAt(1, defaultLibraryID, clips, "copy")
	copyAt(2, defaultLibraryID, clips, "copy")
	copyAt(8, defaultLibraryID, films, "features/clips")
	copyAt(10, defaultLibraryID, films, "features/skip")
	exec(`UPDATE scenes SET content_type_override='film' WHERE id='s0000002'`)
	list := func(params ListScenesPageParams) ScenePage {
		t.Helper()
		params.LibraryID = defaultLibraryID
		page, err := db.ListScenesPage(ctx, params)
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	for kind, count := range map[string]int{"scene": 1, "film": 7, "unclassified": 2, "conflict": 1} {
		page := list(ListScenesPageParams{ContentType: kind, Limit: 20})
		if int(page.Total) != count || len(page.Items) != count {
			t.Fatalf("%s count %d, rows %d want %d", kind, page.Total, len(page.Items), count)
		}
		for _, item := range page.Items {
			if item.ContentType != kind {
				t.Fatalf("%s: summary %s, filter %s", item.ID, item.ContentType, kind)
			}
		}
	}
	if page := list(ListScenesPageParams{ContentType: "conflict", SourceIDs: []string{films}, Limit: 20}); page.Total != 1 {
		t.Fatalf("source filter hid conflict: %+v", page)
	}
	film := list(ListScenesPageParams{ContentType: "film", Limit: 1}).Items[0]
	exec(`INSERT INTO scene_metadata_overrides (scene_id,field_name,value_json,updated_at) VALUES (?,'releaseDate','"1997-07-01"','2026-01-01T00:00:00Z')`, film.ID)
	for _, order := range []string{"created_at", "duration", SceneSortReleaseDate} {
		if page := list(ListScenesPageParams{ContentType: "film", ReleaseYear: 1997, Limit: 1, Sort: order}); page.Total != 1 || len(page.Items) != 1 || page.Items[0].ID != film.ID {
			t.Fatalf("year filter %s: %+v", order, page)
		}
	}
	for _, sort := range []string{"created_at", "updated_at", "title", "duration", SceneSortReleaseDate} {
		params := ListScenesPageParams{Sort: sort, Direction: "asc", Limit: 20}
		var want []string
		for _, item := range list(params).Items {
			if item.ContentType == "film" {
				want = append(want, item.ID)
			}
		}
		params.ContentType = "film"
		params.Limit = 3
		var got []string
		for len(got) <= len(want) {
			page := list(params)
			bounded := params
			bounded.PageCountOnly = true
			limited := list(bounded)
			if limited.Total != int64(len(page.Items)) || limited.HasMore != page.HasMore || !slices.EqualFunc(limited.Items, page.Items, func(a, b Scene) bool { return a.ID == b.ID }) {
				t.Fatalf("%s page-only count changed navigation", sort)
			}
			if page.Total != int64(len(want)) {
				t.Fatalf("%s total %d, want %d", sort, page.Total, len(want))
			}
			if len(page.Items) == 0 {
				break
			}
			for _, item := range page.Items {
				got = append(got, item.ID)
			}
			last := page.Items[len(page.Items)-1]
			params.AfterID = last.ID
			params.AfterValue = page.LastSortValue
			switch sort {
			case "created_at":
				params.AfterValue = formatTime(last.CreatedAt)
			case "updated_at":
				params.AfterValue = formatTime(last.UpdatedAt)
			case "duration":
				params.AfterValue = strconv.FormatInt(last.DurationMS, 10)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s got %v, want %v", sort, got, want)
		}
		params.Before = true
		page := list(params)
		if len(page.Items) != 3 || page.Items[0].ID != want[len(want)-4] || page.Items[2].ID != want[len(want)-2] {
			t.Fatalf("wrong %s reverse page", sort)
		}
	}

	// Even with no film source left, a manual override remains visible.
	exec(`UPDATE file_locations SET available=false WHERE source_id=?`, films)
	if page := list(ListScenesPageParams{ContentType: "film", Limit: 20}); page.Total != 1 || page.Items[0].ID != "s0000002" {
		t.Fatal("lost manual film override")
	}
	exec(`UPDATE file_locations SET available=true WHERE source_id=?`, films)
	// A single source beyond the probe budget must fall back to the full
	// reduction. Repeated locations must not inflate the total.
	exec(`INSERT INTO file_locations(id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,updated_at)
SELECT 'extra-'||i,library_id,source_id,blob_id,'features/'||i||'-copy.mp4',md5(i::text),size_bytes,modified_at,observed_at,created_at,updated_at
FROM file_locations CROSS JOIN generate_series(1,4100) i WHERE id='0features'`)
	if page := list(ListScenesPageParams{ContentType: "film", Limit: 20}); page.Total != 7 || len(page.Items) != 7 {
		t.Fatal("truncated film candidates")
	}

	// Mixed source folder rules, availability, film overrides, VR and square
	// renditions are evaluated before clipping a page.
	exec(`UPDATE renditions SET width=1080,height=1920`)
	exec(`UPDATE file_locations SET available=true WHERE source_id=?`, films)
	exec(`UPDATE scenes SET content_type_override='scene' WHERE id IN ('s0000003','s0000004','s0000005')`)
	exec(`UPDATE presentations SET stereo_layout='side_by_side' WHERE id='qs0000004'`)
	exec(`UPDATE renditions SET width=1920 WHERE id='rs0000005'`)
	portrait := ListScenesPageParams{Portrait: true, Limit: 1}
	one := list(portrait)
	if one.Total != 2 || !one.HasMore || len(one.Items) != 1 {
		t.Fatalf("portrait total %d", one.Total)
	}
	portrait.AfterID = one.Items[0].ID
	portrait.AfterValue = formatTime(one.Items[0].CreatedAt)
	two := list(portrait)
	if two.Total != 2 || two.HasMore || len(two.Items) != 1 || two.Items[0].ID == one.Items[0].ID {
		t.Fatal("portrait keyset")
	}
	exec(`UPDATE file_locations SET available=false WHERE source_id=?`, films)
	// The formerly conflicting copy at the other enabled location is now a scene.
	if got := list(ListScenesPageParams{Portrait: true, Limit: 10}); got.Total != 1 || got.Items[0].ID != "s0000001" {
		t.Fatal("unavailable portrait included")
	}
	exec(`UPDATE library_sources SET enabled=false WHERE id=?`, clips)
	exec(`UPDATE scenes SET content_type_override=NULL`)
	if got := list(ListScenesPageParams{ContentType: "scene", Limit: 10}); got.Total != 0 {
		t.Fatal("disabled source remained in scene index")
	}
}
