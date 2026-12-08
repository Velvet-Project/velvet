package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/buildinfo"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func TestComponentHealthSeparatesRequiredCoreFromOptionalCapabilities(t *testing.T) {
	handler := NewTestHandler(t, Dependencies{
		ComponentHealth: ComponentHealthChecks{
			Database: ComponentHealthProbe{Configured: true, Check: func(context.Context) error {
				return errors.New("database unavailable")
			}},
			Catalog: ComponentHealthProbe{Configured: true, Check: func(context.Context) error { return nil }},
			Scanner: ComponentHealthProbe{Configured: true, Check: func(context.Context) error {
				return errors.New("scanner unavailable")
			}},
			MediaRuntime: ComponentHealthProbe{Configured: true, Check: func(context.Context) error {
				return errors.New("media runtime unavailable")
			}},
			StashAdapter:     ComponentHealthProbe{Disabled: true},
			OutboundMetadata: ComponentHealthProbe{Disabled: true},
		},
		MediaInspection: MediaInspectionCapabilities{
			Configured: true, Available: false, Provider: "ffprobe", MaxConcurrency: 2,
		},
	})
	response := httptest.NewRecorder()

	handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))

	if response.Code != http.StatusOK {
		t.Fatalf("component health should remain observable while not ready: %d %s",
			response.Code, response.Body.String())
	}
	var body struct {
		Status     string `json:"status"`
		Components []struct {
			Name     string `json:"name"`
			Status   string `json:"status"`
			Required bool   `json:"required"`
		} `json:"components"`
	}
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatalf("decode component health: %v", err)
	}
	statuses := map[string]string{}
	required := map[string]bool{}
	for _, component := range body.Components {
		statuses[component.Name] = component.Status
		required[component.Name] = component.Required
	}
	if body.Status != "not_ready" || statuses["database"] != "unavailable" ||
		statuses["catalog"] != "ready" || statuses["scanner"] != "unavailable" ||
		!required["database"] || !required["catalog"] ||
		statuses["media_runtime"] != "unavailable" || required["media_runtime"] ||
		statuses["accelerators"] != "not_configured" ||
		statuses["stash_adapter"] != "disabled" || required["stash_adapter"] {
		t.Fatalf("component health collapsed required and optional dependencies: %#v %#v",
			body, statuses)
	}
}

func TestHealth(t *testing.T) {
	handler := NewTestHandler(t, Dependencies{}).Routes()
	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, response.Code)
	}
	if response.Header().Get("X-Request-ID") == "" {
		t.Fatal("expected a request ID response header")
	}
	if response.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("expected security headers")
	}
}

func TestRequestCorrelationRejectsUnsafeExternalIdentifiers(t *testing.T) {
	handler := NewTestHandler(t, Dependencies{}).Routes()
	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	request.Header.Set("X-Request-ID", "unsafe\n"+strings.Repeat("x", 100))
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	requestID := response.Header().Get("X-Request-ID")
	if requestID == "" || len(requestID) > 64 || strings.ContainsAny(requestID, "\r\n") ||
		requestID == request.Header.Get("X-Request-ID") {
		t.Fatalf("unsafe external request ID was trusted: %q", requestID)
	}
}

func TestRequestLogsExcludeSecretsPathsAndBodies(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	handler := NewTestHandler(t, Dependencies{}).Routes()
	request := httptest.NewRequest(http.MethodPost,
		"/api/v1/libraries?token=customer-secret&path=%2Fmedia%2Fprivate%2Fscene.mp4",
		strings.NewReader(`{"fingerprint":"private-derived-identifier","title":"private title"}`))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	logged := output.String()
	for _, privateValue := range []string{
		"customer-secret", "/media/private/scene.mp4", "private-derived-identifier", "private title",
	} {
		if strings.Contains(logged, privateValue) {
			t.Fatalf("request log retained private value %q: %s", privateValue, logged)
		}
	}
	for _, expected := range []string{`"method":"POST"`, `"route":"POST /api/v1/libraries"`, `"status":401`} {
		if !strings.Contains(logged, expected) {
			t.Fatalf("request log omitted safe operational field %s: %s", expected, logged)
		}
	}
}

func TestReadinessCanBeDisabled(t *testing.T) {
	handler := NewTestHandler(t, Dependencies{})
	handler.SetReady(false)
	request := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	response := httptest.NewRecorder()

	handler.Routes().ServeHTTP(response, request)

	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected status %d, got %d", http.StatusServiceUnavailable, response.Code)
	}
}

func TestSystemInfo(t *testing.T) {
	baseHandler := NewTestHandler(t, Dependencies{BuildInfo: buildinfo.Info{
		Version: "0.1.0-test",
		Commit:  "abc123",
		BuiltAt: "2026-08-09T00:00:00Z",
	}, Deployment: DeploymentInfo{Mode: "demo", InstanceID: "public-demo-east", CorpusID: "velvet-synthetic-demo-v1"}})
	handler := baseHandler.Routes()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/system/info", nil)
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("expected status %d, got %d", http.StatusOK, response.Code)
	}

	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not valid JSON: %v", err)
	}
	if body["name"] != "Velvet Server" {
		t.Fatalf("unexpected server name: %v", body["name"])
	}
	if body["apiVersion"] != apiVersion {
		t.Fatalf("unexpected API version: %v", body["apiVersion"])
	}
	if body["version"] != "0.1.0-test" {
		t.Fatalf("unexpected build version: %v", body["version"])
	}
	deployment, ok := body["deployment"].(map[string]any)
	if !ok || deployment["mode"] != "demo" || deployment["instanceId"] != "public-demo-east" ||
		deployment["corpusId"] != "velvet-synthetic-demo-v1" {
		t.Fatalf("deployment identity is not explicit: %#v", body["deployment"])
	}
	api, ok := body["api"].(map[string]any)
	if !ok || api["currentVersion"] != "v1" || api["versionHeader"] != "Velvet-API-Version" {
		t.Fatalf("API negotiation is not explicit: %#v", body["api"])
	}
	authentication, ok := body["authentication"].(map[string]any)
	if !ok || authentication["catalogReadScope"] != "catalog:read" ||
		authentication["catalogWriteScope"] != "catalog:write" ||
		authentication["commandAuthorization"] != true {
		t.Fatalf("authentication capabilities are not explicit: %#v", body["authentication"])
	}
	roles, ok := authentication["roles"].([]any)
	if !ok || len(roles) != 2 || roles[0] != "user" || roles[1] != "admin" {
		t.Fatalf("two-role identity contract is not explicit: %#v", authentication)
	}
	pagination, ok := body["pagination"].(map[string]any)
	if !ok || pagination["style"] != "cursor" {
		t.Fatalf("pagination convention is not explicit: %#v", body["pagination"])
	}
	operations, ok := pagination["operations"].([]any)
	if !ok || len(operations) != 9 || operations[0] != "listLibraries" ||
		operations[1] != "listCanonicalScenes" || operations[2] != "listCatalogEntities" ||
		operations[3] != "listSceneMarkers" || operations[4] != "listOperationalJobs" ||
		operations[5] != "listCatalogImages" || operations[6] != "listCatalogGalleries" ||
		operations[7] != "listLibraryFiles" || operations[8] != "searchCatalog" {
		t.Fatalf("pagination support is not scoped truthfully: %#v", pagination)
	}
	extensions, ok := body["extensions"].(map[string]any)
	if !ok || extensions["contractVersion"] != "v1" || extensions["installedByDefault"] != false ||
		extensions["execution"] != "out_of_process" || extensions["storage"] != "namespaced_filesystem" {
		t.Fatalf("extension boundary is not scoped truthfully: %#v", body["extensions"])
	}
	retirement, ok := body["legacyPluginRetirement"].(map[string]any)
	behaviors, behaviorsOK := retirement["behaviors"].([]any)
	if !ok || retirement["stashRuntimeRequired"] != false || !behaviorsOK || len(behaviors) < 15 {
		t.Fatalf("installed plugin retirement is not operator-visible: %#v", body["legacyPluginRetirement"])
	}
	mediaRuntime, ok := body["mediaRuntime"].(map[string]any)
	if !ok || mediaRuntime["available"] != false || mediaRuntime["packageType"] != "source" ||
		mediaRuntime["sbomEvidence"] != "unavailable" || mediaRuntime["provider"] != nil {
		t.Fatalf("media runtime build contract is not explicit: %#v", body["mediaRuntime"])
	}
	if response.Header().Get("Velvet-API-Version") != "v1" {
		t.Fatalf("missing negotiated API response header: %v", response.Header())
	}
}

func TestSystemInfoReportsHTTPUserDataGate(t *testing.T) {
	provider := &systemInfoUserDataGate{}
	handler := NewTestHandler(t, Dependencies{
		HomeRails: provider,
	})
	for _, unavailable := range []bool{true, false, true} {
		provider.err = nil
		if unavailable {
			provider.err = userdata.ErrUnavailable
		}
		response := httptest.NewRecorder()
		handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/system/info", nil))
		var body struct {
			UserData *struct {
				Available bool `json:"available"`
			} `json:"userData"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body.UserData == nil || body.UserData.Available == unavailable {
			t.Fatalf("userData must report the HTTP gate (unavailable=%v): %s", unavailable, response.Body.String())
		}
	}
}

type systemInfoUserDataGate struct{ err error }

func (store *systemInfoUserDataGate) Available(context.Context) error { return store.err }

func (store *systemInfoUserDataGate) Capabilities(context.Context) userdata.Capabilities {
	return userdata.Capabilities{Available: store.err == nil}
}

func (store *systemInfoUserDataGate) Invoke(context.Context, string, string, userdata.Request) (userdata.Result, error) {
	return userdata.Result{}, store.err
}

func TestUnsupportedAPIVersionFailsBeforeDispatch(t *testing.T) {
	handler := NewTestHandler(t, Dependencies{}).Routes()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/system/info", nil)
	request.Header.Set("Velvet-API-Version", "v2")
	response := httptest.NewRecorder()

	handler.ServeHTTP(response, request)

	if response.Code != http.StatusUpgradeRequired || response.Header().Get("Velvet-API-Version") != "v1" {
		t.Fatalf("unexpected version-negotiation response: %d %#v %s",
			response.Code, response.Header(), response.Body.String())
	}
}

func TestVersionNegotiationIsLimitedToPublishedReadOperations(t *testing.T) {
	routes := NewTestHandler(t, Dependencies{}).Routes()
	negotiated := func(method, path string) bool {
		request := httptest.NewRequest(method, path, nil)
		request.Header.Set("Velvet-API-Version", "v2")
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, request)
		return response.Code == http.StatusUpgradeRequired
	}
	if !negotiated(http.MethodGet, "/api/v1/scenes/scene-id") {
		t.Fatal("canonical scene read must negotiate its published API version")
	}
	if !negotiated(http.MethodPost, "/api/v1/scenes/scene-id/playback-plans") {
		t.Fatal("playback planning must negotiate its published API version")
	}
	for _, operation := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/scenes/scene-id/markers"},
		{http.MethodPost, "/api/v1/scenes/scene-id/markers"},
		{http.MethodPut, "/api/v1/scenes/scene-id/relationships/tag"},
		{http.MethodGet, "/api/v1/unknown-operation"},
	} {
		if negotiated(operation.method, operation.path) {
			t.Fatalf("unpublished version negotiation applied to %s %s", operation.method, operation.path)
		}
	}
}

func TestUnknownNativeOperationAndGraphQLAreNotForwarded(t *testing.T) {
	handler := NewTestHandler(t, Dependencies{}).Routes()
	for _, path := range []string{"/api/v1/unknown-operation", "/graphql"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, path, nil))
		if response.Code != http.StatusNotFound || !json.Valid(response.Body.Bytes()) {
			t.Fatalf("%s should be a bounded JSON 404, got %d %s", path, response.Code, response.Body.String())
		}
	}
}

func TestSystemInfoAdvertisesOIDCIssuerForNativeLogin(t *testing.T) {
	primary := OIDCProviderConfig{Issuer: "https://auth.example.com/application/o/velvet-web/", ClientID: "velvet-web"}
	quest := OIDCProviderConfig{Issuer: "https://auth.example.com/application/o/velvet-quest/", ClientID: "velvet-quest"}
	ios := OIDCProviderConfig{Issuer: "https://auth.example.com/application/o/velvet-ios/", ClientID: "velvet-ios"}
	for _, tc := range []struct {
		name       string
		configured bool
		clients    []OIDCProviderConfig
		want       []map[string]any
	}{
		{name: "OIDC off", clients: []OIDCProviderConfig{primary}},
		{name: "configured verifier lists no clients", configured: true},
		{name: "no additional clients", configured: true, clients: []OIDCProviderConfig{primary},
			want: []map[string]any{{"clientId": "velvet-web", "issuer": primary.Issuer}}},
		{name: "two additional clients", configured: true, clients: []OIDCProviderConfig{primary, quest, ios},
			want: []map[string]any{{"clientId": "velvet-web", "issuer": primary.Issuer},
				{"clientId": "velvet-quest", "issuer": quest.Issuer}, {"clientId": "velvet-ios", "issuer": ios.Issuer}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := NewTestHandler(t, Dependencies{Authentication: AuthenticationCapabilities{
				OIDCConfigured: tc.configured, OIDCIssuer: primary.Issuer, OIDCClients: tc.clients}})
			response := httptest.NewRecorder()
			handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/system/info", nil))
			if response.Code != http.StatusOK {
				t.Fatalf("system info status: %d", response.Code)
			}
			var body struct {
				Authentication map[string]any `json:"authentication"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			issuer, exists := body.Authentication["oidcIssuer"]
			if exists != tc.configured || (tc.configured && issuer != primary.Issuer) {
				t.Fatalf("oidcIssuer with configured=%v: %#v", tc.configured, body.Authentication)
			}
			clients, exists := body.Authentication["oidcClients"]
			if exists != (tc.want != nil) {
				t.Fatalf("oidcClients advertised with configured=%v: %#v", tc.configured, body.Authentication)
			}
			if tc.want == nil {
				return
			}
			encoded, _ := json.Marshal(clients)
			expected, _ := json.Marshal(tc.want)
			if string(encoded) != string(expected) {
				t.Fatalf("oidcClients = %s, want %s", encoded, expected)
			}
		})
	}
}

// The media runtime is optional: with FFprobe
// missing the server still serves its catalog and playback, so it stays
// ready, and the component reports unavailable and not required.
func TestHealthStaysReadyWhileFFprobeIsMissing(t *testing.T) {
	handler := NewTestHandler(t, Dependencies{
		ComponentHealth: ComponentHealthChecks{
			Database: ComponentHealthProbe{Configured: true, Check: func(context.Context) error { return nil }},
			Catalog:  ComponentHealthProbe{Configured: true, Check: func(context.Context) error { return nil }},
			MediaRuntime: ComponentHealthProbe{Configured: true,
				Check: func(context.Context) error { return errors.New("FFprobe is missing") }},
		},
	})
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/health", nil))
	var body componentHealthResponse
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	var media componentHealthComponent
	for _, component := range body.Components {
		if component.Name == "media_runtime" {
			media = component
		}
	}
	if body.Status != "ready" || media.Status != "unavailable" || media.Required {
		t.Fatalf("status %q, media %+v; want ready, and media unavailable and optional", body.Status, media)
	}
}
