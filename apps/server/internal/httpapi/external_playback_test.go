package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/gpuid"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestMain(m *testing.M) {
	if len(os.Args) >= 4 && os.Args[1] == "extension-worker" {
		if err := extensions.RunWorkerCommand(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	restore := gpuid.Use(gpuid.Empty())
	code := m.Run()
	restore()
	os.Exit(code)
}

func TestExternalPlayersAreAbsentUnlessEnabledAndRequireLogin(t *testing.T) {
	identity := identityResolverStub{principal: httpapi.Principal{
		Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"user"},
	}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: &identity,
	})
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/playback-targets", nil))
	if response.Code != http.StatusOK || response.Body.String() != "{\"items\":[]}\n" {
		t.Fatalf("uninstalled integrations must be absent: %d %s", response.Code, response.Body.String())
	}
	identity = identityResolverStub{err: httpapi.ErrUnauthenticated}
	response = httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/playback-targets", nil))
	if response.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous target discovery: %d", response.Code)
	}
}

func TestExternalPlayerLaunchDeliversOnlyGrantedSceneAndCanBeRevoked(t *testing.T) {
	host := externalPlayerFixture(t, "", nil)
	handler, registry, sceneID, identity := host.handler, host.registry, host.sceneID, host.identity
	routes := handler.Routes()
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer viewer-credential")
		request.Header.Set("Range", "bytes=2-5")
		routes.ServeHTTP(response, request)
		return response
	}
	listed := call("GET", "/api/v1/playback-targets", "")
	if listed.Code != 200 || !strings.Contains(listed.Body.String(), "Fixture player") {
		t.Fatalf("target absent: %d %s", listed.Code, listed.Body.String())
	}
	launch := call("POST", "/api/v1/scenes/"+sceneID+"/external-playback", `{"targetId":"org.example.fixture-player"}`)
	if launch.Code != 201 {
		t.Fatalf("launch: %d %s", launch.Code, launch.Body.String())
	}
	var granted struct{ ID, LaunchURL, ExpiresAt string }
	if err := json.Unmarshal(launch.Body.Bytes(), &granted); err != nil {
		t.Fatal(err)
	}
	owned := call("GET", "/api/v1/external-playback", "")
	if owned.Code != 200 || !strings.Contains(owned.Body.String(), granted.ID) || strings.Contains(owned.Body.String(), "launchUrl") || strings.Contains(owned.Body.String(), "playback-grants/") {
		t.Fatalf("revocation discovery must expose only owner handles: %d %s", owned.Code, owned.Body.String())
	}
	if !strings.HasPrefix(granted.LaunchURL, "fixtureplayer://https://velvet.example/") || strings.Contains(granted.LaunchURL, "viewer-credential") {
		t.Fatal("unsafe launch URL")
	}
	descriptorURL, err := url.Parse(strings.TrimPrefix(granted.LaunchURL, "fixtureplayer://"))
	if err != nil {
		t.Fatal(err)
	}
	// Native readers deliberately have no browser cookies or bearer credentials.
	*identity = identityResolverStub{err: httpapi.ErrUnauthenticated}
	for range 2 {
		descriptor := call("GET", descriptorURL.RequestURI(), "")
		if descriptor.Code != 200 {
			t.Fatalf("repeatable native descriptor: %d %s", descriptor.Code, descriptor.Body.String())
		}
		var body struct {
			Media     string
			NumericID float64 `json:"numericId"`
		}
		_ = json.Unmarshal(descriptor.Body.Bytes(), &body)
		// The plugin receives the scene's stable number, the DeoVR library's id.
		if body.NumericID < 1 {
			t.Fatalf("the plugin did not receive the scene number: %s", descriptor.Body.String())
		}
		mediaURL, err := url.Parse(body.Media)
		if err != nil {
			t.Fatal(err)
		}
		media := call("GET", mediaURL.RequestURI(), "")
		if media.Code != 206 || media.Body.String() != "2345" || media.Header().Get("Content-Range") != "bytes 2-5/10" {
			t.Fatalf("native seek: %d %s", media.Code, media.Body.String())
		}
		if media.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatal("grant response is cacheable")
		}
		head := call("HEAD", mediaURL.RequestURI(), "")
		if head.Code != 206 || head.Body.Len() != 0 {
			t.Fatalf("native HEAD: %d", head.Code)
		}
	}
	*identity = identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "other", Roles: []string{"user"}}}
	if owned := call("GET", "/api/v1/external-playback", ""); owned.Code != 200 || owned.Body.String() != "{\"items\":[]}\n" {
		t.Fatal("another viewer discovered revocation handles")
	}
	if revoked := call("DELETE", "/api/v1/external-playback/"+granted.ID, ""); revoked.Code != 404 {
		t.Fatalf("cross-user revoke: %d", revoked.Code)
	}
	*identity = identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalDeviceToken, Subject: "viewer", Scopes: []string{"catalog:read"}}}
	if handles := call("GET", "/api/v1/external-playback", ""); handles.Code != 403 {
		t.Fatalf("device subject collision discovered viewer grants: %d", handles.Code)
	}
	if revoked := call("DELETE", "/api/v1/external-playback/"+granted.ID, ""); revoked.Code != 403 {
		t.Fatalf("device subject collision revoked viewer grant: %d", revoked.Code)
	}
	*identity = identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"user"}}}
	if revoked := call("DELETE", "/api/v1/external-playback/"+granted.ID, ""); revoked.Code != 204 {
		t.Fatalf("owner revoke: %d %s", revoked.Code, revoked.Body.String())
	}
	if descriptor := call("GET", descriptorURL.RequestURI(), ""); descriptor.Code != 404 {
		t.Fatal("revoked grant remains live")
	}
	if _, err := registry.Disable(context.Background(), "org.example.fixture-player"); err != nil {
		t.Fatal(err)
	}
	if disabled := call("GET", "/api/v1/playback-targets", ""); disabled.Code != 200 || disabled.Body.String() != "{\"items\":[]}\n" {
		t.Fatal("disabled target visible")
	}
}

func TestExternalGrantsExpireAndDisableReenableDoesNotResurrectThem(t *testing.T) {
	now := time.Now()
	host := externalPlayerFixture(t, "", func(deps *httpapi.Dependencies, _ *storage.Database) {
		deps.ExternalPlayback.Now = func() time.Time { return now }
	})
	handler, registry, sceneID := host.handler, host.registry, host.sceneID
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(previous)
	launch := func() string {
		t.Helper()
		response := httptest.NewRecorder()
		handler.Routes().ServeHTTP(response, httptest.NewRequest("POST", "/api/v1/scenes/"+sceneID+"/external-playback", strings.NewReader(`{"targetId":"org.example.fixture-player"}`)))
		if response.Code != 201 {
			t.Fatalf("launch: %d %s", response.Code, response.Body.String())
		}
		var body struct{ LaunchURL string }
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		parsed, _ := url.Parse(strings.TrimPrefix(body.LaunchURL, "fixtureplayer://"))
		return parsed.RequestURI()
	}
	read := func(path string) int {
		response := httptest.NewRecorder()
		handler.Routes().ServeHTTP(response, httptest.NewRequest("GET", path, nil))
		return response.Code
	}
	expired := launch()
	now = now.Add(7 * time.Hour)
	if read(expired) != 404 {
		t.Fatal("expired capability was accepted")
	}
	disabled := launch()
	if _, err := registry.Disable(context.Background(), "org.example.fixture-player"); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Enable(context.Background(), "org.example.fixture-player"); err != nil {
		t.Fatal(err)
	}
	if read(disabled) != 404 {
		t.Fatal("disable/re-enable resurrected capability")
	}
	current := launch()
	restarted := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ExternalPlayback: httpapi.ExternalPlaybackOptions{PublicOrigin: "https://velvet.example"},
	})
	response := httptest.NewRecorder()
	restarted.Routes().ServeHTTP(response, httptest.NewRequest("GET", current, nil))
	if response.Code != 404 {
		t.Fatal("fresh process accepted old capability")
	}
	for _, path := range []string{expired, disabled, current} {
		token := strings.Split(path, "/")[4]
		if strings.Contains(logs.String(), token) {
			t.Fatal("capability leaked into access logs")
		}
	}
}

func TestExternalGrantDeniesChangedFilesAndRechecksProtocolPolicy(t *testing.T) {
	host := externalPlayerFixture(t, "", func(deps *httpapi.Dependencies, database *storage.Database) {
		deps.ClientPolicies = database
	})
	handler, sceneID, database := host.handler, host.sceneID, host.database
	call := func(method, path, body string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.Routes().ServeHTTP(response, httptest.NewRequest(method, path, strings.NewReader(body)))
		return response
	}
	launch := call("POST", "/api/v1/scenes/"+sceneID+"/external-playback", `{"targetId":"org.example.fixture-player"}`)
	if launch.Code != 201 {
		t.Fatalf("launch: %d %s", launch.Code, launch.Body.String())
	}
	var granted struct{ LaunchURL string }
	_ = json.Unmarshal(launch.Body.Bytes(), &granted)
	parsed, _ := url.Parse(strings.TrimPrefix(granted.LaunchURL, "fixtureplayer://"))
	mediaPath := strings.TrimSuffix(parsed.Path, "video.json") + "media.mp4"
	graph, err := database.GetCanonicalSceneGraph(context.Background(), sceneID)
	if err != nil {
		t.Fatal(err)
	}
	location, err := database.ResolveRenditionOriginal(context.Background(), sceneID, graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(location.SourceRoot, location.RelativePath), []byte("replaced-media"), 0600); err != nil {
		t.Fatal(err)
	}
	if result := call("GET", mediaPath, ""); result.Code != 404 {
		t.Fatalf("changed source delivered: %d", result.Code)
	}
	allowed := false
	if _, err := database.UpsertClientPolicyScope(context.Background(), "production", "device_class", "protocol", storage.ClientPolicyPatch{ExternalPlaybackAllowed: &allowed}, 0); err != nil {
		t.Fatal(err)
	}
	if result := call("GET", parsed.Path, ""); result.Code != 404 {
		t.Fatalf("disabled policy descriptor: %d", result.Code)
	}
	if result := call("POST", "/api/v1/scenes/"+sceneID+"/external-playback", `{"targetId":"org.example.fixture-player"}`); result.Code != 403 {
		t.Fatalf("disabled policy launch: %d %s", result.Code, result.Body.String())
	}
}

func TestExternalPlayerSupportsFlatStereoTheaterWithoutConversion(t *testing.T) {
	host := externalPlayerFixture(t, "side_by_side", nil)
	handler, sceneID := host.handler, host.sceneID
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest("POST", "/api/v1/scenes/"+sceneID+"/external-playback", strings.NewReader(`{"targetId":"org.example.fixture-player","xrMode":"immersive"}`)))
	if response.Code != 201 {
		t.Fatalf("native stereo theater failed: %d %s", response.Code, response.Body.String())
	}
}

type externalPlayerHost struct {
	handler  *httpapi.Handler
	registry *extensions.Registry
	sceneID  string
	database *storage.Database
	// identity is the caller the handler resolves; tests reassign it.
	identity *identityResolverStub
}

// externalPlayerFixture installs the fixture player. configure may adjust the
// handler bundle before it is built.
func externalPlayerFixture(t *testing.T, layout string, configure func(*httpapi.Dependencies, *storage.Database)) externalPlayerHost {
	t.Helper()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Fixture"})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "fixture.mp4"), []byte("0123456789"), 0600); err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID, Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: root, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	info, err := os.Stat(filepath.Join(root, "fixture.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("0123456789"))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID, RelativePath: "fixture.mp4", SHA256: hex.EncodeToString(digest[:]), Size: 10, ModifiedAt: info.ModTime(), ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatal(err)
	}
	stereoLayout, eyeOrder := "mono", "not_applicable"
	if layout != "" {
		stereoLayout, eyeOrder = layout, "left_first"
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{LibraryID: library.ID, Title: "Fixture scene", Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear", StereoLayout: stereoLayout, EyeOrder: eyeOrder, FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "1080p", Container: "mp4", VideoCodec: "h264", AudioCodec: "aac", Width: 1920, Height: 1080, DurationMS: 60000}}}}}}})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	identity := identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"admin"}}}
	deps := httpapi.Dependencies{
		Identity:         &identity,
		Audit:            acceptingAuditStore{},
		Scenes:           database,
		PlaybackSessions: database,
		Extensions:       registry,
		ExternalPlayback: httpapi.ExternalPlaybackOptions{PublicOrigin: "https://velvet.example"},
	}
	if configure != nil {
		configure(&deps, database)
	}
	handler := httpapi.NewTestHandler(t, deps)
	wasmPath := filepath.Join(t.TempDir(), "player.wasm")
	command := exec.Command("go", "build", "-o", wasmPath, "./testdata/external-player")
	command.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("WASI fixture: %v %s", err, output)
	}
	wasm, err := os.ReadFile(wasmPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest, _ := json.Marshal(extensions.Manifest{ID: "org.example.fixture-player", Name: "Fixture player", Version: "1.0.0", ContractRange: "v1", Executable: "player.wasm", Permissions: []extensions.Permission{extensions.PermissionTasksRun}, Tasks: []string{"external-player"}, Limits: extensions.Limits{TimeoutSeconds: 30, MaxConcurrentTasks: 2, MaxResponseBytes: 65536}})
	hash := sha256.New()
	_, _ = hash.Write(manifest)
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write(wasm)
	sum := hash.Sum(nil)
	pack := extensions.PackageEnvelope{Manifest: manifest, Executable: base64.StdEncoding.EncodeToString(wasm), Digest: hex.EncodeToString(sum)}
	body, _ := json.Marshal(map[string]any{"package": pack, "acknowledgeUnlistedSource": true})
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest("POST", "/api/v1/extensions", strings.NewReader(string(body))))
	if response.Code != 201 {
		t.Fatalf("install: %d %s", response.Code, response.Body.String())
	}
	var item extensions.Installation
	_ = json.Unmarshal(response.Body.Bytes(), &item)
	body, _ = json.Marshal(map[string]any{"digest": item.Digest, "permissions": []string{"tasks:run"}})
	response = httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest("POST", "/api/v1/extensions/org.example.fixture-player/activate", strings.NewReader(string(body))))
	if response.Code != 200 {
		t.Fatalf("activate: %d %s", response.Code, response.Body.String())
	}
	identity = identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"user"}}}
	return externalPlayerHost{handler: handler, registry: registry, sceneID: graph.Scene.ID, database: database, identity: &identity}
}

func TestExternalPlaybackLimitSaysWhenASlotFrees(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	host := externalPlayerFixture(t, "", func(deps *httpapi.Dependencies, _ *storage.Database) {
		deps.ExternalPlayback.Now = func() time.Time { return now }
	})
	launch := func() *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		host.handler.Routes().ServeHTTP(response, httptest.NewRequest("POST", "/api/v1/scenes/"+host.sceneID+"/external-playback",
			strings.NewReader(`{"targetId":"org.example.fixture-player"}`)))
		return response
	}
	first := launch()
	var granted struct{ ExpiresAt time.Time }
	if first.Code != 201 || json.Unmarshal(first.Body.Bytes(), &granted) != nil {
		t.Fatalf("first launch: %d %s", first.Code, first.Body.String())
	}
	now = now.Add(time.Minute)
	for range 3 {
		if response := launch(); response.Code != 201 {
			t.Fatalf("launch: %d %s", response.Code, response.Body.String())
		}
	}
	now = now.Add(time.Minute)
	refused := launch()
	want := strconv.Itoa(int(granted.ExpiresAt.Sub(now).Seconds()) + 1)
	if refused.Code != 429 || refused.Header().Get("Retry-After") != want ||
		!strings.Contains(refused.Body.String(), "external_playback_limit") {
		t.Fatalf("limit: %d %q (want %s) %s", refused.Code, refused.Header().Get("Retry-After"), want, refused.Body.String())
	}
}
