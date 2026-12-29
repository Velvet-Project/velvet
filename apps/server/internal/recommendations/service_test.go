package recommendations

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// legacyRank is the pre-optimization Rank, kept verbatim as the equality
// oracle for the diversity selection rewrite.
func legacyRank(snapshot storage.RecommendationSnapshot, seed string, favoriteIDs ...string) []Item {
	items := make([]Item, 0, len(snapshot.Scenes))
	for _, scene := range snapshot.Scenes {
		item := Item{Scene: scene, Reasons: []Reason{}, Sources: snapshot.Sources[scene.ID]}
		if snapshot.Context != nil {
			pairs := []struct {
				code                 string
				candidate, reference []storage.SceneEntitySummary
				weight               float64
			}{{"shared_performers", scene.Performers, snapshot.Context.Performers, 0.45}, {"shared_studios", scene.Studios, snapshot.Context.Studios, 0.15}, {"shared_tags", scene.Tags, snapshot.Context.Tags, 0.4}}
			for _, pair := range pairs {
				entities := []storage.SceneEntitySummary{}
				for _, v := range pair.candidate {
					for _, ref := range pair.reference {
						if v.ID == ref.ID {
							entities = append(entities, v)
							weight := pair.weight
							if pair.code == "shared_tags" {
								weight /= math.Log2(float64(max(2, snapshot.TagFrequency[v.ID]+1)))
							}
							item.Score += weight
						}
					}
				}
				if len(entities) > 0 {
					item.Reasons = append(item.Reasons, Reason{pair.code, entities})
				}
			}
		}
		if len(item.Reasons) == 0 {
			code := "discovery"
			if slices.Contains(item.Sources, "recent") {
				code = "recently_added"
			}
			item.Reasons = append(item.Reasons, Reason{code, []storage.SceneEntitySummary{}})
		}
		hash := sha256.Sum256([]byte(seed + scene.ID))
		item.Score += float64(hash[0]) / 255 * 0.02
		if slices.Contains(item.Sources, "favorites") {
			item.Score += 0.15
			matched := []storage.SceneEntitySummary{}
			for _, entity := range append(append(append([]storage.SceneEntitySummary{}, scene.Performers...), scene.Studios...), scene.Tags...) {
				if slices.Contains(favoriteIDs, entity.ID) {
					matched = append(matched, entity)
				}
			}
			if len(matched) > 0 {
				item.Reasons = append([]Reason{{"favorite_entities", matched}}, item.Reasons...)
			}
		}
		if slices.Contains(item.Sources, "recent") {
			item.Score += 0.03
		}
		items = append(items, item)
	}
	slices.SortFunc(items, func(a, b Item) int {
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
		return strings.Compare(a.Scene.ID, b.Scene.ID)
	})
	if snapshot.Context == nil {
		recent, exploration := []Item{}, []Item{}
		for _, item := range items {
			if slices.Contains(item.Sources, "recent") {
				recent = append(recent, item)
			} else {
				exploration = append(exploration, item)
			}
		}
		items = []Item{}
		for len(recent) > 0 || len(exploration) > 0 {
			for range 3 {
				if len(recent) > 0 {
					items = append(items, recent[0])
					recent = recent[1:]
				}
			}
			if len(exploration) > 0 {
				items = append(items, exploration[0])
				exploration = exploration[1:]
			} else if len(recent) > 0 {
				items = append(items, recent[0])
				recent = recent[1:]
			}
		}
	}
	result := make([]Item, 0, len(items))
	for len(items) > 0 {
		pick := 0
		if len(result) > 0 {
			last := result[len(result)-1].Scene
			for i, item := range items {
				if !overlap(last.Studios, item.Scene.Studios) && !overlap(last.Performers, item.Scene.Performers) {
					pick = i
					break
				}
			}
		}
		result = append(result, items[pick])
		items = append(items[:pick], items[pick+1:]...)
	}
	return result
}

func entities(prefix string, random *rand.Rand, pool, maximum int) []storage.SceneEntitySummary {
	count := random.IntN(maximum + 1)
	result := make([]storage.SceneEntitySummary, 0, count)
	for range count {
		id := fmt.Sprintf("%s-%d", prefix, random.IntN(pool))
		result = append(result, storage.SceneEntitySummary{ID: id, Name: id})
	}
	return result
}

func syntheticSnapshot(random *rand.Rand, scenes, studioPool, performerPool int, withContext bool) storage.RecommendationSnapshot {
	snapshot := storage.RecommendationSnapshot{Sources: map[string][]string{}, TagFrequency: map[string]int{}}
	sources := []string{"recent", "exploration", "related", "favorites"}
	for index := range scenes {
		id := fmt.Sprintf("scene-%04d", index)
		scene := storage.Scene{ID: id, Title: id,
			Studios:    entities("studio", random, studioPool, 1),
			Performers: entities("performer", random, performerPool, 3),
			Tags:       entities("tag", random, 12, 4)}
		for _, tag := range scene.Tags {
			snapshot.TagFrequency[tag.ID]++
		}
		snapshot.Scenes = append(snapshot.Scenes, scene)
		snapshot.Sources[id] = []string{sources[random.IntN(len(sources))]}
		if random.IntN(4) == 0 {
			snapshot.Sources[id] = append(snapshot.Sources[id], "recent")
		}
	}
	if withContext {
		snapshot.Context = &storage.Scene{ID: "context",
			Studios:    entities("studio", random, studioPool, 1),
			Performers: entities("performer", random, performerPool, 3),
			Tags:       entities("tag", random, 12, 4)}
	}
	return snapshot
}

func TestRankMatchesLegacyDiversitySelectionExactly(t *testing.T) {
	random := rand.New(rand.NewPCG(7, 11))
	for iteration := range 200 {
		scenes := []int{0, 1, 2, 3, 17, 120, 544}[iteration%7]
		studioPool := 1 + iteration%6
		performerPool := 1 + iteration%9
		snapshot := syntheticSnapshot(random, scenes, studioPool, performerPool, iteration%2 == 0)
		favorites := []string{"performer-0", "studio-1", "tag-2"}
		seed := fmt.Sprintf("seed-%d", iteration%5)
		got, want := Rank(snapshot, seed, favorites...), legacyRank(snapshot, seed, favorites...)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("iteration %d (%d scenes): Rank order diverged from legacy selection", iteration, scenes)
		}
	}
}

func TestRankMatchesLegacyOnEvaluationFixtures(t *testing.T) {
	raw, err := os.ReadFile("testdata/evaluation.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name     string                         `json:"name"`
		Seed     string                         `json:"seed"`
		Snapshot storage.RecommendationSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got, want := Rank(c.Snapshot, c.Seed), legacyRank(c.Snapshot, c.Seed); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: Rank diverged from legacy", c.Name)
		}
	}
}

type fixedStore struct {
	query storage.RecommendationQuery
	// candidatesErr and summariesErr fail one of the two reads.
	candidatesErr, summariesErr error
	late                        int // summaries after this many wait; 0 for none
	hydrated                    int
	snapshot                    storage.RecommendationSnapshot
}

func (s *fixedStore) RecommendationCandidates(ctx context.Context, query storage.RecommendationQuery) (storage.RecommendationSnapshot, error) {
	s.query = query
	return s.snapshot, s.fail(ctx, s.candidatesErr)
}

func (s *fixedStore) ListSceneSummaries(ctx context.Context, ids, _ []string) ([]storage.Scene, error) {
	s.hydrated += len(ids)
	if s.summariesErr != nil {
		return nil, s.fail(ctx, s.summariesErr)
	}
	var scenes []storage.Scene
	for _, scene := range s.snapshot.Scenes {
		for _, id := range ids {
			if scene.ID == id {
				scenes = append(scenes, scene)
				break
			}
		}
	}
	return scenes, nil
}

// Names and kinds of all candidates are hundreds of entities; ranking may read them only for the best.
func TestRankWithSharedCreditsAloneMatchesFullCredits(t *testing.T) {
	random := rand.New(rand.NewPCG(13, 17))
	for iteration := range 300 {
		pools := [][2]int{{3, 5}, {1, 80}, {40, 80}, {200, 400}}[iteration%4]
		full := syntheticSnapshot(random, []int{0, 1, 24, 60, 448}[iteration%5], pools[0], pools[1], true)
		complete := map[string]storage.Scene{}
		light := full
		light.Scenes = slices.Clone(full.Scenes)
		shared := func(list, context []storage.SceneEntitySummary) []storage.SceneEntitySummary {
			return slices.DeleteFunc(slices.Clone(list), func(entity storage.SceneEntitySummary) bool {
				return !slices.ContainsFunc(context, func(known storage.SceneEntitySummary) bool { return known.ID == entity.ID })
			})
		}
		for i := range light.Scenes {
			scene := &light.Scenes[i]
			complete[scene.ID] = *scene
			scene.Performers, scene.Studios, scene.Tags = shared(scene.Performers, full.Context.Performers), shared(scene.Studios, full.Context.Studios), shared(scene.Tags, full.Context.Tags)
		}
		read := 0
		credits := func(_ context.Context, scenes []*storage.Scene) error {
			for _, scene := range scenes {
				read++
				*scene = complete[scene.ID]
			}
			return nil
		}
		want := Rank(full, "catalog")
		got, err := varied(t.Context(), score(light, "catalog"), 12, credits)
		if err != nil || len(got) != len(want) {
			t.Fatalf("iteration %d: %d items, want %d, %v", iteration, len(got), len(want), err)
		}
		for i := range min(12, len(want)) {
			if !reflect.DeepEqual(got[i], want[i]) {
				t.Fatalf("iteration %d, item %d: %#v, want %#v", iteration, i, got[i], want[i])
			}
		}
		// Only where nearly all candidates overlap does the selection look further.
		if pools[0] == 200 && read > 2*creditBatch {
			t.Fatalf("iteration %d read the credits of %d scenes", iteration, read)
		}
	}
}

// Up to 448 candidates are ranked for one scene; summaries for all of them can
// take longer than the whole request may.
func TestListLoadsSummariesOnlyForTheReturnedPageOfASceneContext(t *testing.T) {
	store := &fixedStore{snapshot: syntheticSnapshot(rand.New(rand.NewPCG(7, 11)), 448, 40, 80, true)}
	want := Rank(store.snapshot, "catalog")
	page, err := New(store).List(t.Context(), Request{LibraryID: "library", SceneID: "seed", Limit: 12})
	if err != nil {
		t.Fatal(err)
	}
	if !store.query.RankingOnly || store.hydrated != 12 || len(page.Items) != 12 {
		t.Fatalf("ranking only %v, loaded %d summaries for %d items", store.query.RankingOnly, store.hydrated, len(page.Items))
	}
	for index, item := range page.Items {
		if item.Scene.ID != want[index].Scene.ID || item.Score != want[index].Score {
			t.Fatalf("item %d = %s, want %s", index, item.Scene.ID, want[index].Scene.ID)
		}
	}
}

func TestListPagesConcatenateToDeterministicRankAndRejectChangedRevision(t *testing.T) {
	store := &fixedStore{snapshot: syntheticSnapshot(rand.New(rand.NewPCG(3, 5)), 230, 3, 5, false)}
	service := New(store)
	want := Rank(store.snapshot, "catalog")
	collected := []string{}
	request := Request{LibraryID: "library", Limit: 48}
	var secondCursor string
	for page := 0; ; page++ {
		result, err := service.List(context.Background(), request)
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		for _, item := range result.Items {
			collected = append(collected, item.Scene.ID)
		}
		if store.hydrated != len(collected) {
			t.Fatal("hydrated off-page summaries")
		}
		if result.NextCursor == nil {
			break
		}
		if page == 0 {
			secondCursor = *result.NextCursor
			request.Limit = 100 // Home fetches a smaller first page.
		}
		request.Cursor = *result.NextCursor
	}
	if len(collected) != len(want) {
		t.Fatalf("collected %d items, want %d", len(collected), len(want))
	}
	for index, item := range want {
		if collected[index] != item.Scene.ID {
			t.Fatalf("item %d = %s, want %s", index, collected[index], item.Scene.ID)
		}
	}
	store.snapshot.Scenes[0].Title = "changed between pages"
	if _, err := service.List(context.Background(), Request{LibraryID: "library", Limit: 100, Cursor: secondCursor}); !errors.Is(err, ErrChanged) {
		t.Fatalf("changed snapshot error = %v, want ErrChanged", err)
	}
}

func BenchmarkRank544OverlappingCandidates(b *testing.B) {
	snapshot := syntheticSnapshot(rand.New(rand.NewPCG(1, 2)), 544, 2, 3, false)
	b.ReportAllocs()
	for b.Loop() {
		Rank(snapshot, "catalog")
	}
}

func BenchmarkLegacyRank544OverlappingCandidates(b *testing.B) {
	snapshot := syntheticSnapshot(rand.New(rand.NewPCG(1, 2)), 544, 2, 3, false)
	b.ReportAllocs()
	for b.Loop() {
		legacyRank(snapshot, "catalog")
	}
}
