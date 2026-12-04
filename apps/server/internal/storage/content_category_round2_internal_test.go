package storage

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// storedFormats is a scene's stored video formats, read as they are (no refresh).
func (fixture *contentRefreshFixture) storedFormats(sceneID string) int64 {
	fixture.t.Helper()
	var formats int64
	if err := fixture.database.sql.QueryRowContext(context.Background(), fixture.database.bind(`SELECT video_formats
		FROM scenes WHERE id=?`), sceneID).Scan(&formats); err != nil {
		fixture.t.Fatal(err)
	}
	return formats
}

// A VR change committed while a refresh holds a scene, after
// it read the presentations and before it wrote, must win. The refresh is the only writer of the
// stored formats; the presentation's write queues the scene again, so the next pass reads it.
func TestAPresentationChangedDuringASceneRefreshIsNotOverwritten(t *testing.T) {
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	scene := fixture.scene("flat", woman)
	fixture.refresh()
	if got := fixture.storedFormats(scene.Scene.ID); got != videoFormatFlat {
		t.Fatalf("stored formats = %d, want flat", got)
	}
	// Queued with stored categories the batch will change, so the refresh writes the row.
	fixture.run(`UPDATE scenes SET content_categories=0 WHERE id=?`, scene.Scene.ID)
	fixture.run(`INSERT INTO content_category_dirty_scenes (scene_id) VALUES (?)`, scene.Scene.ID)

	written := make(chan error, 1)
	contentCategoryBeforeSceneWrite = func() {
		contentCategoryBeforeSceneWrite = nil
		go func() {
			_, err := fixture.database.sql.ExecContext(ctx, fixture.database.bind(`UPDATE presentations
				SET projection='equirectangular',stereo_layout='side_by_side' WHERE id=?`),
				scene.Editions[0].Presentations[0].Presentation.ID)
			written <- err
		}()
		// The VR write either commits now or waits on the refresh's claim of the scene.
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			select {
			case err := <-written:
				written <- err
				return
			default:
			}
			var waiting bool
			if err := fixture.database.sql.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
				WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE 'UPDATE presentations%')`).
				Scan(&waiting); err == nil && waiting {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	t.Cleanup(func() { contentCategoryBeforeSceneWrite = nil })
	if _, err := fixture.database.RefreshContentCategories(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	fixture.refresh()
	if got := fixture.storedFormats(scene.Scene.ID); got != videoFormatVR {
		t.Fatalf("stored formats after the VR change = %d, want VR (%d)", got, videoFormatVR)
	}
	if got := fixture.member(woman, contentcategory.All, "vr"); got != 1 {
		t.Fatalf("the woman's VR scenes = %d, want 1", got)
	}
	if got := fixture.member(woman, contentcategory.All, "flat"); got != 0 {
		t.Fatalf("the woman's flat scenes = %d, want 0", got)
	}
}

// The other order. A VR change whose scene is already queued, still
// uncommitted when the refresh takes its batch, holds the queued row, so the refresh leaves that
// scene for a later pass instead of reading the presentations the change is replacing.
func TestASceneWithAnUncommittedPresentationChangeWaitsForIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	scene := fixture.scene("flat", woman)
	fixture.refresh()
	fixture.run(`UPDATE scenes SET content_categories=0 WHERE id=?`, scene.Scene.ID)
	fixture.run(`INSERT INTO content_category_dirty_scenes (scene_id) VALUES (?)`, scene.Scene.ID)
	writer, err := fixture.database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback() }()
	if _, err := writer.ExecContext(ctx, fixture.database.bind(`UPDATE presentations
		SET projection='equirectangular',stereo_layout='side_by_side' WHERE id=?`),
		scene.Editions[0].Presentations[0].Presentation.ID); err != nil {
		t.Fatal(err)
	}
	passed := make(chan error, 1)
	go func() {
		passCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := fixture.database.RefreshContentCategories(passCtx)
		passed <- err
	}()
	select {
	case err := <-passed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		_ = writer.Commit()
		t.Fatal("the refresh waited on the uncommitted presentation change")
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	fixture.refresh()
	if got := fixture.storedFormats(scene.Scene.ID); got != videoFormatVR {
		t.Fatalf("stored formats after the VR change = %d, want VR (%d)", got, videoFormatVR)
	}
	if got := fixture.member(woman, contentcategory.All, "vr"); got != 1 {
		t.Fatalf("the woman's VR scenes = %d, want 1", got)
	}
}

// A gender a provider wrote longer than the stored bound is
// cut at a character boundary, never inside a UTF-8 sequence, and the refresh goes on.
func TestALongGenderIsBoundedAtACharacter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	performer := fixture.entity(CatalogEntityPerformer, "Long")
	fixture.claim(performer, strings.Repeat("a", 63)+"é")
	other := fixture.entity(CatalogEntityPerformer, "Other")
	fixture.claim(other, "FEMALE")
	scene := fixture.scene("pair", performer, other)
	if err := fixture.database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatalf("refresh with a long gender: %v", err)
	}
	var gender string
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT content_gender FROM catalog_entities
		WHERE id=?`), performer.ID).Scan(&gender); err != nil {
		t.Fatal(err)
	}
	if !utf8.ValidString(gender) || len(gender) > 64 || !strings.HasPrefix(gender, strings.Repeat("a", 63)) {
		t.Fatalf("stored gender %q (%d bytes)", gender, len(gender))
	}
	if got := fixture.categories(scene.Scene.ID); got != straightBit {
		t.Fatalf("a woman and an unknown gender = %b, want Straight", got)
	}
}

// One queued row the refresh cannot write does not hold up the
// rest. Its batch is retried a row at a time, the row is parked with its error (and logged), and
// the diagnostics count it; every other row is refreshed.
func TestARowTheRefreshCannotWriteIsParked(t *testing.T) {
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	bad := fixture.entity(CatalogEntityPerformer, "Bad")
	good := fixture.entity(CatalogEntityPerformer, "Good")
	fixture.claim(bad, "FEMALE")
	fixture.claim(good, "FEMALE")
	contentCategoryRowCheck = func(queue, id string) error {
		if queue == "genders" && id == bad.ID {
			return errors.New("unsupported value")
		}
		return nil
	}
	t.Cleanup(func() { contentCategoryRowCheck = nil })
	solo := fixture.scene("solo", good)
	if err := fixture.database.RefreshContentCategoriesNow(ctx); err != nil {
		t.Fatalf("the refresh stopped on one bad row: %v", err)
	}
	if got := fixture.categories(solo.Scene.ID); got != straightBit {
		t.Fatalf("the good performer's solo scene = %b, want Straight", got)
	}
	var parked int
	var message string
	if err := fixture.database.sql.QueryRowContext(ctx, fixture.database.bind(`SELECT COUNT(*),COALESCE(MAX(error),'')
		FROM content_category_parked WHERE queue='genders' AND row_id=?`), bad.ID).Scan(&parked, &message); err != nil {
		t.Fatal(err)
	}
	if parked != 1 || !strings.Contains(message, "unsupported value") {
		t.Fatalf("parked rows for the bad performer = %d (%q), want 1", parked, message)
	}
	diagnostics, err := fixture.database.ContentCategoryDiagnostics(ctx, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics.Parked != 1 || diagnostics.Pending != 0 {
		t.Fatalf("diagnostics parked %d pending %d, want 1 and 0", diagnostics.Parked, diagnostics.Pending)
	}
	// A later write to the parked row queues it again, and it is tried again.
	contentCategoryRowCheck = nil
	fixture.claim(bad, "MALE")
	fixture.refresh()
	if err := fixture.database.sql.QueryRowContext(ctx, `SELECT COUNT(*) FROM content_category_parked`).Scan(&parked); err != nil {
		t.Fatal(err)
	}
	if parked != 0 {
		t.Fatalf("a parked row refreshed after a new write is still parked (%d)", parked)
	}
}

// A stored mask that drifted from what the rule computes (a
// lost write, a bug, a restore) is found and requeued by the reconciliation, which walks every
// scene in bounded steps once the queues first drain and then on a slow schedule, and records its
// cost.
func TestReconciliationRepairsADriftedMask(t *testing.T) {
	t.Parallel()
	fixture := newContentRefreshFixture(t)
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	man := fixture.entity(CatalogEntityPerformer, "Man")
	fixture.claim(man, "MALE")
	couple := fixture.scene("couple", woman, man)
	solo := fixture.scene("solo", woman)
	fixture.refresh()
	// The first drain ran the reconciliation through every scene.
	state := fixture.database.reconcileState(t)
	if state.FinishedAt == "" || state.LastScenes < 2 || state.StartedAt != "" {
		t.Fatalf("after the first drain the reconciliation = %+v, want a finished sweep", state)
	}
	// Drift: stored values the rule would not write, with nothing queued.
	fixture.run(`UPDATE scenes SET content_categories=?,video_formats=? WHERE id=?`, int64(transBit), videoFormatVR,
		couple.Scene.ID)
	fixture.run(`UPDATE scenes SET content_categories=0 WHERE id=?`, solo.Scene.ID)
	fixture.refresh()
	if got := fixture.storedFormats(couple.Scene.ID); got != videoFormatVR {
		t.Fatalf("the sweep ran again before it was due: formats %d", got)
	}
	// Due again on its schedule, the next sweep finds and repairs both.
	later := time.Now().UTC().Add(contentCategoryReconcileInterval + time.Minute)
	fixture.database.contentCategoryClock = func() time.Time { return later }
	fixture.refresh()
	if got := fixture.categories(couple.Scene.ID); got != straightBit {
		t.Fatalf("the drifted couple = %b, want Straight", got)
	}
	if got := fixture.storedFormats(couple.Scene.ID); got != videoFormatFlat {
		t.Fatalf("the drifted couple's formats = %d, want flat", got)
	}
	if got := fixture.categories(solo.Scene.ID); got != straightBit {
		t.Fatalf("the drifted solo scene = %b, want Straight", got)
	}
	state = fixture.database.reconcileState(t)
	if state.LastRequeued != 2 || state.LastScenes < 2 || state.LastWorkMS < 0 {
		t.Fatalf("the repairing sweep = %+v, want 2 requeued", state)
	}
}

// reconcileState reads the reconciliation's stored state.
func (database *Database) reconcileState(t *testing.T) ContentCategoryReconciliation {
	t.Helper()
	state, err := database.contentCategoryReconciliation(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return state
}

// A change of a scene's categories (here a performer's gender,
// which moves no scene or link count) makes the featured categories due, and a drain that changed
// any reports its libraries so the server queues one recalculation at once.
func TestACategoryChangeMakesFeaturedCategoriesDue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newFeaturedFixture(t)
	fixture.tag(t, "Outdoor")
	fixture.withWomen = true
	for day := 1; day <= 3; day++ {
		fixture.scene(t, "s"+string(rune('0'+day)), day, "Outdoor")
	}
	fixture.withWomen = false
	fixture.refresh(t)
	if due, err := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now()); err != nil || due {
		t.Fatalf("right after a refresh featured is due: %v %v", due, err)
	}
	// A trans override on the woman of every scene moves each scene to Trans; no scene or link
	// count moves.
	if _, _, err := fixture.database.SetMetadataOverride(ctx, SetMetadataOverrideParams{EntityID: fixture.women[0].ID,
		Field: "gender", ValueJSON: json.RawMessage(`"Transgender Female"`), Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	drained := []string{}
	for {
		pass, err := fixture.database.RefreshContentCategories(ctx)
		if err != nil {
			t.Fatal(err)
		}
		drained = append(drained, pass.Drained...)
		if !pass.Pending {
			break
		}
	}
	if len(drained) != 1 || drained[0] != fixture.library.ID {
		t.Fatalf("the drain reported libraries %v, want the fixture's", drained)
	}
	if due, err := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now()); err != nil || !due {
		t.Fatalf("after the scenes' categories changed featured is due: %v %v", due, err)
	}
	fixture.refresh(t)
	if due, _ := fixture.database.FeaturedCategoryRefreshDue(ctx, fixture.library.ID, time.Now()); due {
		t.Fatal("the recalculation did not record the categories it read")
	}
}

// Until the refresh sorts a library's queued scenes, a read
// under a category or VR choice says so, instead of silently listing fewer scenes; a read under
// no choice, and every read once drained, does not.
func TestAListUnderAChoiceSaysWhileScenesArePending(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	woman := fixture.entity(CatalogEntityPerformer, "Woman")
	fixture.claim(woman, "FEMALE")
	fixture.scene("solo", woman)
	page := func(category contentcategory.Category, video string) ScenePage {
		t.Helper()
		result, err := fixture.database.ListScenesPage(ctx, ListScenesPageParams{LibraryID: fixture.library.ID, Limit: 10,
			Category: category, Video: video})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if !page(contentcategory.Straight, "").ContentCategoriesPending || !page("", "vr").ContentCategoriesPending {
		t.Fatal("a choice read while the scene is queued does not say it is pending")
	}
	if page("", "").ContentCategoriesPending {
		t.Fatal("a read under no choice says pending")
	}
	diagnostics, err := fixture.database.ContentCategoryDiagnostics(ctx, fixture.library.ID)
	if err != nil {
		t.Fatal(err)
	}
	if diagnostics.AllOnlyScenes != 0 {
		t.Fatalf("a queued scene counts as All only (%d)", diagnostics.AllOnlyScenes)
	}
	fixture.refresh()
	if got := page(contentcategory.Straight, ""); got.ContentCategoriesPending || len(got.Items) != 1 {
		t.Fatalf("once drained: pending %v, %d scenes", got.ContentCategoriesPending, len(got.Items))
	}
	directory, err := fixture.database.ListCatalogEntityDirectoryPage(ctx, fixture.library.ID, CatalogEntityPerformer,
		EntityDirectoryFilters{Category: contentcategory.Straight, Limit: 10})
	if err != nil || directory.ContentCategoriesPending || len(directory.Items) != 1 {
		t.Fatalf("drained directory: %+v %v", directory, err)
	}
	fixture.scene("another", woman)
	directory, err = fixture.database.ListCatalogEntityDirectoryPage(ctx, fixture.library.ID, CatalogEntityPerformer,
		EntityDirectoryFilters{Category: contentcategory.Straight, Limit: 10})
	if err != nil || !directory.ContentCategoriesPending {
		t.Fatalf("a directory read under a choice while a scene is queued: %+v %v", directory, err)
	}
}
