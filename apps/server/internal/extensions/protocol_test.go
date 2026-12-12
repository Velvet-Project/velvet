package extensions

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func protocolManifest(id string, prefixes ...string) Manifest {
	return Manifest{ID: id, Name: "Protocol", Version: "1.0.0", ContractRange: ContractVersion, Executable: "protocol.wasm",
		Permissions: []Permission{PermissionProtocolServe},
		Protocol: &ProtocolDeclaration{Prefixes: prefixes, CaseInsensitivePaths: true,
			Credentials:     ProtocolCredentials{Headers: []string{"X-Emby-Token"}, AuthorizationScheme: "MediaBrowser", QueryParams: []string{"api_key"}},
			PublicRoutes:    []string{"GET /System/Info/Public", "POST /Users/AuthenticateByName"},
			RequestHeaders:  []string{"Accept", "Range"},
			ResponseHeaders: []string{"Content-Type", "Cache-Control", "ETag", "Location"},
			FastPaths: []ProtocolFastPath{{Method: "GET", Pattern: "/Items/{itemId}/Images/{imageType}", Resource: "image"},
				{Method: "GET", Pattern: "/Items/{itemId}/Download", Resource: "download"}}},
		RequiredBrokers: []BrokerCapability{BrokerCatalogQuery},
		Limits:          Limits{TimeoutSeconds: 10, MaxConcurrentTasks: 4, MaxResponseBytes: 1 << 20}}
}

func TestValidateProtocolDeclaration(t *testing.T) {
	t.Parallel()
	if err := ValidateManifest(protocolManifest("app.velvet.protocol.one", "/jellyfin", "/emby")); err != nil {
		t.Fatalf("valid protocol refused: %v", err)
	}
	cases := map[string]func(*Manifest){
		"no permission":         func(m *Manifest) { m.Permissions = nil },
		"permission only":       func(m *Manifest) { m.Protocol = nil },
		"protocol broker only":  func(m *Manifest) { m.Protocol, m.Permissions = nil, nil },
		"reserved prefix":       func(m *Manifest) { m.Protocol.Prefixes = []string{"/api"} },
		"spa prefix":            func(m *Manifest) { m.Protocol.Prefixes = []string{"/scenes"} },
		"upper-case prefix":     func(m *Manifest) { m.Protocol.Prefixes = []string{"/Jellyfin"} },
		"nested prefix":         func(m *Manifest) { m.Protocol.Prefixes = []string{"/a/b"} },
		"duplicate prefix":      func(m *Manifest) { m.Protocol.Prefixes = []string{"/jellyfin", "/jellyfin"} },
		"no prefix":             func(m *Manifest) { m.Protocol.Prefixes = nil },
		"bad pattern":           func(m *Manifest) { m.Protocol.PublicRoutes = []string{"GET /Items/{a b}"} },
		"bad method":            func(m *Manifest) { m.Protocol.PublicRoutes = []string{"FETCH /x"} },
		"unknown resource":      func(m *Manifest) { m.Protocol.FastPaths[0].Resource = "thumbnail" },
		"missing item param":    func(m *Manifest) { m.Protocol.FastPaths[0].Pattern = "/Items/x/Images/{imageType}" },
		"stray param":           func(m *Manifest) { m.Protocol.FastPaths[1].Pattern = "/Items/{itemId}/{other}" },
		"post fast path":        func(m *Manifest) { m.Protocol.FastPaths[1].Method = "POST" },
		"cookie request header": func(m *Manifest) { m.Protocol.RequestHeaders = []string{"Cookie"} },
		"set-cookie response":   func(m *Manifest) { m.Protocol.ResponseHeaders = []string{"Set-Cookie"} },
		"authorization header":  func(m *Manifest) { m.Protocol.Credentials.Headers = []string{"Authorization"} },
		"public fast path": func(m *Manifest) {
			m.Protocol.PublicRoutes = append(m.Protocol.PublicRoutes, "GET /items/{itemId}/download")
		},
	}
	for name, mutate := range cases {
		manifest := protocolManifest("app.velvet.protocol.one", "/jellyfin")
		mutate(&manifest)
		if err := ValidateManifest(manifest); err == nil {
			t.Errorf("%s: invalid protocol accepted", name)
		}
	}
}

func TestMatchProtocolPattern(t *testing.T) {
	t.Parallel()
	parameters, ok := MatchProtocolPattern("/Items/{itemId}/Images/{imageType}", "/items/abc/IMAGES/Primary", true)
	if !ok || parameters["itemId"] != "abc" || parameters["imageType"] != "Primary" {
		t.Fatalf("case-insensitive match: %v %v", parameters, ok)
	}
	if _, ok := MatchProtocolPattern("/Items/{itemId}", "/items/abc", false); ok {
		t.Fatal("case-sensitive pattern matched other case")
	}
	if _, ok := MatchProtocolPattern("/Items/{itemId}", "/Items/", true); ok {
		t.Fatal("parameter matched an empty segment")
	}
	if _, ok := MatchProtocolPattern("/", "", true); !ok {
		t.Fatal("root pattern did not match the bare prefix")
	}
}

func installProtocolGuest(t *testing.T, registry *Registry, manifest Manifest) {
	t.Helper()
	ctx := context.Background()
	digest := strings.Repeat("b", 64)
	if _, err := registry.Install(ctx, cacheOfficial, manifest, buildTestGuest(t, "protocol-guest"), digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
}

func TestProtocolPrefixesCannotBeSharedByTwoEnabledPlugins(t *testing.T) {
	ctx := context.Background()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry.SetCapabilityMux(echoProtocolMux(t))
	first := protocolManifest("app.velvet.protocol.first", "/jellyfin")
	installProtocolGuest(t, registry, first)
	second := protocolManifest("app.velvet.protocol.second", "/emby", "/jellyfin")
	digest := strings.Repeat("c", 64)
	if _, err := registry.Install(ctx, cacheOfficial, second, buildTestGuest(t, "protocol-guest"), digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(ctx, second.ID, digest, second.Permissions); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, second.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("overlapping protocol enabled: %v", err)
	}
	if _, err := registry.Disable(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, second.ID); err != nil {
		t.Fatalf("protocol refused after the other was disabled: %v", err)
	}
	if _, err := registry.Enable(ctx, first.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("re-enabled an overlapping protocol: %v", err)
	}
	items, err := registry.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	hosts := EnabledProtocolHosts(items)
	if len(hosts) != 1 || hosts[0].ExtensionID != second.ID {
		t.Fatalf("protocol hosts: %+v", hosts)
	}
}

func echoProtocolMux(t *testing.T) *CapabilityMux {
	t.Helper()
	mux := NewCapabilityMux()
	if err := mux.Register(BrokerCatalogQuery, Operation("echo", func(ctx context.Context, _ BrokerCall, input struct {
		Index int `json:"index"`
	}) (any, error) {
		principal, _ := BrokerPrincipal(ctx)
		// Later calls finish first, so ordered results prove ordering.
		time.Sleep(time.Duration(16-input.Index) * time.Millisecond)
		return map[string]any{"index": input.Index, "principal": principal}, nil
	})); err != nil {
		t.Fatal(err)
	}
	return mux
}

func TestInvokeProtocolRunsBatchedBrokersAsThePrincipalInOrder(t *testing.T) {
	ctx := context.Background()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry.SetCapabilityMux(echoProtocolMux(t))
	registry.SetCapabilityAuditRecorder(&noopBrokerAudit{})
	manifest := protocolManifest("app.velvet.protocol.batch", "/jellyfin")
	installProtocolGuest(t, registry, manifest)
	started := time.Now()
	response, err := registry.InvokeProtocol(WithBrokerPrincipal(ctx, "device-1"), manifest.ID, json.RawMessage(`{"calls":16}`))
	if err != nil || !response.OK {
		t.Fatalf("invoke: %+v %v", response, err)
	}
	var answer struct {
		Kind, Name string
		Results    []struct {
			ID      string
			Payload struct {
				Index     int
				Principal string
			}
			Error string
		}
	}
	if err := json.Unmarshal(response.Payload, &answer); err != nil || answer.Kind != "protocol" || answer.Name != ProtocolRequestName ||
		len(answer.Results) != 16 {
		t.Fatalf("answer: %s %v", response.Payload, err)
	}
	for index, result := range answer.Results {
		if result.Payload.Index != index || result.Payload.Principal != "device-1" || result.Error != "" {
			t.Fatalf("result %d: %+v", index, result)
		}
	}
	// Sixteen calls of up to 16 ms each would take over 130 ms in series.
	if elapsed := time.Since(started); elapsed > successDeadline(5*time.Second) {
		t.Fatalf("batched brokers took %s", elapsed)
	}
	if _, err := registry.InvokeProtocol(ctx, manifest.ID, json.RawMessage(`{"calls":17}`)); err == nil {
		t.Fatal("a round of 17 broker calls was accepted")
	}
	response, err = registry.InvokeProtocol(ctx, manifest.ID, json.RawMessage(`{"mode":"write"}`))
	if err != nil || string(response.Payload) != `{"writable":false}` {
		t.Fatalf("protocol data is writable: %s %v", response.Payload, err)
	}
	if _, err := os.Stat(filepath.Join(registry.extensionRoot(manifest.ID), "data", "written")); !os.IsNotExist(err) {
		t.Fatalf("protocol wrote its data: %v", err)
	}
	if _, err := registry.Disable(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.InvokeProtocol(ctx, manifest.ID, json.RawMessage(`{}`)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("disabled protocol invoked: %v", err)
	}
}

func TestOnlyProtocolRequestsCallProtocolBrokers(t *testing.T) {
	t.Parallel()
	manifest := protocolManifest("app.velvet.protocol.tasks", "/jellyfin")
	manifest.Protocol = nil
	manifest.Permissions = []Permission{PermissionTasksRun}
	manifest.Tasks = []string{"serve"}
	if err := ValidateManifest(manifest); err == nil {
		t.Fatal("a task plugin may require a protocol broker")
	}
}

func TestProtocolHostRequiresVerifiedOrigin(t *testing.T) {
	m := protocolManifest("example-protocol", "/example")
	for _, o := range []Origin{ThirdPartyOrigin("local"), BundledOrigin(), OfficialOrigin("official", ""), {Kind: OriginOfficial, Signer: "claimed", Inferred: true}} {
		if !errors.Is(clientOriginAllowed(m, o), ErrClientPluginOrigin) {
			t.Fatal("accepted unverified protocol")
		}
		if len(EnabledProtocolHosts([]Installation{{Manifest: m, Origin: o, State: StateEnabled, GrantedPermissions: m.Permissions}})) != 0 {
			t.Fatal("published unverified protocol")
		}
	}
}
