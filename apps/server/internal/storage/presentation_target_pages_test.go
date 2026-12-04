package storage_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPresentationTargetPagesResumeAfterTheirCursorAndWrap(t *testing.T) {
	t.Parallel()
	assertPresentationTargetPages(t, openReconciliationDatabase(t))
}

func TestPostgresPresentationTargetPages(t *testing.T) {
	t.Parallel()
	assertPresentationTargetPages(t, openPostgresTestDatabase(t))
}

func TestPresentationTargetPageListsCoversFirst(t *testing.T) {
	t.Parallel()
	assertPresentationTargetPageListsCoversFirst(t, openReconciliationDatabase(t))
}

func TestPostgresPresentationTargetPageListsCoversFirst(t *testing.T) {
	t.Parallel()
	assertPresentationTargetPageListsCoversFirst(t, openPostgresTestDatabase(t))
}

type presentationPageFixture struct {
	database *storage.Database
	library  storage.Library
	source   storage.LibrarySource
	blobs    []string
}

func newPresentationPageFixture(t *testing.T, database *storage.Database, videos int) *presentationPageFixture {
	t.Helper()
	library := createReconciliationLibrary(t, database, "Presentation pages "+time.Now().UTC().Format(time.RFC3339Nano))
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	fixture := &presentationPageFixture{database: database, library: library, source: source}
	for range videos {
		fixture.add(t, "h264", 60_000)
	}
	return fixture
}

// add observes and inspects one more file with the given video codec and
// duration, and returns its blob.
func (fixture *presentationPageFixture) add(t *testing.T, videoCodec string, durationMS int64) string {
	t.Helper()
	ctx := context.Background()
	index := len(fixture.blobs)
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: fixture.library.ID,
		SourceID: fixture.source.ID, RelativePath: fmt.Sprintf("video-%d.mp4", index),
		SHA256: fmt.Sprintf("%064x", index+1), Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatalf("observe fixture: %v", err)
	}
	work, err := fixture.database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim inspection: %v", err)
	}
	if err := fixture.database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: videoCodec, Width: 1280, Height: 720,
		DurationMS: durationMS}); err != nil {
		t.Fatalf("complete inspection: %v", err)
	}
	fixture.blobs = append(fixture.blobs, work.BlobID)
	return work.BlobID
}

// bindCover gives the target's scene a queued automatic cover, as the
// background loop does.
func (fixture *presentationPageFixture) bindCover(t *testing.T, target storage.PresentationAssetRepairTarget) {
	t.Helper()
	ctx := context.Background()
	recipe, err := fixture.database.ResolveArtworkRecipe(ctx, fixture.library.ID, storage.ArtworkTargetScene,
		target.SceneID, string(storage.ArtworkRoleCover))
	if err != nil {
		t.Fatal(err)
	}
	asset, _, _, err := fixture.database.RequestThumbnail(ctx, fixture.library.ID, recipe.BlobID,
		"presentation-artwork-"+target.SceneID, storage.ThumbnailParameters{Width: recipe.Width,
			Height: recipe.Height, TimestampMS: recipe.TimestampMS, RecipeVersion: recipe.Version})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.database.BindArtwork(ctx, recipe, asset.ID, "automatic"); err != nil {
		t.Fatal(err)
	}
}

// A walk examines a bounded window of renditions after its cursor, and the
// page that reaches the last rendition returns an empty cursor, so the next
// page starts over. Renditions that need nothing are passed over, not
// returned, but still move the cursor.
func assertPresentationTargetPages(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	fixture := newPresentationPageFixture(t, database, 5)
	walk := func() ([]storage.PresentationAssetRepairTarget, int) {
		t.Helper()
		all := make([]storage.PresentationAssetRepairTarget, 0)
		cursor, pages := "", 0
		for {
			page, next, err := database.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
				AfterRenditionID: cursor, Limit: 2, MaxTargets: 100})
			if err != nil {
				t.Fatalf("page after %q: %v", cursor, err)
			}
			pages++
			if len(page) > 2 {
				t.Fatalf("a two-rendition window returned %d targets", len(page))
			}
			for _, target := range page {
				if target.RenditionID <= cursor {
					t.Fatalf("target %s is not after the cursor %s", target.RenditionID, cursor)
				}
			}
			all = append(all, page...)
			if next == "" {
				return all, pages
			}
			if next <= cursor {
				t.Fatalf("cursor did not advance: %q after %q", next, cursor)
			}
			cursor = next
			if pages > 10 {
				t.Fatal("the walk did not wrap")
			}
		}
	}
	all, pages := walk()
	if len(all) != 5 || pages != 3 {
		t.Fatalf("a walk of five renditions in windows of two found %d targets in %d pages", len(all), pages)
	}
	seen := map[string]bool{}
	for _, target := range all {
		if seen[target.RenditionID] {
			t.Fatalf("rendition %s was listed twice in one walk", target.RenditionID)
		}
		seen[target.RenditionID] = true
	}

	// Satisfy every rendition but one: the walk still covers the whole
	// table, and only the unsatisfied rendition is listed.
	for _, target := range all[1:] {
		fixture.bindCover(t, target)
		for _, params := range []storage.SeekAssetParameters{
			{Kind: storage.SeekAssetPreview, RenditionID: target.RenditionID, Width: 320, Height: 180, DurationMS: 10_000},
			{Kind: storage.SeekAssetSprite, RenditionID: target.RenditionID, Width: 160, Height: 90,
				IntervalMS: 10_000, Columns: 6, Rows: 1},
		} {
			if _, _, _, err := database.RequestSeekAsset(ctx, fixture.library.ID, target.BlobID,
				"seed-"+string(params.Kind)+"-"+target.RenditionID, params); err != nil {
				t.Fatal(err)
			}
		}
	}
	remaining, pages := walk()
	if pages != 3 || len(remaining) != 1 || remaining[0].RenditionID != all[0].RenditionID {
		t.Fatalf("after satisfying four renditions the walk found %#v in %d pages", remaining, pages)
	}

	named, next, err := database.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
		BlobIDs: []string{all[0].BlobID, all[1].BlobID, "00000000-0000-0000-0000-000000000000"}, Limit: 10, MaxTargets: 10})
	if err != nil || next != "" || len(named) != 1 || named[0].RenditionID != all[0].RenditionID {
		t.Fatalf("a page naming blobs = %#v next=%q err=%v", named, next, err)
	}
	for _, page := range []storage.PresentationAssetTargetPage{
		{Limit: 0, MaxTargets: 1}, {Limit: 1, MaxTargets: 0}, {Limit: 5001, MaxTargets: 1},
		{BlobIDs: make([]string, 501), Limit: 10, MaxTargets: 10},
	} {
		if _, _, err := database.ListPresentationAssetTargetPage(ctx, page); err == nil {
			t.Fatalf("an invalid page was accepted: %+v", page)
		}
	}

	// A page that reaches MaxTargets stops there, and its cursor resumes at
	// the next rendition.
	first, next, err := database.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
		Limit: 5, MaxTargets: 1})
	if err != nil || len(first) != 1 || next != first[0].RenditionID {
		t.Fatalf("a page bounded to one target = %#v next=%q err=%v", first, next, err)
	}
}

// Within a page, renditions whose scene needs a cover come first, so the
// loop requests covers before scrubber sprites.
func assertPresentationTargetPageListsCoversFirst(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	fixture := newPresentationPageFixture(t, database, 3)
	page, _, err := database.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
		Limit: 10, MaxTargets: 10})
	if err != nil || len(page) != 3 {
		t.Fatalf("initial page = %#v, %v", page, err)
	}
	// Give the first two scenes a cover; only the last still needs one.
	fixture.bindCover(t, page[0])
	fixture.bindCover(t, page[1])
	page, _, err = database.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
		Limit: 10, MaxTargets: 10})
	if err != nil || len(page) != 3 {
		t.Fatalf("page after covers = %#v, %v", page, err)
	}
	if !page[0].NeedsArtwork || page[1].NeedsArtwork || page[2].NeedsArtwork {
		t.Fatalf("the scene still missing its cover was not listed first: %#v", page)
	}
}

func TestPresentationTargetWindowAdvancesOverIneligibleRenditions(t *testing.T) {
	t.Parallel()
	assertPresentationWindowAdvancesOverIneligibleRenditions(t, openReconciliationDatabase(t))
}

func TestPostgresPresentationTargetWindowAdvancesOverIneligibleRenditions(t *testing.T) {
	t.Parallel()
	assertPresentationWindowAdvancesOverIneligibleRenditions(t, openPostgresTestDatabase(t))
}

func TestPresentationTargetWalkCoversEveryTargetPastThePageBound(t *testing.T) {
	t.Parallel()
	assertPresentationWalkCoversEveryTarget(t, openReconciliationDatabase(t))
}

func TestPostgresPresentationTargetWalkCoversEveryTargetPastThePageBound(t *testing.T) {
	t.Parallel()
	assertPresentationWalkCoversEveryTarget(t, openPostgresTestDatabase(t))
}

func TestPresentationTargetPageCountsArchiveMembersAsAvailable(t *testing.T) {
	t.Parallel()
	assertPresentationPageCountsArchiveMembers(t, openReconciliationDatabase(t))
}

func TestPostgresPresentationTargetPageCountsArchiveMembersAsAvailable(t *testing.T) {
	t.Parallel()
	assertPresentationPageCountsArchiveMembers(t, openPostgresTestDatabase(t))
}

// walkPresentationPages walks every page from the start and returns the
// targets and how many pages it took.
func walkPresentationPages(t *testing.T, database *storage.Database, limit, maxTargets int) (
	[]storage.PresentationAssetRepairTarget, []int) {
	t.Helper()
	ctx := context.Background()
	all := make([]storage.PresentationAssetRepairTarget, 0)
	sizes := make([]int, 0)
	cursor := ""
	for {
		page, next, err := database.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
			AfterRenditionID: cursor, Limit: limit, MaxTargets: maxTargets})
		if err != nil {
			t.Fatalf("page after %q: %v", cursor, err)
		}
		all = append(all, page...)
		sizes = append(sizes, len(page))
		if next == "" {
			return all, sizes
		}
		if next <= cursor {
			t.Fatalf("cursor did not advance: %q after %q", next, cursor)
		}
		cursor = next
		if len(sizes) > 1000 {
			t.Fatal("the walk did not wrap")
		}
	}
}

// The window bounds the renditions a page reads, eligible or not: a window
// of renditions too short for presentation assets still moves the cursor
// instead of reading on to the end of the table.
func assertPresentationWindowAdvancesOverIneligibleRenditions(t *testing.T, database *storage.Database) {
	t.Helper()
	fixture := newPresentationPageFixture(t, database, 0)
	eligible := fixture.add(t, "h264", 60_000)
	for range 4 {
		fixture.add(t, "h264", 500)
	}
	all, sizes := walkPresentationPages(t, database, 2, 100)
	if len(all) != 1 || all[0].BlobID != eligible {
		t.Fatalf("the walk listed %#v, want only the eligible rendition", all)
	}
	// Five renditions in windows of two take three pages.
	if len(sizes) != 3 {
		t.Fatalf("a walk of five renditions in windows of two took %d pages (%v)", len(sizes), sizes)
	}
	quiet := 0
	for _, size := range sizes[:2] {
		if size == 0 {
			quiet++
		}
	}
	if quiet == 0 && sizes[2] != 0 {
		t.Fatalf("no page was made only of ineligible renditions: %v", sizes)
	}
}

// A walk whose targets exceed one page's MaxTargets still lists every one of
// them exactly once before it wraps, and the next page starts over.
func assertPresentationWalkCoversEveryTarget(t *testing.T, database *storage.Database) {
	t.Helper()
	fixture := newPresentationPageFixture(t, database, 105)
	all, sizes := walkPresentationPages(t, database, 1000, 100)
	if len(sizes) != 2 || sizes[0] != 100 || sizes[1] != 5 {
		t.Fatalf("105 targets in pages of at most 100 came as %v", sizes)
	}
	seen := map[string]bool{}
	for _, target := range all {
		if seen[target.BlobID] {
			t.Fatalf("blob %s was listed twice in one walk", target.BlobID)
		}
		seen[target.BlobID] = true
	}
	for _, blob := range fixture.blobs {
		if !seen[blob] {
			t.Fatalf("the walk missed blob %s", blob)
		}
	}
	again, _, err := database.ListPresentationAssetTargetPage(context.Background(), storage.PresentationAssetTargetPage{
		Limit: 1000, MaxTargets: 100})
	if err != nil || len(again) != 100 || again[0].RenditionID != all[0].RenditionID {
		t.Fatalf("the page after the wrap did not start over: %d targets, %v", len(again), err)
	}
}

// A rendition whose only available copy is a member of an archive is still
// available for presentation assets, and stops being one when the member does.
func assertPresentationPageCountsArchiveMembers(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	fixture := newPresentationPageFixture(t, database, 1)
	list := func() int {
		t.Helper()
		page, _, err := database.ListPresentationAssetTargetPage(ctx, storage.PresentationAssetTargetPage{
			Limit: 10, MaxTargets: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(page)
	}
	if got := list(); got != 1 {
		t.Fatalf("the video was not listed: %d", got)
	}
	member, err := storage.MoveBlobIntoArchiveForTest(database, fixture.library.ID, fixture.source.ID, fixture.blobs[0])
	if err != nil {
		t.Fatal(err)
	}
	if got := list(); got != 1 {
		t.Fatalf("a video available only inside an archive was not listed: %d", got)
	}
	if err := storage.SetArchiveMemberAvailableForTest(database, member, false); err != nil {
		t.Fatal(err)
	}
	if got := list(); got != 0 {
		t.Fatalf("a video with no available copy was listed: %d", got)
	}
}
