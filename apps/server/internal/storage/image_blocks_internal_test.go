package storage

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// blockFixture is a small library with random links, and the same links in Go for the reference.
type blockFixture struct {
	database                                      *Database
	images, galleries                             []string
	created                                       map[string]time.Time
	imageEntities, galleryEntities, sceneEntities map[string][]string
	galleryScenes, galleryImages                  map[string][]string
	covers                                        map[string]string
	entities, scenes                              []string
}

func newBlockFixture(t *testing.T, random *rand.Rand) *blockFixture {
	t.Helper()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	fixture := &blockFixture{database: database, created: map[string]time.Time{}, imageEntities: map[string][]string{},
		galleryEntities: map[string][]string{}, sceneEntities: map[string][]string{}, galleryScenes: map[string][]string{},
		galleryImages: map[string][]string{}, covers: map[string]string{}}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := database.sql.ExecContext(ctx, database.bind(query), args...); err != nil {
			t.Fatalf("%.80s: %v", query, err)
		}
	}
	at := func() time.Time { return time.Date(2026, 1, 1, 0, random.Intn(20), 0, 0, time.UTC) }
	some := func(from []string, most int) []string {
		picked := []string{}
		for _, index := range random.Perm(len(from))[:random.Intn(most+1)] {
			picked = append(picked, from[index])
		}
		return picked
	}
	for index := range 12 {
		id, kind := fmt.Sprintf("entity-%02d", index), []string{"performer", "studio", "tag"}[index%3]
		fixture.entities = append(fixture.entities, id)
		run(`INSERT INTO catalog_entities (id,library_id,kind,name,name_key,description,created_at,updated_at) VALUES (?,?,?,?,?,'',?,?)`,
			id, defaultLibraryID, kind, id, id, formatTime(at()), formatTime(at()))
	}
	for index := range 15 {
		id := fmt.Sprintf("scene-%02d", index)
		fixture.scenes = append(fixture.scenes, id)
		run(`INSERT INTO scenes (id,library_id,title,created_at,updated_at) VALUES (?,?,?,?,?)`, id, defaultLibraryID, id, formatTime(at()), formatTime(at()))
		fixture.sceneEntities[id] = some(fixture.entities, 2)
		for position, entity := range fixture.sceneEntities[id] {
			run(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,?)`, id, entity, position)
		}
	}
	for index := range 90 {
		id, created := fmt.Sprintf("00000000-0000-4000-8000-0000000001%02d", index), at()
		fixture.images, fixture.created[id] = append(fixture.images, id), created
		run(`INSERT INTO catalog_images (id,library_id,blob_sha256,identity_namespace,identity_key,title,description,width,height,created_at,updated_at)
			VALUES (?,?,'','test',?,?,'',1,1,?,?)`, id, defaultLibraryID, id, "image "+id, formatTime(created), formatTime(created))
		if random.Intn(4) == 0 {
			fixture.imageEntities[id] = some(fixture.entities, 2)
		}
		for _, entity := range fixture.imageEntities[id] {
			run(`INSERT INTO image_catalog_entities (image_id,entity_id) VALUES (?,?)`, id, entity)
		}
	}
	for index := range 24 {
		id, created := fmt.Sprintf("00000000-0000-4000-8000-0000000002%02d", index), at()
		fixture.galleries, fixture.created[id] = append(fixture.galleries, id), created
		items := some(fixture.images, 9)
		var cover any
		if len(items) > 0 && random.Intn(2) == 0 {
			fixture.covers[id] = items[random.Intn(len(items))]
			cover = fixture.covers[id]
		}
		run(`INSERT INTO catalog_galleries (id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,cover_image_id,
			created_at,updated_at,provider_content_role) VALUES (?,?,'test',?,?,'','manual','',?,?,?,'')`, id, defaultLibraryID, id, "gallery "+id, cover,
			formatTime(created), formatTime(created))
		fixture.galleryImages[id] = items
		for position, image := range items {
			run(`INSERT INTO gallery_items (gallery_id,image_id,position) VALUES (?,?,?)`, id, image, position)
		}
		if random.Intn(3) == 0 {
			fixture.galleryEntities[id] = some(fixture.entities, 2)
		}
		for _, entity := range fixture.galleryEntities[id] {
			run(`INSERT INTO gallery_catalog_entities (gallery_id,entity_id) VALUES (?,?)`, id, entity)
		}
		if random.Intn(3) == 0 {
			fixture.galleryScenes[id] = some(fixture.scenes, 2)
		}
		for _, scene := range fixture.galleryScenes[id] {
			run(`INSERT INTO catalog_gallery_scenes (gallery_id,scene_id,created_at) VALUES (?,?,?)`, id, scene, formatTime(created))
		}
	}
	run(`INSERT INTO library_sources (id,name,name_key,kind,locator,locator_hash,enabled,created_at,updated_at)
		VALUES ('source','Disk','disk','filesystem','/disk','disk',TRUE,?,?)`, formatTime(at()), formatTime(at()))
	for _, id := range fixture.galleries[:12] {
		run(`INSERT INTO scanner_folder_galleries (gallery_id,source_id,directory_path) VALUES (?,'source',?)`, id, id)
	}
	return fixture
}

// allowed is the reference: the rules as they are written, link by link.
func (fixture *blockFixture) allowed(blocks ContentBlocks) (images, galleries []string) {
	blockedEntity := func(ids []string) bool {
		return slices.ContainsFunc(ids, func(id string) bool { return slices.Contains(blocks.EntityIDs, id) })
	}
	hidden := map[string]bool{}
	for _, gallery := range fixture.galleries {
		hides := blockedEntity(fixture.galleryEntities[gallery])
		for _, scene := range fixture.galleryScenes[gallery] {
			hides = hides || slices.Contains(blocks.SceneIDs, scene) || blockedEntity(fixture.sceneEntities[scene])
		}
		if !hides {
			galleries = append(galleries, gallery)
			continue
		}
		for _, image := range fixture.galleryImages[gallery] {
			hidden[image] = true
		}
	}
	for _, image := range fixture.images {
		if !hidden[image] && !blockedEntity(fixture.imageEntities[image]) {
			images = append(images, image)
		}
	}
	order := func(a, b string) int {
		if compared := fixture.created[a].Compare(fixture.created[b]); compared != 0 {
			return compared
		}
		if a < b {
			return -1
		}
		return 1
	}
	slices.SortFunc(images, order)
	slices.SortFunc(galleries, order)
	return images, galleries
}

// smallSteps makes a statement look through three rows, or matches, one by one before it collects what is hidden, so
// that a small library reaches both ways.
func smallSteps(query string) string {
	return strings.NewReplacer(fmt.Sprint(blockedMatches+1), "4", fmt.Sprint(blockedMatches), "3", fmt.Sprint(followedGalleries), "3", fmt.Sprint(blockedWindow), "3").Replace(query)
}

// Lists, totals, covers, counts, single items and search leave out exactly what the rules hide.
func TestBlocksHideImagesAndGalleriesLikeTheReference(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	random := rand.New(rand.NewSource(3))
	fixture := newBlockFixture(t, random)
	database := fixture.database
	hiddenRounds := 0
	for round := range 40 {
		blocks := ContentBlocks{}
		for _, index := range random.Perm(len(fixture.scenes))[:random.Intn(4)] {
			blocks.SceneIDs = append(blocks.SceneIDs, fixture.scenes[index])
		}
		for _, index := range random.Perm(len(fixture.entities))[:random.Intn(4)] {
			blocks.EntityIDs = append(blocks.EntityIDs, fixture.entities[index])
		}
		if round == 0 {
			blocks.EntityIDs = fixture.entities
		}
		wantImages, wantGalleries := fixture.allowed(blocks)
		if len(wantImages) < len(fixture.images) && len(wantGalleries) < len(fixture.galleries) {
			hiddenRounds++
		}
		check := func(name string, got, want []string) {
			t.Helper()
			if !slices.Equal(got, want) {
				t.Fatalf("round %d, %s, %+v:\n got %v\nwant %v", round, name, blocks, got, want)
			}
		}
		read := func(name, query string, args []any, want []string) {
			t.Helper()
			for step, text := range map[string]string{"": query, " in small steps": smallSteps(query)} {
				got, err := database.readIDs(ctx, database.sql, text, args)
				if err != nil {
					t.Fatalf("round %d, %s%s: %v", round, name, step, err)
				}
				check(name+step, got, want)
			}
		}

		wantScenes := slices.DeleteFunc(slices.Clone(fixture.scenes), func(scene string) bool {
			return slices.Contains(blocks.SceneIDs, scene) ||
				slices.ContainsFunc(fixture.sceneEntities[scene], func(id string) bool { return slices.Contains(blocks.EntityIDs, id) })
		})
		if !blocks.Empty() {
			scenes := `SELECT id FROM scenes WHERE library_id=?`
			for _, limit := range []int{5, 200} {
				query, args := blocks.allowedPageSQL(blockedScenes, scenes, []any{defaultLibraryID}, "id", limit)
				read(fmt.Sprintf("%d scenes", limit), `SELECT id FROM (`+query+`) page ORDER BY id`, args, wantScenes[:min(limit, len(wantScenes))])
			}
			query, args := blocks.allowedCountSQL(blockedScenes, scenes, []any{defaultLibraryID})
			read("scene total", query, args, []string{fmt.Sprint(len(wantScenes))})
		}
		fixture.checkScenes(t, blocks, wantScenes)

		got, after, afterID := []string{}, time.Time{}, ""
		for more := true; more; {
			page, err := database.ListAllowedCatalogImages(ctx, defaultLibraryID, after, afterID, 7, blocks)
			if err != nil {
				t.Fatal(err)
			}
			if page.Total != int64(len(wantImages)) {
				t.Fatalf("round %d: total %d images, want %d", round, page.Total, len(wantImages))
			}
			for _, image := range page.Items {
				got, after, afterID = append(got, image.ID), image.CreatedAt, image.ID
			}
			more = page.HasMore
		}
		check("image list", got, wantImages)
		if !blocks.Empty() {
			for _, ready := range []bool{true, false} {
				for _, start := range []int{0, len(wantImages) / 2} {
					after, afterID, rest := time.Time{}, "", wantImages[start:]
					if start > 0 {
						afterID = wantImages[start-1]
						after = fixture.created[afterID]
					}
					for _, limit := range []int{5, 200} {
						query, args := allowedImagePageSQL(ready, blocks, defaultLibraryID, after, afterID, limit)
						read(fmt.Sprintf("images, stored %t, %d from %d", ready, limit, start), query, args, rest[:min(limit, len(rest))])
					}
				}
				query, args := allowedImageTotalSQL(ready, blocks, defaultLibraryID)
				read("image total", query, args, []string{fmt.Sprint(len(wantImages))})
			}
		}

		for _, entity := range []string{"", fixture.entities[round%len(fixture.entities)]} {
			want := slices.DeleteFunc(slices.Clone(wantGalleries), func(gallery string) bool {
				return entity != "" && !slices.Contains(fixture.galleryEntities[gallery], entity)
			})
			// Gallery pages are newest first, including the ID tie-breaker.
			slices.Reverse(want)
			got, after, afterID := []string{}, time.Time{}, ""
			for more := true; more; {
				page, err := database.ListAllowedCatalogGalleries(ctx, defaultLibraryID, after, afterID, 5, entity, blocks)
				if err != nil {
					t.Fatal(err)
				}
				if page.Total != int64(len(want)) {
					t.Fatalf("round %d: total %d galleries of %q, want %d", round, page.Total, entity, len(want))
				}
				for _, gallery := range page.Items {
					got, after, afterID = append(got, gallery.ID), gallery.CreatedAt, gallery.ID
					fixture.checkGallery(t, blocks, wantImages, gallery, true)
				}
				more = page.HasMore
			}
			check("galleries of "+entity, got, want)
		}

		for _, id := range fixture.galleries {
			gallery, err := database.GetAllowedCatalogGallery(ctx, defaultLibraryID, id, blocks)
			if hidden := !slices.Contains(wantGalleries, id); hidden != errors.Is(err, ErrGalleryNotFound) || !hidden && err != nil {
				t.Fatalf("round %d, %s: hidden %t, %v", round, id, hidden, err)
			}
			if err == nil {
				fixture.checkGallery(t, blocks, wantImages, gallery, false)
			}
		}
		for _, id := range fixture.images[:20] {
			_, err := database.GetAllowedCatalogImage(ctx, defaultLibraryID, id, blocks)
			if hidden := !slices.Contains(wantImages, id); hidden != errors.Is(err, ErrImageNotFound) || !hidden && err != nil {
				t.Fatalf("round %d, %s: hidden %t, %v", round, id, hidden, err)
			}
		}

		folders := fixture.galleries[:12]
		wantFolders := slices.DeleteFunc(slices.Clone(wantGalleries), func(gallery string) bool { return !slices.Contains(folders, gallery) })
		for kind, want := range map[DiscoveryKind][]string{DiscoveryImage: wantImages, DiscoveryGallery: wantGalleries, DiscoveryFolder: wantFolders} {
			want = slices.Sorted(slices.Values(want))
			all := map[DiscoveryKind][]string{DiscoveryImage: fixture.images, DiscoveryGallery: fixture.galleries, DiscoveryFolder: folders}[kind]
			word := map[DiscoveryKind]string{DiscoveryImage: "image", DiscoveryGallery: "gallery", DiscoveryFolder: "gallery"}[kind]
			for name, params := range map[string]SearchCatalogParams{
				"blank browse":        {},
				"blank browse, later": {Sort: "created_at", Direction: "desc"},
				"blank, described":    {DescriptionState: "missing"},
				"search":              {Query: word},
				"search by name":      {Query: word, Sort: "name"},
				"search from a start": {Query: word, QueryMode: "prefix"},
			} {
				params.LibraryID, params.Kinds, params.Limit = defaultLibraryID, []DiscoveryKind{kind}, 7
				params.ExcludeSceneIDs, params.ExcludeTagIDs = blocks.SceneIDs, blocks.EntityIDs
				got := []string{}
				for more := true; more; {
					page, err := database.SearchCatalog(ctx, params)
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					if len(want) > 0 && (len(page.Counts) != 1 || page.Counts[0].Total != int64(len(want))) || len(want) == 0 && len(page.Counts) != 0 {
						t.Fatalf("round %d, %s of %s: counts %+v, want %d", round, name, kind, page.Counts, len(want))
					}
					for _, item := range page.Items {
						got = append(got, item.ID)
						params.HasCursor, params.AfterValue, params.AfterKind, params.AfterID, params.AfterScore = true, item.SortValue, item.Kind, item.ID, item.Score
					}
					more = page.HasMore
				}
				check(fmt.Sprintf("%s of %s", name, kind), slices.Sorted(slices.Values(got)), want)
			}
			for _, id := range all[:8] {
				page, err := database.SearchCatalog(ctx, SearchCatalogParams{LibraryID: defaultLibraryID, TargetID: id, Kinds: []DiscoveryKind{kind},
					Limit: 1, ExcludeSceneIDs: blocks.SceneIDs, ExcludeStudioIDs: blocks.EntityIDs})
				if err != nil || (len(page.Items) == 1) != slices.Contains(want, id) {
					t.Fatalf("round %d, target %s: %+v, %v", round, id, page.Items, err)
				}
			}
			if blocks.Empty() || kind == DiscoveryFolder {
				continue
			}
			target := map[DiscoveryKind]blockTarget{DiscoveryImage: blockedImages, DiscoveryGallery: blockedGalleries}[kind]
			table := map[DiscoveryKind]string{DiscoveryImage: "catalog_images", DiscoveryGallery: "catalog_galleries"}[kind]
			query, args := blocks.allowedMatchesSQL(target, `SELECT id FROM `+table+` WHERE library_id=?`, []any{defaultLibraryID})
			read("matches", `SELECT id FROM (`+query+`) matches ORDER BY id`, args, want)
		}
	}
	if hiddenRounds < 20 {
		t.Errorf("only %d rounds hid both images and galleries", hiddenRounds)
	}
}

// checkScenes compares the scene list in every order, page by page and with a filter, with the list without blocks.
func (fixture *blockFixture) checkScenes(t *testing.T, blocks ContentBlocks, allowed []string) {
	t.Helper()
	for _, sort := range []string{"created_at", "updated_at", "title", "duration", SceneSortReleaseDate} {
		for name, params := range map[string]ListScenesPageParams{"all": {}, "typed": {ContentType: "scene"}, "unclassified": {ContentType: "unclassified"},
			"of a performer": {PerformerIDs: fixture.entities[:1]}, "search": {Query: "scene"}} {
			params.LibraryID, params.Sort, params.Direction, params.Limit = defaultLibraryID, sort, "desc", 50
			whole, err := fixture.database.ListScenesPage(context.Background(), params)
			if err != nil {
				t.Fatal(err)
			}
			want := []string{}
			for _, scene := range whole.Items {
				if slices.Contains(allowed, scene.ID) {
					want = append(want, scene.ID)
				}
			}
			params.ExcludeSceneIDs, params.ExcludeTagIDs = blocks.SceneIDs, blocks.EntityIDs
			for _, limit := range []int{4, 50} {
				params.Limit = limit
				page, err := fixture.database.ListScenesPage(context.Background(), params)
				if err != nil {
					t.Fatal(err)
				}
				got := []string{}
				for _, scene := range page.Items {
					got = append(got, scene.ID)
				}
				if !slices.Equal(got, want[:min(limit, len(want))]) || page.Total != int64(len(want)) || page.HasMore != (len(want) > limit) {
					t.Fatalf("%s by %s with %+v: %v of %d, want %v of %d", name, sort, blocks, got, page.Total, want, len(want))
				}
			}
		}
	}
}

// checkGallery compares a gallery's cover and count, and its items when it is read alone, with the reference.
func (fixture *blockFixture) checkGallery(t *testing.T, blocks ContentBlocks, allowed []string, gallery CatalogGallery, listed bool) {
	t.Helper()
	items := slices.DeleteFunc(slices.Clone(fixture.galleryImages[gallery.ID]), func(image string) bool { return !slices.Contains(allowed, image) })
	cover := fixture.covers[gallery.ID]
	if !slices.Contains(items, cover) {
		cover = ""
		if listed && len(items) > 0 {
			cover = items[0]
		}
	}
	if gallery.CoverImageID != cover || gallery.ItemCount != int64(len(items)) {
		t.Fatalf("%s with %+v: cover %q of %d images, want %q of %d", gallery.ID, blocks, gallery.CoverImageID, gallery.ItemCount, cover, len(items))
	}
	got := []string{}
	for _, item := range gallery.Items {
		got = append(got, item.Image.ID)
	}
	if listed && cover != "" {
		items = []string{cover}
	}
	if !slices.Equal(got, items) {
		t.Fatalf("%s with %+v: items %v, want %v", gallery.ID, blocks, got, items)
	}
}

// A client keeps the ID it blocked. After a merge the block follows the item into what it became, also through a
// second merge, in the scene list and search as well, and an undone merge no longer counts.
func TestBlocksFollowMerges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSearchInternalFixture(t)
	for _, scene := range []string{"first", "second", "third", "other"} {
		fixture.scene(scene, "Harbor "+scene)
	}
	for _, entity := range []string{"blocked", "between", "final"} {
		fixture.entity(entity, "performer", "Harbor "+entity)
	}
	fixture.link("first", "final")
	now := formatTime(time.Now().UTC())
	fixture.run(`INSERT INTO catalog_galleries (id,library_id,identity_namespace,identity_key,name,description,gallery_kind,origin_digest,created_at,updated_at,provider_content_role)
		VALUES ('of-final',?,'test','a','Harbor a','','manual','',?,?,''),('of-third',?,'test','b','Harbor b','','manual','',?,?,'')`,
		defaultLibraryID, now, now, defaultLibraryID, now, now)
	fixture.run(`INSERT INTO gallery_catalog_entities (gallery_id,entity_id) VALUES ('of-final','final')`)
	fixture.run(`INSERT INTO catalog_gallery_scenes (gallery_id,scene_id,created_at) VALUES ('of-third','third',?)`, now)
	left := func(performers, blockedScenes []string) string {
		t.Helper()
		scenes, err := fixture.database.ListScenesPage(ctx, ListScenesPageParams{LibraryID: defaultLibraryID, Limit: 10, ExcludePerformerIDs: performers,
			ExcludeSceneIDs: blockedScenes})
		if err != nil {
			t.Fatal(err)
		}
		found, err := fixture.database.SearchCatalog(ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Query: "harbor", Limit: 20,
			Kinds: []DiscoveryKind{DiscoveryScene, DiscoveryGallery}, ExcludePerformerIDs: performers, ExcludeSceneIDs: blockedScenes})
		if err != nil {
			t.Fatal(err)
		}
		galleries, err := fixture.database.ListAllowedCatalogGalleries(ctx, defaultLibraryID, time.Time{}, "", 10, "",
			ContentBlocks{SceneIDs: blockedScenes, EntityIDs: performers})
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d scenes, %d found, %d galleries", scenes.Total, len(found.Items), galleries.Total)
	}
	blocked, scene := []string{"blocked"}, []string{"second"}
	if got := left(blocked, scene); got != "3 scenes, 5 found, 2 galleries" {
		t.Fatalf("before a merge: %s", got)
	}
	for _, pair := range [][2]string{{"between", "blocked"}, {"final", "between"}} {
		if _, err := fixture.database.MergeCatalogEntities(ctx, pair[0], pair[1], "test"); err != nil {
			t.Fatal(err)
		}
	}
	if got := left(blocked, nil); got != "3 scenes, 4 found, 1 galleries" {
		t.Errorf("after two merges: %s", got)
	}
	if _, err := fixture.database.UnmergeCatalogEntity(ctx, "final"); err != nil {
		t.Fatal(err)
	}
	if got := left(blocked, nil); got != "4 scenes, 6 found, 2 galleries" {
		t.Errorf("after one was undone: %s", got)
	}
	fixture.run(`INSERT INTO scene_identity_merges (source_scene_id,canonical_scene_id,namespace,external_id,merged_at) VALUES ('second','third','test','x',?)`, now)
	if got := left(nil, scene); got != "2 scenes, 3 found, 1 galleries" {
		t.Errorf("after a scene merge: %s", got)
	}
	// A circle ends.
	fixture.run(`INSERT INTO catalog_entity_merge_events (id,library_id,kind,destination_id,source_id,reason,occurred_at)
		VALUES ('circle',?,'performer','blocked','between','test',?)`, defaultLibraryID, now)
	left(blocked, scene)
}

// A search with blocks reads its matches once, and its cursor and filters stay outside the full join. Inside they would make it an anti join, which PostgreSQL
// without statistics can run row by row: 17 seconds for 24,000 galleries of which half are hidden.
func TestSearchesWithBlocksKeepTheFullJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newBlockFixture(t, rand.New(rand.NewSource(7)))
	traced, trace := tracedDatabase(t, fixture.database)
	word := map[DiscoveryKind]string{DiscoveryImage: "image", DiscoveryGallery: "gallery", DiscoveryFolder: "gallery"}
	for _, kind := range []DiscoveryKind{DiscoveryImage, DiscoveryGallery, DiscoveryFolder} {
		for name, params := range map[string]SearchCatalogParams{
			"by name, later":    {Sort: "name", HasCursor: true, AfterValue: word[kind], AfterKind: kind, AfterID: "0"},
			"by date, later":    {Sort: "created_at", HasCursor: true, AfterValue: "2026-01-01T00:01:00Z", AfterKind: kind, AfterID: "0"},
			"relevance, later":  {HasCursor: true, AfterValue: word[kind], AfterKind: kind, AfterID: "0", AfterScore: 1},
			"description":       {DescriptionState: "missing"},
			"first of the kind": {PerKindLimit: 3},
		} {
			params.LibraryID, params.Kinds, params.Limit, params.Query = defaultLibraryID, []DiscoveryKind{kind}, 5, word[kind]
			params.ExcludeSceneIDs, params.ExcludeTagIDs = fixture.scenes[:3], fixture.entities[:3]
			trace.statements = nil
			if _, err := traced.SearchCatalog(ctx, params); err != nil {
				t.Fatal(err)
			}
			explained := 0
			for _, statement := range slices.Clone(trace.statements) {
				if !strings.Contains(statement.SQL, "hidden.id IS NULL") {
					continue
				}
				explained++
				lines, err := traced.readIDs(ctx, traced.sql, "EXPLAIN "+statement.SQL, statement.Args)
				if err != nil {
					t.Fatal(err)
				}
				// The counts and the page share the matches, so that what is hidden is collected once.
				if plan := strings.Join(lines, "\n"); strings.Contains(plan, "Anti Join") || !strings.Contains(plan, "Full Join") ||
					strings.Count(plan, "CTE matched\n") != 1 {
					t.Errorf("%s of %s:\n%s", name, kind, plan)
				}
			}
			if explained != 1 {
				t.Errorf("%s of %s: %d statements with the join", name, kind, explained)
			}
		}
	}
}

// A scene list collects what is blocked once, whatever PostgreSQL expects: every full join stays one. As a condition of
// each scene, with statistics from before a large scan, it was collected again for every scene.
func TestSceneListsWithBlocksKeepTheFullJoin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newBlockFixture(t, rand.New(rand.NewSource(8)))
	traced, trace := tracedDatabase(t, fixture.database)
	for name, params := range map[string]ListScenesPageParams{"by date": {}, "by title": {Sort: "title"}, "by length": {Sort: "duration"},
		"by release date": {Sort: SceneSortReleaseDate}, "typed": {ContentType: "scene"}, "search": {Query: "scene"},
		"of a performer": {PerformerIDs: fixture.entities[:1]}, "later": {AfterValue: "2026-01-01T00:09:00Z", AfterID: "scene-01"}} {
		params.LibraryID, params.Limit = defaultLibraryID, 5
		params.ExcludeSceneIDs, params.ExcludeTagIDs = fixture.scenes[:2], fixture.entities[:3]
		trace.statements = nil
		if _, err := traced.ListScenesPage(ctx, params); err != nil {
			t.Fatal(err)
		}
		explained := 0
		for _, statement := range slices.Clone(trace.statements) {
			joins := strings.Count(statement.SQL, "FULL JOIN")
			if joins == 0 {
				continue
			}
			explained++
			lines, err := traced.readIDs(ctx, traced.sql, "EXPLAIN "+statement.SQL, statement.Args)
			if err != nil {
				t.Fatal(err)
			}
			if plan := strings.Join(lines, "\n"); strings.Count(plan, "Full Join") != joins {
				t.Errorf("%s: want %d full joins\n%s", name, joins, plan)
			}
		}
		if explained != 2 {
			t.Errorf("%s: %d statements with the join, want the total and the page", name, explained)
		}
	}
}

// Empty blocks leave the statements, their order and their arguments unchanged.
func TestReadsWithoutBlocksSendTheSameStatements(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newBlockFixture(t, rand.New(rand.NewSource(5)))
	database := fixture.database
	traced, trace := tracedDatabase(t, database)
	traced.claimClock = func() time.Time { return time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC) }
	statements := func(read func() error) string {
		t.Helper()
		trace.statements = nil
		if err := read(); err != nil {
			t.Fatal(err)
		}
		texts := []string{}
		for _, statement := range trace.statements {
			texts = append(texts, fmt.Sprintf("%s\n%v", statement.SQL, statement.Args))
		}
		return strings.Join(texts, "\n--\n")
	}
	if err := traced.MaintainBrowsePages(ctx); err != nil {
		t.Fatal(err)
	}
	// The first search after a write refreshes the search documents.
	if _, err := traced.SearchCatalog(ctx, SearchCatalogParams{LibraryID: defaultLibraryID, Query: "image", Limit: 1}); err != nil {
		t.Fatal(err)
	}
	image, gallery, start := fixture.images[0], fixture.galleries[0], time.Date(2026, 1, 1, 0, 3, 0, 0, time.UTC)
	for name, reads := range map[string][2]func() error{
		"images": {
			func() error { _, err := traced.ListCatalogImages(ctx, defaultLibraryID, start, image, 5); return err },
			func() error {
				_, err := traced.ListAllowedCatalogImages(ctx, defaultLibraryID, start, image, 5, ContentBlocks{})
				return err
			}},
		"image": {
			func() error { _, err := traced.GetCatalogImage(ctx, defaultLibraryID, image); return err },
			func() error {
				_, err := traced.GetAllowedCatalogImage(ctx, defaultLibraryID, image, ContentBlocks{SceneIDs: []string{}})
				return err
			}},
		"galleries": {
			func() error {
				_, err := traced.ListCatalogGalleries(ctx, defaultLibraryID, start, gallery, 5, "")
				return err
			},
			func() error {
				_, err := traced.ListAllowedCatalogGalleries(ctx, defaultLibraryID, start, gallery, 5, "", ContentBlocks{})
				return err
			}},
		"gallery": {
			func() error { _, err := traced.GetCatalogGallery(ctx, defaultLibraryID, gallery); return err },
			func() error {
				_, err := traced.GetAllowedCatalogGallery(ctx, defaultLibraryID, gallery, ContentBlocks{EntityIDs: []string{}})
				return err
			}},
	} {
		today, allowed := statements(reads[0]), statements(reads[1])
		if today != allowed || today == "" {
			t.Errorf("%s: without blocks\n%s\nwant\n%s", name, allowed, today)
		}
	}
	// The text itself is held too: a change to one of these statements has to be meant.
	sent := map[string]string{}
	for name, params := range map[string]SearchCatalogParams{"browse": {}, "search": {Query: "image one"}, "by name": {Query: "ga", Sort: "name"},
		"target": {TargetID: image}, "browse, later": {HasCursor: true, AfterValue: "gallery", AfterKind: DiscoveryGallery, AfterID: gallery},
		"browse, items": {ResultMode: "items", Sort: "created_at", Direction: "desc"}, "browse, counts": {ResultMode: "counts"},
		"described": {Query: "image", DescriptionState: "missing"}, "folders": {Query: "gallery", Kinds: []DiscoveryKind{DiscoveryFile, DiscoveryFolder}},
		"browse, folders": {Kinds: []DiscoveryKind{DiscoveryFile, DiscoveryFolder}}} {
		params.LibraryID, params.Limit = defaultLibraryID, 5
		if len(params.Kinds) == 0 {
			params.Kinds = []DiscoveryKind{DiscoveryImage, DiscoveryGallery}
		}
		sent["search, "+name] = statements(func() error { _, err := traced.SearchCatalog(ctx, params); return err })
	}
	sent["scenes"] = statements(func() error {
		_, err := traced.ListScenesPage(ctx, ListScenesPageParams{LibraryID: defaultLibraryID, Limit: 5, Query: "scene"})
		return err
	})
	sent["images"] = statements(func() error { _, err := traced.ListCatalogImages(ctx, defaultLibraryID, start, image, 5); return err })
	sent["galleries"] = statements(func() error {
		_, err := traced.ListCatalogGalleries(ctx, defaultLibraryID, start, gallery, 5, fixture.entities[0])
		return err
	})
	sent["gallery"] = statements(func() error { _, err := traced.GetCatalogGallery(ctx, defaultLibraryID, gallery); return err })
	for name, text := range sent {
		got := fmt.Sprintf("%d %x", strings.Count(text, "\n--\n")+1, sha256.Sum256([]byte(text)))[:18]
		if want := statementsWithoutBlocks[name]; got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

// The first 18 characters include the count and part of the digest of the SQL and arguments.
// Text searches include BEGIN READ ONLY, SET LOCAL enable_parallel_hash and COMMIT.
var statementsWithoutBlocks = map[string]string{
	"galleries":               "2 45a3ebc1b59c88d6",
	"gallery":                 "8 ab7010563bb929b9",
	"images":                  "9 63cd106898fed299",
	"scenes":                  "13 1c6ef685ab09c3b",
	"search, browse":          "5 0a7677f9bda1234c",
	"search, browse, counts":  "5 75606ac7178a6f01",
	"search, browse, folders": "2 70edabc33d992da7",
	"search, browse, items":   "5 f081e907ae7d4af3",
	"search, browse, later":   "5 94ec25faeefb500f",
	"search, by name":         "6 3f271db441eb8b77",
	"search, described":       "6 4da9aced04bbe81f",
	"search, folders":         "6 8b11c5d93ea9123f",
	"search, search":          "6 6c9f4fda28ff5a37",
	"search, target":          "2 e395e6b93f3f8eb8",
}

type statementTrace struct{ statements []pgx.TraceQueryStartData }

// tracedDatabase is another pool on the same database that records what it sends.
func tracedDatabase(t *testing.T, database *Database) (*Database, *statementTrace) {
	t.Helper()
	config, err := pgx.ParseConfig(database.dsn)
	if err != nil {
		t.Fatal(err)
	}
	trace := &statementTrace{}
	config.Tracer = trace
	pool := stdlib.OpenDB(*config)
	t.Cleanup(func() { _ = pool.Close() })
	traced := &Database{sql: pool, dsn: database.dsn}
	traced.searchReads = database.searchReads
	return traced, trace
}

func (trace *statementTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	trace.statements = append(trace.statements, data)
	return ctx
}

func (*statementTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
