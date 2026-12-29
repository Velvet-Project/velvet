package recommendations

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// fakeRelated has one tag on numbered scenes, the newest first; scenes for which hidden is true cannot be shown.
type fakeRelated struct {
	total, given, limit int
	hidden              func(int) bool
	checked             int
	failAfter           int // checks before time runs out; 0 for never
	late                int
	recent              int
}

var sharedTag = storage.SceneEntitySummary{ID: "tag", Name: "Tag"}

func relatedID(index int) string { return fmt.Sprintf("scene-%05d", 99999-index) }

func (f *fakeRelated) take(count int) (scenes []storage.Scene) {
	for ; count > 0 && f.given < f.total; count-- {
		scenes = append(scenes, storage.Scene{ID: relatedID(f.given), LibraryID: "library", Tags: []storage.SceneEntitySummary{sharedTag}})
		f.given++
	}
	return scenes
}

func (f *fakeRelated) Check(ctx context.Context, scenes []*storage.Scene) (map[string]bool, []storage.Scene, error) {
	if f.failAfter > 0 && f.checked >= f.failAfter {
		<-ctx.Done()
		return nil, nil, fmt.Errorf("check related scenes: %w", ctx.Err())
	}
	gone := map[string]bool{}
	for _, scene := range scenes {
		var number int
		_, _ = fmt.Sscanf(scene.ID, "scene-%05d", &number)
		if f.hidden != nil && f.hidden(99999-number) {
			gone[scene.ID] = true
		}
	}
	f.checked += len(scenes)
	return gone, f.take(2 * len(gone)), nil
}
func (f *fakeRelated) Older(context.Context) ([]storage.Scene, error) { return f.take(48), nil }
func (f *fakeRelated) Exhausted() bool                                { return f.checked >= f.limit }
func (f *fakeRelated) Late() int                                      { return f.late }
func (f *fakeRelated) Recent(context.Context) (scenes []storage.Scene, err error) {
	for i := range f.recent {
		scenes = append(scenes, storage.Scene{ID: fmt.Sprintf("recent-%05d", i), LibraryID: "library"})
	}
	// The newest related scene is one of the library's newest too.
	return append(scenes, storage.Scene{ID: relatedID(0), LibraryID: "library", Tags: []storage.SceneEntitySummary{sharedTag}}), nil
}
func (f *fakeRelated) Credits(context.Context, []*storage.Scene) error { return nil }

func relatedSnapshot(f *fakeRelated) storage.RecommendationSnapshot {
	snapshot := storage.RecommendationSnapshot{Context: &storage.Scene{ID: "seed", Tags: []storage.SceneEntitySummary{sharedTag}},
		Related: f, Sources: map[string][]string{}, TagFrequency: map[string]int{"tag": f.total}}
	snapshot.Scenes = f.take(24)
	return snapshot
}

func pickedIDs(items []Item) (ids []string) {
	for _, item := range items {
		ids = append(ids, item.Scene.ID)
	}
	return ids
}

func TestPickRelatedReplacesScenesThatCannotBeShown(t *testing.T) {
	source := &fakeRelated{total: 400, limit: 480, recent: 100, hidden: func(i int) bool { return i < 200 }}
	picks, more, err := pickRelated(t.Context(), relatedSnapshot(source), "catalog", 12)
	if err != nil || !more || len(picks) != 12 {
		t.Fatalf("%d picks, more %v, %v", len(picks), more, err)
	}
	for _, id := range pickedIDs(picks) {
		if id > relatedID(200) || id[:5] != "scene" {
			t.Fatalf("picked %s; the newest 200 cannot be shown and older related scenes exist", id)
		}
	}
}

func TestPickRelatedContinuesTheSameListWithoutRepeats(t *testing.T) {
	list := func(need int) []string {
		source := &fakeRelated{total: 150, limit: 480, recent: 30, hidden: func(i int) bool { return i%3 == 0 }}
		picks, _, err := pickRelated(t.Context(), relatedSnapshot(source), "catalog", need)
		if err != nil {
			t.Fatal(err)
		}
		return pickedIDs(picks)[:min(need, len(picks))]
	}
	whole := list(200)
	for _, need := range []int{1, 12, 24, 25, 60, 100, 120} {
		if got := list(need); !slices.Equal(got, whole[:min(need, len(whole))]) {
			t.Fatalf("the first %d change with the number asked for", need)
		}
	}
	unique := slices.Clone(whole)
	slices.Sort(unique)
	if len(slices.Compact(unique)) != len(whole) {
		t.Fatal("a scene is repeated")
	}
	if first := slices.IndexFunc(whole, func(id string) bool { return id[:6] == "recent" }); first < 90 {
		t.Fatalf("recent scenes start at %d, before the related scenes ran out", first)
	}
}

func TestPickRelatedFillsUpWithRecentScenes(t *testing.T) {
	for name, source := range map[string]*fakeRelated{
		"nothing related exists":         {limit: 480, recent: 30},
		"the bound on checks is reached": {total: 5000, limit: 480, recent: 30, hidden: func(int) bool { return true }},
	} {
		picks, _, err := pickRelated(t.Context(), relatedSnapshot(source), "catalog", 12)
		if err != nil || len(picks) < 12 {
			t.Fatalf("%s: %d picks, %v", name, len(picks), err)
		}
		if source.checked > 480+creditBatch {
			t.Fatalf("%s: checked %d scenes", name, source.checked)
		}
	}
}

// At the bound, related scenes that passed come before recent ones.
func TestPickRelatedUsesEveryCheckedSceneAtTheBound(t *testing.T) {
	source := &fakeRelated{total: 5000, limit: 48, recent: 30}
	picks, _, err := pickRelated(t.Context(), relatedSnapshot(source), "catalog", 60)
	if err != nil {
		t.Fatal(err)
	}
	for index, id := range pickedIDs(picks)[:48] {
		if id[:5] != "scene" {
			t.Fatalf("pick %d is %s, although 48 related scenes passed", index, id)
		}
	}
}

func TestPickRelatedKeepsWhatWasFoundInTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		source := &fakeRelated{total: 100, limit: 480, recent: 30, failAfter: 24}
		picks, more, err := pickRelated(ctx, relatedSnapshot(source), "catalog", 60)
		if err != nil || more || len(picks) != 24 {
			t.Fatalf("%d picks, more %v, %v", len(picks), more, err)
		}
		source = &fakeRelated{total: 100, limit: 480, recent: 30, failAfter: 1, checked: 1}
		if _, _, err := pickRelated(ctx, relatedSnapshot(source), "catalog", 12); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("nothing in time: %v", err)
		}
	})
}

func TestRelatedCursorEndsWhenThePickBeforeItChanged(t *testing.T) {
	hidden := map[int]bool{}
	page := func(cursor string) (Page, error) {
		store := &fixedStore{snapshot: relatedSnapshot(&fakeRelated{total: 100, limit: 480, recent: 30, hidden: func(i int) bool { return hidden[i] }})}
		return New(relatedStore{store}).List(t.Context(), Request{LibraryID: "library", SceneID: "seed", Limit: 12, Cursor: cursor})
	}
	first, err := page("")
	if err != nil || first.NextCursor == nil {
		t.Fatalf("first page: %v", err)
	}
	second, err := page(*first.NextCursor)
	if err != nil || len(second.Items) != 12 {
		t.Fatalf("second page: %d items, %v", len(second.Items), err)
	}
	for _, id := range pickedIDs(second.Items) {
		if slices.Contains(pickedIDs(first.Items), id) {
			t.Fatalf("%s is on both pages", id)
		}
	}
	for i := range 100 {
		hidden[i] = relatedID(i) == first.Items[11].Scene.ID
	}
	if _, err := page(*first.NextCursor); !errors.Is(err, ErrChanged) {
		t.Fatalf("a changed list continued: %v", err)
	}
}

// relatedStore returns summaries of the picked scenes, as storage does.
type relatedStore struct{ *fixedStore }

func (relatedStore) ListSceneSummaries(_ context.Context, ids, _ []string) (scenes []storage.Scene, err error) {
	for _, id := range ids {
		scene := storage.Scene{ID: id}
		if id[:5] == "scene" {
			scene.Tags = []storage.SceneEntitySummary{sharedTag}
		}
		scenes = append(scenes, scene)
	}
	return scenes, nil
}
