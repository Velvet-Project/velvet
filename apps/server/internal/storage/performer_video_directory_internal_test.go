package storage

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// The performer directory under a video choice, alone and with a content category.
// A performer is listed when one of their scenes is in the choice, and their count is the
// number of those scenes; the total, the A-Z starts and the scene-count order follow it.
func TestThePerformerDirectoryFollowsTheVideoChoice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newContentRefreshFixture(t)
	alice := fixture.entity(CatalogEntityPerformer, "Alice")
	fixture.claim(alice, "FEMALE")
	bob := fixture.entity(CatalogEntityPerformer, "Bob")
	fixture.claim(bob, "MALE")
	carl := fixture.entity(CatalogEntityPerformer, "Carl")
	fixture.claim(carl, "MALE")
	dan := fixture.entity(CatalogEntityPerformer, "Dan")
	fixture.claim(dan, "MALE")

	vr := func(name string, performers ...CatalogEntity) {
		t.Helper()
		graph := fixture.scene(name, performers...)
		fixture.run(`UPDATE presentations SET projection='equirectangular',stereo_layout='side_by_side' WHERE id=?`,
			graph.Editions[0].Presentations[0].Presentation.ID)
	}
	vr("vr-straight", alice, bob) // VR, Straight
	vr("vr-gay", bob, carl)       // VR, Gay
	fixture.scene("flat-straight", alice, carl)
	fixture.scene("flat-gay", carl, dan)
	fixture.refresh()

	read := func(filters EntityDirectoryFilters) ([]string, int64) {
		t.Helper()
		page, err := fixture.database.ListCatalogEntityDirectoryPage(ctx, fixture.library.ID, CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatal(err)
		}
		names := []string{}
		for _, performer := range page.Items {
			names = append(names, fmt.Sprintf("%s:%d", performer.Name, performer.SceneCount))
		}
		return names, page.Total
	}
	listed := func(filters EntityDirectoryFilters) string {
		t.Helper()
		names, total := read(filters)
		if total != int64(len(names)) {
			t.Fatalf("%+v: total %d for %d rows", filters, total, len(names))
		}
		return strings.Join(names, " ")
	}
	for _, check := range []struct {
		category contentcategory.Category
		video    string
		want     string
	}{
		{contentcategory.All, "", "Alice:2 Bob:2 Carl:3 Dan:1"},
		{contentcategory.All, "vr", "Alice:1 Bob:2 Carl:1"},
		{contentcategory.All, "flat", "Alice:1 Carl:2 Dan:1"},
		{contentcategory.Straight, "vr", "Alice:1 Bob:1"},
		{contentcategory.Gay, "vr", "Bob:1 Carl:1"},
		{contentcategory.Straight, "flat", "Alice:1 Carl:1"},
		{contentcategory.Gay, "flat", "Carl:1 Dan:1"},
	} {
		filters := EntityDirectoryFilters{Category: check.category, Video: check.video}
		if got := listed(filters); got != check.want {
			t.Fatalf("category %q video %q = %q, want %q", check.category, check.video, got, check.want)
		}
		// A one-row page starts the same list and counts all of it.
		filters.Limit = 1
		want := strings.Split(check.want, " ")
		if names, total := read(filters); len(names) != 1 || names[0] != want[0] || total != int64(len(want)) {
			t.Fatalf("category %q video %q first page = %v of %d, want %s of %d", check.category, check.video,
				names, total, want[0], len(want))
		}
	}

	// The scene-count order counts the choice's scenes: under VR, Bob (2) leads Carl (1, of 3).
	if got := listed(EntityDirectoryFilters{Video: "vr", Sort: "sceneCount", Direction: "desc"}); got != "Bob:2 Alice:1 Carl:1" {
		t.Fatalf("VR by scene count = %q", got)
	}
	if got := listed(EntityDirectoryFilters{Video: "flat", Sort: "sceneCount", Direction: "desc"}); !strings.HasPrefix(got, "Carl:2 ") {
		t.Fatalf("flat by scene count = %q", got)
	}

	// The A-Z index starts only at letters the choice lists.
	letters := func(filters EntityDirectoryFilters) []string {
		t.Helper()
		starts, err := fixture.database.ListCatalogEntityDirectoryLetters(ctx, fixture.library.ID, CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatal(err)
		}
		found := []string{}
		for _, start := range starts {
			found = append(found, start.Letter)
		}
		return found
	}
	if got := letters(EntityDirectoryFilters{Video: "vr"}); !slices.Equal(got, []string{"A", "B", "C"}) {
		t.Fatalf("VR letters = %v", got)
	}
	if got := letters(EntityDirectoryFilters{Video: "flat", Category: contentcategory.Gay}); !slices.Equal(got, []string{"C", "D"}) {
		t.Fatalf("flat Gay letters = %v", got)
	}
}
