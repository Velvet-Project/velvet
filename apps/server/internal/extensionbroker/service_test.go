package extensionbroker_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (function roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

type resolverFunc func(context.Context, string) ([]net.IPAddr, error)

func (function resolverFunc) LookupIPAddr(ctx context.Context, host string) ([]net.IPAddr, error) {
	return function(ctx, host)
}

type auditRecorder struct {
	mu     sync.Mutex
	events []extensionbroker.AuditEvent
}

func (recorder *auditRecorder) RecordExtensionBrokerAudit(_ context.Context, event extensionbroker.AuditEvent) error {
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	recorder.events = append(recorder.events, event)
	return nil
}

func TestInvocationUsesAllowedHostAndOpaqueCredential(t *testing.T) {
	t.Setenv("VELVET_PLUGIN_CREDENTIAL_TMDB", "provider-secret")
	credentials, err := extensionbroker.NewEnvironmentCredentialStore([]extensionbroker.EnvironmentCredentialBinding{{
		ExtensionID: "app.velvetproject.metadata.tmdb", Handle: "provider-api", EnvReference: "VELVET_PLUGIN_CREDENTIAL_TMDB",
		HeaderName: "Authorization", Prefix: "Bearer ",
	}})
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	audits := &auditRecorder{}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.String() != "https://api.themoviedb.org/3/movie/11" {
			t.Fatalf("unexpected request URL: %s", request.URL)
		}
		if got := request.Header.Get("Accept-Language"); got != "en-US,en;q=0.5" {
			t.Fatalf("locale preference was not forwarded: %q", got)
		}
		if got := request.Header.Get("Authorization"); got != "Bearer provider-secret" {
			t.Fatalf("opaque credential was not injected: %q", got)
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`{"id":11}`)), Request: request}, nil
	})
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080},
		Credentials: credentials, Audit: audits, RoundTripper: transport, MaxConcurrentRequests: 2,
	})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	invocation, err := service.Begin(extensionbroker.Policy{
		ExtensionID: "app.velvetproject.metadata.tmdb", AllowedHosts: []string{"api.themoviedb.org"},
		AllowedMethods: []string{http.MethodGet}, MaxRequests: 2, MaxRequestBytes: 1024,
		MaxResponseBytes: 4096, Timeout: 2 * time.Second, MaxRedirects: 1,
	})
	if err != nil {
		t.Fatalf("begin invocation: %v", err)
	}
	response, err := invocation.Do(context.Background(), extensionbroker.Request{
		RequestID: "request-1", Method: http.MethodGet, URL: "https://api.themoviedb.org/3/movie/11",
		Headers: map[string]string{"Accept": "application/json", "Accept-Language": "en-US,en;q=0.5"}, CredentialHandle: "provider-api",
	})
	if err != nil {
		t.Fatalf("execute request: %v", err)
	}
	if response.StatusCode != http.StatusOK || string(response.Body) != `{"id":11}` {
		t.Fatalf("unexpected response: %#v", response)
	}
	if len(audits.events) != 2 || audits.events[0].Outcome != "attempted" || audits.events[1].Outcome != "completed" {
		t.Fatalf("unexpected audit lifecycle: %#v", audits.events)
	}
	for _, event := range audits.events {
		serialized := event.ExtensionID + event.RequestID + event.Method + event.Host + event.Outcome
		if strings.Contains(serialized, "provider-secret") || strings.Contains(serialized, "/3/movie/11") {
			t.Fatalf("audit leaked a credential or URL path: %#v", event)
		}
	}
}

func TestInvocationDeniesUnapprovedHostsAndExhaustedBudgets(t *testing.T) {
	credentials, err := extensionbroker.NewEnvironmentCredentialStore(nil)
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	audits := &auditRecorder{}
	requests := 0
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: audits,
		RoundTripper: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			requests++
			return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}), MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	invocation, err := service.Begin(extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.tmdb",
		AllowedHosts: []string{"api.themoviedb.org"}, AllowedMethods: []string{http.MethodGet}, MaxRequests: 2,
		MaxRequestBytes: 0, MaxResponseBytes: 64, Timeout: time.Second, MaxRedirects: 0})
	if err != nil {
		t.Fatalf("begin invocation: %v", err)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "denied-1", Method: http.MethodGet,
		URL: "https://metadata.attacker.example/private"})
	if !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("unapproved host was not denied: %v", err)
	}
	if requests != 0 {
		t.Fatalf("denied request reached transport: %d", requests)
	}
	if len(audits.events) != 1 || audits.events[0].Host != "metadata.attacker.example" || audits.events[0].Outcome != "denied" {
		t.Fatalf("denied request was not redacted and audited: %#v", audits.events)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "allowed-1", Method: http.MethodGet,
		URL: "https://api.themoviedb.org/3/movie/11"})
	if err != nil {
		t.Fatalf("allowed request failed: %v", err)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "over-budget", Method: http.MethodGet,
		URL: "https://api.themoviedb.org/3/movie/12"})
	if !errors.Is(err, extensionbroker.ErrBudgetExhausted) {
		t.Fatalf("request budget was not enforced: %v", err)
	}
}

func TestPolicyRejectsNormalizedDuplicateHostsAndMethods(t *testing.T) {
	credentials, err := extensionbroker.NewEnvironmentCredentialStore(nil)
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: &auditRecorder{},
		RoundTripper: roundTripFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("invalid policy reached transport")
			return nil, nil
		}), MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	base := extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.tmdb",
		AllowedHosts:   []string{"api.themoviedb.org", "API.THEMOVIEDB.ORG"},
		AllowedMethods: []string{http.MethodGet}, MaxRequests: 1, MaxResponseBytes: 64,
		Timeout: time.Second}
	if _, err := service.Begin(base); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("normalized duplicate host was accepted: %v", err)
	}
	base.AllowedHosts = []string{"api.themoviedb.org"}
	base.AllowedMethods = []string{http.MethodGet, "get"}
	if _, err := service.Begin(base); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("normalized duplicate method was accepted: %v", err)
	}
	base.AllowedMethods = []string{http.MethodGet}
	invocation, err := service.Begin(base)
	if err != nil {
		t.Fatalf("begin valid policy: %v", err)
	}
	if _, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: "malformed-url",
		Method: http.MethodGet, URL: "%"}); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("malformed URL was not safely denied: %v", err)
	}
}

func TestInvocationRejectsOversizedResponsesAndCredentialedCrossHostRedirects(t *testing.T) {
	t.Setenv("VELVET_PLUGIN_CREDENTIAL_FIXTURE", "secret")
	credentials, err := extensionbroker.NewEnvironmentCredentialStore([]extensionbroker.EnvironmentCredentialBinding{{
		ExtensionID: "app.velvetproject.metadata.tmdb", Handle: "provider-api", EnvReference: "VELVET_PLUGIN_CREDENTIAL_FIXTURE",
		HeaderName: "Authorization", Prefix: "Bearer ",
	}})
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	audits := &auditRecorder{}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/redirect" {
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://images.themoviedb.org/resource"}},
				Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(strings.Repeat("x", 65))), Request: request}, nil
	})
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: audits,
		RoundTripper: transport, MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	invocation, err := service.Begin(extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.tmdb",
		AllowedHosts: []string{"api.themoviedb.org", "images.themoviedb.org"}, AllowedMethods: []string{http.MethodGet},
		MaxRequests: 2, MaxRequestBytes: 0, MaxResponseBytes: 64, Timeout: time.Second, MaxRedirects: 1})
	if err != nil {
		t.Fatalf("begin invocation: %v", err)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "oversized", Method: http.MethodGet,
		URL: "https://api.themoviedb.org/oversized"})
	if !errors.Is(err, extensionbroker.ErrResponseTooLarge) {
		t.Fatalf("oversized response was not rejected: %v", err)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "redirect", Method: http.MethodGet,
		URL: "https://api.themoviedb.org/redirect", CredentialHandle: "provider-api"})
	if !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("credentialed cross-host redirect was not rejected: %v", err)
	}
}

func TestInvocationRejectsPrivateResolvedAddressesBeforeDial(t *testing.T) {
	credentials, err := extensionbroker.NewEnvironmentCredentialStore(nil)
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	dials := 0
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: &auditRecorder{},
		Resolver: resolverFunc(func(_ context.Context, host string) ([]net.IPAddr, error) {
			if host != "api.themoviedb.org" {
				t.Fatalf("unexpected DNS name: %s", host)
			}
			return []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}, nil
		}), DialContext: func(context.Context, string, string) (net.Conn, error) {
			dials++
			return nil, errors.New("dial must not run")
		}, MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	invocation, err := service.Begin(extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.tmdb",
		AllowedHosts: []string{"api.themoviedb.org"}, AllowedMethods: []string{http.MethodGet}, MaxRequests: 1,
		MaxRequestBytes: 0, MaxResponseBytes: 64, Timeout: time.Second, MaxRedirects: 0})
	if err != nil {
		t.Fatalf("begin invocation: %v", err)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "private-address",
		Method: http.MethodGet, URL: "https://api.themoviedb.org/3/movie/11"})
	if !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("private DNS result was not denied: %v", err)
	}
	if dials != 0 {
		t.Fatalf("private DNS result reached the dialer: %d", dials)
	}
}

func TestInvocationFailureDoesNotExposeRequestPathOrCredential(t *testing.T) {
	t.Setenv("VELVET_PLUGIN_CREDENTIAL_FIXTURE", "provider-secret")
	credentials, err := extensionbroker.NewEnvironmentCredentialStore([]extensionbroker.EnvironmentCredentialBinding{{
		ExtensionID: "app.velvetproject.metadata.tmdb", Handle: "provider-api", EnvReference: "VELVET_PLUGIN_CREDENTIAL_FIXTURE",
		HeaderName: "Authorization", Prefix: "Bearer ",
	}})
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: &auditRecorder{},
		RoundTripper: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("provider-secret leaked from /private/provider/path")
		}), MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	invocation, err := service.Begin(extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.tmdb",
		AllowedHosts: []string{"api.themoviedb.org"}, AllowedMethods: []string{http.MethodGet}, MaxRequests: 1,
		MaxRequestBytes: 0, MaxResponseBytes: 64, Timeout: time.Second, MaxRedirects: 0})
	if err != nil {
		t.Fatalf("begin invocation: %v", err)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "redacted-failure",
		Method: http.MethodGet, URL: "https://api.themoviedb.org/private/provider/path", CredentialHandle: "provider-api"})
	if !errors.Is(err, extensionbroker.ErrRequestFailed) {
		t.Fatalf("request failure was not classified: %v", err)
	}
	if strings.Contains(err.Error(), "provider-secret") || strings.Contains(err.Error(), "/private/provider/path") {
		t.Fatalf("request failure exposed sensitive content: %v", err)
	}
}

func TestServiceBoundsConcurrencyAndHonorsCancellationWhileWaiting(t *testing.T) {
	credentials, err := extensionbroker.NewEnvironmentCredentialStore(nil)
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int64
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: &auditRecorder{},
		RoundTripper: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			calls.Add(1)
			close(started)
			select {
			case <-release:
				return &http.Response{StatusCode: http.StatusNoContent, Header: make(http.Header),
					Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
			case <-request.Context().Done():
				return nil, request.Context().Err()
			}
		}), MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	policy := extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.tmdb", AllowedHosts: []string{"api.themoviedb.org"},
		AllowedMethods: []string{http.MethodGet}, MaxRequests: 1, MaxRequestBytes: 0, MaxResponseBytes: 64,
		Timeout: time.Second, MaxRedirects: 0}
	first, err := service.Begin(policy)
	if err != nil {
		t.Fatalf("begin first invocation: %v", err)
	}
	firstResult := make(chan error, 1)
	go func() {
		_, runErr := first.Do(context.Background(), extensionbroker.Request{RequestID: "first", Method: http.MethodGet,
			URL: "https://api.themoviedb.org/first"})
		firstResult <- runErr
	}()
	<-started
	second, err := service.Begin(policy)
	if err != nil {
		t.Fatalf("begin second invocation: %v", err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = second.Do(cancelled, extensionbroker.Request{RequestID: "second", Method: http.MethodGet,
		URL: "https://api.themoviedb.org/second"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled admission wait returned %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("canceled queued request reached transport: %d calls", calls.Load())
	}
	close(release)
	if err := <-firstResult; err != nil {
		t.Fatalf("first request failed: %v", err)
	}
}

func TestCredentialBindingsCannotReferenceArbitraryEnvironmentSecrets(t *testing.T) {
	_, err := extensionbroker.NewEnvironmentCredentialStore([]extensionbroker.EnvironmentCredentialBinding{{
		ExtensionID: "app.velvetproject.metadata.tmdb", Handle: "provider-api", EnvReference: "DATABASE_PASSWORD",
		HeaderName: "Authorization", Prefix: "Bearer ",
	}})
	if !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("arbitrary environment credential reference was accepted: %v", err)
	}
}

type credentialStoreFunc func(context.Context, string, string) (extensionbroker.Credential, error)

func (function credentialStoreFunc) ResolveExtensionCredential(ctx context.Context, extensionID, handle string) (extensionbroker.Credential, error) {
	return function(ctx, extensionID, handle)
}

func TestInvocationCredentialsReplaceTheServiceStoreForThatInvocationOnly(t *testing.T) {
	serviceStore := credentialStoreFunc(func(context.Context, string, string) (extensionbroker.Credential, error) {
		return extensionbroker.Credential{HeaderName: "Authorization", HeaderValue: "Bearer operator-binding"}, nil
	})
	var seen []string
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		seen = append(seen, request.Header.Get("Authorization"))
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)),
			Request: request}, nil
	})
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: serviceStore, Audit: &auditRecorder{},
		RoundTripper: transport, MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	policy := extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.theporndb", AllowedHosts: []string{"api.theporndb.net"},
		AllowedMethods: []string{http.MethodGet}, MaxRequests: 2, MaxResponseBytes: 1024, Timeout: time.Second}
	request := extensionbroker.Request{RequestID: "r-1", Method: http.MethodGet, URL: "https://api.theporndb.net/scenes/1",
		CredentialHandle: "provider-bearer"}
	scoped := policy
	scoped.Credentials = credentialStoreFunc(func(_ context.Context, extensionID, handle string) (extensionbroker.Credential, error) {
		if extensionID != "app.velvetproject.metadata.theporndb" || handle != "provider-bearer" {
			return extensionbroker.Credential{}, extensionbroker.ErrCredentialUnavailable
		}
		return extensionbroker.Credential{HeaderName: "Authorization", HeaderValue: "Bearer provider-row-secret"}, nil
	})
	for _, value := range []extensionbroker.Policy{scoped, policy} {
		invocation, err := service.Begin(value)
		if err != nil {
			t.Fatalf("begin invocation: %v", err)
		}
		if _, err := invocation.Do(context.Background(), request); err != nil {
			t.Fatalf("brokered request failed: %v", err)
		}
	}
	if len(seen) != 2 || seen[0] != "Bearer provider-row-secret" || seen[1] != "Bearer operator-binding" {
		t.Fatalf("invocation credentials leaked across invocations: %q", seen)
	}
	scoped.Credentials = credentialStoreFunc(func(context.Context, string, string) (extensionbroker.Credential, error) {
		return extensionbroker.Credential{HeaderName: "Host", HeaderValue: "attacker.example"}, nil
	})
	invocation, _ := service.Begin(scoped)
	if _, err := invocation.Do(context.Background(), request); !errors.Is(err, extensionbroker.ErrCredentialUnavailable) {
		t.Fatalf("an invocation credential could set a forbidden header: %v", err)
	}
}

func TestProviderHostsWidenOneInvocationAndCredentialsReachOnlyCredentialedHosts(t *testing.T) {
	store := credentialStoreFunc(func(context.Context, string, string) (extensionbroker.Credential, error) {
		return extensionbroker.Credential{HeaderName: "ApiKey", HeaderValue: "provider-row-secret"}, nil
	})
	seen := map[string]string{}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		seen[request.URL.Hostname()] = request.Header.Get("ApiKey")
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{}`)),
			Request: request}, nil
	})
	audits := &auditRecorder{}
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: store, Audit: audits,
		RoundTripper: transport, MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	policy := extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.stashbox", ProviderEndpointHosts: true,
		AllowedMethods: []string{http.MethodGet, http.MethodPost}, MaxRequests: 8, MaxRequestBytes: 1024,
		MaxResponseBytes: 1024, Timeout: time.Second,
		ProviderHosts: []extensionbroker.ProviderHost{{Host: "StashDB.org", Credentials: true}, {Host: "images.stashdb.org"}}}
	invocation, err := service.Begin(policy)
	if err != nil {
		t.Fatalf("a provider-host policy without manifest hosts was refused: %v", err)
	}
	do := func(id, target, handle string) error {
		_, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: id, Method: http.MethodGet,
			URL: target, CredentialHandle: handle})
		return err
	}
	if err := do("endpoint", "https://stashdb.org/graphql", "provider-api-key"); err != nil {
		t.Fatalf("credentialed request to the approved endpoint host failed: %v", err)
	}
	if err := do("image", "https://images.stashdb.org/a.jpg", ""); err != nil {
		t.Fatalf("uncredentialed request to an approved image host failed: %v", err)
	}
	if err := do("image-credential", "https://images.stashdb.org/b.jpg", "provider-api-key"); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("a credential was allowed toward an image host: %v", err)
	}
	if err := do("other", "https://fansdb.cc/graphql", ""); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("an unapproved host was allowed: %v", err)
	}
	if seen["stashdb.org"] != "provider-row-secret" || seen["images.stashdb.org"] != "" || len(seen) != 2 {
		t.Fatalf("credentials reached the wrong hosts: %#v", seen)
	}
	denied := 0
	for _, event := range audits.events {
		if event.Outcome == "denied" {
			denied++
		}
	}
	if denied != 2 {
		t.Fatalf("denied provider-host requests were not audited: %#v", audits.events)
	}

	// Without the declaration provider hosts are refused, and a policy needs at
	// least one manifest host.
	undeclared := policy
	undeclared.ProviderEndpointHosts = false
	undeclared.AllowedHosts = []string{"api.example.org"}
	if _, err := service.Begin(undeclared); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("provider hosts were accepted without the declaration: %v", err)
	}
	undeclared.ProviderHosts = nil
	undeclared.AllowedHosts = nil
	if _, err := service.Begin(undeclared); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("a policy without any host was accepted: %v", err)
	}
	// Every host an administrator can approve fits: the endpoint plus the 50
	// image hosts a provider may record.
	many := policy
	many.ProviderHosts = []extensionbroker.ProviderHost{{Host: "stashdb.org", Credentials: true}}
	for index := range 50 {
		many.ProviderHosts = append(many.ProviderHosts, extensionbroker.ProviderHost{Host: fmt.Sprintf("img%d.stashdb.org", index)})
	}
	if _, err := service.Begin(many); err != nil {
		t.Fatalf("a provider's full set of approved hosts was refused: %v", err)
	}
	for _, invalid := range []string{"10.0.0.1", "*.stashdb.org", "localhost", "stashdb.org:8443"} {
		bad := policy
		bad.ProviderHosts = []extensionbroker.ProviderHost{{Host: invalid, Credentials: true}}
		if _, err := service.Begin(bad); !errors.Is(err, extensionbroker.ErrDenied) {
			t.Fatalf("invalid provider host %q was accepted: %v", invalid, err)
		}
	}
}

func TestRetryAfterReachesTheExtensionAsCoreMeasuredSeconds(t *testing.T) {
	credentials, err := extensionbroker.NewEnvironmentCredentialStore(nil)
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	var status atomic.Int64
	var retryAfter atomic.Value
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: &auditRecorder{},
		RoundTripper: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			value := retryAfter.Load().(string)
			if value == "an hour ahead" {
				value = time.Now().Add(time.Hour).UTC().Format(http.TimeFormat)
			}
			return &http.Response{StatusCode: int(status.Load()), Header: http.Header{"Retry-After": {value}},
				Body: io.NopCloser(strings.NewReader(`{}`)), Request: request}, nil
		}), MaxConcurrentRequests: 2})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	for _, tc := range []struct {
		name   string
		status int
		value  string
		header []string
		delay  time.Duration
	}{
		{"seconds on 429", http.StatusTooManyRequests, "3600", []string{"3600"}, time.Hour},
		{"HTTP-date on 429", http.StatusTooManyRequests, "an hour ahead", []string{"3600"}, time.Hour},
		{"seconds on 503", http.StatusServiceUnavailable, " 120 ", []string{"120"}, 2 * time.Minute},
		{"beyond a year is clamped", http.StatusTooManyRequests, "99999999999999999999", []string{"31536000"}, 365 * 24 * time.Hour},
		{"past HTTP-date is now", http.StatusTooManyRequests, "Sun, 06 Nov 1994 08:49:37 GMT", []string{"0"}, 0},
		{"negative is dropped", http.StatusTooManyRequests, "-5", nil, 0},
		{"malformed is dropped", http.StatusTooManyRequests, "soon", nil, 0},
		{"other statuses drop it", http.StatusOK, "3600", nil, 0},
		{"other errors drop it", http.StatusInternalServerError, "3600", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status.Store(int64(tc.status))
			retryAfter.Store(tc.value)
			invocation, err := service.Begin(extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.tmdb",
				AllowedHosts: []string{"api.themoviedb.org"}, AllowedMethods: []string{http.MethodGet}, MaxRequests: 1,
				MaxResponseBytes: 4096, Timeout: 2 * time.Second})
			if err != nil {
				t.Fatalf("begin invocation: %v", err)
			}
			response, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: "request-1",
				Method: http.MethodGet, URL: "https://api.themoviedb.org/3/movie/11"})
			if err != nil {
				t.Fatalf("broker request failed: %v", err)
			}
			if got := response.Headers.Values("Retry-After"); fmt.Sprint(got) != fmt.Sprint(tc.header) {
				t.Fatalf("Retry-After reached the extension as %q, want %q", got, tc.header)
			}
			if response.RetryAfter != tc.delay {
				t.Fatalf("Core measured Retry-After as %v, want %v", response.RetryAfter, tc.delay)
			}
		})
	}
}
