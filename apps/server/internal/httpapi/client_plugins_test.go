package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle/clientbundletest"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
)

const clientHubID = "app.velvetproject.webxr-hub"

var clientOfficial = extensions.OfficialOrigin("official",
	"https://github.com/Velvet-Project/velvet-plugins/.github/workflows/release.yml@refs/tags/v0.1.0")

func clientPluginUserRoutes(t *testing.T, registry *extensions.Registry, identity identityResolverStub) http.Handler {
	t.Helper()
	return httpapi.NewTestHandler(t, httpapi.Dependencies{Extensions: registry, Audit: acceptingAuditStore{}, Identity: identity}).Routes()
}

func clientPluginGet(routes http.Handler, path string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("Velvet-API-Version", "v1")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	return response
}

func clientPluginAdminPost(routes http.Handler, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, nil)
	request.Header.Set("Velvet-API-Version", "v1")
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	return response
}

func installClientHub(t *testing.T, registry *extensions.Registry, id string, options clientbundletest.Options) extensions.Installation {
	t.Helper()
	manifest, bundle, digest, err := extensions.VerifyPackage(clientbundletest.Package(t, id, "0.1.0", clientbundletest.Bundle(t, options)))
	if err != nil {
		t.Fatal(err)
	}
	item, err := registry.Install(context.Background(), clientOfficial, manifest, bundle, digest)
	if err != nil {
		t.Fatal(err)
	}
	return item
}

func TestClientPluginUploadIsRefused(t *testing.T) {
	routes, _ := uploadHandler(t)
	payload := clientbundletest.Package(t, "example.hub", "0.1.0", clientbundletest.Bundle(t, clientbundletest.Options{}))
	for _, call := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/extensions"}, {http.MethodPut, "/api/v1/extensions/example.hub"},
	} {
		response := uploadPackage(t, routes, call.method, call.path, payload, true)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "client_plugin_official_only") {
			t.Fatalf("%s upload: %d %s", call.method, response.Code, response.Body.String())
		}
	}
}

func TestClientPluginListAndFiles(t *testing.T) {
	_, registry := uploadHandler(t)
	user := clientPluginUserRoutes(t, registry, identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user", Roles: []string{"user"}}})

	empty := clientPluginGet(user, "/api/v1/client-plugins", nil)
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != `{"items":[]}` ||
		empty.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("empty list: %d %q %q", empty.Code, empty.Body.String(), empty.Header().Get("Cache-Control"))
	}

	item := installClientHub(t, registry, clientHubID, clientbundletest.Options{})
	if _, err := registry.Approve(context.Background(), clientHubID, item.Digest, nil); err != nil {
		t.Fatal(err)
	}
	listed := clientPluginGet(user, "/api/v1/client-plugins", nil)
	var list struct {
		Items []struct {
			ID, Name, Version, Digest, Contract, Slug, APIVersion, Entry string
			Files                                                        []struct {
				Path, SHA256, ContentType string
				Size                      int64
			}
		}
	}
	if listed.Code != http.StatusOK {
		t.Fatalf("list: %d %s", listed.Code, listed.Body.String())
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("list body: %v %s", err, listed.Body.String())
	}
	got := list.Items[0]
	if got.ID != clientHubID || got.Name == "" || got.Version != "0.1.0" || got.Digest != item.Digest ||
		got.Contract != "webxr-player-v1" || got.Slug != "vr-hub" || got.APIVersion != "v1" || got.Entry != "index.html" ||
		len(got.Files) != 2 {
		t.Fatalf("item: %+v", got)
	}
	sum := sha256.Sum256([]byte(`export {};`))
	appHash := hex.EncodeToString(sum[:])
	for _, file := range got.Files {
		if file.Path == "" || file.SHA256 == "" || file.ContentType == "" || file.Size == 0 {
			t.Fatalf("file: %+v", file)
		}
	}

	path := "/api/v1/client-plugins/" + clientHubID + "/files/" + appHash
	file := clientPluginGet(user, path, nil)
	if file.Code != http.StatusOK || file.Body.String() != `export {};` ||
		file.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || file.Header().Get("Content-Length") != "10" ||
		file.Header().Get("ETag") != `"`+appHash+`"` ||
		file.Header().Get("Cache-Control") != "private, max-age=31536000, immutable" {
		t.Fatalf("file: %d %q %v", file.Code, file.Body.String(), file.Header())
	}
	cached := clientPluginGet(user, path, map[string]string{"If-None-Match": `"` + appHash + `"`})
	if cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
		t.Fatalf("conditional: %d %q", cached.Code, cached.Body.String())
	}
	for _, hash := range []string{strings.Repeat("0", 64), "abc"} {
		miss := clientPluginGet(user, "/api/v1/client-plugins/"+clientHubID+"/files/"+hash, nil)
		if miss.Code != http.StatusNotFound || !strings.Contains(miss.Body.String(), "client_plugin_file_not_found") {
			t.Fatalf("miss %s: %d %s", hash, miss.Code, miss.Body.String())
		}
	}

	if _, err := registry.Disable(context.Background(), clientHubID); err != nil {
		t.Fatal(err)
	}
	if disabled := clientPluginGet(user, "/api/v1/client-plugins", nil); disabled.Code != http.StatusOK ||
		strings.TrimSpace(disabled.Body.String()) != `{"items":[]}` {
		t.Fatalf("disabled list: %d %s", disabled.Code, disabled.Body.String())
	}
	if gone := clientPluginGet(user, path, nil); gone.Code != http.StatusNotFound {
		t.Fatalf("disabled file: %d", gone.Code)
	}
}

func TestClientPluginListRequiresSignIn(t *testing.T) {
	_, registry := uploadHandler(t)
	anonymous := clientPluginUserRoutes(t, registry, identityResolverStub{err: httpapi.ErrUnauthenticated})
	if response := clientPluginGet(anonymous, "/api/v1/client-plugins", nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d %s", response.Code, response.Body.String())
	}
}

func TestClientPluginFileRequiresSignIn(t *testing.T) {
	_, registry := uploadHandler(t)
	anonymous := clientPluginUserRoutes(t, registry, identityResolverStub{err: httpapi.ErrUnauthenticated})
	path := "/api/v1/client-plugins/" + clientHubID + "/files/" + strings.Repeat("0", 64)
	if response := clientPluginGet(anonymous, path, nil); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d %s", response.Code, response.Body.String())
	}
}

func TestClientPluginEnableReportsSlugClash(t *testing.T) {
	admin, registry := uploadHandler(t)
	const twoID = "app.velvetproject.webxr-hub-two"
	first := installClientHub(t, registry, clientHubID, clientbundletest.Options{})
	second := installClientHub(t, registry, twoID, clientbundletest.Options{Slug: "vr-hub"})
	ctx := context.Background()
	if _, err := registry.Approve(ctx, twoID, second.Digest, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Disable(ctx, twoID); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, clientHubID, first.Digest, nil); err != nil {
		t.Fatal(err)
	}
	response := clientPluginAdminPost(admin, "/api/v1/extensions/"+twoID+"/enable")
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "client_plugin_slug_taken") {
		t.Fatalf("enable clash: %d %s", response.Code, response.Body.String())
	}
}
