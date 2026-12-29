package recommendations

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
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
	picks, more, _, err := pickRelated(t.Context(), relatedSnapshot(source), "catalog", 12)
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
		picks, _, _, err := pickRelated(t.Context(), relatedSnapshot(source), "catalog", need)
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
		picks, _, _, err := pickRelated(t.Context(), relatedSnapshot(source), "catalog", 12)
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
	picks, _, _, err := pickRelated(t.Context(), relatedSnapshot(source), "catalog", 60)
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
		picks, more, late, err := pickRelated(ctx, relatedSnapshot(source), "catalog", 60)
		if err != nil || more || !late || len(picks) != 24 {
			t.Fatalf("%d picks, more %v, late %v, %v", len(picks), more, late, err)
		}
		source = &fakeRelated{total: 100, limit: 480, recent: 30, failAfter: 1, checked: 1}
		if _, _, _, err := pickRelated(ctx, relatedSnapshot(source), "catalog", 12); !errors.Is(err, ErrLate) {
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

var errWaits = errors.New("waits until its time is over")

// fail returns err, or for one that waits what the context says once it ends.
func (s *fixedStore) fail(ctx context.Context, err error) error {
	if err == nil || !strings.HasPrefix(err.Error(), "waits") {
		return err
	}
	<-ctx.Done()
	return fmt.Errorf("list scene summaries: %w", ctx.Err())
}

// relatedStore returns summaries of the picked scenes, as storage does.
type relatedStore struct{ *fixedStore }

func (store relatedStore) ListSceneSummaries(ctx context.Context, ids, _ []string) (scenes []storage.Scene, err error) {
	if store.hydrated += len(ids); store.summariesErr != nil || store.late > 0 && store.hydrated > store.late {
		return nil, store.fail(ctx, cmp.Or(store.summariesErr, errWaits))
	}
	for _, id := range ids {
		scene := storage.Scene{ID: id}
		if id[:5] == "scene" {
			scene.Tags = []storage.SceneEntitySummary{sharedTag}
		}
		scenes = append(scenes, scene)
	}
	return scenes, nil
}

// A list that ran out of time must not look like one without related scenes.
func TestRelatedScenesThatRunOutOfTimeAskForARetry(t *testing.T) {
	synctest.Test(t, testRelatedScenesThatRunOutOfTime)
}

func testRelatedScenesThatRunOutOfTime(t *testing.T) {
	late := errWaits
	broken := errors.New("broken read")
	gone, leave := context.WithCancel(t.Context())
	leave()
	scene, performer, home := Request{SceneID: "seed"}, Request{PerformerID: "seed"}, Request{}
	related := func() *fakeRelated { return &fakeRelated{total: 100, limit: 480, recent: 30} }
	performerSnapshot := func(found int, relatedLate bool) storage.RecommendationSnapshot {
		snapshot := relatedSnapshot(&fakeRelated{total: found, limit: 480})
		snapshot.Related, snapshot.RelatedLate = nil, relatedLate
		for _, scene := range snapshot.Scenes {
			snapshot.Sources[scene.ID] = []string{"related"}
		}
		snapshot.Credits = func(context.Context, []*storage.Scene) error { return nil }
		return snapshot
	}
	for name, test := range map[string]struct {
		ctx                   context.Context
		request               Request
		snapshot              storage.RecommendationSnapshot
		candidates, summaries error
		cards                 int // summaries that load in time; 0 for all
		items                 int
		want                  error
	}{
		"late candidates":                  {request: scene, candidates: late, want: ErrLate},
		"late summaries":                   {request: scene, snapshot: relatedSnapshot(related()), summaries: late, want: ErrLate},
		"late checks":                      {request: scene, snapshot: relatedSnapshot(&fakeRelated{total: 100, limit: 480, checked: 1, failAfter: 1}), want: ErrLate},
		"relations late, only recent left": {request: scene, snapshot: relatedSnapshot(&fakeRelated{limit: 480, recent: 30, late: 2}), want: ErrLate},
		"one relation late":                {request: scene, snapshot: relatedSnapshot(&fakeRelated{total: 5, limit: 480, recent: 30, late: 1}), items: 5},
		"three relations late, one scene":  {request: scene, snapshot: relatedSnapshot(&fakeRelated{total: 1, limit: 480, recent: 30, late: 3}), items: 1},
		"cut short":                        {request: Request{SceneID: "seed", Limit: 60}, snapshot: relatedSnapshot(&fakeRelated{total: 100, limit: 480, failAfter: 24}), items: 24},
		"nothing related exists":           {request: scene, snapshot: relatedSnapshot(&fakeRelated{limit: 480, recent: 30}), items: 12},
		"broken read":                      {request: scene, snapshot: relatedSnapshot(related()), summaries: broken, want: broken},
		"client went away":                 {ctx: gone, request: scene, snapshot: relatedSnapshot(related()), summaries: late, want: context.Canceled},
		"cards of the second part late":    {request: Request{SceneID: "seed", Limit: 24}, snapshot: relatedSnapshot(related()), cards: 12, items: 12},
		"picking and cards late":           {request: Request{SceneID: "seed", Limit: 60}, snapshot: relatedSnapshot(&fakeRelated{total: 100, limit: 480, failAfter: 24}), cards: 12, items: 12},
		"performer late":                   {request: performer, snapshot: performerSnapshot(0, true), want: ErrLate},
		"performer partly late":            {request: performer, snapshot: performerSnapshot(5, true), items: 5},
		"performer without related scenes": {request: performer, snapshot: performerSnapshot(0, false)},
		"Home":                             {request: home, snapshot: storage.RecommendationSnapshot{Scenes: []storage.Scene{{ID: "recent"}}}, summaries: late, want: context.DeadlineExceeded},
	} {
		if test.ctx == nil {
			test.ctx = t.Context()
		}
		test.request.LibraryID, test.request.Limit = "library", max(test.request.Limit, 12)
		service := New(relatedStore{&fixedStore{snapshot: test.snapshot, candidatesErr: test.candidates, summariesErr: test.summaries, late: test.cards}})
		page, err := service.List(test.ctx, test.request)
		if !errors.Is(err, test.want) || (err == nil) != (test.want == nil) || len(page.Items) != test.items {
			t.Errorf("%s: %d items, %v; want %d, %v", name, len(page.Items), err, test.items, test.want)
		}
		if failures := service.Diagnostics().Failures; (failures == 1) != (test.want != nil) {
			t.Errorf("%s: %d failures counted", name, failures)
		}
		if test.cards > 0 && (page.NextCursor == nil || !page.Diagnostics.Fallback) {
			t.Errorf("%s: no way to the rest, or not counted as a fallback", name)
		}
		if (name == "cut short" || strings.Contains(name, "relation")) && err == nil && !page.Diagnostics.Fallback {
			t.Errorf("%s: not counted as a fallback", name)
		}
	}
}

// slowStore reads until the request ends, as a cold library does.
type slowStore struct {
	*fixedStore
	reading, most atomic.Int32
}

func (s *slowStore) RecommendationCandidates(ctx context.Context, query storage.RecommendationQuery) (storage.RecommendationSnapshot, error) {
	if query.SceneID == "" && query.PerformerID == "" {
		return storage.RecommendationSnapshot{}, nil
	}
	now := s.reading.Add(1)
	defer s.reading.Add(-1)
	for most := s.most.Load(); now > most && !s.most.CompareAndSwap(most, now); most = s.most.Load() {
	}
	<-ctx.Done()
	return storage.RecommendationSnapshot{}, ctx.Err()
}

func TestSlowRelatedRequestsLeaveRoomForOthersAndEndWithTheirReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &slowStore{fixedStore: &fixedStore{}}
		service := New(store)
		start := time.Now()
		left, leave := context.WithCancel(t.Context())
		results := make(chan error, 12)
		for index := range 12 {
			ctx := t.Context()
			if index%2 == 0 {
				ctx = left
			}
			go func() {
				_, err := service.List(ctx, Request{LibraryID: "library", SceneID: "seed", Limit: 12})
				results <- err
			}()
		}
		synctest.Wait()
		if reading := store.reading.Load(); reading != relatedAtOnce {
			t.Fatalf("%d related requests read at once, want %d", reading, relatedAtOnce)
		}
		if _, err := service.List(t.Context(), Request{LibraryID: "library", Limit: 12}); err != nil || time.Since(start) != 0 {
			t.Fatalf("Home waited %s: %v", time.Since(start), err)
		}
		leave()
		for range 6 {
			if err := <-results; !errors.Is(err, context.Canceled) || time.Since(start) != 0 {
				t.Fatalf("a request whose reader left ended after %s: %v", time.Since(start), err)
			}
		}
		for range 6 {
			if err := <-results; !errors.Is(err, ErrLate) || time.Since(start) != 8*time.Second {
				t.Fatalf("a slow request ended after %s: %v", time.Since(start), err)
			}
		}
		if store.most.Load() > relatedAtOnce || store.reading.Load() != 0 {
			t.Fatalf("%d at once, %d still reading", store.most.Load(), store.reading.Load())
		}
	})
}

func TestHomeKeepsItsOwnTimeLimit(t *testing.T) {
	if home, scene, performer := (Request{}).Budget(), (Request{SceneID: "s"}).Budget(), (Request{PerformerID: "p"}).Budget(); home != 3*time.Second || scene != 8*time.Second || performer != scene {
		t.Fatalf("Home %s, scene %s, performer %s", home, scene, performer)
	}
}
