package httpapi_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// pluginStatusFailingSetupStub reports readiness for some plugins, nothing
// for others, and fails the lookup for one.
type pluginStatusFailingSetupStub struct {
	metadataSetupServiceStub
	ready     map[string]extensions.MetadataProviderPlugin
	failingID string
	asked     []string
}

func (service *pluginStatusFailingSetupStub) PluginStatus(_ context.Context,
	provider storage.MetadataProvider) (*extensions.MetadataProviderPlugin, error) {
	service.asked = append(service.asked, provider.Key)
	if provider.PluginID == service.failingID {
		return nil, errors.New("extension host unavailable")
	}
	if status, ok := service.ready[provider.PluginID]; ok {
		return &status, nil
	}
	return nil, nil
}

// TestMetadataProviderResponsesCarryAttributionAndPluginReadiness pins the
// provider response's attribution and plugin readiness: TMDB-backed
// providers carry the TMDB notice and every other provider names itself; a
// plugin-backed provider reports its plugin, and a failed or empty readiness
// lookup reports it as not installed; built-in adapters report no plugin and
// are never looked up.
func TestMetadataProviderResponsesCarryAttributionAndPluginReadiness(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	accepted := time.Now().UTC()
	create := func(key, name, adapter, pluginID string) {
		t.Helper()
		params := storage.CreateMetadataProviderParams{
			LibraryID: library.ID, Key: key, Name: name, Version: "1", Adapter: adapter, PluginID: pluginID,
			Endpoint: "https://" + key + ".example.org", AllowedFields: []string{"external_alias", "name"}}
		if pluginID == storage.MetadataTMDBPluginID {
			params.ContentProfile, params.TermsAcceptedAt = storage.MetadataContentProfileGeneral, &accepted
		}
		if _, err := database.CreateMetadataProvider(context.Background(), params); err != nil {
			t.Fatalf("create %s: %v", key, err)
		}
	}
	plugin := storage.MetadataProviderAdapterPlugin
	create("tmdb", "The Movie Database", plugin, storage.MetadataTMDBPluginID)
	create("stashdb", "StashDB", plugin, storage.MetadataStashBoxPluginID)
	create("broken", "Broken Host", plugin, "app.velvetproject.metadata.broken")
	create("silent", "Silent Host", plugin, "app.velvetproject.metadata.silent")
	create("custom", "Custom Feed", storage.MetadataProviderAdapterCustomJSON, "")

	setup := &pluginStatusFailingSetupStub{failingID: "app.velvetproject.metadata.broken",
		ready: map[string]extensions.MetadataProviderPlugin{
			storage.MetadataTMDBPluginID: {ID: storage.MetadataTMDBPluginID, Version: "2.1.0",
				State: extensions.MetadataPluginReady, Contracts: []string{extensions.MetadataProviderContract}},
			storage.MetadataStashBoxPluginID: {ID: storage.MetadataStashBoxPluginID, Version: "0.4.0",
				State: extensions.MetadataPluginReady, ProviderEndpointHosts: true,
				Contracts: []string{extensions.MetadataProviderContract, extensions.MetadataProviderContractV2}},
		}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "metadata-admin", Roles: []string{"admin"},
		}},
		Audit: database, Metadata: database, MetadataSetup: setup, Entities: database,
	})
	listed := performJSONRequest(t, handler.Routes(), "GET",
		"/api/v1/libraries/"+library.ID+"/metadata/providers", nil, 200)

	type shape struct {
		attribution string
		pluginID    any
		plugin      any
	}
	got := map[string]shape{}
	for _, item := range listed["items"].([]any) {
		provider := item.(map[string]any)
		got[provider["key"].(string)] = shape{attribution: provider["attribution"].(string),
			pluginID: provider["pluginId"], plugin: provider["plugin"]}
	}
	notInstalled := func(id string) map[string]any {
		return map[string]any{"id": id, "state": "not_installed", "version": nil, "contracts": []any{},
			"providerEndpointHosts": false}
	}
	want := map[string]shape{
		"tmdb": {attribution: "This product uses the TMDB API but is not endorsed or certified by TMDB.",
			pluginID: storage.MetadataTMDBPluginID,
			plugin: map[string]any{"id": storage.MetadataTMDBPluginID, "state": "ready", "version": "2.1.0",
				"contracts": []any{extensions.MetadataProviderContract}, "providerEndpointHosts": false}},
		"stashdb": {attribution: "Metadata supplied by StashDB.", pluginID: storage.MetadataStashBoxPluginID,
			plugin: map[string]any{"id": storage.MetadataStashBoxPluginID, "state": "ready", "version": "0.4.0",
				"contracts":             []any{extensions.MetadataProviderContract, extensions.MetadataProviderContractV2},
				"providerEndpointHosts": true}},
		"broken": {attribution: "Metadata supplied by Broken Host.", pluginID: "app.velvetproject.metadata.broken",
			plugin: notInstalled("app.velvetproject.metadata.broken")},
		"silent": {attribution: "Metadata supplied by Silent Host.", pluginID: "app.velvetproject.metadata.silent",
			plugin: notInstalled("app.velvetproject.metadata.silent")},
		"custom": {attribution: "Metadata supplied by Custom Feed.", pluginID: nil, plugin: nil},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("provider responses:\n got %#v\nwant %#v", got, want)
	}
	for _, key := range setup.asked {
		if key == "custom" {
			t.Fatalf("a built-in adapter's plugin readiness was looked up: %v", setup.asked)
		}
	}
}
