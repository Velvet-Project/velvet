package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/featured"
)

func setFeaturedReadPage(t *testing.T, size int) {
	t.Helper()
	previous := featuredReadPage
	featuredReadPage = size
	t.Cleanup(func() { featuredReadPage = previous })
}

// newVariedFeaturedFixture has a tag on most scenes, unused and excluded tags,
// scenes without covers, studios or tags, and scenes with two studios.
func newVariedFeaturedFixture(t *testing.T) *featuredFixture {
	t.Helper()
	fixture := newFeaturedFixture(t)
	fixture.withWomen = true
	for _, name := range []string{"Common", "Outdoor", "Backyard", "Brown Hair", "Massage", "Gay", "Unused", "Rare"} {
		fixture.tag(t, name)
	}
	fixture.categorize(t, "Location", "SCENE", "Outdoor", "Backyard")
	fixture.categorize(t, "Hair Color", "PEOPLE", "Brown Hair")
	for n := range 23 {
		title := fmt.Sprintf("v%02d", n)
		tags := []string{}
		if n%4 != 3 {
			tags = append(tags, "Common")
		}
		for name, every := range map[string]int{"Outdoor": 3, "Backyard": 5, "Brown Hair": 2, "Massage": 7, "Gay": 6, "Rare": 22} {
			if n > 0 && n%every == 0 {
				tags = append(tags, name)
			}
		}
		fixture.scene(t, title, 1+n, tags...)
		if n%3 != 0 {
			fixture.cover(t, title)
		}
		if n%5 != 0 {
			fixture.studio(t, title, fmt.Sprintf("Studio %d", n%4))
		}
	}
	both := []string{fixture.tags["studio:Studio 1"].ID, fixture.tags["studio:Studio 2"].ID}
	if err := fixture.database.SetSceneCatalogEntities(context.Background(), fixture.scenes["v08"], CatalogEntityStudio, both); err != nil {
		t.Fatal(err)
	}
	fixture.curate(t, 20, 1, []string{"Brown Hair", "Rare"}, []string{"Massage"})
	return fixture
}

// addLibrary adds a second library with its own tags, studio and links.
func (fixture *featuredFixture) addLibrary(t *testing.T, scenes int) *featuredFixture {
	t.Helper()
	library, err := fixture.database.CreateLibrary(context.Background(), CreateLibraryParams{Name: "Other"})
	if err != nil {
		t.Fatal(err)
	}
	other := &featuredFixture{database: fixture.database, library: library, blobID: fixture.blobID,
		tags: map[string]CatalogEntity{}, scenes: map[string]string{}, links: map[string][]string{}}
	other.tag(t, "Common")
	other.tag(t, "Outdoor")
	for n := range scenes {
		title := fmt.Sprintf("o%02d", n)
		id := featuredRow(t, fixture.database, `INSERT INTO scenes (id,library_id,title,created_at,updated_at)
			VALUES (gen_random_uuid()::text,?,?,'2026-11-01T00:00:00Z','2026-11-01T00:00:00Z') RETURNING id`, library.ID, title)
		other.scenes[title] = id
		if err := fixture.database.SetSceneCatalogEntities(context.Background(), id, CatalogEntityTag,
			[]string{other.tags["Common"].ID, other.tags["Outdoor"].ID}); err != nil {
			t.Fatal(err)
		}
		other.studio(t, title, "Elsewhere")
	}
	return other
}

func featuredRow(t *testing.T, database *Database, query string, args ...any) string {
	t.Helper()
	var value string
	if err := database.sql.QueryRowContext(context.Background(), database.bind(query), args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// storedFeatured reads a library's snapshots as stored: counts and exact JSON.
func storedFeatured(t *testing.T, database *Database, libraryID string) map[string]string {
	t.Helper()
	rows, err := database.sql.QueryContext(context.Background(), database.bind(`SELECT content_category,
		scene_count||' '||tag_link_count||' '||picks_json FROM featured_category_snapshots WHERE library_id=?`), libraryID)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	result := map[string]string{}
	for rows.Next() {
		var category, value string
		if err := rows.Scan(&category, &value); err != nil {
			t.Fatal(err)
		}
		result[category] = value
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

// expectedFeatured rebuilds the snapshots from whole, unpaged joins: the
// definition the paged reads must match.
func expectedFeatured(t *testing.T, database *Database, libraryID string) map[string]string {
	t.Helper()
	ctx := context.Background()
	each := func(query string, columns int, apply func([]string)) {
		t.Helper()
		rows, err := database.sql.QueryContext(ctx, database.bind(query), libraryID)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			values, targets := make([]string, columns), make([]any, columns)
			for index := range values {
				targets[index] = &values[index]
			}
			if err := rows.Scan(targets...); err != nil {
				t.Fatal(err)
			}
			apply(values)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	}
	scenes, index := []featured.Scene{}, map[string]int32{}
	each(`SELECT id, created_at FROM scenes scene WHERE library_id=? AND NOT EXISTS
		(SELECT 1 FROM scene_identity_merges merged WHERE merged.source_scene_id=scene.id) ORDER BY id`, 2, func(row []string) {
		added, _ := parseTime(row[1])
		index[row[0]] = int32(len(scenes))
		scenes = append(scenes, featured.Scene{ID: row[0], AddedUnixNano: added.UnixNano()})
	})
	each(`SELECT binding.target_id, asset.id, COALESCE(asset.checksum,''), binding.recipe_version
		FROM catalog_artwork_bindings binding JOIN generated_assets asset ON asset.id=binding.asset_id AND asset.status='ready'
		WHERE binding.library_id=? AND binding.target_kind='scene' AND binding.role='cover'
		ORDER BY binding.target_id, asset.id`, 4, func(row []string) {
		if position, ok := index[row[0]]; ok {
			scenes[position].CoverAssetID, scenes[position].CoverIdentity = row[1], row[2]
			scenes[position].CoverIsFrame = row[3] == sceneFrameCoverRecipe
		}
	})
	each(`SELECT rel.scene_id, rel.entity_id FROM scene_entity_relationships rel JOIN catalog_entities studio
		ON studio.id=rel.entity_id WHERE studio.library_id=? AND studio.kind='studio' ORDER BY rel.scene_id, rel.entity_id`, 2,
		func(row []string) {
			if position, ok := index[row[0]]; ok {
				scenes[position].Studios = append(scenes[position].Studios, row[1])
			}
		})
	links, tagScenes := 0, map[string][]int32{}
	each(`SELECT rel.entity_id, rel.scene_id FROM scene_entity_relationships rel JOIN catalog_entities tag
		ON tag.id=rel.entity_id WHERE tag.library_id=? AND tag.kind='tag' ORDER BY rel.entity_id, rel.scene_id`, 2,
		func(row []string) {
			links++
			if position, ok := index[row[1]]; ok {
				tagScenes[row[0]] = append(tagScenes[row[0]], position)
				scenes[position].TagCount++
			}
		})
	tags, _, err := database.featuredTags(ctx, libraryID, nil)
	if err != nil {
		t.Fatal(err)
	}
	markers, err := database.featuredMarkerCovers(ctx, libraryID, index, nil)
	if err != nil {
		t.Fatal(err)
	}
	curation, err := database.GetFeaturedCategoryCuration(ctx, libraryID)
	if err != nil {
		t.Fatal(err)
	}
	groups, families := featured.Groups(tags), [][]string{}
	for _, group := range groups {
		if len(group) > 1 {
			families = append(families, group)
		}
	}
	result := map[string]string{}
	for _, category := range featuredContentCategories {
		visible, err := database.featuredVisibleScenes(ctx, libraryID, category, index, len(scenes), nil)
		if err != nil {
			t.Fatal(err)
		}
		filtered := map[string][]int32{}
		for tagID, positions := range tagScenes {
			filtered[tagID] = slices.DeleteFunc(slices.Clone(positions),
				func(position int32) bool { return visible != nil && !visible[position] })
		}
		input := (featured.Input{Tags: tags, Groups: groups, Scenes: scenes, TagScenes: filtered, MarkerCovers: markers,
			VisibleScenes: visible, OverlapThreshold: curation.OverlapThreshold}).WithCoverTagRanks()
		payload := featuredSnapshotPayload{Picks: featured.Select(input), Pinned: map[string]featured.Pick{},
			Families: families, ArtworkVersion: featuredArtworkVersion}
		for _, pinned := range curation.Pinned {
			if pick, ok := featured.FamilyOf(input, pinned); ok {
				payload.Pinned[pinned] = pick
			}
		}
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		result[featuredSnapshotCategory(category)] = fmt.Sprintf("%d %d %s", len(scenes), links, encoded)
	}
	return result
}

func requireExpectedFeatured(t *testing.T, fixture *featuredFixture) {
	t.Helper()
	got, want := storedFeatured(t, fixture.database, fixture.library.ID), expectedFeatured(t, fixture.database, fixture.library.ID)
	if len(got) != len(featuredContentCategories) {
		t.Fatalf("%d snapshots stored, want %d", len(got), len(featuredContentCategories))
	}
	for category := range want {
		if got[category] != want[category] {
			t.Errorf("%s snapshot differs\n got %s\nwant %s", category, got[category], want[category])
		}
	}
}

func TestFeaturedPagedReadsStoreTheSameSnapshots(t *testing.T) {
	fixture := newVariedFeaturedFixture(t)
	other := fixture.addLibrary(t, 9)
	if list := fixture.featured(t, contentcategory.All); len(list) != 0 {
		t.Fatalf("snapshot before the first run: %v", list)
	}
	// The popular tag has 18 links: pages of 1 to 7 end inside it, 9 and 18 end exactly with it.
	for _, size := range []int{1, 2, 3, 7, 9, 18, 5000} {
		t.Run(fmt.Sprintf("page %d", size), func(t *testing.T) {
			setFeaturedReadPage(t, size)
			for _, library := range []*featuredFixture{fixture, other} {
				library.refresh(t)
				requireExpectedFeatured(t, library)
			}
		})
	}
	if list := fixture.featured(t, contentcategory.All); len(list) < 4 {
		t.Fatalf("the fixture features too little to compare: %v", list)
	}
}

// Playback pauses the run once per page, so rows it does not need cost time.
func TestFeaturedPagesIgnoreOtherLibrariesAndPerformers(t *testing.T) {
	fixture := newVariedFeaturedFixture(t)
	setFeaturedReadPage(t, 5)
	pages := func() int {
		count := 0
		if err := fixture.refreshWith(t, func(context.Context) error { count++; return nil }); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := pages()
	fixture.addLibrary(t, 40)
	for _, id := range fixture.scenes {
		if err := fixture.database.SetSceneCatalogEntities(context.Background(), id, CatalogEntityPerformer,
			[]string{fixture.woman(t, 0).ID, fixture.woman(t, 1).ID}); err != nil {
			t.Fatal(err)
		}
	}
	if after := pages(); after != before {
		t.Fatalf("unrelated links changed the pauses from %d to %d", before, after)
	}
}

func TestFeaturedLinkWalkToleratesConcurrentChanges(t *testing.T) {
	fixture := newVariedFeaturedFixture(t)
	setFeaturedReadPage(t, 2)
	ctx := context.Background()
	_, ids, err := fixture.database.featuredTags(ctx, fixture.library.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	type link struct{ entity, scene string }
	walk := func(pace FeaturedCategoryPace) []link {
		seen := []link{}
		if err := fixture.database.featuredLinks(ctx, pace, ids, func(entity, scene string) {
			seen = append(seen, link{entity, scene})
		}); err != nil {
			t.Fatal(err)
		}
		return seen
	}
	all := walk(nil)
	// After each of the first pages, remove the link the walk stands on and the
	// one after next, and put back what the page before removed.
	exec := func(query string, item link) {
		t.Helper()
		if _, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(query), item.scene, item.entity); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(item link) { exec(`DELETE FROM scene_entity_relationships WHERE scene_id=? AND entity_id=?`, item) }
	restore := func(item link) {
		exec(`INSERT INTO scene_entity_relationships (scene_id,entity_id,position) VALUES (?,?,0)`, item)
	}
	changed, pending, page := map[link]bool{}, []link{}, 0
	seen := walk(func(context.Context) error {
		page++
		for _, item := range pending {
			restore(item)
		}
		pending = nil
		for _, position := range []int{2*page - 1, 2*page + 2} {
			if page <= 6 && position < len(all) {
				remove(all[position])
				changed[all[position]] = true
				pending = append(pending, all[position])
			}
		}
		return nil
	})
	if page < 6 {
		t.Fatalf("the walk paused %d times", page)
	}
	counts := map[link]int{}
	for _, item := range seen {
		counts[item]++
	}
	for _, item := range all {
		if count := counts[item]; count > 1 || (count == 0 && !changed[item]) {
			t.Errorf("link %v was read %d times (changed %v)", item, count, changed[item])
		}
	}
	// A tag deleted while the walk is inside it ends that tag only.
	popular := fixture.tags["Common"].ID
	deleted, inside := false, 0
	rest := []link{}
	if err := fixture.database.featuredLinks(ctx, func(context.Context) error {
		if inside > 0 && !deleted {
			deleted = true
			_, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`DELETE FROM catalog_entities WHERE id=?`), popular)
			return err
		}
		return nil
	}, ids, func(entity, scene string) {
		if entity == popular {
			inside++
		} else {
			rest = append(rest, link{entity, scene})
		}
	}); err != nil {
		t.Fatal(err)
	}
	want := slices.DeleteFunc(slices.Clone(all), func(item link) bool { return item.entity == popular })
	if !deleted || inside >= 18 || !slices.Equal(rest, want) {
		t.Fatalf("after deleting a tag mid-walk: deleted %v, %d of its links, %d other links, want %d", deleted, inside, len(rest), len(want))
	}
	fixture.refresh(t)
	requireExpectedFeatured(t, fixture)
}

func TestFeaturedRefreshStopsWhenCanceled(t *testing.T) {
	fixture := newVariedFeaturedFixture(t)
	setFeaturedReadPage(t, 2)
	if err := fixture.database.RefreshContentCategoriesNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	total := 0
	if err := fixture.refreshWith(t, func(context.Context) error { total++; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.sql.ExecContext(context.Background(), `DELETE FROM featured_category_snapshots`); err != nil {
		t.Fatal(err)
	}
	for stop := 1; stop <= total; stop += 5 {
		ctx, cancel := context.WithCancel(context.Background())
		claim, ok, err := fixture.database.ClaimFeaturedCategoryRun(ctx, fixture.library.ID, "cancel", time.Minute)
		if err != nil || !ok {
			t.Fatalf("claim = %v %v", ok, err)
		}
		pages := 0
		// The pace ignores the cancellation, so the next read has to notice it.
		err = fixture.database.RefreshFeaturedCategories(ctx, fixture.library.ID, claim, func(context.Context) error {
			if pages++; pages == stop {
				cancel()
			}
			return nil
		})
		cancel()
		if !errors.Is(err, context.Canceled) || pages != stop {
			t.Fatalf("canceled after page %d: %v after %d pages", stop, err, pages)
		}
		if err := fixture.database.FinishFeaturedCategoryRun(context.Background(), fixture.library.ID, claim, time.Now(), ""); err != nil {
			t.Fatal(err)
		}
	}
	if stored := storedFeatured(t, fixture.database, fixture.library.ID); len(stored) != 0 {
		t.Fatalf("a canceled run stored %d snapshots", len(stored))
	}
	if used := fixture.database.sql.Stats().InUse; used != 0 {
		t.Fatalf("%d connections still in use", used)
	}
}

// A page deep inside a popular tag must not reread the tag's earlier links.
func TestFeaturedLinkPagesStartAtTheirCursor(t *testing.T) {
	fixture := newFeaturedFixture(t)
	ctx := context.Background()
	popular, small := fixture.tag(t, "Popular").ID, fixture.tag(t, "Small").ID
	tx, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	for _, statement := range []string{
		`SET LOCAL session_replication_role = replica`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
			SELECT 'scene-'||lpad(n::text,6,'0'), '` + popular + `', 0 FROM generate_series(1,60000) n`,
		`INSERT INTO scene_entity_relationships (scene_id,entity_id,position)
			SELECT 'scene-'||lpad(n::text,6,'0'), '` + small + `', 0 FROM generate_series(1,300) n`,
		`ANALYZE scene_entity_relationships`,
	} {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	buffers := func(query string, args ...any) int {
		t.Helper()
		var raw string
		if err := tx.QueryRowContext(ctx, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) `+fixture.database.bind(query),
			append([]any{pgx.QueryExecModeExec}, args...)...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var plans []struct {
			Plan struct {
				Hit  int `json:"Shared Hit Blocks"`
				Read int `json:"Shared Read Blocks"`
			}
		}
		if err := json.Unmarshal([]byte(raw), &plans); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(raw, `"Sort"`) {
			t.Errorf("the page sorts: %s", raw)
		}
		return plans[0].Plan.Hit + plans[0].Plan.Read
	}
	first := buffers(featuredTagRestSQL, popular, "", 500)
	last := buffers(featuredTagRestSQL, popular, "scene-059000", 500)
	if last > first+20 {
		t.Errorf("a page at the end of the tag read %d buffers, the first page %d", last, first)
	}
	// The first page over several tags stops at its limit too.
	if several := buffers(featuredTagLinksSQL, []string{popular, small}, 500); several > first+20 {
		t.Errorf("a page over several tags read %d buffers, one tag %d", several, first)
	}
}
