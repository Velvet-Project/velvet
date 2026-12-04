package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign/signtest"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// pluginSourceHandler serves the plugin catalog over HTTP with sources held
// in memory: no sockets and no environment.
func pluginSourceHandler(t *testing.T, allowLoopbackHTTP bool) (http.Handler, *pluginsources.MemoryFetcher) {
	t.Helper()
	return pluginSourceHandlerWithPolicy(t, pluginsources.Config{OfficialURL: pluginsources.DefaultOfficialURL,
		AllowLoopbackHTTP: allowLoopbackHTTP})
}

func pluginSourceHandlerWithPolicy(t *testing.T, policy pluginsources.Config) (http.Handler, *pluginsources.MemoryFetcher) {
	t.Helper()
	database, err := storage.Open(context.Background(), storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fetcher := pluginsources.NewMemoryFetcher()
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		BuildInfo:  buildinfo.Info{Version: "1.0.0"},
		Libraries:  database,
		Extensions: registry,
		PluginCatalog: pluginsources.NewCatalog(pluginsources.CatalogConfig{
			Policy: policy, ServerVersion: "1.0.0", Sources: database, Fetcher: fetcher, Installer: registry,
			Signatures: signtest.New(t).Verifier(t, pluginsign.OfficialIdentities...),
		}),
		Audit:    acceptingAuditStore{},
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}},
	})
	return handler.Routes(), fetcher
}

func pluginRequest(t *testing.T, handler http.Handler, method, path, body string, status int, code string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != status || (code != "" && !strings.Contains(response.Body.String(), code)) {
		t.Fatalf("%s %s: %d %s", method, path, response.Code, response.Body.String())
	}
	return response
}

func TestOfficialPluginSourceCannotBeDeletedOrDisabled(t *testing.T) {
	handler, _ := pluginSourceHandler(t, true)
	response := pluginRequest(t, handler, "GET", "/api/v1/plugin-sources", "", 200, "")
	var result struct {
		Items []struct {
			ID       string `json:"id"`
			Official bool   `json:"official"`
			Enabled  bool   `json:"enabled"`
			URL      string `json:"url"`
		} `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || !result.Items[0].Official || !result.Items[0].Enabled || result.Items[0].URL != "https://github.com/Velvet-Project/velvet-plugin-releases/releases/latest/download/index.json" {
		t.Fatalf("official source missing: %s", response.Body.String())
	}
	path := "/api/v1/plugin-sources/" + result.Items[0].ID
	pluginRequest(t, handler, "DELETE", path, "", 409, "plugin_official_source_required")
	pluginRequest(t, handler, "PATCH", path, `{"enabled":false}`, 409, "plugin_official_source_required")
	pluginRequest(t, handler, "GET", "/api/v1/plugin-sources", "", 200, `"enabled":true`)
}

func TestCatalogFailureIdentifiesSourceToDisable(t *testing.T) {
	handler, _ := pluginSourceHandler(t, true)
	response := pluginRequest(t, handler, "GET", "/api/v1/plugins", "", 503, "plugin_source_failed")
	var body struct {
		Error struct {
			Details struct {
				SourceID string `json:"sourceId"`
			} `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error.Details.SourceID != "official" {
		t.Fatalf("missing failed source: %s", response.Body.String())
	}
}

func TestBundledPluginsStayAvailableWhenRemoteSourcesFail(t *testing.T) {
	dir := t.TempDir()
	legacy, _ := signedExtensionPackage(t)
	payload := sourcePackageVersion(t, legacy, "0.1.0")
	checksum := sha256.Sum256(payload)
	version := pluginIndexVersion("0.1.0", hex.EncodeToString(checksum[:]))
	version["url"] = "user-data-0.1.0.vpkg"
	index := pluginIndex(version)
	index["plugins"].([]any)[0].(map[string]any)["classification"] = "recommended"
	body, _ := json.Marshal(index)
	for name, bytes := range map[string][]byte{"index.json": body, "user-data-0.1.0.vpkg": payload} {
		if err := os.WriteFile(filepath.Join(dir, name), bytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	handler, _ := pluginSourceHandlerWithPolicy(t, pluginsources.Config{OfficialURL: pluginsources.DefaultOfficialURL, BundledDir: dir})
	response := pluginRequest(t, handler, "GET", "/api/v1/plugins", "", 200, `"failedSources":["official"]`)
	if !strings.Contains(response.Body.String(), `"sourceId":"bundled"`) ||
		!strings.Contains(response.Body.String(), `"classification":"recommended"`) {
		t.Fatalf("bundled plugin missing from a partial catalog: %s", response.Body.String())
	}
	pluginRequest(t, handler, "GET", "/api/v1/plugin-sources", "", 200, `"bundled":true`)
	pluginRequest(t, handler, "PATCH", "/api/v1/plugin-sources/bundled", `{"enabled":false}`, 409, "plugin_bundled_source_read_only")
	pluginRequest(t, handler, "DELETE", "/api/v1/plugin-sources/bundled", "", 409, "plugin_bundled_source_read_only")
	install, _ := json.Marshal(map[string]string{"sourceId": "bundled", "extensionId": "app.velvetproject.user-data", "version": "0.1.0"})
	pluginRequest(t, handler, "POST", "/api/v1/plugins/install", string(install), 201, `"state":"awaiting_review"`)
}

func TestPluginSourcesRejectInsecureAndPrivateAddresses(t *testing.T) {
	handler, _ := pluginSourceHandler(t, false)
	for _, url := range []string{"http://example.com/index.json", "http://127.0.0.1/index.json", "https://127.0.0.1/index.json", "https://10.0.0.1/index.json", "https://169.254.169.254/index.json", "https://[::1]/index.json", "https://[fc00::1]/index.json", "https://user:secret@example.com/index.json"} {
		t.Run(url, func(t *testing.T) {
			body, _ := json.Marshal(map[string]string{"name": "Invalid", "url": url})
			pluginRequest(t, handler, "POST", "/api/v1/plugin-sources", string(body), 400, "invalid_plugin_source")
		})
	}
}

func TestPluginSourceOperationsNegotiateAPIVersion(t *testing.T) {
	handler, _ := pluginSourceHandler(t, true)
	request := httptest.NewRequest("GET", "/api/v1/plugin-sources", nil)
	request.Header.Set("Velvet-API-Version", "v999")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusUpgradeRequired {
		t.Fatalf("unsupported API version: %d %s", response.Code, response.Body.String())
	}
}

func pluginIndex(versions ...map[string]any) map[string]any {
	return pluginIndexFor("app.velvetproject.user-data", versions...)
}

func pluginIndexFor(id string, versions ...map[string]any) map[string]any {
	return map[string]any{"schemaVersion": "1", "name": "Test", "plugins": []any{map[string]any{"id": id,
		"name": "User data", "description": "Test", "versions": versions}}}
}

func pluginIndexVersion(version, checksum string) map[string]any {
	return map[string]any{"version": version, "minServerVersion": "0.9.0", "url": version + ".vpkg", "sha256": checksum,
		"releasedAt": "2026-10-06T00:00:00Z", "changelog": "Test"}
}

func serveJSON(t *testing.T, fetcher *pluginsources.MemoryFetcher, url string, value any) {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	fetcher.Serve(url, body)
}

func addPluginSource(t *testing.T, handler http.Handler, name, url string) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"name": name, "url": url})
	response := pluginRequest(t, handler, "POST", "/api/v1/plugin-sources", string(body), 201, "")
	var source struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &source); err != nil {
		t.Fatal(err)
	}
	return source.ID
}

func TestSourcePluginChecksumMismatchPreventsStaging(t *testing.T) {
	handler, fetcher := pluginSourceHandler(t, true)
	payload, _ := signedExtensionPackage(t)
	fetcher.Serve("http://127.0.0.1/test/0.1.0.vpkg", payload)
	serveJSON(t, fetcher, "http://127.0.0.1/test/index.json", pluginIndex(pluginIndexVersion("0.1.0", strings.Repeat("0", 64))))
	sourceID := addPluginSource(t, handler, "Test", "http://127.0.0.1/test/index.json")
	body, _ := json.Marshal(map[string]string{"sourceId": sourceID, "extensionId": "app.velvetproject.user-data", "version": "0.1.0"})
	pluginRequest(t, handler, "POST", "/api/v1/plugins/install", string(body), 400, "plugin_checksum_mismatch")
	pluginRequest(t, handler, "GET", "/api/v1/extensions", "", 200, `"items":[]`)
}

func TestPluginInstallTranslatesCatalogOutcomes(t *testing.T) {
	handler, fetcher := pluginSourceHandler(t, true)
	legacy, _ := signedExtensionPackageWithID(t, uploadedExtensionID)
	packages := map[string][]byte{"0.1.0": sourcePackageVersion(t, legacy, "0.1.0"), "0.2.0": sourcePackageVersion(t, legacy, "0.2.0")}
	versions := []map[string]any{}
	for _, version := range []string{"0.1.0", "0.2.0"} {
		checksum := sha256.Sum256(packages[version])
		fetcher.Serve("http://127.0.0.1/one/"+version+".vpkg", packages[version])
		versions = append(versions, pluginIndexVersion(version, hex.EncodeToString(checksum[:])))
	}
	incompatible := pluginIndexVersion("0.3.0", strings.Repeat("0", 64))
	incompatible["minServerVersion"] = "2.0.0"
	serveJSON(t, fetcher, "http://127.0.0.1/one/index.json", pluginIndexFor(uploadedExtensionID, append(versions, incompatible)...))
	serveJSON(t, fetcher, pluginsources.DefaultOfficialURL, map[string]any{"schemaVersion": "1", "name": "Velvet Project", "plugins": []any{}})
	sourceID := addPluginSource(t, handler, "one", "http://127.0.0.1/one/index.json")
	install := func(source, version string, status int, code string) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"sourceId": source, "extensionId": uploadedExtensionID, "version": version})
		pluginRequest(t, handler, "POST", "/api/v1/plugins/install", string(body), status, code)
	}
	install(" ", "0.1.0", 400, "plugin_source_required")
	install(sourceID, "", 400, "invalid_extension")
	install(sourceID, "9.9.9", 404, "plugin_version_not_found")
	install(sourceID, "0.3.0", 400, "plugin_server_version_incompatible")
	install(sourceID, "0.1.0", 201, `"state":"awaiting_review"`)
	install(sourceID, "0.2.0", 201, `"state":"awaiting_review"`)
	response := pluginRequest(t, handler, "GET", "/api/v1/plugins", "", 200, `"installedVersion":"0.2.0"`)
	if !strings.Contains(response.Body.String(), `"sourceId":"`+sourceID+`"`) {
		t.Fatalf("catalog lacks its source: %s", response.Body.String())
	}
	pluginRequest(t, handler, "PATCH", "/api/v1/plugin-sources/"+sourceID, `{"enabled":false}`, 200, "")
	install(sourceID, "0.2.0", 404, "plugin_source_not_found")
	pluginRequest(t, handler, "DELETE", "/api/v1/plugin-sources/"+sourceID, "", 204, "")
}

func sourcePackageVersion(t *testing.T, packageBytes []byte, version string) []byte {
	t.Helper()
	var envelope struct {
		Manifest   json.RawMessage `json:"manifest"`
		Executable string          `json:"executable"`
		Digest     string          `json:"digest"`
	}
	if err := json.Unmarshal(packageBytes, &envelope); err != nil {
		t.Fatal(err)
	}
	var manifest extensions.Manifest
	if err := json.Unmarshal(envelope.Manifest, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest.Version = version
	envelope.Manifest, _ = json.Marshal(manifest)
	executable, err := base64.StdEncoding.DecodeString(envelope.Executable)
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	hash.Write(envelope.Manifest)
	hash.Write([]byte{0})
	hash.Write(executable)
	envelope.Digest = hex.EncodeToString(hash.Sum(nil))
	bytes, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return bytes
}

func TestUnsignedOfficialReleasesAreListedButRefused(t *testing.T) {
	handler, fetcher := pluginSourceHandler(t, true)
	legacy, _ := signedExtensionPackage(t)
	body := sourcePackageVersion(t, legacy, "0.1.0")
	sum := sha256.Sum256(body)
	fetcher.Serve("https://github.com/Velvet-Project/velvet-plugin-releases/releases/latest/download/0.1.0.vpkg", body)
	serveJSON(t, fetcher, pluginsources.DefaultOfficialURL, pluginIndex(pluginIndexVersion("0.1.0", hex.EncodeToString(sum[:]))))
	pluginRequest(t, handler, "GET", "/api/v1/plugins", "", 200, `"signature":{"status":"unsigned"}`)
	pluginRequest(t, handler, "POST", "/api/v1/plugins/install",
		`{"sourceId":"official","extensionId":"app.velvetproject.user-data","version":"0.1.0"}`, 400, "plugin_signature_missing")
	pluginRequest(t, handler, "GET", "/api/v1/extensions", "", 200, `"items":[]`)
}

// A community source listing a newer app.velvetproject.user-data is neither offered
// as an update to the bundled installation nor installable over it.
func TestThirdPartySourceCannotUpdateAFirstPartyPlugin(t *testing.T) {
	dir := t.TempDir()
	legacy, _ := signedExtensionPackage(t)
	bundled := sourcePackageVersion(t, legacy, "0.1.0")
	checksum := sha256.Sum256(bundled)
	version := pluginIndexVersion("0.1.0", hex.EncodeToString(checksum[:]))
	version["url"] = "user-data-0.1.0.vpkg"
	body, _ := json.Marshal(pluginIndex(version))
	for name, bytes := range map[string][]byte{"index.json": body, "user-data-0.1.0.vpkg": bundled} {
		if err := os.WriteFile(filepath.Join(dir, name), bytes, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	handler, fetcher := pluginSourceHandlerWithPolicy(t, pluginsources.Config{OfficialURL: pluginsources.DefaultOfficialURL,
		BundledDir: dir, AllowLoopbackHTTP: true})
	serveJSON(t, fetcher, pluginsources.DefaultOfficialURL, map[string]any{"schemaVersion": "1", "name": "Velvet Project", "plugins": []any{}})
	takeover := sourcePackageVersion(t, legacy, "9.0.0")
	takeoverSum := sha256.Sum256(takeover)
	fetcher.Serve("http://127.0.0.1/community/9.0.0.vpkg", takeover)
	serveJSON(t, fetcher, "http://127.0.0.1/community/index.json", pluginIndex(pluginIndexVersion("9.0.0", hex.EncodeToString(takeoverSum[:]))))
	sourceID := addPluginSource(t, handler, "Community", "http://127.0.0.1/community/index.json")
	install, _ := json.Marshal(map[string]string{"sourceId": "bundled", "extensionId": "app.velvetproject.user-data", "version": "0.1.0"})
	pluginRequest(t, handler, "POST", "/api/v1/plugins/install", string(install), 201, `"kind":"bundled"`)
	response := pluginRequest(t, handler, "GET", "/api/v1/plugins", "", 200, "")
	var catalog struct {
		Items []struct {
			SourceID        string `json:"sourceId"`
			UpdateAvailable bool   `json:"updateAvailable"`
		} `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	for _, item := range catalog.Items {
		if item.SourceID == sourceID && item.UpdateAvailable {
			t.Fatalf("a third-party version is offered as an update: %s", response.Body.String())
		}
	}
	takeoverRequest, _ := json.Marshal(map[string]string{"sourceId": sourceID, "extensionId": "app.velvetproject.user-data", "version": "9.0.0"})
	pluginRequest(t, handler, "POST", "/api/v1/plugins/install", string(takeoverRequest), 403, "extension_reserved_id")
	pluginRequest(t, handler, "GET", "/api/v1/extensions", "", 200, `"version":"0.1.0"`)
}
