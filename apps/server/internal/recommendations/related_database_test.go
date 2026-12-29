package recommendations_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Velvet-Project/velvet-server/internal/recommendations"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// The library: scenes s00001 to s01500, the higher the newer. The seed has one performer, one studio and 32 tags.
func TestRelatedScenesComeFromEachRelationAndCanBeShown(t *testing.T) {
	t.Parallel()
	config := storagetest.Config(t)
	db, err := storage.Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	library, err := db.CreateLibrary(t.Context(), storage.CreateLibraryParams{Name: "Related"})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("pgx", config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	tx, err := raw.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	const now = `'2026-01-01T00:00:00Z'`
	for _, statement := range []string{
		`SET LOCAL session_replication_role = replica`,
		`CREATE TEMP TABLE made ON COMMIT DROP AS SELECT 's'||lpad(n::text,5,'0') id,n FROM generate_series(1,1500) n`,
		`INSERT INTO scenes (id,library_id,title,created_at,updated_at) SELECT id,'LIBRARY',id,to_char(timestamp '2026-01-01'+n*interval '1 minute','YYYY-MM-DD"T"HH24:MI:SS"Z"'),` + now + ` FROM made`,
		`INSERT INTO media_blobs (id,sha256,size_bytes,created_at) SELECT 'b'||id,lpad(n::text,64,'0'),1,` + now + ` FROM made`,
		`INSERT INTO editions (id,scene_id,position,name,created_at) SELECT 'e'||id,id,0,'',` + now + ` FROM made`,
		`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,eye_order,lens_profile,flat_view_mode,created_at)
			SELECT 'q'||id,'e'||id,0,CASE WHEN n%50=0 THEN 'vr180' ELSE 'video' END,CASE WHEN n%50=0 THEN 'equirectangular_180' ELSE 'flat' END,0,0,'mono','','','',` + now + ` FROM made`,
		`INSERT INTO renditions (id,presentation_id,blob_id,position,label,container,video_codec,audio_codec,width,height,bitrate,duration_ms,created_at)
			SELECT 'r'||id,'q'||id,'b'||id,0,'','mp4','h264','aac',1920,1080,1,1000,` + now + ` FROM made`,
		`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,created_at,updated_at) VALUES ('source','Source','source','filesystem','/source','source',TRUE,` + now + `,` + now + `)`,
		// The newest 200 scenes have no available file.
		`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,updated_at,available)
			SELECT 'f'||id,'LIBRARY','source','b'||id,id,id,1,` + now + `,` + now + `,` + now + `,` + now + `,n<=1300 FROM made`,
		`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
			SELECT id,'LIBRARY',kind,id,id,'',` + now + `,` + now + ` FROM (VALUES ('person','performer'),('studio','studio')) v(id,kind)
			UNION ALL SELECT 'tag'||lpad(n::text,2,'0'),'LIBRARY','tag','tag'||n,'tag'||n,'',` + now + `,` + now + ` FROM generate_series(1,32) n`,
		// The performer is in the newest 200 scenes and in 40 old ones.
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) SELECT id,'person',0 FROM made WHERE n>1300 OR n BETWEEN 101 AND 140 OR n=700`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) SELECT id,'studio',1 FROM made WHERE n BETWEEN 201 AND 230 OR n=700`,
		// tag01 is rare, tag32 is on nearly every scene.
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) SELECT id,'tag'||lpad(t::text,2,'0'),1+t FROM made,generate_series(1,32) t WHERE n%(1500/(t*40))=0 AND n<>700 OR n=700`,
	} {
		if _, err := tx.ExecContext(t.Context(), strings.ReplaceAll(statement, "LIBRARY", library.ID)); err != nil {
			t.Fatalf("%.70s: %v", statement, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(t.Context(), `ANALYZE`); err != nil {
		t.Fatal(err)
	}
	list := func(scene, video string, limit int) []recommendations.Item {
		t.Helper()
		items, cursor := []recommendations.Item{}, ""
		for {
			page, err := recommendations.New(db).List(t.Context(), recommendations.Request{LibraryID: library.ID, SceneID: scene, Video: video, Limit: limit, Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			items = append(items, page.Items...)
			if page.NextCursor == nil || len(items) >= 60 {
				return items
			}
			cursor = *page.NextCursor
		}
	}
	number := func(item recommendations.Item) (n int) {
		_, _ = fmt.Sscanf(item.Scene.ID, "s%05d", &n)
		return n
	}
	items := list("s00700", "", 12)
	performers := 0
	seen := map[int]bool{}
	for index, item := range items {
		n := number(item)
		if n > 1300 || n == 700 || seen[n] {
			t.Fatalf("item %d is scene %d: unavailable, the seed or repeated", index, n)
		}
		seen[n] = true
		if index < 12 && slices.ContainsFunc(item.Scene.Performers, func(p storage.SceneEntitySummary) bool { return p.ID == "person" }) {
			performers++
		}
	}
	// Ten relations are read, but a match in any tag counts: tag32, the most common, is not one of them.
	if !slices.ContainsFunc(items, func(item recommendations.Item) bool {
		return slices.ContainsFunc(item.Reasons, func(reason recommendations.Reason) bool {
			return reason.Code == "shared_tags" && slices.ContainsFunc(reason.Entities, func(tag storage.SceneEntitySummary) bool { return tag.ID == "tag32" })
		})
	}) {
		t.Fatal("a tag that was not read for candidates does not count for the score")
	}
	// The performer's newest 200 scenes cannot be shown; the 40 old ones still lead with the studio's.
	if len(items) < 60 || performers < 5 {
		t.Fatalf("%d items, %d of the first twelve with the performer", len(items), performers)
	}
	for _, item := range list("s00700", "vr", 12)[:12] {
		if number(item)%50 != 0 {
			t.Fatalf("scene %d is not VR", number(item))
		}
	}
	// A reader who leaves ends the reads at once, also in PostgreSQL.
	lock, err := raw.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock.ExecContext(t.Context(), `LOCK TABLE editions IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	waiting := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
			var count int
			if err := raw.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d reads wait, want %d", count, want)
			}
		}
	}
	reader, leave := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		_, err := recommendations.New(db).List(reader, recommendations.Request{LibraryID: library.ID, SceneID: "s00700", Limit: 12})
		ended <- err
	}()
	waiting(1)
	leave()
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatalf("the reader left: %v", err)
	}
	waiting(0)
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	// A scene without any relation gets the newest scenes that can be shown.
	if _, err := raw.ExecContext(t.Context(), `DELETE FROM scene_entity_relationships WHERE scene_id='s00001'`); err != nil {
		t.Fatal(err)
	}
	alone := list("s00001", "", 12)[:12]
	for _, item := range alone {
		if n := number(item); n > 1300 || n <= 1300-128 || item.Reasons[0].Code != "recently_added" {
			t.Fatalf("scene %d (%s) for a scene without relations", n, item.Reasons[0].Code)
		}
	}
}
