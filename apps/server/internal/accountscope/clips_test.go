package accountscope_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// Saved clips keep the scene id they were saved under. Core
// answers each one under the scene it now reads as, so a clip follows its
// scene through a scene identity merge, and keeps it only when that scene is
// in the caller's scope.

func clip(id, sceneID string) userdata.Clip {
	at := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	return userdata.Clip{ID: id, SceneID: sceneID, StartMS: 1000, EndMS: 2000, Name: id, CreatedAt: at, UpdatedAt: at}
}

func clipScenes(clips []userdata.Clip) []string {
	scenes := make([]string, 0, len(clips))
	for _, item := range clips {
		scenes = append(scenes, item.ID+"@"+item.SceneID)
	}
	return scenes
}

func TestClipsFollowMergesAndKeepOnlyInScopeScenes(t *testing.T) {
	c := fixture()
	// scene-merged was merged into scene-in; scene-merged-out into a hidden
	// scene.
	c.scenes["scene-merged"] = "listed"
	c.scenes["scene-merged-out"] = "hidden"
	c.merges = map[string]string{"scene-merged": "scene-in", "scene-merged-out": "scene-out"}
	got, err := resolve(t, c).Answer(context.Background(), userdata.OpListClips, userdata.Result{Clips: []userdata.Clip{
		clip("a", "scene-in"), clip("b", "scene-merged"), clip("c", "scene-out"), clip("d", "scene-gone"),
		clip("e", "scene-merged-out")}})
	if err != nil {
		t.Fatal(err)
	}
	if scenes := clipScenes(got.Clips); !reflect.DeepEqual(scenes, []string{"a@scene-in", "b@scene-in"}) {
		t.Fatalf("clips: %v", scenes)
	}
	if len(c.sceneCalls) != 1 {
		t.Fatalf("clips must check scope in one bulk read: %v", c.sceneCalls)
	}
}

func TestAStoredClipIsAnsweredUnderItsCanonicalScene(t *testing.T) {
	c := fixture()
	c.scenes["scene-merged"] = "listed"
	c.merges = map[string]string{"scene-merged": "scene-in"}
	stored := clip("a", "scene-merged")
	got, err := resolve(t, c).Answer(context.Background(), userdata.OpPutClip, userdata.Result{Clip: &stored})
	if err != nil {
		t.Fatal(err)
	}
	if got.Clip == nil || got.Clip.SceneID != "scene-in" || stored.SceneID != "scene-merged" {
		t.Fatalf("the put answer must name the canonical scene without changing the plugin's: %#v", got.Clip)
	}
	outside := clip("b", "scene-out")
	got, err = resolve(t, c).Answer(context.Background(), userdata.OpPutClip, userdata.Result{Clip: &outside})
	if err != nil || got.Clip != nil {
		t.Fatalf("an out-of-scope stored clip is not answered: %#v %v", got.Clip, err)
	}
}

func TestAnEmptyClipListReadsNothingAndStaysAList(t *testing.T) {
	c := fixture()
	got, err := resolve(t, c).Answer(context.Background(), userdata.OpListClips, userdata.Result{Clips: []userdata.Clip{}})
	if err != nil || got.Clips == nil || len(got.Clips) != 0 || len(c.sceneCalls) != 0 {
		t.Fatalf("an empty list: %#v %v %v", got.Clips, err, c.sceneCalls)
	}
}

func TestClipLookupFailureFailsTheAnswer(t *testing.T) {
	c := fixture()
	c.lookupErr = errors.New("database down")
	if _, err := resolve(t, c).Answer(context.Background(), userdata.OpListClips,
		userdata.Result{Clips: []userdata.Clip{clip("a", "scene-in")}}); err == nil {
		t.Fatal("a failed lookup must fail the answer, never return unfiltered clips")
	}
}

func TestAClipChangeNamesAnInScopeScene(t *testing.T) {
	c := fixture()
	scope := resolve(t, c)
	put := func(sceneID string) userdata.Request {
		return userdata.Request{Operation: userdata.OpPutClip, ClipID: "clip-1",
			Clip: &userdata.ClipInput{SceneID: sceneID, StartMS: 0, EndMS: 1, Name: "n"}}
	}
	if err := scope.Change(context.Background(), put("scene-in"), nil); err != nil {
		t.Fatal(err)
	}
	for _, scene := range []string{"scene-out", "scene-gone"} {
		if err := scope.Change(context.Background(), put(scene), nil); !errors.Is(err, storage.ErrSceneNotFound) {
			t.Fatalf("%s must be refused as missing: %v", scene, err)
		}
	}
	// A removal names only the caller's own record.
	if err := scope.Change(context.Background(), userdata.Request{Operation: userdata.OpDeleteClip, ClipID: "clip-1"}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestMergedFilmHistoryAndPlaylist(t *testing.T) {
	c := fixture()
	c.merges = map[string]string{"old": "scene-in", "gone": "scene-out"}
	scope := resolve(t, c)
	history, err := scope.Answer(context.Background(), userdata.OpListHistory, userdata.Result{History: []userdata.HistoryEntry{{SceneID: "old", PlayCount: 3}, {SceneID: "gone"}}})
	if err != nil || len(history.History) != 1 || history.History[0].SceneID != "scene-in" || history.History[0].PlayCount != 3 {
		t.Fatalf("history: %v %#v", err, history.History)
	}
	list, err := scope.Answer(context.Background(), userdata.OpGetPlaylist, userdata.Result{Playlist: &userdata.Playlist{Items: []userdata.PlaylistItem{{ID: "a", SceneID: "old"}, {ID: "b", SceneID: "gone"}}}})
	if err != nil || list.Playlist.Items[0].SceneID != "scene-in" || !list.Playlist.Items[1].Unavailable {
		t.Fatalf("playlist: %v %#v", err, list.Playlist)
	}
}
