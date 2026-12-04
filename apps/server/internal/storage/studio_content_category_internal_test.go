package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// studioMember is the studio's scene count under a category and video choice, after a refresh;
// it checks the studio's stored choice agrees.
func (fixture *contentRefreshFixture) studioMember(studio CatalogEntity, category contentcategory.Category,
	video string) int64 {
	fixture.t.Helper()
	fixture.refresh()
	categoryBit, format := membershipChoice(category, video)
	var count int64
	if err := fixture.database.sql.QueryRowContext(context.Background(), fixture.database.bind(`SELECT COALESCE(SUM(scenes),0)
		FROM studio_content_memberships WHERE studio_id=? AND category=? AND video=?`), studio.ID, categoryBit,
		format).Scan(&count); err != nil {
		fixture.t.Fatal(err)
	}
	var listed bool
	if err := fixture.database.sql.QueryRowContext(context.Background(), fixture.database.bind(`SELECT
		(content_choices & CAST(? AS INTEGER))<>0 FROM catalog_entities WHERE id=?`), contentChoiceBit(categoryBit, format),
		studio.ID).Scan(&listed); err != nil {
		fixture.t.Fatal(err)
	}
	if listed != (count > 0) {
		fixture.t.Fatalf("%s's stored choice %q/%q lists it: %v, with %d scenes", studio.Name, category, video, listed, count)
	}
	return count
}

// studioDirectory reads the studio directory under a choice as "name:count" rows, and checks
// its total.
func (fixture *contentRefreshFixture) studioDirectory(filters EntityDirectoryFilters) (string, bool) {
	fixture.t.Helper()
	page, err := fixture.database.ListCatalogEntityDirectoryPage(context.Background(), fixture.library.ID,
		CatalogEntityStudio, filters)
	if err != nil {
		fixture.t.Fatal(err)
	}
	if filters.Limit == 0 && page.Total != int64(len(page.Items)) {
		fixture.t.Fatalf("%+v: total %d for %d rows", filters, page.Total, len(page.Items))
	}
	rows := []string{}
	for _, studio := range page.Items {
		rows = append(rows, fmt.Sprintf("%s:%d", studio.Name, studio.SceneCount))
	}
	return strings.Join(rows, " "), page.ContentCategoriesPending
}

// countStudioMemberships runs the studio membership repair to its end.
func (fixture *contentRefreshFixture) countStudioMemberships() {
	fixture.t.Helper()
	if _, err := fixture.database.RunStudioContentMembershipRepair(context.Background()); err != nil {
		fixture.t.Fatal(err)
	}
}

// A studio lists under a content category when one of its own scenes is in it, counts
// those scenes, and with a video choice one scene must pass both. A parent studio counts its own
// scenes only, as its plain count and the video filter do.
func TestTheStudioDirectoryFollowsTheContentCategory(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	fixture.countStudioMemberships()
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	man := fixture.entity(CatalogEntityPerformer, "Man")
	fixture.claim(man, "MALE")
	other := fixture.entity(CatalogEntityPerformer, "Other man")
	fixture.claim(other, "MALE")
	alpha := fixture.entity(CatalogEntityStudio, "Alpha")
	beta := fixture.entity(CatalogEntityStudio, "Beta")
	parent := fixture.entity(CatalogEntityStudio, "Parent")
	child, err := fixture.database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: fixture.library.ID,
		Kind: CatalogEntityStudio, Name: "Child", ParentID: parent.ID})
	if err != nil {
		t.Fatal(err)
	}
	vr := func(name string, entities ...CatalogEntity) {
		t.Helper()
		graph := fixture.scene(name, entities...)
		fixture.run(`UPDATE presentations SET projection='equirectangular',stereo_layout='side_by_side' WHERE id=?`,
			graph.Editions[0].Presentations[0].Presentation.ID)
	}
	vr("alpha straight vr", alpha, woman, man)
	fixture.scene("alpha gay flat", alpha, man, other)
	vr("beta gay vr", beta, man, other)
	fixture.scene("beta straight flat", beta, woman, other)
	fixture.scene("child gay flat", child, man, other)
	fixture.refresh()

	for _, check := range []struct {
		category contentcategory.Category
		video    string
		want     string
	}{
		{contentcategory.All, "", "Alpha:2 Beta:2 Child:1 Parent:0"},
		{contentcategory.Gay, "", "Alpha:1 Beta:1 Child:1"},
		{contentcategory.Straight, "", "Alpha:1 Beta:1"},
		{contentcategory.Trans, "", ""},
		{contentcategory.Gay, "vr", "Beta:1"},
		{contentcategory.Straight, "vr", "Alpha:1"},
		{contentcategory.Gay, "flat", "Alpha:1 Child:1"},
		// A video choice alone keeps its direct count.
		{contentcategory.All, "vr", "Alpha:1 Beta:1"},
	} {
		got, pending := fixture.studioDirectory(EntityDirectoryFilters{Category: check.category, Video: check.video})
		if got != check.want {
			t.Fatalf("category %q video %q = %q, want %q", check.category, check.video, got, check.want)
		}
		if pending {
			t.Fatalf("category %q video %q says pending once the memberships are counted", check.category, check.video)
		}
	}
	// A one-row page counts all of the category.
	page, err := fixture.database.ListCatalogEntityDirectoryPage(ctx, fixture.library.ID, CatalogEntityStudio,
		EntityDirectoryFilters{Category: contentcategory.Gay, Limit: 1})
	if err != nil || page.Total != 3 || len(page.Items) != 1 || page.Items[0].Name != "Alpha" {
		t.Fatalf("one-row Gay page = %+v %v", page, err)
	}
	// The scene-count order counts the category's scenes.
	fixture.scene("beta gay flat 2", beta, man, other)
	fixture.refresh()
	if got, _ := fixture.studioDirectory(EntityDirectoryFilters{Category: contentcategory.Gay, Sort: "sceneCount",
		Direction: "desc"}); got != "Beta:2 Alpha:1 Child:1" {
		t.Fatalf("Gay by scene count = %q", got)
	}
	// The A-Z starts follow the category.
	starts, err := fixture.database.ListCatalogEntityDirectoryLetters(ctx, fixture.library.ID, CatalogEntityStudio,
		EntityDirectoryFilters{Category: contentcategory.Straight})
	if err != nil {
		t.Fatal(err)
	}
	letters := []string{}
	for _, start := range starts {
		letters = append(letters, start.Letter)
	}
	if !slices.Equal(letters, []string{"A", "B"}) {
		t.Fatalf("Straight letters = %v", letters)
	}
	// The whole-order read (the snapshot pages walk) carries the category's counts.
	order, err := fixture.database.ListCatalogEntityDirectoryOrder(ctx, fixture.library.ID, CatalogEntityStudio,
		EntityDirectoryFilters{Category: contentcategory.Gay})
	if err != nil || len(order.IDs) != 3 || order.SceneCounts[beta.ID] != 2 || order.SceneCounts[child.ID] != 1 {
		t.Fatalf("Gay order = %+v %v", order, err)
	}
	// Tags take no category.
	if _, err := fixture.database.ListCatalogEntityDirectoryPage(ctx, fixture.library.ID, CatalogEntityTag,
		EntityDirectoryFilters{Category: contentcategory.Gay}); err != ErrCatalogEntityInvalid {
		t.Fatalf("tag directory with a category: %v, want ErrCatalogEntityInvalid", err)
	}
}

// Studio memberships follow every write that changes a scene's category or studio.
func TestStudioMembershipsFollowCategoryStudioAndMergeChanges(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	fixture.countStudioMemberships()
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	man := fixture.entity(CatalogEntityPerformer, "Man")
	fixture.claim(man, "MALE")
	alpha := fixture.entity(CatalogEntityStudio, "Alpha")
	beta := fixture.entity(CatalogEntityStudio, "Beta")
	scene := fixture.scene("duo", alpha, woman, man)
	if got := fixture.studioMember(alpha, contentcategory.Straight, ""); got != 1 {
		t.Fatalf("Alpha's straight scenes = %d, want 1", got)
	}

	// The scene changes category: the woman's gender becomes male, so the duo is two men.
	fixture.claim(woman, "MALE")
	if got := fixture.studioMember(alpha, contentcategory.Straight, ""); got != 0 {
		t.Fatalf("Alpha's straight scenes once the duo is gay = %d, want 0", got)
	}
	if got := fixture.studioMember(alpha, contentcategory.Gay, ""); got != 1 {
		t.Fatalf("Alpha's gay scenes once the duo is gay = %d, want 1", got)
	}

	// The scene changes studio.
	if err := fixture.database.SetSceneCatalogEntities(ctx, scene.Scene.ID, CatalogEntityStudio,
		[]string{beta.ID}); err != nil {
		t.Fatal(err)
	}
	if got := fixture.studioMember(alpha, contentcategory.Gay, ""); got != 0 {
		t.Fatalf("Alpha's gay scenes once the scene moved = %d, want 0", got)
	}
	if got := fixture.studioMember(beta, contentcategory.Gay, ""); got != 1 {
		t.Fatalf("Beta's gay scenes once the scene moved = %d, want 1", got)
	}

	// The scene's format changes.
	fixture.run(`UPDATE presentations SET projection='equirectangular',stereo_layout='side_by_side' WHERE id=?`,
		scene.Editions[0].Presentations[0].Presentation.ID)
	if got := fixture.studioMember(beta, contentcategory.Gay, "vr"); got != 1 {
		t.Fatalf("Beta's gay VR scenes = %d, want 1", got)
	}

	// A scene merged away counts for no studio, and again once the merge is undone.
	other := fixture.scene("other", alpha, woman, man)
	if got := fixture.studioMember(alpha, contentcategory.Gay, ""); got != 1 {
		t.Fatalf("Alpha's gay scenes with the second duo = %d, want 1", got)
	}
	fixture.run(`INSERT INTO scene_identity_merges (source_scene_id,canonical_scene_id,namespace,external_id,merged_at)
		VALUES (?,?,'stashdb','scf1',?)`, other.Scene.ID, scene.Scene.ID, formatTime(time.Now().UTC()))
	if got := fixture.studioMember(alpha, contentcategory.Gay, ""); got != 0 {
		t.Fatalf("Alpha's gay scenes once its scene is merged away = %d, want 0", got)
	}
	fixture.run(`DELETE FROM scene_identity_merges WHERE source_scene_id=?`, other.Scene.ID)
	if got := fixture.studioMember(alpha, contentcategory.Gay, ""); got != 1 {
		t.Fatalf("Alpha's gay scenes once the merge is undone = %d, want 1", got)
	}

	// A studio merge moves the scenes and their counts; unmerging moves them back.
	if _, err := fixture.database.MergeCatalogEntities(ctx, beta.ID, alpha.ID, "duplicate"); err != nil {
		t.Fatal(err)
	}
	if got := fixture.studioMember(beta, contentcategory.Gay, ""); got != 2 {
		t.Fatalf("the merged studio's gay scenes = %d, want 2", got)
	}
	if _, err := fixture.database.UnmergeCatalogEntity(ctx, beta.ID); err != nil {
		t.Fatal(err)
	}
	if got := fixture.studioMember(beta, contentcategory.Gay, ""); got != 1 {
		t.Fatalf("the studio's gay scenes once unmerged = %d, want 1", got)
	}
	if got := fixture.studioMember(alpha, contentcategory.Gay, ""); got != 1 {
		t.Fatalf("the restored studio's gay scenes = %d, want 1", got)
	}

	// A deleted scene leaves its studio.
	fixture.run(`DELETE FROM scenes WHERE id=?`, other.Scene.ID)
	if got := fixture.studioMember(alpha, contentcategory.Gay, ""); got != 0 {
		t.Fatalf("Alpha's gay scenes once its scene is deleted = %d, want 0", got)
	}
}

// The upgrade's repair counts existing studios in batches; until it is done, a studio
// read under a category says pending, and a read under a video choice alone does not wait for it.
func TestTheStudioMembershipRepairCountsExistingStudios(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	man := fixture.entity(CatalogEntityPerformer, "Man")
	fixture.claim(man, "MALE")
	studios := []CatalogEntity{}
	for index := range 5 {
		studio := fixture.entity(CatalogEntityStudio, fmt.Sprintf("Studio %d", index))
		studios = append(studios, studio)
		fixture.scene(fmt.Sprintf("scene %d", index), studio, woman, man)
	}
	fixture.refresh()
	// As after the upgrade: the studios' rows were never counted, and the repair is pending.
	fixture.run(`DELETE FROM studio_content_memberships`)
	fixture.run(`UPDATE catalog_entities SET content_choices=0 WHERE kind='studio'`)
	fixture.run(`UPDATE catalog_data_repairs SET cursor_value='',completed_at='' WHERE id=?`, studioContentMembershipRepair)
	fixture.database.studioMembershipsReady.Store(false)

	if got, pending := fixture.studioDirectory(EntityDirectoryFilters{Category: contentcategory.Straight}); got != "" || !pending {
		t.Fatalf("before the repair: %q pending %v, want nothing and pending", got, pending)
	}
	if got, pending := fixture.studioDirectory(EntityDirectoryFilters{Video: "flat"}); pending ||
		!strings.HasPrefix(got, "Studio 0:1 ") {
		t.Fatalf("a video-only read before the repair: %q pending %v", got, pending)
	}
	// Two studios a batch.
	done, counted, err := fixture.database.RefreshStudioContentMembershipsBatch(ctx, 2)
	if err != nil || done || counted != 2 {
		t.Fatalf("first batch: done %v counted %d %v", done, counted, err)
	}
	if got, pending := fixture.studioDirectory(EntityDirectoryFilters{Category: contentcategory.Straight}); got !=
		"Studio 0:1 Studio 1:1" && !pending {
		t.Fatalf("after one batch: %q pending %v", got, pending)
	}
	for {
		done, _, err := fixture.database.RefreshStudioContentMembershipsBatch(ctx, 2)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
	}
	want := "Studio 0:1 Studio 1:1 Studio 2:1 Studio 3:1 Studio 4:1"
	if got, pending := fixture.studioDirectory(EntityDirectoryFilters{Category: contentcategory.Straight}); got != want || pending {
		t.Fatalf("after the repair: %q pending %v, want %q", got, pending, want)
	}
	// Once it is complete, a video-only read reads the memberships, with the same counts.
	videoOnly := EntityDirectoryFilters{Video: "flat"}
	if !entityChoiceFilter(CatalogEntityStudio, fixture.database.directoryFilters(videoOnly)) {
		t.Fatal("a video-only studio read after the repair does not read the memberships")
	}
	if got, pending := fixture.studioDirectory(videoOnly); pending || got != want {
		t.Fatalf("a video-only read after the repair: %q pending %v, want %q", got, pending, want)
	}
	// A completed repair does nothing more.
	if done, counted, err := fixture.database.RefreshStudioContentMembershipsBatch(ctx, 2); !done || counted != 0 || err != nil {
		t.Fatalf("a completed repair: done %v counted %d %v", done, counted, err)
	}
	// A studio queued after the repair says pending until the refresh counts it.
	fixture.run(`INSERT INTO content_category_dirty_studios (studio_id) VALUES (?)`, studios[0].ID)
	if _, pending := fixture.studioDirectory(EntityDirectoryFilters{Category: contentcategory.Straight}); !pending {
		t.Fatal("a queued studio does not say pending")
	}
	if got := fixture.studioMember(studios[0], contentcategory.Straight, ""); got != 1 {
		t.Fatalf("the queued studio's straight scenes = %d, want 1", got)
	}
}

// The repair and the queue refresh count the same studios at once without a
// conflict: both lock the studios in ID order, so neither parks a row or fails.
func TestTheStudioRepairAndTheRefreshCountTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	man := fixture.entity(CatalogEntityPerformer, "Man")
	fixture.claim(man, "MALE")
	for index := range 40 {
		studio := fixture.entity(CatalogEntityStudio, fmt.Sprintf("Studio %02d", index))
		fixture.scene(fmt.Sprintf("scene %d", index), studio, woman, man)
	}
	fixture.refresh()
	fixture.run(`DELETE FROM studio_content_memberships`)
	fixture.run(`UPDATE catalog_entities SET content_choices=0 WHERE kind='studio'`)
	fixture.run(`UPDATE catalog_data_repairs SET cursor_value='',completed_at='' WHERE id=?`, studioContentMembershipRepair)
	fixture.run(`INSERT INTO content_category_dirty_studios (studio_id) SELECT id FROM catalog_entities WHERE kind='studio'`)
	fixture.database.studioMembershipsReady.Store(false)

	errs := make(chan error, 2)
	go func() {
		for {
			done, _, err := fixture.database.RefreshStudioContentMembershipsBatch(ctx, 3)
			if err != nil || done {
				errs <- err
				return
			}
		}
	}()
	go func() { errs <- fixture.database.RefreshContentCategoriesNow(ctx) }()
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	var parked int
	if err := fixture.database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM content_category_parked`).Scan(&parked); err != nil || parked != 0 {
		t.Fatalf("parked rows = %d %v, want none", parked, err)
	}
	got, pending := fixture.studioDirectory(EntityDirectoryFilters{Category: contentcategory.Straight})
	if pending || strings.Count(got, ":1") != 40 {
		t.Fatalf("after both: pending %v, %q", pending, got)
	}
}

// A link writer racing a membership refresh. The refresh claims the entity's
// queue row, then a relationship insert takes the entity's foreign key KEY SHARE and its links
// trigger waits for that claimed row, and only then does the refresh lock the entity. With
// FOR UPDATE this deadlocked; FOR NO KEY UPDATE SKIP LOCKED never waits, so both commit and the
// new link is counted on the next pass. Studios and performers, twenty times each.
func TestALinkWriterRacingAMembershipRefreshNeverDeadlocks(t *testing.T) {
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	fixture.countStudioMemberships()
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	man := fixture.entity(CatalogEntityPerformer, "Man")
	fixture.claim(man, "MALE")
	studio := fixture.entity(CatalogEntityStudio, "Studio")
	t.Cleanup(func() { contentMembershipBeforeEntityLock = nil })
	for _, entity := range []struct {
		value CatalogEntity
		queue contentCategoryQueue
	}{{studio, contentStudioQueue}, {woman, contentPerformerQueue}} {
		for round := range 20 {
			scene := fixture.scene(fmt.Sprintf("%s %d", entity.value.Name, round), man)
			fixture.refresh()
			fixture.run(`INSERT INTO `+entity.queue.table+` (`+entity.queue.column+`) VALUES (?)`, entity.value.ID)
			written := make(chan error, 1)
			contentMembershipBeforeEntityLock = func() {
				contentMembershipBeforeEntityLock = nil
				go func() {
					tx, err := fixture.database.sql.BeginTx(ctx, nil)
					if err != nil {
						written <- err
						return
					}
					defer func() { _ = tx.Rollback() }()
					if _, err := tx.ExecContext(ctx, fixture.database.bind(`INSERT INTO scene_entity_relationships
						(scene_id,entity_id,position) VALUES (?,?,5)`), scene.Scene.ID, entity.value.ID); err != nil {
						written <- err
						return
					}
					written <- tx.Commit()
				}()
				// Wait until the insert's trigger waits for the claimed queue row.
				deadline := time.Now().Add(5 * time.Second)
				for time.Now().Before(deadline) {
					var waiting bool
					if err := fixture.database.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
						WHERE datname=current_database() AND wait_event_type='Lock'
						AND query LIKE 'INSERT INTO scene_entity_relationships%')`).Scan(&waiting); err == nil && waiting {
						return
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			if _, err := fixture.database.RefreshContentCategories(ctx); err != nil {
				t.Fatalf("%s round %d: the refresh failed: %v", entity.value.Name, round, err)
			}
			if err := <-written; err != nil {
				t.Fatalf("%s round %d: the link insert failed: %v", entity.value.Name, round, err)
			}
		}
	}
	// Every new link is counted once the queues drain.
	if got := fixture.studioMember(studio, contentcategory.All, ""); got != 20 {
		t.Fatalf("the studio's scenes = %d, want 20", got)
	}
	if got := fixture.member(woman, contentcategory.All, ""); got != 20 {
		t.Fatalf("the woman's scenes = %d, want 20", got)
	}
}

// Link writers, the queue refresh and the repair all at once, for a while. No
// statement fails (no deadlock, no parked row), and the memberships end as a fresh count says.
func TestLinkWritersTheRefreshAndTheRepairRunTogether(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	man := fixture.entity(CatalogEntityPerformer, "Man")
	fixture.claim(man, "MALE")
	studios := []CatalogEntity{}
	for index := range 6 {
		studios = append(studios, fixture.entity(CatalogEntityStudio, fmt.Sprintf("Studio %d", index)))
	}
	scenes := []string{}
	for index := range 30 {
		scenes = append(scenes, fixture.scene(fmt.Sprintf("scene %d", index), woman, man).Scene.ID)
	}
	fixture.refresh()
	fixture.run(`UPDATE catalog_data_repairs SET cursor_value='',completed_at='' WHERE id=?`, studioContentMembershipRepair)
	fixture.database.studioMembershipsReady.Store(false)

	stop := time.Now().Add(3 * time.Second)
	errs := make(chan error, 8)
	var running sync.WaitGroup
	for writer := range 4 {
		running.Add(1)
		go func() {
			defer running.Done()
			for step := 0; time.Now().Before(stop); step++ {
				// Each writer its own scenes: two writers replacing one scene's studio at once collide
				// in SetSceneCatalogEntities itself, which is not what this test is about.
				scene := scenes[writer+4*(step%(len(scenes)/4))]
				studio := studios[(writer+step)%len(studios)]
				if err := fixture.database.SetSceneCatalogEntities(ctx, scene, CatalogEntityStudio,
					[]string{studio.ID}); err != nil {
					errs <- fmt.Errorf("writer %d: %w", writer, err)
					return
				}
			}
		}()
	}
	running.Add(2)
	go func() {
		defer running.Done()
		for time.Now().Before(stop) {
			if _, err := fixture.database.RefreshContentCategories(ctx); err != nil {
				errs <- fmt.Errorf("refresh: %w", err)
				return
			}
		}
	}()
	go func() {
		defer running.Done()
		for time.Now().Before(stop) {
			done, _, err := fixture.database.RefreshStudioContentMembershipsBatch(ctx, 2)
			if err != nil {
				errs <- fmt.Errorf("repair: %w", err)
				return
			}
			if done {
				fixture.run(`UPDATE catalog_data_repairs SET cursor_value='',completed_at='' WHERE id=?`,
					studioContentMembershipRepair)
			}
		}
	}()
	running.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	fixture.refresh()
	var parked int
	if err := fixture.database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM content_category_parked`).Scan(&parked); err != nil || parked != 0 {
		t.Fatalf("parked rows = %d %v, want none", parked, err)
	}
	for _, studio := range studios {
		var linked int64
		if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT COUNT(*)
			FROM scene_entity_relationships WHERE entity_id=?`), studio.ID).Scan(&linked); err != nil {
			t.Fatal(err)
		}
		if got := fixture.studioMember(studio, contentcategory.All, ""); got != linked {
			t.Fatalf("%s's scenes = %d, want %d", studio.Name, got, linked)
		}
	}
}

// A studio merge racing a refresh. The merge re-points the source's child
// studio (holding the child's row) and then moves the source's links, whose trigger waits for the
// queue rows the refresh claimed; the refresh then reaches the child. It skips the held child and
// queues it again instead of waiting, so both commit, and every count is right once drained.
func TestAStudioMergeRacingAMembershipRefreshNeverDeadlocks(t *testing.T) {
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	fixture.countStudioMemberships()
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	man := fixture.entity(CatalogEntityPerformer, "Man")
	fixture.claim(man, "MALE")
	t.Cleanup(func() { contentMembershipBeforeEntityLock = nil })
	for round := range 10 {
		target := fixture.entity(CatalogEntityStudio, fmt.Sprintf("Target %d", round))
		source := fixture.entity(CatalogEntityStudio, fmt.Sprintf("Source %d", round))
		child, err := fixture.database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: fixture.library.ID,
			Kind: CatalogEntityStudio, Name: fmt.Sprintf("Child %d", round), ParentID: source.ID})
		if err != nil {
			t.Fatal(err)
		}
		fixture.scene(fmt.Sprintf("target %d", round), target, woman, man)
		fixture.scene(fmt.Sprintf("source %d", round), source, woman, man)
		fixture.scene(fmt.Sprintf("child %d", round), child, woman, man)
		fixture.refresh()
		fixture.run(`INSERT INTO content_category_dirty_studios (studio_id) VALUES (?),(?),(?)`, target.ID, source.ID, child.ID)
		merged := make(chan error, 1)
		contentMembershipBeforeEntityLock = func() {
			contentMembershipBeforeEntityLock = nil
			go func() {
				_, err := fixture.database.MergeCatalogEntities(ctx, target.ID, source.ID, "duplicate")
				merged <- err
			}()
			deadline := time.Now().Add(5 * time.Second)
			for time.Now().Before(deadline) {
				var waiting bool
				if err := fixture.database.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
					WHERE datname=current_database() AND wait_event_type='Lock' AND pid<>pg_backend_pid())`).
					Scan(&waiting); err == nil && waiting {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}
		if _, err := fixture.database.RefreshContentCategories(ctx); err != nil {
			t.Fatalf("round %d: the refresh failed: %v", round, err)
		}
		if err := <-merged; err != nil {
			t.Fatalf("round %d: the merge failed: %v", round, err)
		}
		if got := fixture.studioMember(target, contentcategory.Straight, ""); got != 2 {
			t.Fatalf("round %d: the merged studio's straight scenes = %d, want 2", round, got)
		}
		if got := fixture.studioMember(child, contentcategory.Straight, ""); got != 1 {
			t.Fatalf("round %d: the child's straight scenes = %d, want 1", round, got)
		}
	}
}
