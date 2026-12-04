package extensions

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

const metadataFixtureID = "app.velvetproject.metadata.fixture"

type metadataFixture struct {
	registry *Registry
	mu       sync.Mutex
	requests []*http.Request
	respond  func(*http.Request) *http.Response
}

func (fixture *metadataFixture) seen() []*http.Request {
	fixture.mu.Lock()
	defer fixture.mu.Unlock()
	return append([]*http.Request(nil), fixture.requests...)
}

func metadataFixtureManifest() Manifest {
	return Manifest{ID: metadataFixtureID, Name: "Metadata Fixture", Version: "1.2.3", ContractRange: ContractVersion,
		Executable: "metadata-provider-fake.wasm", Permissions: []Permission{PermissionHTTPFetch, PermissionProviderCredential},
		Resources:         []string{MetadataProviderResource},
		ResourceContracts: map[string][]string{MetadataProviderResource: {MetadataProviderContract}},
		HTTPBroker: &HTTPBrokerDeclaration{AllowedHosts: []string{"provider.example"}, AllowedMethods: []string{http.MethodGet},
			CredentialHandles: []string{MetadataCredentialBearer}, MaxRequests: 4, MaxResponseBytes: 4096,
			TimeoutSeconds: 5, MaxRedirects: 0},
		Limits: Limits{TimeoutSeconds: testTimeoutSeconds(30), MaxConcurrentTasks: 2, MaxResponseBytes: 1 << 20}}
}

// newMetadataFixture installs and enables the fake provider behind an HTTP
// broker whose transport records every outbound request.
func newMetadataFixture(t *testing.T, manifest Manifest, grants []Permission) *metadataFixture {
	t.Helper()
	fixture := &metadataFixture{respond: func(request *http.Request) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"id":"remote-7"}`))}
	}}
	credentials, err := extensionbroker.NewEnvironmentCredentialStore(nil)
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	broker, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: extensionBrokerAudit{},
		RoundTripper: extensionBrokerRoundTrip(func(request *http.Request) (*http.Response, error) {
			fixture.mu.Lock()
			fixture.requests = append(fixture.requests, request)
			respond := fixture.respond
			fixture.mu.Unlock()
			response := respond(request)
			if err := request.Context().Err(); err != nil {
				return nil, err
			}
			response.Request = request
			return response, nil
		}), MaxConcurrentRequests: 2})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	registry.SetHTTPBroker(broker)
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, buildExampleWASM(t, "metadata-provider-fake"), digest); err != nil {
		t.Fatalf("install metadata fixture: %v", err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest, grants); err != nil {
		t.Fatalf("activate metadata fixture: %v", err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatalf("complete metadata fixture activation: %v", err)
	}
	fixture.registry = registry
	return fixture
}

func metadataCall(name, externalID, credential string) MetadataProviderCall {
	return MetadataProviderCall{Credential: credential, Request: MetadataFetchRequest{
		Provider: MetadataFetchProvider{Key: "fixture", Endpoint: "https://provider.example", AllowedFields: []string{"name"}},
		Entity:   MetadataFetchEntity{Kind: "scene", Name: name, ExternalID: externalID}}}
}

func TestMetadataProviderFetchesThroughTheBrokerWithACoreBoundCredential(t *testing.T) {
	fixture := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch, PermissionProviderCredential})
	result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
		metadataCall("fetch", "remote-7", "row-secret"))
	if err != nil || result.Outcome != MetadataOutcomeMatched || len(result.Claims) != 1 ||
		result.Claims[0].Field != "external_alias" || string(result.Claims[0].Value) != `{"externalId":"remote-7","namespace":"fixture"}` ||
		result.Requests != 1 || result.Plugin.ID != metadataFixtureID || result.Plugin.Version != "1.2.3" {
		t.Fatalf("brokered fetch did not return the provider claim: %#v %v", result, err)
	}
	seen := fixture.seen()
	if len(seen) != 1 || seen[0].URL.String() != "https://provider.example/lookup/remote-7" ||
		seen[0].Header.Get("Authorization") != "Bearer row-secret" {
		t.Fatalf("credential was not injected by the broker into the declared host: %#v", seen)
	}
	if strings.Contains(string(result.Claims[0].Evidence), "row-secret") ||
		!strings.Contains(string(result.Claims[0].Evidence), `\"credentialBound\":true`) {
		t.Fatalf("the plugin saw the credential or not the binding: %s", result.Claims[0].Evidence)
	}
	unbound, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
		metadataCall("fetch", "remote-7", ""))
	if err != nil || unbound.Outcome != MetadataOutcomeMatched || len(fixture.seen()) != 2 ||
		fixture.seen()[1].Header.Get("Authorization") != "" {
		t.Fatalf("an unbound provider still sent a credential: %#v %v", unbound, err)
	}
}

func TestMetadataProviderDisclosesOnlyTheTypedRequest(t *testing.T) {
	fixture := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch, PermissionProviderCredential})
	call := metadataCall("echo", "", "row-secret")
	call.Request.Entity.StashBoxIDs = []string{"stash-1"}
	result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, call)
	if err != nil || result.Outcome != MetadataOutcomeMatched || result.Requests != 0 {
		t.Fatalf("echo fetch failed: %#v %v", result, err)
	}
	evidence := string(result.Claims[0].Evidence)
	for _, want := range []string{`\"contract\":\"metadata-provider.v1\"`, `\"operation\":\"fetch\"`, `\"stashBoxIds\":[\"stash-1\"]`} {
		if !strings.Contains(evidence, want) {
			t.Fatalf("request lacked %s: %s", want, evidence)
		}
	}
	for _, forbidden := range []string{"row-secret", `\"actor\"`} {
		if strings.Contains(evidence, forbidden) {
			t.Fatalf("request disclosed %s: %s", forbidden, evidence)
		}
	}
}

func TestMetadataProviderKeepsHTTPContinuationStateInsideTheInvocation(t *testing.T) {
	t.Parallel()
	fixture := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch})
	result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, metadataCall("state", "", ""))
	if err != nil || result.Outcome != MetadataOutcomeMatched || len(result.Claims) != 1 ||
		string(result.Claims[0].Value) != `"saved profile"` {
		t.Fatalf("the continuation lost plugin state: %#v %v", result, err)
	}
	requests := fixture.seen()
	if len(requests) != 1 || requests[0].URL.String() != "https://provider.example/file" ||
		requests[0].ContentLength != 0 || strings.Contains(fmt.Sprint(requests[0].Header), "saved profile") {
		t.Fatalf("unexpected broker request: %v", requests)
	}
}

func TestMetadataProviderCapsOutboundRequestsAtTheProviderBudget(t *testing.T) {
	t.Parallel()
	fixture := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch})
	call := metadataCall("chain", "", "")
	call.MaxRequests = 2
	result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, call)
	if err != nil || result.Outcome != MetadataOutcomeFailed || result.Failure.Code != "provider_budget_exhausted" ||
		len(fixture.seen()) != 2 {
		t.Fatalf("provider budget did not cap the plugin: %#v requests=%d %v", result, len(fixture.seen()), err)
	}
	call.MaxRequests = 0
	result, err = fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, call)
	if err != nil || result.Outcome != MetadataOutcomeMatched || result.Requests != 3 {
		t.Fatalf("manifest budget was not the default cap: %#v %v", result, err)
	}
}

func TestMetadataProviderReportsPluginFailuresCandidatesAndNoMatch(t *testing.T) {
	t.Parallel()
	fixture := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch, PermissionProviderCredential})
	fixture.respond = func(*http.Request) *http.Response {
		return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`))}
	}
	limited, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, metadataCall("fetch", "x", "k"))
	if err != nil || limited.Outcome != MetadataOutcomeFailed || limited.Failure.Code != "rate_limited" ||
		limited.Failure.RetryAfterSeconds != 30 {
		t.Fatalf("plugin-reported rate limit was not returned: %#v %v", limited, err)
	}
	candidates, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, metadataCall("candidates", "", ""))
	if err != nil || candidates.Outcome != MetadataOutcomeCandidates || len(candidates.Candidates) != 2 ||
		candidates.Candidates[1].ExternalID != "b" {
		t.Fatalf("candidates were not returned for review: %#v %v", candidates, err)
	}
	none, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, metadataCall("nomatch", "", ""))
	if err != nil || none.Outcome != MetadataOutcomeNoMatch || none.Claims != nil {
		t.Fatalf("no-match was not returned: %#v %v", none, err)
	}
}

func TestMetadataProviderReportsTheThrottleTheBrokerObserved(t *testing.T) {
	t.Parallel()
	fixture := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch, PermissionProviderCredential})
	for _, tc := range []struct {
		name   string
		status int
		header string
		want   MetadataProviderThrottle
	}{
		{"seconds", http.StatusTooManyRequests, "3600", MetadataProviderThrottle{RateLimited: true, RetryAfter: time.Hour}},
		{"HTTP-date", http.StatusTooManyRequests, "an hour ahead", MetadataProviderThrottle{RateLimited: true, RetryAfter: time.Hour}},
		{"no delay", http.StatusTooManyRequests, "", MetadataProviderThrottle{RateLimited: true}},
		{"unavailable", http.StatusServiceUnavailable, "600", MetadataProviderThrottle{RetryAfter: 10 * time.Minute}},
		{"success", http.StatusOK, "3600", MetadataProviderThrottle{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture.respond = func(*http.Request) *http.Response {
				header := http.Header{}
				switch tc.header {
				case "":
				case "an hour ahead":
					header.Set("Retry-After", time.Now().Add(time.Hour).UTC().Format(http.TimeFormat))
				default:
					header.Set("Retry-After", tc.header)
				}
				return &http.Response{StatusCode: tc.status, Header: header, Body: io.NopCloser(strings.NewReader(`{"id":"remote-7"}`))}
			}
			// The fake plugin reports its own 30-second delay on a 429; Core
			// keeps what the broker saw beside it, whatever the plugin says.
			result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, metadataCall("fetch", "x", ""))
			if err != nil || result.Throttle != tc.want {
				t.Fatalf("broker throttle = %#v, want %#v: %v", result.Throttle, tc.want, err)
			}
		})
	}
}

func TestMetadataProviderKeepsOptionalBoobpediaPortraitThrottleLocal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, pluginID, throttledPath string
		status                        int
		want                          MetadataProviderThrottle
	}{
		{"optional rate limit", "app.velvetproject.metadata.boobpedia", "/boobs/File:Portrait.jpg", http.StatusTooManyRequests, MetadataProviderThrottle{}},
		{"optional unavailable", "app.velvetproject.metadata.boobpedia", "/boobs/File:Portrait.jpg", http.StatusServiceUnavailable, MetadataProviderThrottle{}},
		{"optional timeout", "app.velvetproject.metadata.boobpedia", "/boobs/File:Portrait.jpg", 0, MetadataProviderThrottle{}},
		{"profile rate limit", "app.velvetproject.metadata.boobpedia", "/boobs/Example", http.StatusTooManyRequests, MetadataProviderThrottle{RateLimited: true, RetryAfter: time.Hour}},
		{"other plugin", metadataFixtureID, "/boobs/File:Portrait.jpg", http.StatusTooManyRequests, MetadataProviderThrottle{RateLimited: true, RetryAfter: time.Hour}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := metadataFixtureManifest()
			manifest.ID = tc.pluginID
			manifest.HTTPBroker.TimeoutSeconds = 1
			fixture := newMetadataFixture(t, manifest, []Permission{PermissionHTTPFetch})
			fixture.respond = func(req *http.Request) *http.Response {
				status := http.StatusOK
				header := http.Header{}
				if req.URL.Path == tc.throttledPath {
					if tc.status == 0 {
						<-req.Context().Done()
						return nil
					}
					status = tc.status
					header.Set("Retry-After", "3600")
				}
				return &http.Response{StatusCode: status, Header: header, Body: http.NoBody}
			}
			result, err := fixture.registry.InvokeMetadataProvider(context.Background(), tc.pluginID, metadataCall("optional-portrait", "", ""))
			if err != nil || result.Outcome != MetadataOutcomeMatched || result.Throttle != tc.want {
				t.Fatalf("broker throttle = %#v, want %#v: %v (outcome %s)", result.Throttle, tc.want, err, result.Outcome)
			}
		})
	}
}

func TestMetadataProviderRejectsAnswersOutsideTheContract(t *testing.T) {
	t.Parallel()
	fixture := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch})
	for _, name := range []string{"drift", "unknown-field", "reject", "unknown-code"} {
		if _, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
			metadataCall(name, "", "")); !errors.Is(err, ErrMetadataProviderFailed) {
			t.Fatalf("%s answer was accepted: %v", name, err)
		}
	}
}

func TestMetadataProviderIsUnavailableUntilAReadyPluginServesTheContract(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	if plugin, err := registry.MetadataProviderPlugin(context.Background(), metadataFixtureID); err != nil ||
		plugin.State != MetadataPluginNotInstalled {
		t.Fatalf("missing plugin was not reported as not installed: %#v %v", plugin, err)
	}
	if _, err := registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
		metadataCall("echo", "", "")); !errors.Is(err, ErrMetadataProviderUnavailable) {
		t.Fatalf("missing plugin was not unavailable: %v", err)
	}

	fixture := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch})
	if _, err := fixture.registry.Disable(context.Background(), metadataFixtureID); err != nil {
		t.Fatalf("disable fixture: %v", err)
	}
	if plugin, _ := fixture.registry.MetadataProviderPlugin(context.Background(), metadataFixtureID); plugin.State != MetadataPluginDisabled {
		t.Fatalf("disabled plugin reported %q", plugin.State)
	}
	if _, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
		metadataCall("echo", "", "")); !errors.Is(err, ErrMetadataProviderUnavailable) {
		t.Fatalf("disabled plugin was invoked: %v", err)
	}

	undeclared := metadataFixtureManifest()
	undeclared.ResourceContracts = nil
	stale := newMetadataFixture(t, undeclared, []Permission{PermissionHTTPFetch})
	plugins, err := stale.registry.MetadataProviderPlugins(context.Background())
	if err != nil || len(plugins) != 1 || plugins[0].State != MetadataPluginIncompatible {
		t.Fatalf("plugin without the contract was not incompatible: %#v %v", plugins, err)
	}
	if _, err := stale.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
		metadataCall("echo", "", "")); !errors.Is(err, ErrMetadataProviderUnavailable) {
		t.Fatalf("plugin without the contract was invoked: %v", err)
	}
}

func TestMetadataProviderResourceIsNotReachableThroughGenericInvocation(t *testing.T) {
	t.Parallel()
	manifest := metadataFixtureManifest()
	manifest.Permissions = append(manifest.Permissions, PermissionResourcesWrite)
	fixture := newMetadataFixture(t, manifest, []Permission{PermissionHTTPFetch, PermissionResourcesWrite})
	if _, err := fixture.registry.InvokeCapability(context.Background(), metadataFixtureID, "resource",
		MetadataProviderResource, Invocation{Method: http.MethodPost, Subject: "user", Role: "user",
			Payload: []byte(`{"contract":"metadata-provider.v1"}`)}); !errors.Is(err, ErrInvalid) || len(fixture.seen()) != 0 {
		t.Fatalf("generic invocation reached the metadata provider contract: %v", err)
	}
}

func TestMetadataProviderBoundsEachResponseByTheProviderResultSize(t *testing.T) {
	t.Parallel()
	fixture := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch})
	fixture.respond = func(*http.Request) *http.Response {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(`{"id":"` + strings.Repeat("x", 2048) + `"}`))}
	}
	call := metadataCall("fetch", "remote-7", "")
	call.MaxResponseBytes = 1024
	result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, call)
	if err != nil || result.Outcome != MetadataOutcomeFailed || result.Failure.Code != "result_too_large" {
		t.Fatalf("an oversized provider response reached the plugin: %#v %v", result, err)
	}
	call.MaxResponseBytes = 0
	if result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, call); err != nil ||
		result.Outcome != MetadataOutcomeMatched {
		t.Fatalf("the manifest bound was not the default: %#v %v", result, err)
	}
}

func TestMetadataApprovedHostsReachTheBrokerOnceEach(t *testing.T) {
	t.Parallel()
	hosts := MetadataApprovedHosts{Endpoint: "stashdb.org",
		Images: []string{"images.stashdb.org", "stashdb.org", "images.stashdb.org"}}
	got := hosts.brokerHosts()
	want := []extensionbroker.ProviderHost{{Host: "stashdb.org", Credentials: true}, {Host: "images.stashdb.org"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("approved hosts reached the broker as %#v, want %#v", got, want)
	}
}

func TestMetadataEnvelopeAcceptsARetryAfterUpToTheBrokerMaximum(t *testing.T) {
	t.Parallel()
	envelope := func(seconds int64) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"contract":%q,"outcome":"failed","failure":{"code":"rate_limited","retryAfterSeconds":%d}}`,
			MetadataProviderContract, seconds))
	}
	longest := int64(extensionbroker.MaximumRetryAfter / time.Second)
	if result, err := decodeMetadataEnvelope(MetadataProviderContract, envelope(longest)); err != nil ||
		result.Failure.RetryAfterSeconds != longest {
		t.Fatalf("a year-long Retry-After failed the envelope: %#v %v", result, err)
	}
	if _, err := decodeMetadataEnvelope(MetadataProviderContract, envelope(longest+1)); err == nil {
		t.Fatal("a Retry-After beyond the broker maximum was accepted")
	}
}
