package extensions

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

// fakeAPIKey stands in for a TMDB v3 API Key; fakeReadToken for an API Read
// Access Token. Neither is a real credential.
const (
	fakeAPIKey    = "0123456789abcdef0123456789abcdef"
	fakeReadToken = "eyJhbGciOiJIUzI1NiJ9.eyJhdWQiOiJmYWtlIn0.c2lnbmF0dXJl"
)

func queryKeyFixtureManifest() Manifest {
	manifest := metadataFixtureManifest()
	broker := *manifest.HTTPBroker
	broker.CredentialHandles = []string{MetadataCredentialBearer, MetadataCredentialQueryAPIKey}
	manifest.HTTPBroker = &broker
	return manifest
}

// Core derives the kind from the stored value: exactly 32 hex characters is
// an API key, anything else bearer. It catches a kind keyed on length alone,
// on case, or reported for no credential. Pure, microseconds.
func TestMetadataCredentialKindIsDerivedFromTheValue(t *testing.T) {
	t.Parallel()
	for value, want := range map[string]string{
		"":                                 "",
		fakeAPIKey:                         MetadataCredentialKindAPIKey,
		strings.ToUpper(fakeAPIKey):        MetadataCredentialKindAPIKey,
		fakeAPIKey[:31]:                    MetadataCredentialKindBearer,
		fakeAPIKey + "0":                   MetadataCredentialKindBearer,
		"0123456789abcdef0123456789abcdeg": MetadataCredentialKindBearer,
		fakeReadToken:                      MetadataCredentialKindBearer,
	} {
		if got := MetadataCredentialKind(value); got != want {
			t.Errorf("MetadataCredentialKind(%d chars) = %q, want %q", len(value), got, want)
		}
	}
}

// The reserved query handle resolves only to Core's fixed api_key parameter,
// only for an API key, and only for the bound extension; a token never goes
// in a URL, and the bearer handle is unchanged. It catches a query handle that
// leaks a token into a URL or serves another extension. Pure, microseconds.
func TestMetadataQueryHandleResolvesOnlyAnAPIKeyAsTheFixedParameter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	key := metadataCredentialStore{extensionID: metadataFixtureID, value: fakeAPIKey}
	if credential, err := key.ResolveExtensionCredential(ctx, metadataFixtureID, MetadataCredentialQueryAPIKey); err != nil ||
		credential != (extensionbroker.Credential{QueryName: "api_key", QueryValue: fakeAPIKey}) {
		t.Fatalf("query handle = %#v, %v", credential, err)
	}
	if credential, err := key.ResolveExtensionCredential(ctx, metadataFixtureID, MetadataCredentialBearer); err != nil ||
		credential != (extensionbroker.Credential{HeaderName: "Authorization", HeaderValue: "Bearer " + fakeAPIKey}) {
		t.Fatalf("bearer handle changed for an API key: %#v, %v", credential, err)
	}
	token := metadataCredentialStore{extensionID: metadataFixtureID, value: fakeReadToken}
	if _, err := token.ResolveExtensionCredential(ctx, metadataFixtureID, MetadataCredentialQueryAPIKey); !errors.Is(err,
		extensionbroker.ErrCredentialUnavailable) {
		t.Fatalf("a token resolved into a URL parameter: %v", err)
	}
	if _, err := key.ResolveExtensionCredential(ctx, "app.velvetproject.metadata.other", MetadataCredentialQueryAPIKey); !errors.Is(err,
		extensionbroker.ErrCredentialUnavailable) {
		t.Fatalf("another extension resolved the query handle: %v", err)
	}
}

// End to end through a real WASM guest and the runner: a plugin declaring
// both handles is told the kind (never the value), picks the query handle for
// an API key and the bearer handle for a token, and the broker puts each
// where it belongs. A provider that echoes the URL reaches the plugin, and so
// the stored claim, with the key redacted. A plugin without the query handle
// is not told the kind at all. It catches a kind that is missing, wrong, sent
// to every plugin, or a key that reaches the plugin. Three guest invocations,
// about 100 ms after the shared guest build.
func TestMetadataProviderTellsTheKindAndBrokersEachKindInItsPlace(t *testing.T) {
	t.Parallel()
	fixture := newMetadataFixture(t, queryKeyFixtureManifest(), []Permission{PermissionHTTPFetch, PermissionProviderCredential})
	fixture.respond = func(request *http.Request) *http.Response {
		body := fmt.Sprintf(`{"id":%q}`, request.URL.String())
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
	}
	result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
		metadataCall("fetch", "remote-7", fakeAPIKey))
	if err != nil || result.Outcome != MetadataOutcomeMatched || len(result.Claims) != 1 {
		t.Fatalf("API key fetch failed: %#v %v", result, err)
	}
	seen := fixture.seen()
	if len(seen) != 1 || seen[0].URL.String() != "https://provider.example/lookup/remote-7?api_key="+fakeAPIKey ||
		seen[0].Header.Get("Authorization") != "" {
		t.Fatalf("the API key was not sent as the api_key parameter only: %#v", seen)
	}
	claim := string(result.Claims[0].Value) + string(result.Claims[0].Evidence)
	if strings.Contains(claim, fakeAPIKey) || !strings.Contains(claim, "api_key=[redacted]") ||
		!strings.Contains(claim, `\"credentialKind\":\"api_key\"`) {
		t.Fatalf("the plugin saw the key or not its kind: %s", claim)
	}

	result, err = fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
		metadataCall("fetch", "remote-7", fakeReadToken))
	seen = fixture.seen()
	if err != nil || result.Outcome != MetadataOutcomeMatched || len(seen) != 2 ||
		seen[1].URL.String() != "https://provider.example/lookup/remote-7" ||
		seen[1].Header.Get("Authorization") != "Bearer "+fakeReadToken ||
		!strings.Contains(string(result.Claims[0].Evidence), `\"credentialKind\":\"bearer\"`) ||
		strings.Contains(string(result.Claims[0].Evidence), fakeReadToken) {
		t.Fatalf("the token did not stay a Bearer header: %#v %v", seen, err)
	}

	bearerOnly := newMetadataFixture(t, metadataFixtureManifest(), []Permission{PermissionHTTPFetch, PermissionProviderCredential})
	result, err = bearerOnly.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID,
		metadataCall("echo", "", fakeAPIKey))
	if err != nil || result.Outcome != MetadataOutcomeMatched || strings.Contains(string(result.Claims[0].Evidence), "credentialKind") {
		t.Fatalf("a plugin without the query handle was told the kind: %#v %v", result, err)
	}
}

// A failing brokered fetch with an API key (an upstream error whose body and
// headers echo the key, and a host the key may not reach) leaves no key in
// the result, the error, the metadata invocation audit, or the server log. The
// test replaces the process logger, so it does not run in parallel. Two guest
// invocations, about 100 ms after the shared guest build.
func TestMetadataProviderFailuresWithAnAPIKeyNeverRecordIt(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	audit := &capabilityAuditRecorder{}
	fixture := newMetadataFixture(t, queryKeyFixtureManifest(), []Permission{PermissionHTTPFetch, PermissionProviderCredential})
	fixture.registry.SetCapabilityAuditRecorder(audit)
	fixture.respond = func(request *http.Request) *http.Response {
		return &http.Response{StatusCode: http.StatusInternalServerError,
			Header: http.Header{"Content-Type": {"text/plain; key=" + fakeAPIKey}},
			Body:   io.NopCloser(strings.NewReader("upstream failed for " + request.URL.String()))}
	}
	var texts []string
	for _, call := range []MetadataProviderCall{metadataCall("fetch", "remote-7", fakeAPIKey),
		metadataCall("image-host", "image.example", fakeAPIKey)} {
		call.ApprovedHosts = MetadataApprovedHosts{Images: []string{"image.example"}}
		result, err := fixture.registry.InvokeMetadataProvider(context.Background(), metadataFixtureID, call)
		if err != nil || result.Outcome != MetadataOutcomeMatched && result.Outcome != MetadataOutcomeFailed {
			t.Fatalf("%s: %#v %v", call.Request.Entity.Name, result, err)
		}
		texts = append(texts, fmt.Sprintf("%#v %v", result, err))
	}
	if len(fixture.seen()) != 1 {
		t.Fatalf("the key reached a host it may not: %d requests", len(fixture.seen()))
	}
	for _, text := range append(texts, logs.String(), fmt.Sprintf("%#v", audit.events)) {
		if strings.Contains(text, fakeAPIKey) {
			t.Fatalf("a failure recorded the key: %s", text)
		}
	}
}
