package storage

import (
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
)

// A whole-order read selects only what the order keeps (ID, name for the letter index, and the
// video filter's scene count), not each entity's description and timestamps, which it would read
// for every entity of the kind and discard.
func TestTheWholeOrderReadSelectsOnlyWhatTheOrderKeeps(t *testing.T) {
	t.Parallel()
	database := &Database{}
	for _, filters := range []EntityDirectoryFilters{
		{Sort: "name", Direction: "asc"},
		{Sort: "sceneCount", Direction: "desc", Video: "vr", Category: contentcategory.Straight},
	} {
		query, _, err := database.directoryOrderQuery("library", CatalogEntityPerformer, filters)
		if err != nil {
			t.Fatal(err)
		}
		selected, _, _ := strings.Cut(strings.TrimPrefix(query, "SELECT "), " FROM (")
		if want := "id, name, directory_scene_count"; selected != want {
			t.Fatalf("%+v: the order read selects %q, want %q", filters, selected, want)
		}
	}
}
