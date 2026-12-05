package httpapi_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// sceneCursorWalk reads scene pages through the public route and keeps each page's ids and cursors.
type sceneCursorWalk struct {
	t      *testing.T
	routes http.Handler
	base   string
}

type scenePageRead struct {
	ids        []string
	nextCursor string
	prevCursor string
}

func (walk sceneCursorWalk) read(query url.Values, cursor string) scenePageRead {
	walk.t.Helper()
	values := url.Values{}
	for key, value := range query {
		values[key] = value
	}
	if cursor != "" {
		values.Set("cursor", cursor)
	}
	body := performJSONRequest(walk.t, walk.routes, http.MethodGet, walk.base+"?"+values.Encode(), nil, http.StatusOK)
	page := scenePageRead{}
	for _, item := range body["items"].([]any) {
		page.ids = append(page.ids, item.(map[string]any)["id"].(string))
	}
	if value, ok := body["nextCursor"].(string); ok {
		page.nextCursor = value
	}
	if value, ok := body["prevCursor"].(string); ok {
		page.prevCursor = value
	}
	if _, present := body["prevCursor"]; !present {
		walk.t.Fatalf("prevCursor is missing from the page: %#v", body)
	}
	return page
}

func seedCursorScenes(t *testing.T, database *storage.Database, library storage.Library, blobID string, count, from int) []string {
	t.Helper()
	ctx := context.Background()
	// Ties in the title key, and titles whose case folding differs outside ASCII.
	titles := []string{"Amber", "amber", "Cobalt", "Émile", "émile", "Dune"}
	ids := make([]string, 0, count)
	for index := from; index < from+count; index++ {
		graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: library.ID, Title: titles[index%len(titles)], Editions: []storage.CreateEditionParams{{Name: "Original",
				Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
					StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
					Renditions: []storage.CreateRenditionParams{{BlobID: blobID, Label: "Original",
						Width: 1920, Height: 1080, DurationMS: int64(60_000 * (1 + index%3))}},
				}}}},
		})
		if err != nil {
			t.Fatalf("create cursor scene %d: %v", index, err)
		}
		if index%2 == 0 {
			// Every other scene gets a release date, two to a date, so release order has ties and undated scenes.
			date := fmt.Sprintf("2024-01-%02d", 1+index/4)
			if _, err := database.UpdateScene(ctx, graph.Scene.ID, storage.UpdateSceneParams{Title: graph.Scene.Title,
				Actor: "test", SceneMetadataPatch: storage.SceneMetadataPatch{ReleaseDate: &date}}); err != nil {
				t.Fatalf("date cursor scene %d: %v", index, err)
			}
		}
		ids = append(ids, graph.Scene.ID)
	}
	return ids
}

// Paging forward then back with prevCursor visits every scene once, in order, under every sort,
// both directions and ties in each sort key; the first page has no prevCursor.
func TestScenePrevCursorWalksBackWithoutGapsOrDuplicates(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	locations, err := database.ListFileLocations(context.Background(), library.ID)
	if err != nil || len(locations) == 0 {
		t.Fatalf("load scene blob: %#v %v", locations, err)
	}
	seedCursorScenes(t, database, library, locations[0].BlobID, 22, 0)
	identity := identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "cursor-user", Roles: []string{"user"},
	}}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, Audit: database, Identity: &identity}).Routes()
	walk := sceneCursorWalk{t: t, routes: routes, base: "/api/v1/libraries/" + library.ID + "/scenes"}

	for _, sort := range []string{"created_at", "updated_at", "title", "duration", "release_date"} {
		for _, direction := range []string{"asc", "desc"} {
			t.Run(sort+"_"+direction, func(t *testing.T) {
				walk.t = t
				query := url.Values{"sort": {sort}, "direction": {direction}}
				all := walk.read(url.Values{"sort": {sort}, "direction": {direction}, "limit": {"200"}}, "")
				if len(all.ids) != 23 || all.prevCursor != "" || all.nextCursor != "" {
					t.Fatalf("whole list = %d ids, prev %q next %q", len(all.ids), all.prevCursor, all.nextCursor)
				}
				query.Set("limit", "5")
				var forward []scenePageRead
				for cursor := ""; ; {
					page := walk.read(query, cursor)
					if (len(forward) == 0) != (page.prevCursor == "") {
						t.Fatalf("page %d prevCursor = %q", len(forward), page.prevCursor)
					}
					forward = append(forward, page)
					if page.nextCursor == "" {
						break
					}
					cursor = page.nextCursor
				}
				var flat []string
				for _, page := range forward {
					flat = append(flat, page.ids...)
				}
				if !slices.Equal(flat, all.ids) {
					t.Fatalf("forward walk = %v, want %v", flat, all.ids)
				}
				// Walk back from the last page: each previous page is the forward page before it.
				cursor := forward[len(forward)-1].prevCursor
				for index := len(forward) - 2; index >= 0; index-- {
					page := walk.read(query, cursor)
					if !slices.Equal(page.ids, forward[index].ids) {
						t.Fatalf("backward page %d = %v, want %v", index, page.ids, forward[index].ids)
					}
					if (index == 0) != (page.prevCursor == "") || page.nextCursor == "" {
						t.Fatalf("backward page %d cursors: prev %q next %q", index, page.prevCursor, page.nextCursor)
					}
					// A backward page's nextCursor continues forward to the page after it.
					if after := walk.read(query, page.nextCursor); !slices.Equal(after.ids, forward[index+1].ids) {
						t.Fatalf("after backward page %d = %v, want %v", index, after.ids, forward[index+1].ids)
					}
					cursor = page.prevCursor
				}
			})
		}
	}
}

// Scenes added while someone pages keep the keyset whole: reading back from a later page meets the
// new scenes once and every earlier scene once.
func TestScenePrevCursorIsStableUnderInserts(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	locations, err := database.ListFileLocations(context.Background(), library.ID)
	if err != nil || len(locations) == 0 {
		t.Fatalf("load scene blob: %#v %v", locations, err)
	}
	seedCursorScenes(t, database, library, locations[0].BlobID, 14, 0)
	identity := identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "cursor-user", Roles: []string{"user"},
	}}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, Audit: database, Identity: &identity}).Routes()
	walk := sceneCursorWalk{t: t, routes: routes, base: "/api/v1/libraries/" + library.ID + "/scenes"}

	for _, sort := range []string{"created_at", "title"} {
		query := url.Values{"sort": {sort}, "direction": {"desc"}, "limit": {"4"}}
		first := walk.read(query, "")
		second := walk.read(query, first.nextCursor)
		third := walk.read(query, second.nextCursor)
		// New scenes land before the third page under both sorts (newest first; titles cycle through every key).
		added := seedCursorScenes(t, database, library, locations[0].BlobID, 4, 100)
		back := walk.read(query, third.prevCursor)
		if sort == "created_at" && !slices.Equal(back.ids, second.ids) {
			t.Fatalf("%s: previous page after inserts at the top = %v, want %v", sort, back.ids, second.ids)
		}
		var before []string
		for cursor := third.prevCursor; cursor != ""; {
			page := walk.read(query, cursor)
			before = append(page.ids, before...)
			cursor = page.prevCursor
		}
		all := walk.read(url.Values{"sort": {sort}, "direction": {"desc"}, "limit": {"200"}}, "")
		position := slices.Index(all.ids, third.ids[0])
		if position < 0 || !slices.Equal(before, all.ids[:position]) {
			t.Fatalf("%s: walk back from page three = %v, want %v", sort, before, all.ids[:max(position, 0)])
		}
		for _, id := range added {
			if !slices.Contains(all.ids, id) {
				t.Fatalf("%s: added scene %s missing", sort, id)
			}
		}
	}
}

// When the scenes before a page leave the list (hidden, merged), reading back returns what is left
// before it, and an empty page with no cursors once nothing is.
func TestScenePrevCursorAfterEarlierScenesLeave(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	locations, err := database.ListFileLocations(context.Background(), library.ID)
	if err != nil || len(locations) == 0 {
		t.Fatalf("load scene blob: %#v %v", locations, err)
	}
	seedCursorScenes(t, database, library, locations[0].BlobID, 11, 0)
	identity := identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "cursor-user", Roles: []string{"user"},
	}}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, Audit: database, Identity: &identity}).Routes()
	walk := sceneCursorWalk{t: t, routes: routes, base: "/api/v1/libraries/" + library.ID + "/scenes"}

	query := url.Values{"limit": {"4"}}
	first := walk.read(query, "")
	second := walk.read(query, first.nextCursor)
	third := walk.read(query, second.nextCursor)

	hidden := url.Values{"limit": {"4"}, "excludeSceneId": second.ids}
	back := walk.read(hidden, third.prevCursor)
	if !slices.Equal(back.ids, first.ids) || back.prevCursor != "" || back.nextCursor == "" {
		t.Fatalf("back over a hidden page = %v prev %q next %q, want %v and no prevCursor",
			back.ids, back.prevCursor, back.nextCursor, first.ids)
	}
	hidden["excludeSceneId"] = append(slices.Clone(first.ids), second.ids...)
	empty := walk.read(hidden, third.prevCursor)
	if len(empty.ids) != 0 || empty.prevCursor != "" || empty.nextCursor != "" {
		t.Fatalf("back with nothing left = %v prev %q next %q", empty.ids, empty.prevCursor, empty.nextCursor)
	}
}

// A cursor without the before flag, as older servers wrote, still reads forward.
func TestSceneCursorWithoutBeforeReadsForward(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	locations, err := database.ListFileLocations(context.Background(), library.ID)
	if err != nil || len(locations) == 0 {
		t.Fatalf("load scene blob: %#v %v", locations, err)
	}
	seedCursorScenes(t, database, library, locations[0].BlobID, 5, 0)
	identity := identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "cursor-user", Roles: []string{"user"},
	}}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, Audit: database, Identity: &identity}).Routes()
	walk := sceneCursorWalk{t: t, routes: routes, base: "/api/v1/libraries/" + library.ID + "/scenes"}
	query := url.Values{"limit": {"3"}}
	first := walk.read(query, "")
	all := walk.read(url.Values{"limit": {"200"}}, "")
	second := walk.read(query, first.nextCursor)
	if !slices.Equal(append(slices.Clone(first.ids), second.ids...), all.ids) {
		t.Fatalf("forward pages = %v + %v, want %v", first.ids, second.ids, all.ids)
	}
	// The forward cursor carries no before flag on the wire, so earlier cursors decode the same way.
	if decoded := decodeTestCursor(t, first.nextCursor); decoded["before"] != nil {
		t.Fatalf("forward cursor carries before: %#v", decoded)
	}
	if decoded := decodeTestCursor(t, second.prevCursor); decoded["before"] != true {
		t.Fatalf("prevCursor lacks before: %#v", decoded)
	}
}

func decodeTestCursor(t *testing.T, cursor string) map[string]any {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	decoded := map[string]any{}
	if err != nil || json.Unmarshal(raw, &decoded) != nil {
		t.Fatalf("decode cursor %q: %v", cursor, err)
	}
	return decoded
}
