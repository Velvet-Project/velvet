package storage

import (
	"fmt"
	"testing"
)

func TestRelatedScenesReadTenRelationsThePeopleFirstThenTheRarestTags(t *testing.T) {
	t.Parallel()
	seed := Scene{ID: "seed", LibraryID: "library", Performers: []SceneEntitySummary{{ID: "first"}, {ID: "second"}}, Studios: []SceneEntitySummary{{ID: "studio"}}}
	frequency := map[string]int{}
	for index := range 32 {
		id := fmt.Sprintf("tag%02d", index)
		seed.Tags = append(seed.Tags, SceneEntitySummary{ID: id})
		frequency[id] = 90000 - index*2000 // the last is the rarest
	}
	source := (&Database{}).newRelatedSource(seed, frequency, "")
	got := []string{}
	for _, relation := range source.relations {
		got = append(got, relation.id)
	}
	if want := "[first second studio tag31 tag30 tag29 tag28 tag27 tag26 tag25]"; fmt.Sprint(got) != want {
		t.Fatalf("relations %v, want %s", got, want)
	}
}
