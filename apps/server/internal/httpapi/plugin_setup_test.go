package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/pluginsetup"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign/signtest"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// pluginSetupHandler serves first-run plugin setup over real storage and a
// real registry, with the official source serving user-data from memory.
func pluginSetupHandler(t *testing.T) (http.Handler, *extensions.Registry) {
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
	legacy, _ := signedExtensionPackage(t)
	body := sourcePackageVersion(t, legacy, "0.1.0")
	sum := sha256.Sum256(body)
	authority := signtest.New(t)
	authority.ServeSigned(t, fetcher, "http://127.0.0.1/official/0.1.0.vpkg", body)
	version := pluginIndexVersion("0.1.0", hex.EncodeToString(sum[:]))
	version["sigstoreBundle"] = "0.1.0.vpkg.sigstore.json"
	index := pluginIndex(version)
	plugin := index["plugins"].([]any)[0].(map[string]any)
	plugin["classification"], plugin["permissions"] = "recommended", []string{"user-data:store"}
	indexBody, _ := json.Marshal(index)
	authority.ServeSigned(t, fetcher, "http://127.0.0.1/official/index.json", indexBody)
	catalog := pluginsources.NewCatalog(pluginsources.CatalogConfig{
		Policy:        pluginsources.Config{OfficialURL: "http://127.0.0.1/official/index.json", AllowLoopbackHTTP: true},
		ServerVersion: "1.0.0", Sources: database, Fetcher: fetcher, Installer: registry,
		Signatures: authority.Verifier(t, pluginsign.OfficialIdentities...),
	})
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		BuildInfo: buildinfo.Info{Version: "1.0.0"}, Extensions: registry, PluginCatalog: catalog,
		PluginSetup: pluginsetup.New(pluginsetup.Config{Settings: database, Catalog: catalog, Plugins: registry}),
		Audit:       acceptingAuditStore{},
		Identity:    identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}},
	})
	return handler.Routes(), registry
}

func TestFirstRunPluginSetupInstallsAndEnablesTheConfirmedPlugins(t *testing.T) {
	handler, registry := pluginSetupHandler(t)
	pluginRequest(t, handler, "GET", "/api/v1/plugins/setup", "", 200, `{"state":"pending","offer":true}`)
	pluginRequest(t, handler, "GET", "/api/v1/plugins", "", 200, `"classification":"recommended"`)
	pluginRequest(t, handler, "POST", "/api/v1/plugins/setup/confirm", `{"selections":[
		{"sourceId":"official","extensionId":"app.velvetproject.user-data","version":"0.1.0","permissions":["user-data:store"],"sensitiveData":false},
		{"sourceId":"official","extensionId":"app.velvetproject.user-data","version":"0.1.0","permissions":[],"sensitiveData":false}]}`,
		400, "invalid_plugin_setup")
	pluginRequest(t, handler, "POST", "/api/v1/plugins/setup/confirm", `{}`, 400, "invalid_plugin_setup")
	pluginRequest(t, handler, "GET", "/api/v1/plugins/setup", "", 200, `"state":"pending"`)

	response := pluginRequest(t, handler, "POST", "/api/v1/plugins/setup/confirm", `{"selections":[
		{"sourceId":"official","extensionId":"app.velvetproject.user-data","version":"0.1.0","permissions":["user-data:store"],"sensitiveData":false},
		{"sourceId":"official","extensionId":"app.velvetproject.missing","version":"0.1.0","permissions":[],"sensitiveData":false}]}`, 200, "")
	var body struct {
		Status  pluginsetup.Status `json:"status"`
		Results []struct {
			ExtensionID string `json:"extensionId"`
			Outcome     string `json:"outcome"`
			State       string `json:"state"`
			Error       *struct {
				Code string `json:"code"`
			} `json:"error"`
		} `json:"results"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Status.State != pluginsetup.StateCompleted || body.Status.Offer || len(body.Results) != 2 ||
		body.Results[0].Outcome != "enabled" || body.Results[0].State != "enabled" || body.Results[0].Error != nil ||
		body.Results[1].Outcome != "failed" || body.Results[1].Error == nil ||
		body.Results[1].Error.Code != "plugin_version_not_found" {
		t.Fatalf("confirmation: %s", response.Body.String())
	}
	items, err := registry.List(context.Background())
	if err != nil || len(items) != 1 || items[0].State != extensions.StateEnabled {
		t.Fatalf("installed plugins: %#v %v", items, err)
	}
	pluginRequest(t, handler, "POST", "/api/v1/plugins/setup/confirm", `{"selections":[]}`, 409, "plugin_setup_finished")
	pluginRequest(t, handler, "POST", "/api/v1/plugins/setup/skip", "", 200, `{"state":"completed","offer":false}`)
}

func TestFirstRunPluginSetupSkipIsRecorded(t *testing.T) {
	handler, registry := pluginSetupHandler(t)
	pluginRequest(t, handler, "POST", "/api/v1/plugins/setup/skip", "", 200, `{"state":"skipped","offer":false}`)
	pluginRequest(t, handler, "GET", "/api/v1/plugins/setup", "", 200, `{"state":"skipped","offer":false}`)
	pluginRequest(t, handler, "POST", "/api/v1/plugins/setup/confirm", `{"selections":[
		{"sourceId":"official","extensionId":"app.velvetproject.user-data","version":"0.1.0","permissions":["user-data:store"],"sensitiveData":false}]}`,
		409, "plugin_setup_finished")
	if items, err := registry.List(context.Background()); err != nil || len(items) != 0 {
		t.Fatalf("skip installed plugins: %#v %v", items, err)
	}
}

func TestFirstRunPluginSetupNeedsAnExtensionHost(t *testing.T) {
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Audit:    acceptingAuditStore{},
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}},
	}).Routes()
	for _, request := range [][2]string{{"GET", "/api/v1/plugins/setup"}, {"POST", "/api/v1/plugins/setup/skip"}} {
		pluginRequest(t, handler, request[0], request[1], "", 503, "extensions_unavailable")
	}
}

func TestFirstRunPluginSetupIsAdministratorOnly(t *testing.T) {
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"}}},
	}).Routes()
	for _, path := range []string{"/api/v1/plugins/setup/skip", "/api/v1/plugins/setup/confirm"} {
		response := pluginRequest(t, handler, "POST", path, `{"selections":[]}`, 403, "")
		if strings.Contains(response.Body.String(), "pending") {
			t.Fatalf("reader saw setup state: %s", response.Body.String())
		}
	}
}
