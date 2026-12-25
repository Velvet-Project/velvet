package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

const lengthOtherLibrary = "00000000-0000-4000-8000-0000000000ff"

// referenceSceneLengthSQL is the per-scene aggregate the stored length replaces.
const referenceSceneLengthSQL = `(SELECT COALESCE(MAX(r.duration_ms),0) FROM editions e JOIN presentations p ON p.edition_id=e.id
	JOIN renditions r ON r.presentation_id=p.id WHERE e.scene_id=scene.id)`

type lengthFixture struct {
	t   *testing.T
	ctx context.Context
	db  *Database
}

func newLengthFixture(t *testing.T) *lengthFixture {
	t.Helper()
	fixture := &lengthFixture{t: t, ctx: context.Background()}
	db, err := Open(fixture.ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	fixture.db = db
	return fixture
}

func (fixture *lengthFixture) run(query string, args ...any) {
	fixture.t.Helper()
	if _, err := fixture.db.sql.ExecContext(fixture.ctx, query, args...); err != nil {
		fixture.t.Fatalf("%s: %v", query, err)
	}
}

func (fixture *lengthFixture) count(query string) (value int) {
	fixture.t.Helper()
	if err := fixture.db.sql.QueryRowContext(fixture.ctx, query).Scan(&value); err != nil {
		fixture.t.Fatalf("%s: %v", query, err)
	}
	return value
}

// seed writes scenes whose lengths sit on, beside and between the bucket
// limits, with ties, zero lengths, several files, films, unclassified titles,
// a merged title, a second library, and a tag on every third scene.
func (fixture *lengthFixture) seed(scenes int) {
	fixture.t.Helper()
	fixture.run(`INSERT INTO libraries (id,name,name_key,created_at,updated_at) VALUES ($1,'Other','other','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, lengthOtherLibrary)
	fixture.run(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at)
		VALUES ('tag',$1,'tag','Tag','tag','','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, defaultLibraryID)
	fixture.run(`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,content_type,created_at,updated_at)
		VALUES ('source','Source','source','filesystem','/source','source',TRUE,'scene','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	fixture.run(`INSERT INTO scenes (id,library_id,title,created_at,updated_at,content_type_override)
		SELECT 's'||lpad(i::text,4,'0'),CASE WHEN i%11=10 THEN $1 ELSE $2 END,'Scene '||i%5,
		'2026-01-01T00:'||lpad((i%60)::text,2,'0')||':00Z','2026-01-01T00:00:00Z',CASE WHEN i%13=12 THEN NULL WHEN i%4=3 THEN 'film' ELSE 'scene' END
		FROM generate_series(0,$3::int-1) i`, lengthOtherLibrary, defaultLibraryID, scenes)
	fixture.run(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
		SELECT id,'tag',0 FROM scenes WHERE right(id,4)::int%3=0 AND library_id=$1`, defaultLibraryID)
	fixture.run(`INSERT INTO media_blobs (id,sha256,size_bytes,created_at)
		SELECT 'b'||i,lpad(i::text,64,'0'),1,'2026-01-01T00:00:00Z' FROM generate_series(0,$1::int*2+20) i`, scenes)
	fixture.run(`INSERT INTO editions (id,scene_id,position,name,created_at) SELECT 'e'||id,id,0,'','2026-01-01T00:00:00Z' FROM scenes`)
	fixture.run(`INSERT INTO presentations (id,edition_id,position,kind,projection,horizontal_fov,vertical_fov,stereo_layout,eye_order,lens_profile,flat_view_mode,created_at)
		SELECT 'p'||id,'e'||id,0,'video','flat',0,0,'mono','','','','2026-01-01T00:00:00Z' FROM scenes`)
	fixture.run(`INSERT INTO scene_metadata_overrides (scene_id,field_name,value_json,updated_at)
		SELECT id,'releaseDate','"202'||right(id,1)::int%4||'-05-01"','2026-01-01T00:00:00Z' FROM scenes WHERE right(id,4)::int%3<>1`)
	// Every seventh scene has no file at all; every fifth has a second one.
	lengths := []int64{0, 1, 599_999, 600_000, 600_001, 1_199_999, 1_200_000, 1_200_001, 2_400_000, 2_400_001,
		3_600_000, 3_600_001, 7_200_000, 7_200_001, 9_000_000, 900_000, 900_000}
	for index := range scenes {
		if index%7 == 6 {
			continue
		}
		fixture.rendition(fmt.Sprintf("r%04d", index), fmt.Sprintf("ps%04d", index), index, lengths[index%len(lengths)])
		if index%5 == 0 {
			fixture.rendition(fmt.Sprintf("x%04d", index), fmt.Sprintf("ps%04d", index), scenes+index, lengths[(index*3+1)%len(lengths)])
		}
	}
	fixture.run(`INSERT INTO scene_identity_merges (source_scene_id,canonical_scene_id,namespace,external_id,merged_at)
		VALUES ('s0008','s0009','test','merged','2026-01-01T00:00:00Z')`)
}

func (fixture *lengthFixture) rendition(id, presentation string, blob int, length int64) {
	fixture.t.Helper()
	fixture.run(`INSERT INTO renditions (id,presentation_id,blob_id,position,label,container,video_codec,audio_codec,width,height,bitrate,duration_ms,created_at)
		VALUES ($1,$2,$3,0,'','mp4','h264','aac',1920,1080,1,$4,'2026-01-01T00:00:00Z')`, id, presentation, "b"+strconv.Itoa(blob), length)
}

type lengthRow struct {
	id     string
	length int64
}

// reference reads the whole result the way the page query did before lengths
// were stored.
func (fixture *lengthFixture) reference(params ListScenesPageParams) []lengthRow {
	fixture.t.Helper()
	query := `SELECT id,length FROM (SELECT scene.id,scene.created_at,LOWER(scene.title) title,scene.updated_at,
		COALESCE((SELECT o.value_json FROM scene_metadata_overrides o WHERE o.scene_id=scene.id AND o.field_name='releaseDate'),'"0000-00-00"') release,` + referenceSceneLengthSQL + ` length FROM scenes scene
		WHERE scene.library_id=$1 AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)`
	args := []any{params.LibraryID}
	if params.ContentType != "" {
		query += ` AND ` + sceneContentTypeSQL + `=$2`
		args = append(args, params.ContentType)
	}
	if len(params.TagIDs) > 0 {
		query += ` AND EXISTS (SELECT 1 FROM scene_entity_relationships rel WHERE rel.scene_id=scene.id AND rel.entity_id='tag')`
	}
	if len(params.ExcludeTagIDs) > 0 {
		query += ` AND NOT EXISTS (SELECT 1 FROM scene_entity_relationships rel WHERE rel.scene_id=scene.id AND rel.entity_id='tag')`
	}
	query += `) scene WHERE TRUE`
	if params.DurationMinMS != nil {
		query += fmt.Sprintf(` AND length>%d`, *params.DurationMinMS)
	}
	if params.DurationMaxMS != nil {
		query += fmt.Sprintf(` AND length<%d`, *params.DurationMaxMS)
	}
	if params.ReleaseYear != 0 {
		query += fmt.Sprintf(` AND release LIKE '"%d-%%'`, params.ReleaseYear)
	}
	column := map[string]string{"duration": "length", "release_date": "release", "updated_at": "updated_at", "created_at": "created_at", "title": "title"}[params.Sort]
	query += ` ORDER BY ` + column + ` ` + params.Direction + `,id ` + params.Direction
	rows, err := fixture.db.sql.QueryContext(fixture.ctx, query, args...)
	if err != nil {
		fixture.t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	result := []lengthRow{}
	for rows.Next() {
		var row lengthRow
		if err := rows.Scan(&row.id, &row.length); err != nil {
			fixture.t.Fatal(err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		fixture.t.Fatal(err)
	}
	return result
}

// walk reads every page forward, then every page back from the last item.
func (fixture *lengthFixture) walk(label string, params ListScenesPageParams) {
	fixture.t.Helper()
	want := fixture.reference(params)
	cursor := func(scene Scene, page ScenePage, first bool) string {
		switch params.Sort {
		case "duration":
			return strconv.FormatInt(scene.DurationMS, 10)
		case "updated_at":
			return formatTime(scene.UpdatedAt)
		case "title", "release_date":
			if first {
				return page.FirstSortValue
			}
			return page.LastSortValue
		}
		return formatTime(scene.CreatedAt)
	}
	read := func(params ListScenesPageParams) ScenePage {
		fixture.t.Helper()
		page, err := fixture.db.ListScenesPage(fixture.ctx, params)
		if err != nil {
			fixture.t.Fatalf("%s: %v", label, err)
		}
		if page.Total != int64(len(want)) {
			fixture.t.Fatalf("%s: total %d, want %d", label, page.Total, len(want))
		}
		return page
	}
	compare := func(way string, got []lengthRow) {
		fixture.t.Helper()
		if !slices.Equal(got, want) {
			fixture.t.Fatalf("%s %s:\n got %v\nwant %v", label, way, got, want)
		}
	}
	forward := []lengthRow{}
	for {
		page := read(params)
		for _, item := range page.Items {
			forward = append(forward, lengthRow{item.ID, item.DurationMS})
		}
		if len(page.Items) > 0 {
			last := page.Items[len(page.Items)-1]
			params.AfterID, params.AfterValue = last.ID, cursor(last, page, false)
		}
		if !page.HasMore {
			break
		}
	}
	compare("forward", forward)
	if len(want) == 0 {
		return
	}
	backward := []lengthRow{want[len(want)-1]}
	params.Before = true
	for {
		page := read(params)
		rows := []lengthRow{}
		for _, item := range page.Items {
			rows = append(rows, lengthRow{item.ID, item.DurationMS})
		}
		backward = append(rows, backward...)
		if !page.HasMore {
			break
		}
		params.AfterID, params.AfterValue = page.Items[0].ID, cursor(page.Items[0], page, true)
	}
	compare("backward", backward)
}

// lengthBuckets are the Web length choices, plus none and a zero limit.
func lengthBuckets() map[string][2]*int64 {
	minutes := func(value int64) *int64 { value *= 60_000; return &value }
	return map[string][2]*int64{
		"any": {}, "veryShort": {nil, minutes(10)}, "short": {minutes(10), minutes(20)}, "medium": {minutes(20), minutes(40)},
		"long": {minutes(40), minutes(60)}, "veryLong": {minutes(60), minutes(120)}, "movie": {minutes(120), nil}, "aboveZero": {minutes(0), nil},
	}
}

func (fixture *lengthFixture) compareAll(label string, limit int) {
	fixture.t.Helper()
	for bucket, limits := range lengthBuckets() {
		for _, sort := range []string{"duration", "created_at", "title", "updated_at", "release_date"} {
			for _, direction := range []string{"asc", "desc"} {
				if bucket == "any" && sort != "duration" {
					continue
				}
				for name, filter := range map[string]ListScenesPageParams{
					"scenes": {ContentType: "scene"}, "films": {ContentType: "film"}, "untyped": {},
					"films of a year": {ContentType: "film", ReleaseYear: 2023},
					"tag":             {ContentType: "scene", TagIDs: []string{"tag"}},
					"hidden tag":      {ContentType: "scene", ExcludeTagIDs: []string{"tag"}},
					"other scenes":    {ContentType: "scene", LibraryID: lengthOtherLibrary},
				} {
					params := filter
					if params.LibraryID == "" {
						params.LibraryID = defaultLibraryID
					}
					params.Sort, params.Direction, params.Limit = sort, direction, limit
					params.DurationMinMS, params.DurationMaxMS = limits[0], limits[1]
					fixture.walk(fmt.Sprintf("%s: %s %s %s %s", label, bucket, sort, direction, name), params)
				}
			}
		}
	}
}

// checkStored compares every stored length with the graph.
func (fixture *lengthFixture) checkStored(label string) {
	fixture.t.Helper()
	if err := fixture.db.MaintainBrowsePages(fixture.ctx); err != nil {
		fixture.t.Fatalf("%s: %v", label, err)
	}
	if wrong := fixture.count(`SELECT count(*) FROM browse_page_members m JOIN scenes scene ON scene.id=m.id
		WHERE m.kind IN ('scene','film') AND m.duration_ms IS DISTINCT FROM ` + referenceSceneLengthSQL); wrong != 0 {
		fixture.t.Fatalf("%s: %d stored lengths differ from the graph", label, wrong)
	}
	if missing := fixture.count(`SELECT count(*) FROM scenes scene WHERE NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=scene.id)
		AND ` + sceneContentTypeSQL + ` IN ('scene','film') AND NOT EXISTS (SELECT 1 FROM browse_page_members b WHERE b.id=scene.id AND b.kind=` + sceneContentTypeSQL + `)`); missing != 0 {
		fixture.t.Fatalf("%s: %d scenes are not listed", label, missing)
	}
}

// Stored, partly stored and unstored lengths must all list what the per-scene
// aggregate lists.
func TestSceneLengthPagesMatchTheGraphAggregate(t *testing.T) {
	t.Parallel()
	for name, prepare := range map[string]func(*lengthFixture){
		"stored": func(*lengthFixture) {},
		// Leave a wrong value in the rest: a page must not read any of them.
		"partly stored": func(fixture *lengthFixture) {
			fixture.run(`UPDATE browse_page_members SET duration_ms=CASE WHEN right(id,1) IN ('1','4','7') THEN NULL ELSE 700000 END WHERE kind IN ('scene','film')`)
		},
		"not stored": func(fixture *lengthFixture) {
			fixture.run(`UPDATE browse_page_members SET duration_ms=NULL WHERE kind IN ('scene','film')`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fixture := newLengthFixture(t)
			fixture.seed(110)
			fixture.checkStored("seed")
			prepare(fixture)
			fixture.compareAll(name, 9)
		})
	}
}

// Every other filter lists the same scenes from stored lengths as without them.
func TestStoredSceneLengthCombinesWithEveryFilter(t *testing.T) {
	t.Parallel()
	fixture := newLengthFixture(t)
	fixture.seed(66)
	fixture.run(`UPDATE scenes SET video_formats=CASE WHEN right(id,1)::int%2=0 THEN 1 ELSE 2 END`)
	fixture.run(`UPDATE renditions SET width=1080,height=1920 WHERE right(id,1)='1'`)
	fixture.checkStored("seed")
	yes, no, since := true, false, time.Date(2026, 1, 1, 0, 0, 20, 0, time.UTC)
	least := int64(1)
	filters := map[string]func(*ListScenesPageParams){
		"text":         func(p *ListScenesPageParams) { p.Query = "scene" },
		"symbols":      func(p *ListScenesPageParams) { p.Query = "%" },
		"performer":    func(p *ListScenesPageParams) { p.PerformerIDs = []string{"tag"} },
		"studio":       func(p *ListScenesPageParams) { p.StudioIDs = []string{"tag"} },
		"any tag":      func(p *ListScenesPageParams) { p.AnyTagIDs = []string{"tag", "none"} },
		"hidden scene": func(p *ListScenesPageParams) { p.ExcludeSceneIDs = []string{"s0001", "s0004"} },
		"VR":           func(p *ListScenesPageParams) { p.Video = "vr" },
		"flat":         func(p *ListScenesPageParams) { p.Video = "flat" },
		"category":     func(p *ListScenesPageParams) { p.Category = contentcategory.Straight },
		"portrait":     func(p *ListScenesPageParams) { p.Portrait = true },
		"location":     func(p *ListScenesPageParams) { p.SourceIDs = []string{"source"} },
		"available":    func(p *ListScenesPageParams) { p.AvailableOnly = true },
		"added since":  func(p *ListScenesPageParams) { p.CreatedAfter = &since },
		"interactive":  func(p *ListScenesPageParams) { p.Interactive = true },
		"organized":    func(p *ListScenesPageParams) { p.Organized = &yes },
		"unorganized":  func(p *ListScenesPageParams) { p.Organized = &no },
		"fingerprint":  func(p *ListScenesPageParams) { p.FingerprintMissing = true },
		"year":         func(p *ListScenesPageParams) { p.ReleaseYear = 2023 },
		"unmatched":    func(p *ListScenesPageParams) { p.Review = "unmatched" },
		"ambiguous":    func(p *ListScenesPageParams) { p.Review = "ambiguous" },
		"linking":      func(p *ListScenesPageParams) { p.Review = "linking" },
		"artwork":      func(p *ListScenesPageParams) { p.Review = "missing_artwork" },
	}
	list := func() map[string]string {
		pages := map[string]string{}
		for name, filter := range filters {
			for _, sort := range []string{"duration", "created_at", "title"} {
				for _, limited := range []bool{false, true} {
					params := ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: "scene", Sort: sort, Direction: "desc", Limit: 200}
					filter(&params)
					if limited {
						params.DurationMinMS = &least
					}
					page, err := fixture.db.ListScenesPage(fixture.ctx, params)
					if err != nil {
						t.Fatalf("%s by %s: %v", name, sort, err)
					}
					rows := []lengthRow{}
					for _, item := range page.Items {
						rows = append(rows, lengthRow{item.ID, item.DurationMS})
					}
					pages[fmt.Sprintf("%s by %s, limited=%t", name, sort, limited)] = fmt.Sprint(page.Total, rows)
				}
			}
		}
		return pages
	}
	stored := list()
	fixture.run(`UPDATE browse_page_members SET duration_ms=NULL WHERE kind='scene'`)
	for name, want := range list() {
		if stored[name] != want {
			t.Errorf("%s:\n got %s\nwant %s", name, stored[name], want)
		}
	}
}

func TestStoredSceneLengthFollowsTheGraph(t *testing.T) {
	t.Parallel()
	fixture := newLengthFixture(t)
	fixture.seed(44)
	fixture.checkStored("seed")
	edit := func(query string, args ...any) func() { return func() { fixture.run(query, args...) } }
	for _, step := range []struct {
		name  string
		apply func()
	}{
		{"add a longer file", func() { fixture.rendition("new-1", "ps0001", 100, 8_000_000) }},
		{"add a shorter file", func() { fixture.rendition("new-2", "ps0001", 101, 5) }},
		{"first file of an empty scene", func() { fixture.rendition("new-3", "ps0006", 102, 650_000) }},
		{"probe a longer length", edit(`UPDATE renditions SET duration_ms=9500000 WHERE id='new-2'`)},
		{"probe a shorter length", edit(`UPDATE renditions SET duration_ms=4 WHERE id='new-2'`)},
		{"probe a zero length", edit(`UPDATE renditions SET duration_ms=0 WHERE id='r0002'`)},
		{"probe a length after zero", edit(`UPDATE renditions SET duration_ms=1000000 WHERE id='r0002'`)},
		{"replace the file", edit(`UPDATE renditions SET blob_id='b103',duration_ms=1300000 WHERE id='r0003'`)},
		{"move a file to another scene", edit(`UPDATE renditions SET presentation_id='ps0004' WHERE id='new-1'`)},
		{"move a presentation", edit(`UPDATE presentations SET edition_id='es0005' WHERE id='ps0004'`)},
		{"move an edition", edit(`UPDATE editions SET scene_id='s0007' WHERE id='es0005'`)},
		{"delete a file", edit(`DELETE FROM renditions WHERE id='new-1'`)},
		{"delete a presentation", edit(`DELETE FROM presentations WHERE id='ps0001'`)},
		{"delete an edition", edit(`DELETE FROM editions WHERE id='es0003'`)},
		{"merge scenes", func() {
			fixture.run(`UPDATE editions SET scene_id='s0014' WHERE scene_id='s0011'`)
			fixture.run(`INSERT INTO scene_identity_merges (source_scene_id,canonical_scene_id,namespace,external_id,merged_at)
				VALUES ('s0011','s0014','test','two','2026-01-01T00:00:00Z')`)
		}},
		{"split scenes", func() {
			fixture.run(`DELETE FROM scene_identity_merges WHERE source_scene_id='s0011'`)
			fixture.run(`UPDATE editions SET scene_id='s0011' WHERE id='es0011'`)
		}},
		{"delete a scene", edit(`DELETE FROM scenes WHERE id='s0015'`)},
		{"turn a scene into a film", edit(`UPDATE scenes SET content_type_override='film' WHERE id='s0016'`)},
		{"move a scene to another library", edit(`UPDATE scenes SET library_id=$1 WHERE id='s0017'`, lengthOtherLibrary)},
		{"classify by location", edit(`INSERT INTO file_locations (id,library_id,source_id,blob_id,relative_path,path_hash,size_bytes,modified_at,observed_at,created_at,updated_at)
			SELECT 'l12',library_id,'source','b12','a.mp4','a',1,created_at,created_at,created_at,created_at FROM scenes WHERE id='s0012'`)},
		{"disable the location", edit(`UPDATE library_sources SET enabled=FALSE WHERE id='source'`)},
		{"enable the location", edit(`UPDATE library_sources SET enabled=TRUE WHERE id='source'`)},
		{"several edits in one transaction", func() {
			tx, err := fixture.db.sql.BeginTx(fixture.ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			for _, query := range []string{`UPDATE renditions SET presentation_id='ps0021' WHERE id='r0022'`,
				`UPDATE renditions SET duration_ms=8800000 WHERE id='r0022'`, `DELETE FROM presentations WHERE id='ps0022'`,
				`UPDATE presentations SET edition_id='es0023' WHERE id='ps0021'`} {
				if _, err := tx.ExecContext(fixture.ctx, query); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}},
		{"rebuild after many changes", edit(`INSERT INTO browse_page_changes SELECT 'scene','id','none' FROM generate_series(1,4100)`)},
		{"restore without derived rows", func() {
			fixture.run(`DELETE FROM browse_page_ready WHERE kind='scene'`)
			fixture.run(`DELETE FROM browse_page_members WHERE kind IN ('scene','film')`)
		}},
	} {
		step.apply()
		// A page read right after the edit sees it, without waiting for maintenance.
		for _, kind := range []string{"scene", "film"} {
			fixture.walk(step.name, ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: kind, Sort: "duration", Direction: "desc", Limit: 9})
		}
		fixture.checkStored(step.name)
	}
	fixture.compareAll("after every edit", 20)
	// An unchanged probe queues nothing.
	fixture.run(`UPDATE renditions SET duration_ms=duration_ms,bitrate=bitrate+1`)
	if pending := fixture.count(`SELECT count(*) FROM browse_page_changes WHERE kind='scene'`); pending != 0 {
		t.Fatalf("an unchanged length queued %d changes", pending)
	}
}

// Readers that need a refresh wait for one batch, not for the whole backfill.
func TestSceneLengthBackfillLetsWaitingReadersIn(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var lock sync.Mutex
		const batches = 200
		filled, done := 0, make(chan error, 1)
		go func() {
			done <- fillSceneLengths(t.Context(), func() (int64, bool, error) {
				if !lock.TryLock() {
					return 0, true, nil
				}
				defer lock.Unlock()
				time.Sleep(100 * time.Millisecond)
				if filled++; filled == batches {
					return 1, false, nil
				}
				return sceneLengthBackfillBatch, false, nil
			})
		}()
		// Start readers at every point of a batch and its pause.
		var readers sync.WaitGroup
		for index := range 100 {
			readers.Go(func() {
				time.Sleep(time.Duration(index) * 97 * time.Millisecond)
				started := time.Now()
				tx, err := awaitBrowseSnapshot(t.Context(), func() (*sql.Tx, error) {
					if !lock.TryLock() {
						return nil, nil
					}
					lock.Unlock()
					return new(sql.Tx), nil
				})
				if waited := time.Since(started); tx == nil || err != nil || waited > 500*time.Millisecond {
					t.Errorf("reader %d waited %v: %v", index, waited, err)
				}
			})
		}
		readers.Wait()
		if err := <-done; err != nil || filled != batches {
			t.Fatalf("%d batches: %v", filled, err)
		}
	})
}

// A refresh that keeps the lock leaves the backfill to the next pass.
func TestSceneLengthBackfillGivesWayToRefreshes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		if err := fillSceneLengths(t.Context(), func() (int64, bool, error) {
			calls++
			if calls == 3 {
				return sceneLengthBackfillBatch, false, nil
			}
			return 0, true, nil
		}); err != nil || calls != 3+sceneLengthBackfillRetries {
			t.Fatalf("%d calls: %v", calls, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := fillSceneLengths(ctx, func() (int64, bool, error) { return 0, true, nil }); !errors.Is(err, context.Canceled) {
			t.Fatalf("stopped server: %v", err)
		}
	})
}

// The upgrade must not hold the locks for the column and the trigger together:
// building the indexes commits the transaction that adds the column.
func TestSceneLengthMigrationTakesOneTableLockAtATime(t *testing.T) {
	t.Parallel()
	for _, item := range migrations {
		if item.version < migrationSceneLength {
			continue
		}
		column := strings.Contains(strings.Join(item.statements, ";"), "ALTER TABLE browse_page_members")
		trigger := strings.Contains(strings.Join(item.statements, ";"), "ON renditions")
		if column && trigger || trigger && len(item.concurrentIndexes()) == 0 {
			t.Errorf("migration %d (%s) locks both tables in one transaction", item.version, item.name)
		}
	}
}

// Rows from before the upgrade, or from an older server still running beside
// it, have no length until maintenance fills them.
func TestSceneLengthBackfillFillsOlderRows(t *testing.T) {
	t.Parallel()
	fixture := newLengthFixture(t)
	fixture.seed(60)
	fixture.checkStored("seed")
	fixture.run(`UPDATE browse_page_members SET duration_ms=NULL WHERE kind IN ('scene','film')`)
	missing := fixture.count(`SELECT count(*) FROM browse_page_members WHERE kind IN ('scene','film')`)
	filled, busy, err := fixture.db.backfillSceneLengths(fixture.ctx, 10)
	if err != nil || busy || filled != 10 {
		t.Fatalf("first batch filled %d: %v", filled, err)
	}
	if left := fixture.count(`SELECT count(*) FROM browse_page_members WHERE kind IN ('scene','film') AND duration_ms IS NULL`); left != missing-10 {
		t.Fatalf("%d of %d left after one batch", left, missing)
	}
	fixture.compareAll("part of the backfill", 30)
	// A refresh owns the rows: the backfill leaves them for its next pass.
	fixture.run(`UPDATE renditions SET duration_ms=duration_ms+1`)
	refresh, err := fixture.db.browseSnapshot(fixture.ctx, "scene")
	if err != nil || refresh == nil {
		t.Fatalf("snapshot: %v", err)
	}
	defer refresh.Rollback()
	if filled, busy, err := fixture.db.backfillSceneLengths(fixture.ctx, 10); err != nil || !busy || filled != 0 {
		t.Fatalf("backfill during a refresh filled %d: %v", filled, err)
	}
	if err := refresh.Commit(); err != nil {
		t.Fatal(err)
	}
	fixture.checkStored("maintenance")
	if images := fixture.count(`SELECT count(*) FROM browse_page_members WHERE kind='image' AND duration_ms IS NOT NULL`); images != 0 {
		t.Fatalf("%d images have a length", images)
	}
}

// The upgrade keeps the browse rows, lists correctly before the backfill, and
// misses no length a writer changed while it ran.
func TestSceneLengthMigrationOnAPopulatedLibrary(t *testing.T) {
	t.Parallel()
	fixture := newLengthFixture(t)
	fixture.seed(60)
	fixture.checkStored("seed")
	for _, statement := range browsePageMigration() {
		if strings.HasPrefix(statement, "CREATE OR REPLACE FUNCTION") {
			fixture.run(statement)
		}
	}
	fixture.run(`ALTER TABLE browse_page_members DROP COLUMN duration_ms`)
	fixture.run(`DELETE FROM schema_migrations WHERE version>=` + strconv.FormatInt(migrationSceneLength, 10))
	members := fixture.count(`SELECT count(*) FROM browse_page_members`)

	// A long read of the browse rows holds up the new column, but no file write.
	reader, err := fixture.db.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Rollback()
	if _, err := reader.ExecContext(fixture.ctx, `SELECT 1 FROM browse_page_members LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	migrated := make(chan error, 1)
	go func() { migrated <- migrate(fixture.ctx, fixture.db) }()
	awaitBlocked := func(table string) {
		t.Helper()
		for blocked := 0; blocked == 0; {
			select {
			case err := <-migrated:
				t.Fatalf("the upgrade did not wait for %s: %v", table, err)
			default:
				blocked = fixture.count(`SELECT count(*) FROM pg_locks WHERE relation='` + table + `'::regclass AND NOT granted
					AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`)
			}
		}
	}
	awaitBlocked("browse_page_members")
	writer, err := fixture.db.sql.BeginTx(fixture.ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(fixture.ctx, `SET LOCAL lock_timeout='10s'; UPDATE renditions SET duration_ms=9900000 WHERE id='r0001'`); err != nil {
		t.Fatalf("a file write waited for the upgrade: %v", err)
	}
	if err := reader.Rollback(); err != nil {
		t.Fatal(err)
	}
	// The trigger then waits for that write, which the earlier one did not record.
	awaitBlocked("renditions")
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-migrated; err != nil {
		t.Fatal(err)
	}
	if after := fixture.count(`SELECT count(*) FROM browse_page_members WHERE duration_ms IS NULL`); after != members {
		t.Fatalf("the upgrade left %d of %d rows", after, members)
	}
	if ready := fixture.count(`SELECT count(*) FROM browse_page_ready WHERE kind='scene'`); ready != 1 {
		t.Fatal("the upgrade dropped the scene index")
	}
	fixture.compareAll("before the backfill", 30)
	fixture.checkStored("after the backfill")
	fixture.run(`UPDATE renditions SET duration_ms=9800000 WHERE id='r0002'`)
	fixture.checkStored("probe after the upgrade")
	fixture.compareAll("after the upgrade", 30)
	if err := migrate(fixture.ctx, fixture.db); err != nil {
		t.Fatalf("second start: %v", err)
	}
}

// Writers, pages, maintenance and a backfill run together and settle on the
// graph's lengths.
func TestStoredSceneLengthUnderConcurrentWrites(t *testing.T) {
	t.Parallel()
	fixture := newLengthFixture(t)
	fixture.seed(66)
	fixture.checkStored("seed")
	written := make(chan struct{})
	var writers, others sync.WaitGroup
	start := func(work func(random *rand.Rand) error) {
		seed := rand.Uint64()
		others.Go(func() {
			random := rand.New(rand.NewPCG(seed, 1))
			for {
				select {
				case <-written:
					return
				default:
				}
				if err := work(random); err != nil {
					t.Errorf("seed %d: %v", seed, err)
					return
				}
			}
		})
	}
	write := func(query string, args ...any) error {
		_, err := fixture.db.sql.ExecContext(fixture.ctx, query, args...)
		if err != nil && contentCategoryRetryable(err) {
			return nil
		}
		return err
	}
	edit := func(random *rand.Rand) error {
		scene := fmt.Sprintf("%04d", random.IntN(66))
		switch random.IntN(3) {
		case 0:
			return write(`UPDATE renditions SET duration_ms=$1 WHERE id=$2`, random.Int64N(9_000_000), "r"+scene)
		case 1:
			return write(`UPDATE renditions SET presentation_id=$1 WHERE id=$2`, fmt.Sprintf("ps%04d", random.IntN(66)), "r"+scene)
		}
		return write(`UPDATE editions SET scene_id=$1 WHERE id=$2`, fmt.Sprintf("s%04d", random.IntN(66)), "es"+scene)
	}
	for range 3 {
		seed := rand.Uint64()
		writers.Go(func() {
			random := rand.New(rand.NewPCG(seed, 1))
			for range 600 {
				if err := edit(random); err != nil {
					t.Errorf("seed %d: %v", seed, err)
					return
				}
			}
		})
	}
	least := int64(600_000)
	for range 2 {
		start(func(random *rand.Rand) error {
			page, err := fixture.db.ListScenesPage(fixture.ctx, ListScenesPageParams{LibraryID: defaultLibraryID, ContentType: "scene",
				Sort: "duration", Direction: []string{"asc", "desc"}[random.IntN(2)], DurationMinMS: &least, Limit: 20})
			if err == nil && page.Total < int64(len(page.Items)) {
				err = fmt.Errorf("%d items of %d", len(page.Items), page.Total)
			}
			return err
		})
	}
	start(func(*rand.Rand) error { return fixture.db.MaintainBrowsePages(fixture.ctx) })
	// An older server beside this one writes rows without a length, under the
	// refresh lock every version takes.
	start(func(random *rand.Rand) error {
		tx, err := fixture.db.sql.BeginTx(fixture.ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(fixture.ctx, `SELECT pg_advisory_xact_lock(hashtextextended('browse_page_scene',0))`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(fixture.ctx, `UPDATE browse_page_members SET duration_ms=NULL WHERE kind='scene' AND right(id,1)=$1`,
			strconv.Itoa(random.IntN(10))); err != nil {
			return err
		}
		return tx.Commit()
	})
	writers.Wait()
	close(written)
	others.Wait()
	if t.Failed() {
		return
	}
	fixture.checkStored("settled")
	fixture.compareAll("settled", 30)
}
