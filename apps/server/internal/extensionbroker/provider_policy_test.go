package extensionbroker_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

func okResponse(request *http.Request) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(`{}`)), Request: request}
}

func baseURLPolicy(baseURL string) extensionbroker.Policy {
	return extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.selfhosted", ProviderEndpointHosts: true,
		ProviderHosts:   []extensionbroker.ProviderHost{{Host: "media.example.com", Credentials: true}, {Host: "images.example.com"}},
		ProviderBaseURL: baseURL, AllowedMethods: []string{http.MethodGet}, MaxRequests: 16,
		MaxResponseBytes: 4096, Timeout: 2 * time.Second}
}

func TestProviderBaseURLConfinesRequestsToItsPath(t *testing.T) {
	seen := []string{}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		seen = append(seen, request.URL.String())
		return okResponse(request), nil
	})
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentialStoreFunc(nil), Audit: &auditRecorder{},
		RoundTripper: transport, MaxConcurrentRequests: 2})
	if err != nil {
		t.Fatal(err)
	}
	invocation, err := service.Begin(baseURLPolicy("https://media.example.com/app"))
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	allowed := []string{"https://media.example.com/app", "https://media.example.com/app/api/v3/status?x=1",
		"https://images.example.com/anything.jpg"}
	denied := []string{"https://media.example.com/", "https://media.example.com/apples", "https://media.example.com/other/app",
		"https://media.example.com/app/../admin", "https://media.example.com/app/./api", "https://media.example.com/app/%2e%2e/admin",
		"https://media.example.com:8443/app/api"}
	for index, target := range append(allowed, denied...) {
		_, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: "r" + string(rune('a'+index)),
			Method: http.MethodGet, URL: target})
		wantDenied := index >= len(allowed)
		if wantDenied != errors.Is(err, extensionbroker.ErrDenied) || (!wantDenied && err != nil) {
			t.Fatalf("%s: err=%v, want denied=%v", target, err, wantDenied)
		}
	}
	if len(seen) != len(allowed) {
		t.Fatalf("transport saw %v", seen)
	}
}

func TestProviderBaseURLPolicyIsValidated(t *testing.T) {
	for _, baseURL := range []string{"http://media.example.com", "https://user@media.example.com", "https://media.example.com/app?q=1",
		"https://media.example.com/app#x", "https://media.example.com:8443", "https://10.0.0.5", "https://media.example.com/a/../b",
		"https://media.example.com/a%20b", "media.example.com"} {
		if err := extensionbroker.ValidatePolicy(baseURLPolicy(baseURL)); !errors.Is(err, extensionbroker.ErrDenied) {
			t.Fatalf("%s: accepted", baseURL)
		}
	}
	policy := baseURLPolicy("https://media.example.com/app/")
	policy.MaxRedirects = 1
	if err := extensionbroker.ValidatePolicy(policy); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatal("a base URL policy allowed redirects")
	}
	policy = baseURLPolicy("https://media.example.com")
	policy.ProviderEndpointHosts, policy.ProviderHosts = false, nil
	policy.AllowedHosts = []string{"media.example.com"}
	if err := extensionbroker.ValidatePolicy(policy); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatal("a base URL needs provider endpoint hosts")
	}
	if err := extensionbroker.ValidatePolicy(baseURLPolicy("https://Media.Example.com/app/")); err != nil {
		t.Fatalf("valid base URL refused: %v", err)
	}
}

func TestProviderBaseURLKeepsTheConnectTimeAddressCheck(t *testing.T) {
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentialStoreFunc(nil), Audit: &auditRecorder{},
		MaxConcurrentRequests: 1,
		Resolver: resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
			return []net.IPAddr{{IP: net.ParseIP("192.168.1.20")}}, nil
		}),
		DialContext: func(context.Context, string, string) (net.Conn, error) {
			t.Fatal("dialed a private address")
			return nil, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	invocation, err := service.Begin(baseURLPolicy("https://media.example.com/app"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: "private", Method: http.MethodGet,
		URL: "https://media.example.com/app/status"}); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("private address err = %v", err)
	}
}

func TestProviderBaseURLRefusesRedirects(t *testing.T) {
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path == "/app/start" {
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"/app/next"}},
				Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
		}
		t.Fatalf("followed a redirect to %s", request.URL)
		return nil, nil
	})
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentialStoreFunc(nil), Audit: &auditRecorder{},
		RoundTripper: transport, MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatal(err)
	}
	invocation, err := service.Begin(baseURLPolicy("https://media.example.com/app"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: "redirect", Method: http.MethodGet,
		URL: "https://media.example.com/app/start"}); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("redirect err = %v", err)
	}
}

func pacedPolicy(extensionID string, interval time.Duration) extensionbroker.Policy {
	return extensionbroker.Policy{ExtensionID: extensionID, AllowedHosts: []string{"api.example.com", "cdn.example.com"},
		AllowedMethods: []string{http.MethodGet}, MaxRequests: 4, MaxResponseBytes: 4096, Timeout: 2 * time.Second,
		MinRequestIntervals: map[string]time.Duration{"api.example.com": interval}}
}

func TestRequestPacingSpacesRequestsPerExtensionAndHostAcrossInvocations(t *testing.T) {
	var mu sync.Mutex
	times := map[string][]time.Time{}
	transport := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		mu.Lock()
		key := request.Header.Get("User-Agent") + " " + request.URL.Hostname()
		times[key] = append(times[key], time.Now())
		mu.Unlock()
		return okResponse(request), nil
	})
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentialStoreFunc(nil), Audit: &auditRecorder{},
		RoundTripper: transport, MaxConcurrentRequests: 8})
	if err != nil {
		t.Fatal(err)
	}
	const interval = 150 * time.Millisecond
	do := func(extensionID, host, id string) {
		invocation, err := service.Begin(pacedPolicy(extensionID, interval))
		if err != nil {
			t.Error(err)
			return
		}
		if _, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: id, Method: http.MethodGet,
			URL: "https://" + host + "/x", Headers: map[string]string{"User-Agent": extensionID}}); err != nil {
			t.Error(err)
		}
	}
	var wait sync.WaitGroup
	for index, job := range [][2]string{{"app.velvetproject.one", "api.example.com"}, {"app.velvetproject.one", "api.example.com"},
		{"app.velvetproject.one", "api.example.com"}, {"app.velvetproject.one", "cdn.example.com"}, {"app.velvetproject.one", "cdn.example.com"},
		{"app.velvetproject.two", "api.example.com"}} {
		wait.Add(1)
		go func() {
			defer wait.Done()
			do(job[0], job[1], "pace-"+string(rune('a'+index)))
		}()
	}
	wait.Wait()
	paced := times["app.velvetproject.one api.example.com"]
	if len(paced) != 3 {
		t.Fatalf("paced requests = %d", len(paced))
	}
	earliest, latest := paced[0], paced[0]
	for _, at := range paced {
		if at.Before(earliest) {
			earliest = at
		}
		if at.After(latest) {
			latest = at
		}
	}
	if spread := latest.Sub(earliest); spread < 2*interval-20*time.Millisecond {
		t.Fatalf("three paced requests spread over only %v", spread)
	}
	for _, key := range []string{"app.velvetproject.one cdn.example.com", "app.velvetproject.two api.example.com"} {
		if len(times[key]) == 0 {
			t.Fatalf("%s was not sent", key)
		}
		if gap := times[key][0].Sub(earliest); gap > interval {
			t.Fatalf("%s waited %v for another key's pacing", key, gap)
		}
	}
}

func TestRequestPacingWaitHonorsCancellation(t *testing.T) {
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentialStoreFunc(nil), Audit: &auditRecorder{},
		RoundTripper:          roundTripFunc(func(request *http.Request) (*http.Response, error) { return okResponse(request), nil }),
		MaxConcurrentRequests: 2})
	if err != nil {
		t.Fatal(err)
	}
	first, _ := service.Begin(pacedPolicy("app.velvetproject.one", time.Minute))
	if _, err := first.Do(context.Background(), extensionbroker.Request{RequestID: "first", Method: http.MethodGet,
		URL: "https://api.example.com/x"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	second, _ := service.Begin(pacedPolicy("app.velvetproject.one", time.Minute))
	started := time.Now()
	if _, err := second.Do(ctx, extensionbroker.Request{RequestID: "second", Method: http.MethodGet,
		URL: "https://api.example.com/x"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("canceled wait err = %v", err)
	}
	if time.Since(started) > 2*time.Second {
		t.Fatal("the pacing wait ignored cancellation")
	}
}

func TestRequestPacingPolicyIsBounded(t *testing.T) {
	for _, intervals := range []map[string]time.Duration{
		{"api.example.com": 0}, {"api.example.com": -time.Second}, {"api.example.com": time.Minute + time.Millisecond},
		{"10.0.0.1": time.Second}, {"*.example.com": time.Second},
	} {
		policy := pacedPolicy("app.velvetproject.one", time.Second)
		policy.MinRequestIntervals = intervals
		if err := extensionbroker.ValidatePolicy(policy); !errors.Is(err, extensionbroker.ErrDenied) {
			t.Fatalf("%v accepted", intervals)
		}
	}
}
