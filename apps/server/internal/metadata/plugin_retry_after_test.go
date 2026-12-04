package metadata_test

import (
	"context"
	"encoding/hex"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/metadata"
)

// TestMain lets the extension registry run this test binary as its WASI
// worker.
func TestMain(m *testing.M) {
	if len(os.Args) >= 4 && os.Args[1] == "extension-worker" {
		if err := extensions.RunWorkerCommand(context.Background(), os.Args[2:], os.Stdin, os.Stdout, os.Stderr); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

type brokerAuditDiscard struct{}

func (brokerAuditDiscard) RecordExtensionBrokerAudit(context.Context, extensionbroker.AuditEvent) error {
	return nil
}

type brokerRoundTrip func(*http.Request) (*http.Response, error)

func (function brokerRoundTrip) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

// TestBrokerObservedRetryAfterHoldsAPluginProvider runs the fake metadata
// plugin through the real extension registry and HTTP broker. The provider
// answers 429 with a Retry-After an hour out, as seconds or as an HTTP-date;
// the plugin reports only its own 30-second delay, and Core still holds the
// provider for the hour the broker saw.
func TestBrokerObservedRetryAfterHoldsAPluginProvider(t *testing.T) {
	module := filepath.Join(t.TempDir(), "metadata-provider-fake.wasm")
	build := exec.Command("go", "build", "-o", module, "../../examples/extensions/metadata-provider-fake")
	build.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fake metadata plugin: %v: %s", err, output)
	}
	wasm, err := os.ReadFile(module)
	if err != nil {
		t.Fatalf("read fake metadata plugin: %v", err)
	}
	for _, retryAfter := range []func() string{
		func() string { return "3600" },
		func() string { return time.Now().Add(time.Hour).UTC().Format(http.TimeFormat) },
	} {
		var mu sync.Mutex
		outbound := 0
		credentials, err := extensionbroker.NewEnvironmentCredentialStore(nil)
		if err != nil {
			t.Fatalf("create credential store: %v", err)
		}
		broker, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: brokerAuditDiscard{},
			RoundTripper: brokerRoundTrip(func(request *http.Request) (*http.Response, error) {
				mu.Lock()
				outbound++
				mu.Unlock()
				return &http.Response{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": {retryAfter()}},
					Body: io.NopCloser(strings.NewReader(`{}`)), Request: request}, nil
			}), MaxConcurrentRequests: 2})
		if err != nil {
			t.Fatalf("create broker: %v", err)
		}
		registry, err := extensions.NewRegistry(t.TempDir())
		if err != nil {
			t.Fatalf("create registry: %v", err)
		}
		registry.SetHTTPBroker(broker)
		manifest := extensions.Manifest{ID: "app.velvetproject.metadata.fixture", Name: "Metadata Fixture", Version: "1.2.3",
			ContractRange: extensions.ContractVersion, Executable: "metadata-provider-fake.wasm",
			Permissions: []extensions.Permission{extensions.PermissionHTTPFetch},
			Resources:   []string{extensions.MetadataProviderResource},
			ResourceContracts: map[string][]string{
				extensions.MetadataProviderResource: {extensions.MetadataProviderContract}},
			HTTPBroker: &extensions.HTTPBrokerDeclaration{AllowedHosts: []string{"provider.example"},
				AllowedMethods: []string{http.MethodGet}, MaxRequests: 4, MaxResponseBytes: 4096, TimeoutSeconds: 5},
			Limits: extensions.Limits{TimeoutSeconds: 60, MaxConcurrentTasks: 2, MaxResponseBytes: 1 << 20}}
		digest := hex.EncodeToString(make([]byte, 32))
		ctx := context.Background()
		if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, wasm, digest); err != nil {
			t.Fatalf("install fake metadata plugin: %v", err)
		}
		if _, _, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
			t.Fatalf("activate fake metadata plugin: %v", err)
		}
		if _, err := registry.CompleteActivation(ctx, manifest.ID); err != nil {
			t.Fatalf("complete fake metadata plugin activation: %v", err)
		}

		repository := pluginRepository()
		repository.provider.SecretReference = ""
		repository.entity.Entity.Name = "fetch"
		service := metadata.New(repository, metadata.Config{Secrets: secretResolverStub{}, Plugins: registry})
		before := time.Now()
		_, err = service.Run(ctx, "provider-1", "scene-1", "operator-1")
		retryAt := metadata.RetryAt(err)
		if !hasFailureCode(err, "rate_limited") || retryAt.Before(before.Add(time.Hour-time.Second)) ||
			retryAt.After(time.Now().Add(time.Hour+time.Second)) {
			t.Fatalf("Retry-After %q did not hold the provider for an hour: %v retry=%v", retryAfter(), err, retryAt)
		}
		_, err = service.Run(ctx, "provider-1", "scene-1", "operator-1")
		mu.Lock()
		requests := outbound
		mu.Unlock()
		if !hasFailureCode(err, "rate_limited") || !metadata.RetryAt(err).Equal(retryAt) || requests != 1 {
			t.Fatalf("the hold did not suppress the provider: %v requests=%d", err, requests)
		}
	}
}
