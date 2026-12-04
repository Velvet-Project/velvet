package extensionbroker_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

// fakeQueryKey stands in for a TMDB v3 API Key; no real credential is used.
const fakeQueryKey = "0123456789abcdef0123456789abcdef"

func queryKeyStore() credentialStoreFunc {
	return func(context.Context, string, string) (extensionbroker.Credential, error) {
		return extensionbroker.Credential{QueryName: "api_key", QueryValue: fakeQueryKey}, nil
	}
}

func queryKeyPolicy(store extensionbroker.CredentialStore) extensionbroker.Policy {
	return extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.tmdb", AllowedHosts: []string{"api.themoviedb.org"},
		ProviderEndpointHosts: true, ProviderHosts: []extensionbroker.ProviderHost{{Host: "image.tmdb.org"}},
		AllowedMethods: []string{http.MethodGet}, MaxRequests: 8, MaxResponseBytes: 4096, Timeout: 2 * time.Second,
		MaxRedirects: 1, Credentials: store}
}

func newQueryKeyBroker(t *testing.T, transport roundTripFunc) (*extensionbroker.Service, *auditRecorder) {
	t.Helper()
	audits := &auditRecorder{}
	service, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: queryKeyStore(), Audit: audits,
		RoundTripper: transport, MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	return service, audits
}

// A query credential is appended to the extension's URL only on the wire, to
// a credentialed host, after the extension's own parameters; the extension
// never sees it, not even when the provider echoes the URL back. It catches a
// key sent as a header, sent to an image host, combined with a parameter the
// extension wrote, or returned to the extension in a body or header. A few
// in-memory round trips, well under 10 ms.
func TestQueryCredentialIsAppendedOnTheWireAndNeverReturnedToTheExtension(t *testing.T) {
	t.Parallel()
	var wire []*http.Request
	service, audits := newQueryKeyBroker(t, func(request *http.Request) (*http.Response, error) {
		wire = append(wire, request)
		echo := fmt.Sprintf(`{"url":%q,"key":"%s"}`, request.URL.String(), fakeQueryKey)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Etag": {`"` + fakeQueryKey + `"`}},
			Body: io.NopCloser(strings.NewReader(echo)), Request: request}, nil
	})
	invocation, err := service.Begin(queryKeyPolicy(nil))
	if err != nil {
		t.Fatalf("begin invocation: %v", err)
	}
	response, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: "search", Method: http.MethodGet,
		URL: "https://api.themoviedb.org/3/search/movie?query=Heat", CredentialHandle: "provider-query-api-key"})
	if err != nil {
		t.Fatalf("brokered request failed: %v", err)
	}
	if len(wire) != 1 || wire[0].URL.String() != "https://api.themoviedb.org/3/search/movie?query=Heat&api_key="+fakeQueryKey ||
		wire[0].Header.Get("Authorization") != "" || wire[0].Header.Get("Api_key") != "" {
		t.Fatalf("the key did not join only the query on the wire: %#v", wire)
	}
	if strings.Contains(string(response.Body), fakeQueryKey) || !strings.Contains(string(response.Body), "api_key=[redacted]") ||
		strings.Contains(fmt.Sprint(response.Headers), fakeQueryKey) {
		t.Fatalf("the extension saw the key: %s %v", response.Body, response.Headers)
	}
	if strings.Contains(fmt.Sprintf("%#v", audits.events), fakeQueryKey) {
		t.Fatalf("an audit event recorded the key: %#v", audits.events)
	}

	// The extension cannot name the parameter itself, in any spelling, nor
	// hide it behind a query the broker cannot read.
	for _, target := range []string{
		"https://api.themoviedb.org/3/movie/1?api_key=chosen-by-the-plugin",
		"https://api.themoviedb.org/3/movie/1?API_KEY=chosen-by-the-plugin",
		"https://api.themoviedb.org/3/movie/1?api%5Fkey=chosen-by-the-plugin",
		"https://api.themoviedb.org/3/movie/1?a=1;api_key=chosen-by-the-plugin",
	} {
		_, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: "again", Method: http.MethodGet,
			URL: target, CredentialHandle: "provider-query-api-key"})
		if !errors.Is(err, extensionbroker.ErrDenied) {
			t.Errorf("%s: %v, want a denial", target, err)
		}
	}
	// An image host never receives the key.
	if _, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: "image", Method: http.MethodGet,
		URL: "https://image.tmdb.org/t/p/w342/a.jpg", CredentialHandle: "provider-query-api-key"}); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("a non-credentialed host was offered the key: %v", err)
	}
	if len(wire) != 1 {
		t.Fatalf("a refused request reached the wire: %d requests", len(wire))
	}
}

// A store answer that is both a header and a query parameter, or names a
// parameter outside the reserved shape, is no credential at all. It catches a
// store bug turning into a stray header or an arbitrary parameter name. In
// memory, well under 10 ms.
func TestQueryCredentialMustBeExactlyOneWellFormedParameter(t *testing.T) {
	t.Parallel()
	service, _ := newQueryKeyBroker(t, func(request *http.Request) (*http.Response, error) {
		t.Errorf("a malformed credential reached the wire: %s", request.URL.Redacted())
		return nil, errors.New("unexpected request")
	})
	for name, credential := range map[string]extensionbroker.Credential{
		"both":      {HeaderName: "Authorization", HeaderValue: "Bearer x", QueryName: "api_key", QueryValue: fakeQueryKey},
		"no name":   {QueryValue: fakeQueryKey},
		"no value":  {QueryName: "api_key"},
		"bad name":  {QueryName: "api key", QueryValue: fakeQueryKey},
		"new line":  {QueryName: "api_key", QueryValue: fakeQueryKey + "\n"},
		"uppercase": {QueryName: "API_KEY", QueryValue: fakeQueryKey},
	} {
		invocation, err := service.Begin(queryKeyPolicy(credentialStoreFunc(func(context.Context, string, string) (extensionbroker.Credential, error) {
			return credential, nil
		})))
		if err != nil {
			t.Fatalf("begin invocation: %v", err)
		}
		_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "r", Method: http.MethodGet,
			URL: "https://api.themoviedb.org/3/movie/1", CredentialHandle: "provider-query-api-key"})
		if !errors.Is(err, extensionbroker.ErrCredentialUnavailable) {
			t.Errorf("%s: %v, want credential unavailable", name, err)
		}
	}
}

// Every way a brokered request with a query credential can fail (an upstream
// transport error quoting the URL, a timeout, a refused redirect whose
// Location repeats the key, a refused host) yields error and audit text with
// no key in it, although net/http's own errors quote the full URL. The
// timeout is a 1 ns request deadline the transport waits out on the request
// context, so its outcome never depends on scheduling. In memory, well under
// 10 ms.
func TestQueryCredentialFailuresNeverQuoteTheKey(t *testing.T) {
	t.Parallel()
	for name, example := range map[string]struct {
		timeout   time.Duration
		url       string
		transport roundTripFunc
		want      error
	}{
		"upstream error": {url: "https://api.themoviedb.org/3/movie/1", want: extensionbroker.ErrRequestFailed,
			transport: func(request *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("connection reset while reading %s", request.URL)
			}},
		"timeout": {timeout: time.Nanosecond, url: "https://api.themoviedb.org/3/movie/1", want: context.DeadlineExceeded,
			transport: func(request *http.Request) (*http.Response, error) {
				<-request.Context().Done()
				return nil, request.Context().Err()
			}},
		"redirect refusal": {url: "https://api.themoviedb.org/3/movie/1", want: extensionbroker.ErrDenied,
			transport: func(request *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusFound, Header: http.Header{
					"Location": {"https://elsewhere.example/?" + request.URL.RawQuery}},
					Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
			}},
		"host refusal": {url: "https://image.tmdb.org/t/p/w342/a.jpg", want: extensionbroker.ErrDenied,
			transport: func(request *http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("unexpected request to %s", request.URL)
			}},
	} {
		service, audits := newQueryKeyBroker(t, example.transport)
		policy := queryKeyPolicy(nil)
		if example.timeout > 0 {
			policy.Timeout = example.timeout
		}
		invocation, err := service.Begin(policy)
		if err != nil {
			t.Fatalf("%s: begin invocation: %v", name, err)
		}
		_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "r", Method: http.MethodGet,
			URL: example.url, CredentialHandle: "provider-query-api-key"})
		if !errors.Is(err, example.want) {
			t.Errorf("%s: %v, want %v", name, err, example.want)
		}
		if err != nil && strings.Contains(err.Error(), fakeQueryKey) {
			t.Errorf("%s: the error quotes the key: %v", name, err)
		}
		if strings.Contains(fmt.Sprintf("%#v", audits.events), fakeQueryKey) {
			t.Errorf("%s: an audit event records the key: %#v", name, audits.events)
		}
	}
}
