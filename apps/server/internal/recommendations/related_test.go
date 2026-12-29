package recommendations

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
	recentWaits         bool // the read of recent scenes ends only with its time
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
func (f *fakeRelated) Recent(ctx context.Context) (scenes []storage.Scene, err error) {
	if f.recentWaits {
		<-ctx.Done()
		return nil, fmt.Errorf("read recent scenes: %w", ctx.Err())
	}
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

// The newest related scene is among the recent ones too; the list names it once.
func TestRecentScenesDoNotRepeatRelatedOnes(t *testing.T) {
	source := &fakeRelated{total: 5, limit: 480, recent: 30}
	picks, _, _, err := pickRelated(t.Context(), relatedSnapshot(source), "catalog", 60)
	if err != nil {
		t.Fatal(err)
	}
	ids := pickedIDs(picks)
	if !slices.Contains(ids, relatedID(0)) || len(ids) != 35 {
		t.Fatalf("%d scenes, want 5 related and 30 recent: %v", len(ids), ids)
	}
	slices.Sort(ids)
	if len(slices.Compact(ids)) != 35 {
		t.Fatal("a scene is repeated")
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
		"performer cards partly late":      {request: Request{PerformerID: "seed", Limit: 24}, snapshot: performerSnapshot(40, false), cards: 12, items: 12},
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
		if name == "performer cards partly late" {
			whole, err := New(relatedStore{&fixedStore{snapshot: test.snapshot}}).List(test.ctx, test.request)
			if err != nil || len(whole.Items) != 24 || !slices.Equal(pickedIDs(page.Items), pickedIDs(whole.Items)[:12]) {
				t.Errorf("%s: %v is not the start of %v (%v)", name, pickedIDs(page.Items), pickedIDs(whole.Items), err)
			}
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

// editedStore has scenes that are edited while they are loaded, the first edits times.
type editedStore struct {
	*relatedStore
	snapshot      func() storage.RecommendationSnapshot
	edits         int
	wait          bool // the second search waits until its time is over
	finds, loads  int
	left          []time.Duration // of the whole request, at each search
	placesAtFinds []int
	places        chan struct{}
}

func (s *editedStore) RecommendationCandidates(ctx context.Context, _ storage.RecommendationQuery) (storage.RecommendationSnapshot, error) {
	s.finds++
	deadline, _ := ctx.Deadline()
	s.left = append(s.left, time.Until(deadline))
	s.placesAtFinds = append(s.placesAtFinds, len(s.places))
	time.Sleep(time.Second)
	if s.wait && s.finds > 1 {
		<-ctx.Done()
		return storage.RecommendationSnapshot{}, fmt.Errorf("read related scenes: %w", ctx.Err())
	}
	return s.snapshot(), nil
}

func (s *editedStore) ListSceneSummaries(ctx context.Context, ids, libraries []string) ([]storage.Scene, error) {
	scenes, err := s.relatedStore.ListSceneSummaries(ctx, ids, libraries)
	if s.loads++; s.loads <= s.edits {
		scenes[0].UpdatedAt = scenes[0].UpdatedAt.Add(time.Second)
	}
	return scenes, err
}

func TestAnEditedSceneGetsOneNewTryOnTheFirstPage(t *testing.T) {
	scene, performer, home := Request{SceneID: "seed"}, Request{PerformerID: "seed"}, Request{}
	related := func() storage.RecommendationSnapshot {
		return relatedSnapshot(&fakeRelated{total: 100, limit: 480, recent: 30})
	}
	ofPerformer := func() storage.RecommendationSnapshot {
		snapshot := related()
		snapshot.Related, snapshot.Credits = nil, func(context.Context, []*storage.Scene) error { return nil }
		return snapshot
	}
	atHome := func() storage.RecommendationSnapshot {
		snapshot := storage.RecommendationSnapshot{Sources: map[string][]string{}}
		for index := range 40 {
			id := fmt.Sprintf("recent-%05d", index)
			snapshot.Scenes, snapshot.Sources[id] = append(snapshot.Scenes, storage.Scene{ID: id}), []string{"recent"}
		}
		return snapshot
	}
	for name, test := range map[string]struct {
		request  Request
		snapshot func() storage.RecommendationSnapshot
		edits    int
		wait     bool
		cursor   bool
		finds    int
		want     error
		took     time.Duration
	}{
		"scene, edited once":           {request: scene, snapshot: related, edits: 1, finds: 2, took: 2 * time.Second},
		"scene, edited again":          {request: scene, snapshot: related, edits: 2, finds: 2, want: ErrChanged, took: 2 * time.Second},
		"scene, no time for it":        {request: scene, snapshot: related, edits: 1, wait: true, finds: 2, want: ErrLate, took: 8 * time.Second},
		"scene, second page":           {request: scene, snapshot: related, edits: 1, cursor: true, finds: 1, want: ErrChanged, took: time.Second},
		"performer, edited once":       {request: performer, snapshot: ofPerformer, edits: 1, finds: 2, took: 2 * time.Second},
		"performer, no time for it":    {request: performer, snapshot: ofPerformer, edits: 1, wait: true, finds: 2, want: ErrLate, took: 8 * time.Second},
		"Home, edited once":            {request: home, snapshot: atHome, edits: 1, finds: 2, took: 2 * time.Second},
		"Home, no time for it":         {request: home, snapshot: atHome, edits: 1, wait: true, finds: 2, want: ErrChanged, took: 3 * time.Second},
		"Home, second page":            {request: home, snapshot: atHome, edits: 1, cursor: true, finds: 1, want: ErrChanged, took: time.Second},
		"Home, nothing edited as ever": {request: home, snapshot: atHome, finds: 1, took: time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				test.request.LibraryID, test.request.Limit = "library", 12
				store := func(edits int) (*editedStore, *Service) {
					store := &editedStore{relatedStore: &relatedStore{&fixedStore{}}, snapshot: test.snapshot, edits: edits, wait: test.wait}
					service := New(store)
					store.places = service.related
					// All places but one are taken: a try that asked for another would wait for itself.
					for range relatedAtOnce - 1 {
						service.related <- struct{}{}
					}
					return store, service
				}
				_, calm := store(0)
				want, err := calm.List(t.Context(), test.request)
				if err != nil {
					t.Fatal(err)
				}
				if test.cursor {
					test.request.Cursor = *want.NextCursor
				}
				edited, service := store(test.edits)
				start := time.Now()
				got, err := service.List(t.Context(), test.request)
				if !errors.Is(err, test.want) || (err == nil) != (test.want == nil) || time.Since(start) != test.took || edited.finds != test.finds {
					t.Fatalf("%v after %s and %d searches; want %v, %s, %d", err, time.Since(start), edited.finds, test.want, test.took, test.finds)
				}
				if err == nil && !slices.Equal(pickedIDs(got.Items), pickedIDs(want.Items)) {
					t.Fatalf("list %v, want %v", pickedIDs(got.Items), pickedIDs(want.Items))
				}
				if edited.finds == 2 && (edited.left[1] != edited.left[0]-time.Second || edited.placesAtFinds[1] != edited.placesAtFinds[0]) {
					t.Fatalf("second try: %s left of %s, %d places of %d", edited.left[1], edited.left[0], edited.placesAtFinds[1], edited.placesAtFinds[0])
				}
				if len(service.related) != relatedAtOnce-1 {
					t.Fatal("the place was not given back")
				}
			})
		})
	}
}

// offlineStore answers each request with a source of its own. The scene's ID says how many related scenes it has;
// recent scenes are never found in time.
type offlineStore struct{}

func (offlineStore) RecommendationCandidates(_ context.Context, query storage.RecommendationQuery) (storage.RecommendationSnapshot, error) {
	related, err := strconv.Atoi(query.SceneID)
	return relatedSnapshot(&fakeRelated{total: related, limit: 480, recentWaits: true}), err
}

func (offlineStore) ListSceneSummaries(ctx context.Context, ids, libraries []string) ([]storage.Scene, error) {
	return relatedStore{&fixedStore{}}.ListSceneSummaries(ctx, ids, libraries)
}

// With a drive offline, hardly any recent scene can be shown and the search for them does not end.
func TestSlowRecentScenesEndEarlyAndGiveTheirPlaceBack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := New(offlineStore{})
		list := func(related string) (Page, time.Duration, error) {
			start := time.Now()
			page, err := service.List(t.Context(), Request{LibraryID: "library", SceneID: related, Limit: 12})
			return page, time.Since(start), err
		}
		page, took, err := list("5")
		if err != nil || len(page.Items) != 5 || took != recentTime || page.Diagnostics.SourceFailures != 1 || !page.Diagnostics.Fallback {
			t.Fatalf("five related scenes: %d after %s, %+v, %v", len(page.Items), took, page.Diagnostics, err)
		}
		if page, took, err = list("0"); !errors.Is(err, ErrLate) || len(page.Items) != 0 || took != recentTime {
			t.Fatalf("no relation: %d after %s, %v", len(page.Items), took, err)
		}
		// Five at once: the fifth waits for a place, but not for the end of anybody's eight seconds.
		results := make(chan time.Duration, 5)
		for range relatedAtOnce {
			go func() {
				_, took, _ := list("0")
				results <- took
			}()
		}
		synctest.Wait()
		if page, took, err = list("100"); err != nil || len(page.Items) != 12 || took != recentTime {
			t.Fatalf("the fifth: %d after %s, %v", len(page.Items), took, err)
		}
		for range relatedAtOnce {
			if took := <-results; took != recentTime {
				t.Fatalf("a place was held for %s", took)
			}
		}
	})
}
