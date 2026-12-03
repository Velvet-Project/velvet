package httpapi_test

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/localmetadata"
)

type localNFOParser struct {
	enabled bool
	sawXML  bool
}

func (p *localNFOParser) List(context.Context) ([]extensions.Installation, error) {
	state := extensions.StateDisabled
	if p.enabled {
		state = extensions.StateEnabled
	}
	return []extensions.Installation{{State: state, Manifest: extensions.Manifest{ID: localmetadata.PluginID, Version: "0.1.0", Resources: []string{"local-metadata"}, ResourceContracts: map[string][]string{"local-metadata": {"local-metadata.v1"}}}}}, nil
}
func (p *localNFOParser) InvokeCapability(_ context.Context, _, _, _ string, in extensions.Invocation) (extensions.Response, error) {
	var input struct {
		XML string `json:"xml"`
	}
	_ = json.Unmarshal(in.Payload, &input)
	p.sawXML = input.XML == `<movie><title>Local title</title><plot>Local synopsis.</plot><premiered>2026-10-01</premiered></movie>`
	return extensions.Response{OK: true, Payload: json.RawMessage(`{"contract":"local-metadata.v1","claims":[{"field":"title","value":"Local title"},{"field":"description","value":"Local synopsis."},{"field":"release_date","value":"2026-10-01"}],"poster":"poster.png"}`)}, nil
}
func TestLocalNFOImportPreviewsBeforeApplyingAndPreservesAcceptedDataWhenDisabled(t *testing.T) {
	db, lib, scene := createHTTPCatalogFixture(t)
	ctx := context.Background()
	files, _ := db.ListSceneFileLocations(ctx, scene.ID)
	source, _ := db.GetLibrarySource(ctx, files[0].SourceID)
	if err := os.WriteFile(filepath.Join(source.Locator, "scene.nfo"), []byte(`<movie><title>Local title</title><plot>Local synopsis.</plot><premiered>2026-10-01</premiered></movie>`), 0600); err != nil {
		t.Fatal(err)
	}
	png, _ := hex.DecodeString("89504e470d0a1a0a0000000d49484452000000010000000108060000001f15c4890000000d4944415408d763f8cfc0f01f00050001ff89993d1d0000000049454e44ae426082")
	if err := os.WriteFile(filepath.Join(source.Locator, "poster.png"), png, 0600); err != nil {
		t.Fatal(err)
	}
	parser := &localNFOParser{enabled: true}
	var plugins localmetadata.Plugins = parser
	if wasmPath := os.Getenv("VELVET_NFO_TEST_WASM"); wasmPath != "" {
		registry, err := extensions.NewRegistry(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		wasm, err := os.ReadFile(wasmPath)
		if err != nil {
			t.Fatal(err)
		}
		manifest := extensions.Manifest{ID: localmetadata.PluginID, Name: "Local NFO Metadata", Version: "0.1.0", ContractRange: "v1", Executable: "metadata-local-nfo.wasm", Permissions: []extensions.Permission{extensions.PermissionResourcesWrite}, Resources: []string{"local-metadata"}, ResourceContracts: map[string][]string{"local-metadata": {"local-metadata.v1"}}, Limits: extensions.Limits{TimeoutSeconds: 30, MaxConcurrentTasks: 1, MaxResponseBytes: 65536}}
		digest := hex.EncodeToString(make([]byte, 32))
		if _, err = registry.Install(ctx, extensions.BundledOrigin(), manifest, wasm, digest); err != nil {
			t.Fatal(err)
		}
		if _, _, err = registry.Activate(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
			t.Fatal(err)
		}
		if _, err = registry.CompleteActivation(ctx, manifest.ID); err != nil {
			t.Fatal(err)
		}
		plugins = registry
	}
	jobs, _ := jobservice.New(db)
	jobs.SetGeneratedAssetRunner(instantGeneratedAssetRunner{database: db})
	t.Cleanup(func() { _ = jobs.Close() })
	svc := localmetadata.New(db, plugins, jobs, t.TempDir())
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "nfo-admin", Roles: []string{"admin"}}}, Audit: db, Scenes: db, LocalMetadata: svc})
	routes := handler.Routes()
	target := "/api/v1/libraries/" + lib.ID + "/scenes/" + scene.ID + "/local-metadata"
	preview := performJSONRequest(t, routes, http.MethodPost, target, map[string]any{}, http.StatusOK)
	graph, _ := db.GetCanonicalSceneGraph(ctx, scene.ID)
	if graph.Scene.Title != "HTTP scene" || preview["applied"] != false || preview["posterAvailable"] != true {
		t.Fatalf("preview mutated data or lost poster: %#v", preview)
	}
	digest := preview["digest"].(string)
	performJSONRequest(t, routes, http.MethodPost, target, map[string]any{"apply": true, "expectedDigest": "stale"}, http.StatusConflict)
	applied := performJSONRequest(t, routes, http.MethodPost, target, map[string]any{"apply": true, "expectedDigest": digest}, http.StatusOK)
	graph, _ = db.GetCanonicalSceneGraph(ctx, scene.ID)
	if graph.Scene.Title != "Local title" || graph.Scene.Description != "Local synopsis." || graph.Scene.ReleaseDate != "2026-10-01" || applied["applied"] != true || applied["posterQueued"] != true {
		t.Fatalf("import failed: %#v title=%s", applied, graph.Scene.Title)
	}
	performJSONRequest(t, routes, http.MethodPatch, "/api/v1/scenes/"+scene.ID, map[string]any{"title": "Manual title"}, http.StatusOK)
	performJSONRequest(t, routes, http.MethodPost, target, map[string]any{"apply": true, "expectedDigest": digest}, http.StatusOK)
	graph, _ = db.GetCanonicalSceneGraph(ctx, scene.ID)
	if graph.Scene.Title != "Manual title" {
		t.Fatal("import overwrote manual title")
	}
	if registry, ok := plugins.(*extensions.Registry); ok {
		_, _ = registry.Disable(ctx, localmetadata.PluginID)
	} else {
		parser.enabled = false
		if !parser.sawXML {
			t.Fatal("plugin did not receive bounded XML")
		}
	}
	performJSONRequest(t, routes, http.MethodPost, target, map[string]any{}, http.StatusServiceUnavailable)
	graph, _ = db.GetCanonicalSceneGraph(ctx, scene.ID)
	if graph.Scene.Title != "Manual title" {
		t.Fatal("disable erased accepted metadata")
	}
	if registry, ok := plugins.(*extensions.Registry); ok {
		if _, err := registry.Enable(ctx, localmetadata.PluginID); err != nil {
			t.Fatal(err)
		}
	} else {
		parser.enabled = true
	}
	performJSONRequest(t, routes, http.MethodPost, target, map[string]any{}, http.StatusOK)
	outside := filepath.Join(t.TempDir(), "outside.nfo")
	if err := os.WriteFile(outside, []byte(`<movie><title>Outside</title></movie>`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(source.Locator, "scene.nfo")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(source.Locator, "scene.nfo")); err != nil {
		t.Fatal(err)
	}
	performJSONRequest(t, routes, http.MethodPost, target, map[string]any{}, http.StatusBadRequest)
	providers, _ := db.ListMetadataProviders(ctx, lib.ID)
	if len(providers) != 1 || providers[0].OutboundEnabled {
		t.Fatalf("outbound source created: %#v", providers)
	}
}
