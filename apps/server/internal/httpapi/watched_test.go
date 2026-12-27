package httpapi_test

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// marksPlugin stands in for a user-data plugin with home-rails.v13: marks per account, and nothing else.
type marksPlugin struct {
	mu        sync.Mutex
	contracts []string
	marks     map[string][]string
	calls     []userdata.Call
	hold      chan struct{}
	fail      bool
	aborted   int
}

func (*marksPlugin) Activated(context.Context) bool                   { return true }
func (*marksPlugin) Persist(context.Context, userdata.Provider) error { return nil }
func (plugin *marksPlugin) Provider(context.Context) (userdata.Provider, error) {
	plugin.mu.Lock()
	defer plugin.mu.Unlock()
	return userdata.Provider{ID: extensions.UserDataPluginID, Timeout: 10 * time.Second,
		Resources: map[string][]string{userdata.Resource: plugin.contracts}}, nil
}

func (plugin *marksPlugin) Invoke(ctx context.Context, _ userdata.Provider, call userdata.Call) (userdata.Reply, error) {
	plugin.mu.Lock()
	plugin.calls = append(plugin.calls, call)
	hold := plugin.hold
	marks := slices.Clone(plugin.marks[call.Subject]) // As they are when the read begins.
	plugin.mu.Unlock()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			plugin.set(func() { plugin.aborted++ })
			return userdata.Reply{}, ctx.Err()
		}
	}
	plugin.mu.Lock()
	defer plugin.mu.Unlock()
	if plugin.fail {
		return userdata.Reply{Error: "broken"}, nil
	}
	var sent struct {
		Contract string
		SceneIDs []string
	}
	_ = json.Unmarshal(call.Payload, &sent)
	generations := map[string]int{}
	for _, category := range userdata.CategoriesFor(sent.Contract) {
		generations[category] = 0
	}
	answer := map[string]any{"contract": sent.Contract, "clearGenerations": generations}
	switch call.Operation {
	case userdata.OpListWatched:
		packed := []byte{}
		for _, id := range marks {
			mark, _ := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
			packed = append(packed, mark...)
		}
		answer["watched"] = base64.StdEncoding.EncodeToString(packed)
	case userdata.OpRemoveHistory:
		plugin.marks[call.Subject] = slices.DeleteFunc(plugin.marks[call.Subject], func(id string) bool { return slices.Contains(sent.SceneIDs, id) })
	}
	payload, _ := json.Marshal(answer)
	return userdata.Reply{OK: true, Payload: payload}, nil
}

func (plugin *marksPlugin) operations() (names []string) {
	plugin.mu.Lock()
	defer plugin.mu.Unlock()
	for _, call := range plugin.calls {
		names = append(names, call.Operation)
	}
	plugin.calls = nil
	return names
}

// set changes the plugin while a read that timed out may still use it.
func (plugin *marksPlugin) set(change func()) {
	plugin.mu.Lock()
	defer plugin.mu.Unlock()
	change()
}

// started waits until the plugin has been called count times.
func (plugin *marksPlugin) started(t *testing.T, count int) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		plugin.mu.Lock()
		calls := len(plugin.calls)
		plugin.mu.Unlock()
		if calls >= count {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the plugin was called %d times, want %d", calls, count)
		}
	}
}

type headerIdentity struct{}

func (headerIdentity) ResolveIdentity(request *http.Request) (httpapi.Principal, error) {
	if request.Header.Get("X-User") == "" {
		return httpapi.Principal{Kind: httpapi.PrincipalDeviceToken, Subject: "device", Scopes: []string{"catalog:read"}}, nil
	}
	return httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer.example", Subject: request.Header.Get("X-User"), Roles: []string{"user"}}, nil
}

type watchedFixture struct {
	routes  http.Handler
	plugin  *marksPlugin
	library string
	scenes  []string // Newest first.
	dsn     string
}

func newWatchedFixture(t *testing.T) watchedFixture {
	t.Helper()
	database, dsn := storagetest.OpenDSN(t)
	library, scene := seedHTTPCatalogFixture(t, database)
	fixture := watchedFixture{plugin: &marksPlugin{contracts: []string{userdata.ContractV12, userdata.ContractV13}, marks: map[string][]string{}},
		library: library.ID, scenes: []string{scene.ID}, dsn: dsn}
	files, err := database.ListFileLocations(t.Context(), library.ID)
	if err != nil {
		t.Fatal(err)
	}
	for range 5 {
		graph, err := database.CreateCanonicalSceneGraph(t.Context(), storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID, Title: "Another scene",
			Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{Kind: "flat",
				Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
				Renditions: []storage.CreateRenditionParams{{BlobID: files[0].BlobID, Label: "Original", Container: "mp4", VideoCodec: "hevc",
					AudioCodec: "ac3", Width: 1920, Height: 1080, Bitrate: 8_000_000, DurationMS: 60_000}}}}}}})
		if err != nil {
			t.Fatal(err)
		}
		fixture.scenes = append([]string{graph.Scene.ID}, fixture.scenes...)
	}
	fixture.routes = fixture.handler(t, database)
	return fixture
}

func (fixture watchedFixture) handler(t *testing.T, database *storage.Database) http.Handler {
	return httpapi.NewTestHandler(t, httpapi.Dependencies{Scenes: database, Catalog: catalogread.New(database), Libraries: database,
		AccountScope: database, Identity: headerIdentity{}, HomeRails: userdata.New(fixture.plugin),
		Authentication: httpapi.AuthenticationCapabilities{OIDCConfigured: true, OIDCIssuer: "https://issuer.example"}}).Routes()
}

func (fixture watchedFixture) serve(routes http.Handler, user, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, nil)
	if user != "" {
		request.Header.Set("X-User", user)
	}
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	return response
}

func (fixture watchedFixture) list(t *testing.T, user, query string) (ids []string, total int, response *httptest.ResponseRecorder) {
	t.Helper()
	response = fixture.serve(fixture.routes, user, http.MethodGet, "/api/v1/libraries/"+fixture.library+"/scenes?sort=created_at&"+query)
	var body struct {
		Items []struct{ ID string }
		Total int
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil {
		t.Fatalf("%s %s: %d %s", user, query, response.Code, response.Body.String())
	}
	for _, item := range body.Items {
		ids = append(ids, item.ID)
	}
	return ids, body.Total, response
}

func watchedSubject(user string) string {
	return extensions.ActorSubject(true, "https://issuer.example", user)
}

func TestWatchedScenesStayOutOfOnePersonsList(t *testing.T) {
	fixture := newWatchedFixture(t)
	fixture.plugin.marks[watchedSubject("alice")] = []string{fixture.scenes[0], fixture.scenes[3], "00000000-0000-4000-8000-0000000000aa"}
	ids, total, response := fixture.list(t, "alice", "watched=hide")
	want := []string{fixture.scenes[1], fixture.scenes[2], fixture.scenes[4], fixture.scenes[5]}
	if !slices.Equal(ids, want) || total != 4 {
		t.Fatalf("alice sees %v of %d, want %v", ids, total, want)
	}
	if response.Header().Get("Cache-Control") != "private, no-store" || response.Header().Get(httpapi.AccountHeader) == "" ||
		response.Header().Get(userdata.ClearGenerationsHeader) == "" {
		t.Fatalf("a personal list must say so: %v", response.Header())
	}
	if ids, total, _ := fixture.list(t, "bob", "watched=hide"); len(ids) != 6 || total != 6 {
		t.Fatalf("bob's list follows alice's marks: %d of %d", len(ids), total)
	}
	if got := fixture.plugin.operations(); !slices.Equal(got, []string{userdata.OpListWatched, userdata.OpListWatched}) {
		t.Fatalf("one read a list: %v", got)
	}
	// Without the parameter nothing changes, and no plugin is asked.
	_, total, response = fixture.list(t, "alice", "limit=10")
	if total != 6 || response.Header().Get("Cache-Control") == "private, no-store" || len(fixture.plugin.operations()) != 0 {
		t.Fatalf("a plain list became personal: %d %v", total, response.Header())
	}
	// The next list follows a change at once: nothing was kept.
	fixture.plugin.marks[watchedSubject("alice")] = fixture.scenes[:5]
	if ids, total, _ := fixture.list(t, "alice", "watched=hide&countMode=page"); !slices.Equal(ids, fixture.scenes[5:]) || total != 1 {
		t.Fatalf("alice sees %v of %d after watching more", ids, total)
	}
}

// A scene that becomes watched between two pages moves nothing: no scene is repeated or skipped.
func TestPagesHoldWhileASceneBecomesWatched(t *testing.T) {
	fixture := newWatchedFixture(t)
	alice := watchedSubject("alice")
	first, total, response := fixture.list(t, "alice", "watched=hide&limit=2")
	var body struct{ NextCursor string }
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	if !slices.Equal(first, fixture.scenes[:2]) || total != 6 || body.NextCursor == "" {
		t.Fatal(first, total, body.NextCursor)
	}
	fixture.plugin.marks[alice] = []string{fixture.scenes[1], fixture.scenes[2]}
	second, total, response := fixture.list(t, "alice", "watched=hide&limit=2&cursor="+body.NextCursor)
	if !slices.Equal(second, fixture.scenes[3:5]) || total != 4 {
		t.Fatalf("page two is %v of %d", second, total)
	}
	var back struct{ PrevCursor string }
	_ = json.Unmarshal(response.Body.Bytes(), &back)
	if previous, _, _ := fixture.list(t, "alice", "watched=hide&limit=2&cursor="+back.PrevCursor); !slices.Equal(previous, fixture.scenes[:1]) {
		t.Fatalf("back from page two: %v", previous)
	}
}

func TestWatchedScenesFailClosed(t *testing.T) {
	fixture := newWatchedFixture(t)
	path := "/api/v1/libraries/" + fixture.library + "/scenes?watched="
	expect := func(name string, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		body := map[string]any{}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if response.Code != status || apiErrorCode(body) != code {
			t.Errorf("%s: %d %s", name, response.Code, response.Body.String())
		}
	}
	for _, query := range []string{"", "show", "HIDE", "hide&watched=hide", "hide&ids=" + fixture.scenes[0]} {
		expect("watched="+query, fixture.serve(fixture.routes, "alice", http.MethodGet, path+query), http.StatusBadRequest, "invalid_request")
	}
	expect("a device", fixture.serve(fixture.routes, "", http.MethodGet, path+"hide"), http.StatusForbidden, "command_forbidden")
	if got := fixture.plugin.operations(); len(got) != 0 {
		t.Fatalf("refused reads reached the plugin: %v", got)
	}
	fixture.plugin.set(func() { fixture.plugin.fail = true })
	expect("a failing plugin", fixture.serve(fixture.routes, "alice", http.MethodGet, path+"hide"), http.StatusServiceUnavailable, "user_data_unavailable")
	hold := make(chan struct{})
	fixture.plugin.set(func() { fixture.plugin.fail, fixture.plugin.hold = false, hold })
	started := time.Now()
	expect("a slow plugin", fixture.serve(fixture.routes, "alice", http.MethodGet, path+"hide"), http.StatusServiceUnavailable, "user_data_unavailable")
	if waited := time.Since(started); waited < time.Second || waited > 4*time.Second {
		t.Errorf("a slow plugin held the list for %s", waited)
	}
	fixture.plugin.set(func() { fixture.plugin.hold = nil })
	time.Sleep(50 * time.Millisecond)
	fixture.plugin.set(func() {
		if fixture.plugin.aborted != 0 {
			t.Error("the read ended with the list: a plugin that is slow once would stay slow")
		}
	})
	// A later list gets the answer of the read that is still under way.
	fixture.plugin.operations()
	time.AfterFunc(100*time.Millisecond, func() { close(hold) })
	if _, total, _ := fixture.list(t, "alice", "watched=hide"); total != 6 || len(fixture.plugin.operations()) != 0 {
		t.Errorf("the next list shows %d scenes, or asked again", total)
	}

	flag := func(routes http.Handler) any {
		var body struct{ UserData map[string]any }
		_ = json.Unmarshal(fixture.serve(routes, "alice", http.MethodGet, "/api/v1/system/info").Body.Bytes(), &body)
		return body.UserData["watchedFilterAvailable"]
	}
	if flag(fixture.routes) != true {
		t.Error("a v13 plugin offers the filter")
	}
	fixture.plugin.set(func() { fixture.plugin.contracts = []string{userdata.ContractV12} })
	fixture.plugin.operations()
	expect("an older plugin", fixture.serve(fixture.routes, "alice", http.MethodGet, path+"hide"), http.StatusServiceUnavailable, "user_data_upgrade_required")
	expect("an older plugin, unwatching", fixture.serve(fixture.routes, "alice", http.MethodDelete, "/api/v1/history/"+fixture.scenes[0]+"?clearGeneration=0"),
		http.StatusServiceUnavailable, "user_data_upgrade_required")
	expect("an older plugin, one scene", fixture.serve(fixture.routes, "alice", http.MethodGet, "/api/v1/history/"+fixture.scenes[0]+"/watched"),
		http.StatusServiceUnavailable, "user_data_upgrade_required")
	if flag(fixture.routes) != false || len(fixture.plugin.operations()) != 0 {
		t.Error("an older plugin is offered, or asked")
	}
}

// Over the simple protocol the marks would stand in the statement text.
func TestWatchedScenesAreNotSentOverTheSimpleProtocol(t *testing.T) {
	fixture := newWatchedFixture(t)
	database, err := storage.OpenMetadataMaintenance(t.Context(), fixture.dsn+"&default_query_exec_mode=simple_protocol")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	routes := fixture.handler(t, database)
	response := fixture.serve(routes, "alice", http.MethodGet, "/api/v1/libraries/"+fixture.library+"/scenes?watched=hide")
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), "user_data_unavailable") || len(fixture.plugin.operations()) != 0 {
		t.Fatalf("%d %s", response.Code, response.Body.String())
	}
	if body := fixture.serve(routes, "alice", http.MethodGet, "/api/v1/system/info").Body.String(); !strings.Contains(body, `"watchedFilterAvailable":false`) {
		t.Fatal(body)
	}
}

// Home asks for several lists at once: they share one plugin read, but never another account's.
func TestOverlappingListsShareOneReadOfTheMarks(t *testing.T) {
	fixture := newWatchedFixture(t)
	fixture.plugin.marks[watchedSubject("alice")] = fixture.scenes[:2]
	fixture.plugin.hold = make(chan struct{})
	totals := make([]int, 8)
	var wait sync.WaitGroup
	for index := range totals {
		wait.Go(func() {
			_, totals[index], _ = fixture.list(t, []string{"alice", "bob"}[index%2], "watched=hide")
		})
	}
	fixture.plugin.started(t, 2)
	time.Sleep(200 * time.Millisecond) // The other six join.
	close(fixture.plugin.hold)
	wait.Wait()
	if !slices.Equal(totals, []int{4, 6, 4, 6, 4, 6, 4, 6}) {
		t.Fatal(totals)
	}
	if got := fixture.plugin.operations(); len(got) != 2 {
		t.Fatalf("eight lists of two people took %d reads", len(got))
	}
}

// A list asked for after a change was saved never joins a read that began before it.
func TestAListAfterAChangeReadsTheMarksAfresh(t *testing.T) {
	fixture := newWatchedFixture(t)
	fixture.plugin.marks[watchedSubject("alice")] = slices.Clone(fixture.scenes[:1])
	hold := make(chan struct{})
	fixture.plugin.hold = hold
	early := make(chan int, 1)
	go func() {
		path := "/api/v1/libraries/" + fixture.library + "/scenes?watched=hide"
		early <- fixture.serve(fixture.routes, "alice", http.MethodGet, path).Code
	}()
	fixture.plugin.started(t, 1)
	fixture.plugin.set(func() { fixture.plugin.hold = nil })
	if response := fixture.serve(fixture.routes, "alice", http.MethodDelete, "/api/v1/history/"+fixture.scenes[0]+"?clearGeneration=0"); response.Code != http.StatusNoContent {
		t.Fatal(response.Code, response.Body.String())
	}
	if ids, total, _ := fixture.list(t, "alice", "watched=hide"); total != 6 || !slices.Equal(ids, fixture.scenes) {
		t.Errorf("the list after the change shows %v of %d, want %v", ids, total, fixture.scenes)
	}
	close(hold)
	if code := <-early; code != http.StatusOK {
		t.Errorf("the list that was under way ended with %d", code)
	}
}

func TestUnwatchingNamesEveryIDOfTheScene(t *testing.T) {
	fixture := newWatchedFixture(t)
	alice := watchedSubject("alice")
	fixture.plugin.marks[alice] = slices.Clone(fixture.scenes)
	watched := func(user, scene string) string {
		response := fixture.serve(fixture.routes, user, http.MethodGet, "/api/v1/history/"+scene+"/watched")
		if response.Code == http.StatusOK && response.Header().Get("Cache-Control") != "private, no-store" {
			t.Error("the answer is personal")
		}
		return fmt.Sprint(response.Code, " ", strings.TrimSpace(response.Body.String()))
	}
	if got := watched("alice", strings.ToUpper(fixture.scenes[2])); got != `200 {"watched":true}` {
		t.Fatal(got)
	}
	if got := watched("bob", fixture.scenes[2]); got != `200 {"watched":false}` {
		t.Fatal("bob sees alice's mark:", got)
	}
	path := "/api/v1/history/" + strings.ToUpper(fixture.scenes[2]) + "?clearGeneration=0"
	response := fixture.serve(fixture.routes, "alice", http.MethodDelete, path)
	if response.Code != http.StatusNoContent || response.Header().Get(userdata.ClearGenerationsHeader) == "" {
		t.Fatalf("%d %s", response.Code, response.Body.String())
	}
	if ids, total, _ := fixture.list(t, "alice", "watched=hide"); total != 1 || !slices.Equal(ids, fixture.scenes[2:3]) {
		t.Fatal(ids, total)
	}
	if got := watched("alice", fixture.scenes[2]); got != `200 {"watched":false}` {
		t.Fatal(got)
	}
	if got := watched("alice", "a%20b"); !strings.HasPrefix(got, "400 ") {
		t.Fatal(got)
	}
	if got := watched("", fixture.scenes[2]); !strings.HasPrefix(got, "403 ") {
		t.Fatal(got)
	}
	// A scene merged from very many: more IDs than one call to the plugin may name.
	raw, err := sql.Open("pgx", fixture.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	for _, statement := range []string{`SET session_replication_role=replica`, // The merged scenes themselves do not matter here.
		`INSERT INTO scene_identity_merges (source_scene_id,canonical_scene_id,namespace,external_id,merged_at)
			SELECT '00000000-0000-4000-9000-'||lpad(n::text,12,'0'),'` + fixture.scenes[1] + `','test',n::text,'2026-01-01T00:00:00Z' FROM generate_series(1,450) n`} {
		if _, err := raw.ExecContext(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	fixture.plugin.set(func() { fixture.plugin.marks[alice] = []string{"00000000-0000-4000-9000-000000000450"} })
	fixture.plugin.operations()
	if response := fixture.serve(fixture.routes, "alice", http.MethodDelete, "/api/v1/history/"+fixture.scenes[1]+"?clearGeneration=0"); response.Code != http.StatusNoContent {
		t.Fatal(response.Code, response.Body.String())
	}
	if calls := fixture.plugin.operations(); len(calls) != 3 || len(fixture.plugin.marks[alice]) != 0 {
		t.Fatalf("451 IDs in %v, %d marks left", calls, len(fixture.plugin.marks[alice]))
	}
	// A scene that is gone, or was never watched, is no error.
	if response := fixture.serve(fixture.routes, "alice", http.MethodDelete, "/api/v1/history/00000000-0000-4000-8000-0000000000aa?clearGeneration=0"); response.Code != http.StatusNoContent {
		t.Fatal(response.Code)
	}
	if response := fixture.serve(fixture.routes, "alice", http.MethodDelete, "/api/v1/history/a%20b?clearGeneration=0"); response.Code != http.StatusBadRequest {
		t.Fatal(response.Code)
	}
	if response := fixture.serve(fixture.routes, "", http.MethodDelete, path); response.Code != http.StatusForbidden {
		t.Fatal(response.Code)
	}
}

// The length beside a saved view is the catalog's, whatever the client says, and the view itself reaches the plugin as it was sent.
func TestASavedViewCarriesTheScenesOwnLength(t *testing.T) {
	fixture := newWatchedFixture(t)
	raw, err := sql.Open("pgx", fixture.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	const files = `FROM editions e JOIN presentations p ON p.edition_id=e.id WHERE r.presentation_id=p.id AND e.scene_id=$1`
	// Of two files of one scene the longest counts, as in every list.
	if _, err := raw.ExecContext(t.Context(), `UPDATE renditions r SET duration_ms=0 `+files, fixture.scenes[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(t.Context(), `UPDATE editions SET scene_id=$1 WHERE scene_id=$2`, fixture.scenes[0], fixture.scenes[2]); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(t.Context(), `UPDATE renditions r SET duration_ms=90500 `+files+` AND e.id=(SELECT MIN(id) FROM editions WHERE scene_id=$1)`, fixture.scenes[0]); err != nil {
		t.Fatal(err)
	}
	send := func(method, path, body string) map[string]any {
		t.Helper()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("X-User", "alice")
		request.Header.Set("Content-Type", "application/json")
		fixture.plugin.operations()
		response := httptest.NewRecorder()
		fixture.routes.ServeHTTP(response, request)
		fixture.plugin.mu.Lock()
		defer fixture.plugin.mu.Unlock()
		if len(fixture.plugin.calls) != 1 {
			t.Fatalf("%s: %d calls, %d %s", path, len(fixture.plugin.calls), response.Code, response.Body.String())
		}
		var sent map[string]any
		if err := json.Unmarshal(fixture.plugin.calls[0].Payload, &sent); err != nil {
			t.Fatal(err)
		}
		return sent
	}
	const value = `{"plays":1,"watchedSeconds":3,"activeWatchSeconds":3,"durationSeconds":5}`
	for name, want := range map[string]struct {
		scene  string
		length any
	}{"two files": {fixture.scenes[0], 90.5}, "one file": {fixture.scenes[3], 60.0}, "unknown": {fixture.scenes[1], nil}} {
		view := send(http.MethodPut, "/api/v1/history/"+want.scene+"?clearGeneration=0", value)
		sync := send(http.MethodPost, "/api/v1/account-sync/apply", `{"target":{"kind":"history","id":"`+want.scene+`"},"expectedRevision":"v1:`+strings.Repeat("a", 32)+`:`+strings.Repeat("b", 64)+`","operationId":"one","clearGeneration":0,"value":`+value+`}`)
		if view["sceneSeconds"] != want.length || sync["sceneSeconds"] != want.length {
			t.Errorf("%s: %v directly and %v through account sync, want %v", name, view["sceneSeconds"], sync["sceneSeconds"], want.length)
		}
		if view["history"].(map[string]any)["durationSeconds"] != 5.0 || sync["sync"].(map[string]any)["value"].(map[string]any)["durationSeconds"] != 5.0 {
			t.Error(name, "the view was changed:", view, sync)
		}
	}
	resume := send(http.MethodPut, "/api/v1/libraries/"+fixture.library+"/scenes/"+fixture.scenes[0]+"/resume?clearGeneration=0", `{"positionMs":3000,"durationMs":5000}`)
	if _, sent := resume["sceneSeconds"]; sent || resume["durationMs"] != 5000.0 {
		t.Error("Continue Watching changed:", resume)
	}
	// An older plugin gets exactly what it always got.
	fixture.plugin.set(func() { fixture.plugin.contracts = []string{userdata.ContractV12} })
	if older := send(http.MethodPut, "/api/v1/history/"+fixture.scenes[0]+"?clearGeneration=0", value); older["contract"] != userdata.ContractV12 || slices.Contains(slices.Collect(maps.Keys(older)), "sceneSeconds") {
		t.Error("an older plugin got", older)
	}
}
