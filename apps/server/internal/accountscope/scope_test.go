package accountscope_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/accountscope"
	"github.com/Velvet-Project/velvet-server/internal/releases"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// The fixture has two libraries; the caller can list only "listed". Scenes and
// entities exist in both, and some ids name nothing at all.
type catalog struct {
	libraries      []storage.Library
	scenes         map[string]string
	entities       map[string]string
	merges         map[string]string
	sceneCalls     [][]string
	entityCalls    [][]string
	listCalls      int
	err, lookupErr error
}

func (c *catalog) ListLibraries(context.Context) ([]storage.Library, error) {
	c.listCalls++
	return c.libraries, c.err
}

func (c *catalog) SceneLibraries(_ context.Context, ids []string) (map[string]string, error) {
	c.sceneCalls = append(c.sceneCalls, ids)
	return pick(c.scenes, ids), c.lookupErr
}

func (c *catalog) CatalogEntityLibraries(_ context.Context, ids []string) (map[string]string, error) {
	c.entityCalls = append(c.entityCalls, ids)
	return pick(c.entities, ids), c.lookupErr
}

// CanonicalSceneIDs answers the merges the catalog holds, and every other id
// itself.
func (c *catalog) CanonicalSceneIDs(_ context.Context, ids []string) (map[string]string, error) {
	answered := map[string]string{}
	for _, id := range ids {
		answered[id] = id
		if canonical, merged := c.merges[id]; merged {
			answered[id] = canonical
		}
	}
	return answered, c.lookupErr
}

func pick(all map[string]string, ids []string) map[string]string {
	found := map[string]string{}
	for _, id := range ids {
		if library, ok := all[id]; ok {
			found[id] = library
		}
	}
	return found
}

func fixture() *catalog {
	return &catalog{libraries: []storage.Library{{ID: "listed"}},
		scenes:   map[string]string{"scene-in": "listed", "scene-out": "hidden"},
		entities: map[string]string{"performer-in": "listed", "performer-out": "hidden", "studio-in": "listed", "tag-out": "hidden"}}
}

func resolve(t *testing.T, c *catalog) accountscope.Scope {
	t.Helper()
	scope, err := accountscope.Resolve(context.Background(), c, c)
	if err != nil {
		t.Fatal(err)
	}
	return scope
}

func TestResolveListsLibrariesOnce(t *testing.T) {
	c := fixture()
	scope := resolve(t, c)
	if !scope.Contains("listed") || scope.Contains("hidden") || scope.Contains("") {
		t.Fatalf("scope membership is wrong: %v", scope.LibraryIDs())
	}
	if !reflect.DeepEqual(scope.LibraryIDs(), []string{"listed"}) {
		t.Fatalf("library ids: %v", scope.LibraryIDs())
	}
	for _, op := range []string{userdata.OpListHistory, userdata.OpListEntityFavorites, userdata.OpGetRecommendationFeedback} {
		if _, err := scope.Answer(context.Background(), op, userdata.Result{}); err != nil {
			t.Fatal(err)
		}
	}
	if c.listCalls != 1 {
		t.Fatalf("libraries listed %d times, want once per request", c.listCalls)
	}
	c.err = errors.New("database down")
	if _, err := accountscope.Resolve(context.Background(), c, c); err == nil {
		t.Fatal("a failed library listing must fail the scope, never widen it")
	}
}

func TestHistoryKeepsOnlyInScopeScenes(t *testing.T) {
	c := fixture()
	at := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	got, err := resolve(t, c).Answer(context.Background(), userdata.OpListHistory, userdata.Result{History: []userdata.HistoryEntry{
		{SceneID: "scene-out", ViewedAt: at}, {SceneID: "scene-in", ViewedAt: at}, {SceneID: "scene-gone", ViewedAt: at},
		{SceneID: "scene-in", ViewedAt: at.Add(-time.Hour)}}})
	if err != nil {
		t.Fatal(err)
	}
	if ids := historyIDs(got.History); !reflect.DeepEqual(ids, []string{"scene-in", "scene-in"}) {
		t.Fatalf("history: %v", ids)
	}
	if len(c.sceneCalls) != 1 || len(c.entityCalls) != 0 {
		t.Fatalf("history must hydrate scenes in one bulk read: %v %v", c.sceneCalls, c.entityCalls)
	}
}

func TestEntityFavoritesKeepOnlyInScopeEntities(t *testing.T) {
	c := fixture()
	got, err := resolve(t, c).Answer(context.Background(), userdata.OpListEntityFavorites, userdata.Result{
		EntityFavorites: []userdata.EntityFavorite{{ID: "performer-out"}, {ID: "performer-in"}, {ID: "performer-gone"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.EntityFavorites) != 1 || got.EntityFavorites[0].ID != "performer-in" {
		t.Fatalf("entity favorites: %#v", got.EntityFavorites)
	}
	if len(c.entityCalls) != 1 || len(c.sceneCalls) != 0 {
		t.Fatalf("entity favorites must hydrate entities in one bulk read: %v %v", c.sceneCalls, c.entityCalls)
	}
}

// Feedback names its library; the item must be in scope and really belong to
// that library, so a listed libraryId cannot carry a hidden scene or entity.
func TestFeedbackKeepsOnlyInScopeItems(t *testing.T) {
	for _, op := range []string{userdata.OpGetRecommendationFeedback, userdata.OpPutRecommendationFeedback} {
		c := fixture()
		got, err := resolve(t, c).Answer(context.Background(), op, userdata.Result{Feedback: []userdata.Feedback{
			{Action: "dismiss", Kind: "scene", ID: "scene-in", LibraryID: "listed"},
			{Action: "dismiss", Kind: "scene", ID: "scene-out", LibraryID: "hidden"},
			{Action: "dismiss", Kind: "scene", ID: "scene-out", LibraryID: "listed"},
			{Action: "less", Kind: "performer", ID: "performer-in", LibraryID: "listed"},
			{Action: "less", Kind: "tag", ID: "tag-out", LibraryID: "listed"},
			{Action: "less", Kind: "studio", ID: "studio-in", LibraryID: "listed"},
			{Action: "less", Kind: "performer", ID: "performer-gone", LibraryID: "listed"}}})
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		for _, item := range got.Feedback {
			kept = append(kept, item.ID)
		}
		if !reflect.DeepEqual(kept, []string{"scene-in", "performer-in", "studio-in"}) {
			t.Fatalf("%s feedback: %v", op, kept)
		}
		if len(c.sceneCalls) != 1 || len(c.entityCalls) != 1 {
			t.Fatalf("%s feedback must use one bulk read per id kind: %v %v", op, c.sceneCalls, c.entityCalls)
		}
	}
}

// Settings documents are excluded from Account Scope, and account sync
// carries whole resources under revisions; every answer that carries no
// person-scoped catalog reference passes through untouched.
func TestUnscopedAnswersPassThrough(t *testing.T) {
	c := fixture()
	scope := resolve(t, c)
	result := userdata.Result{Setting: &userdata.Setting{Value: []byte(`{"theme":"dark"}`)},
		Playlist:  &userdata.Playlist{ID: "p", Items: []userdata.PlaylistItem{{ID: "i", SceneID: "scene-out"}}},
		Playlists: []userdata.PlaylistSummary{{ID: "p", ItemCount: 1}}}
	for _, op := range []string{userdata.OpGetSetting, userdata.OpSyncGet, userdata.OpPutHistory, userdata.OpDeletePlaylist} {
		if accountscope.Filters(op) {
			t.Fatalf("%s must not be filtered by Account Scope", op)
		}
		got, err := scope.Answer(context.Background(), op, result)
		if err != nil || !reflect.DeepEqual(got, result) {
			t.Fatalf("%s changed: %#v %v", op, got, err)
		}
	}
	for _, op := range []string{userdata.OpListHistory, userdata.OpListEntityFavorites, userdata.OpGetRecommendationFeedback,
		userdata.OpPutRecommendationFeedback, userdata.OpGetPlaylist, userdata.OpPutPlaylist, userdata.OpListPlaylists} {
		if !accountscope.Filters(op) {
			t.Fatalf("%s must be filtered by Account Scope", op)
		}
	}
	if len(c.sceneCalls)+len(c.entityCalls) != 0 {
		t.Fatalf("unscoped answers must not read the catalog: %v %v", c.sceneCalls, c.entityCalls)
	}
}

func TestLookupFailureFailsTheAnswer(t *testing.T) {
	c := fixture()
	scope := resolve(t, c)
	c.lookupErr = errors.New("database down")
	if _, err := scope.Answer(context.Background(), userdata.OpListHistory,
		userdata.Result{History: []userdata.HistoryEntry{{SceneID: "scene-in"}}}); err == nil {
		t.Fatal("a failed lookup must fail closed rather than return unfiltered items")
	}
	if _, err := scope.ReleaseFollowing(context.Background(), releases.Snapshot{
		Follows: []releases.Follow{{ID: "f", LibraryID: "listed", PerformerID: "performer-in"}}}); err == nil {
		t.Fatal("a failed lookup must fail release following closed")
	}
}

// A follow is in scope when its library is listable and its performer really
// belongs to that library. Items keep only in-scope follow ids and disappear
// when none remain; a matched scene outside scope is not revealed.
func TestReleaseFollowingKeepsOnlyInScopeFollows(t *testing.T) {
	c := fixture()
	snapshot := releases.Snapshot{Choices: map[string]string{"Video1": "wanted"},
		Follows: []releases.Follow{
			{ID: "follow-in", LibraryID: "listed", PerformerID: "performer-in"},
			{ID: "follow-out", LibraryID: "hidden", PerformerID: "performer-out"},
			{ID: "follow-forged", LibraryID: "listed", PerformerID: "performer-out"},
			{ID: "follow-gone", LibraryID: "listed", PerformerID: "performer-gone"}},
		Items: []releases.Item{
			{Entry: releases.Entry{ExternalID: "Video1"}, FollowIDs: []string{"follow-in"}, SceneID: "scene-in"},
			{Entry: releases.Entry{ExternalID: "Video2"}, FollowIDs: []string{"follow-out"}},
			{Entry: releases.Entry{ExternalID: "Video3"}, FollowIDs: []string{"follow-out", "follow-in"}, SceneID: "scene-out"},
			{Entry: releases.Entry{ExternalID: "Video4"}, FollowIDs: []string{"follow-forged", "follow-gone"}}}}
	got, err := resolve(t, c).ReleaseFollowing(context.Background(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Follows) != 1 || got.Follows[0].ID != "follow-in" {
		t.Fatalf("follows: %#v", got.Follows)
	}
	want := []releases.Item{
		{Entry: releases.Entry{ExternalID: "Video1"}, FollowIDs: []string{"follow-in"}, SceneID: "scene-in"},
		{Entry: releases.Entry{ExternalID: "Video3"}, FollowIDs: []string{"follow-in"}}}
	if !reflect.DeepEqual(got.Items, want) {
		t.Fatalf("items:\n got %#v\nwant %#v", got.Items, want)
	}
	if !reflect.DeepEqual(got.Choices, snapshot.Choices) {
		t.Fatalf("choices name external releases, not catalog items, and stay: %#v", got.Choices)
	}
	if len(c.entityCalls) != 1 || len(c.sceneCalls) != 1 {
		t.Fatalf("release following must use one bulk read per id kind: %v %v", c.sceneCalls, c.entityCalls)
	}
	if snapshot.Items[2].SceneID != "scene-out" || len(snapshot.Items[2].FollowIDs) != 2 {
		t.Fatal("filtering must not mutate the provider's answer")
	}
}

func TestEmptyAnswersReadNothing(t *testing.T) {
	c := fixture()
	scope := resolve(t, c)
	for _, op := range []string{userdata.OpListHistory, userdata.OpListEntityFavorites, userdata.OpGetRecommendationFeedback} {
		if _, err := scope.Answer(context.Background(), op, userdata.Result{}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := scope.ReleaseFollowing(context.Background(), releases.Snapshot{}); err != nil {
		t.Fatal(err)
	}
	if len(c.sceneCalls)+len(c.entityCalls) != 0 {
		t.Fatalf("empty answers must not read the catalog: %v %v", c.sceneCalls, c.entityCalls)
	}
}

func historyIDs(entries []userdata.HistoryEntry) []string {
	ids := []string{}
	for _, entry := range entries {
		ids = append(ids, entry.SceneID)
	}
	return ids
}

// A playlist entry outside the scope comes back as an Unavailable Entry: its
// own id and added time and nothing from the catalog, in its place.
// Get and put answers share the rule, and the plugin's answer is not mutated.
func TestPlaylistEntriesOutsideScopeBecomeUnavailable(t *testing.T) {
	for _, op := range []string{userdata.OpGetPlaylist, userdata.OpPutPlaylist} {
		c := fixture()
		scope := resolve(t, c)
		items := []userdata.PlaylistItem{
			{ID: "a", SceneID: "scene-out", AddedAt: at},
			{ID: "b", SceneID: "scene-in", AddedAt: at},
			{ID: "c", SceneID: "scene-gone", AddedAt: at.Add(time.Minute)},
		}
		answer := userdata.Result{Playlist: &userdata.Playlist{ID: "p", Name: "Mixed", CreatedAt: at, UpdatedAt: at,
			Items: append([]userdata.PlaylistItem(nil), items...)}}
		got, err := scope.Answer(context.Background(), op, answer)
		if err != nil {
			t.Fatal(err)
		}
		want := []userdata.PlaylistItem{
			{ID: "a", AddedAt: at, Unavailable: true},
			{ID: "b", SceneID: "scene-in", AddedAt: at},
			{ID: "c", AddedAt: at.Add(time.Minute), Unavailable: true},
		}
		if !reflect.DeepEqual(got.Playlist.Items, want) {
			t.Fatalf("%s: entries %#v, want %#v", op, got.Playlist.Items, want)
		}
		if got.Playlist.Name != "Mixed" || !reflect.DeepEqual(answer.Playlist.Items, items) {
			t.Fatalf("%s: the playlist itself must be kept and the plugin answer left alone: %#v", op, answer.Playlist)
		}
		if len(c.sceneCalls) != 1 || len(c.sceneCalls[0]) != 3 {
			t.Fatalf("%s: entries are looked up in one bulk call: %v", op, c.sceneCalls)
		}
	}
	c := fixture()
	scope := resolve(t, c)
	for _, answer := range []userdata.Result{{}, {Playlist: &userdata.Playlist{ID: "p", Items: []userdata.PlaylistItem{}}}} {
		if got, err := scope.Answer(context.Background(), userdata.OpGetPlaylist, answer); err != nil || !reflect.DeepEqual(got, answer) {
			t.Fatalf("an absent or empty playlist passes through: %#v %v", got, err)
		}
	}
	if len(c.sceneCalls) != 0 {
		t.Fatalf("an empty playlist reads nothing: %v", c.sceneCalls)
	}
}

// Playlist summaries keep the playlist's real length, Unavailable Entries
// included, and never name an out-of-scope first scene.
func TestPlaylistSummariesCountUnavailableEntries(t *testing.T) {
	c := fixture()
	scope := resolve(t, c)
	first := func(id string) *string { return &id }
	answer := userdata.Result{Playlists: []userdata.PlaylistSummary{
		{ID: "hidden-first", ItemCount: 3, FirstSceneID: first("scene-out"), CreatedAt: at, UpdatedAt: at},
		{ID: "listed-first", ItemCount: 2, FirstSceneID: first("scene-in"), CreatedAt: at, UpdatedAt: at},
		{ID: "empty", ItemCount: 0, CreatedAt: at, UpdatedAt: at},
	}}
	got, err := scope.Answer(context.Background(), userdata.OpListPlaylists, answer)
	if err != nil {
		t.Fatal(err)
	}
	counts, firsts := []int{}, []any{}
	for _, summary := range got.Playlists {
		counts = append(counts, summary.ItemCount)
		if summary.FirstSceneID == nil {
			firsts = append(firsts, nil)
		} else {
			firsts = append(firsts, *summary.FirstSceneID)
		}
	}
	if !reflect.DeepEqual(counts, []int{3, 2, 0}) || !reflect.DeepEqual(firsts, []any{nil, "scene-in", nil}) {
		t.Fatalf("summaries: counts %v, first scenes %v", counts, firsts)
	}
	if *answer.Playlists[0].FirstSceneID != "scene-out" {
		t.Fatal("the plugin answer must not be mutated")
	}
	if len(c.sceneCalls) != 1 || !reflect.DeepEqual(c.sceneCalls[0], []string{"scene-out", "scene-in"}) {
		t.Fatalf("first scenes are looked up in one bulk call: %v", c.sceneCalls)
	}
}

// A failed lookup fails a playlist answer; it never answers unmarked entries.
func TestPlaylistLookupFailureFailsTheAnswer(t *testing.T) {
	c := fixture()
	c.lookupErr = errors.New("catalog down")
	scope := resolve(t, c)
	first := "scene-out"
	for op, answer := range map[string]userdata.Result{
		userdata.OpGetPlaylist:   {Playlist: &userdata.Playlist{ID: "p", Items: []userdata.PlaylistItem{{ID: "a", SceneID: "scene-out", AddedAt: at}}}},
		userdata.OpListPlaylists: {Playlists: []userdata.PlaylistSummary{{ID: "p", ItemCount: 1, FirstSceneID: &first}}},
	} {
		if _, err := scope.Answer(context.Background(), op, answer); !errors.Is(err, c.lookupErr) {
			t.Fatalf("%s: a lookup failure must fail the answer: %v", op, err)
		}
	}
}

func TestRecommendationSeedsBatchKindsAfterFiltering(t *testing.T) {
	c := fixture()
	groups := [][]userdata.EntityFavorite{{{ID: "performer-out"}}, {{ID: "studio-in"}}, {{ID: "tag-out"}}}
	for i := 0; i < 10; i++ {
		groups[0] = append(groups[0], userdata.EntityFavorite{ID: "performer-in"})
	}
	seeds, err := resolve(t, c).RecommendationSeeds(t.Context(), groups)
	if err != nil || len(c.entityCalls) != 1 || len(seeds) != 9 || seeds[0] != "performer-in" || seeds[8] != "studio-in" {
		t.Fatalf("got %v, calls %v, error %v", seeds, c.entityCalls, err)
	}
	c.lookupErr = errors.New("lookup failed")
	if seeds, err := resolve(t, c).RecommendationSeeds(t.Context(), groups); err == nil || len(seeds) > 0 {
		t.Fatal("failed scope check returned seeds")
	}
}
