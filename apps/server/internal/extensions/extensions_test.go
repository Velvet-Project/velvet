package extensions

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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
)

type extensionBrokerAudit struct{}

func (extensionBrokerAudit) RecordExtensionBrokerAudit(context.Context, extensionbroker.AuditEvent) error {
	return nil
}

type deletingCapabilityBroker struct{ deleted []string }

type transferableCapabilityBroker struct {
	snapshot []byte
	imported []byte
	failNext bool
}

func (broker *transferableCapabilityBroker) DeleteExtensionData(context.Context, string) error {
	return nil
}

// dataOwnerMux installs owner as the only broker-owned data on a new mux.
func dataOwnerMux(t *testing.T, owner CapabilityDataEraser) *CapabilityMux {
	t.Helper()
	mux := NewCapabilityMux()
	if err := mux.RegisterDataOwner(owner); err != nil {
		t.Fatal(err)
	}
	return mux
}

func (broker *transferableCapabilityBroker) ExportExtensionData(_ context.Context, _ string, destination io.Writer) error {
	_, err := destination.Write(broker.snapshot)
	return err
}

func (broker *transferableCapabilityBroker) ImportExtensionData(_ context.Context, _ string, source io.Reader) error {
	if broker.failNext {
		broker.failNext = false
		return errors.New("injected broker restore failure")
	}
	var err error
	broker.imported, err = io.ReadAll(source)
	if err == nil {
		broker.snapshot = append([]byte(nil), broker.imported...)
	}
	return err
}

func (broker *deletingCapabilityBroker) DeleteExtensionData(_ context.Context, extensionID string) error {
	broker.deleted = append(broker.deleted, extensionID)
	return nil
}

type extensionBrokerRoundTrip func(*http.Request) (*http.Response, error)

func (function extensionBrokerRoundTrip) RoundTrip(request *http.Request) (*http.Response, error) {
	return function(request)
}

func testManifest() Manifest {
	return Manifest{ID: "app.velvetproject.example", Name: "Example", Version: "1.0.0", ContractRange: ContractVersion,
		Executable: "example.wasm", Permissions: []Permission{PermissionCatalogRead, PermissionEventsRead, PermissionTasksRun, PermissionUserData},
		Events: []string{"catalog.changed"}, Tasks: []string{"migrate", "rebuild"}, Routes: []string{"/extensions/app.velvetproject.example/status"},
		Resources: []string{"profile"}, Limits: Limits{TimeoutSeconds: testTimeoutSeconds(10), MaxConcurrentTasks: 1,
			MaxEventRetries: 3, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
}

func TestManifestRequiresReviewedHTTPBrokerDeclarations(t *testing.T) {
	t.Parallel()
	manifest := testManifest()
	manifest.Permissions = append(manifest.Permissions, PermissionHTTPFetch, PermissionProviderCredential)
	manifest.HTTPBroker = &HTTPBrokerDeclaration{AllowedHosts: []string{"api.themoviedb.org"},
		AllowedMethods: []string{http.MethodGet}, CredentialHandles: []string{"provider-api"}, MaxRequests: 4,
		MaxRequestBytes: 1024, MaxResponseBytes: 4096, TimeoutSeconds: 5, MaxRedirects: 1}
	if err := ValidateManifest(manifest); err != nil {
		t.Fatalf("valid broker declaration was rejected: %v", err)
	}
	manifest.HTTPBroker.AllowedHosts = []string{"*.themoviedb.org"}
	if err := ValidateManifest(manifest); err == nil {
		t.Fatal("wildcard broker host was accepted")
	}
	manifest.HTTPBroker.AllowedHosts = []string{"api.themoviedb.org"}
	manifest.Permissions = []Permission{PermissionHTTPFetch}
	if err := ValidateManifest(manifest); err == nil {
		t.Fatal("credential handle was accepted without the credential permission")
	}
}

func TestRegistryDerivesBrokerPolicyFromReviewedManifestAndGrants(t *testing.T) {
	t.Setenv("VELVET_PLUGIN_CREDENTIAL_FIXTURE", "provider-secret")
	credentials, err := extensionbroker.NewEnvironmentCredentialStore([]extensionbroker.EnvironmentCredentialBinding{{
		ExtensionID: "app.velvetproject.example", Handle: "provider-api", EnvReference: "VELVET_PLUGIN_CREDENTIAL_FIXTURE",
		HeaderName: "Authorization", Prefix: "Bearer ",
	}})
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	broker, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: extensionBrokerAudit{},
		RoundTripper: extensionBrokerRoundTrip(func(request *http.Request) (*http.Response, error) {
			if request.Header.Get("Authorization") != "Bearer provider-secret" {
				t.Fatal("reviewed credential handle was not injected")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
				Body: io.NopCloser(strings.NewReader("ok")), Request: request}, nil
		}), MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create HTTP broker: %v", err)
	}
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	registry.SetHTTPBroker(broker)
	manifest := testManifest()
	manifest.Permissions = append(manifest.Permissions, PermissionHTTPFetch, PermissionProviderCredential)
	manifest.HTTPBroker = &HTTPBrokerDeclaration{AllowedHosts: []string{"api.themoviedb.org"},
		AllowedMethods: []string{http.MethodGet}, CredentialHandles: []string{"provider-api"}, MaxRequests: 1,
		MaxRequestBytes: 0, MaxResponseBytes: 64, TimeoutSeconds: 2, MaxRedirects: 0}
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest); err != nil {
		t.Fatalf("install broker extension: %v", err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest,
		[]Permission{PermissionHTTPFetch, PermissionProviderCredential}); err != nil {
		t.Fatalf("activate broker extension: %v", err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatalf("complete activation: %v", err)
	}
	invocation, err := registry.BeginHTTPBrokerInvocation(context.Background(), manifest.ID)
	if err != nil {
		t.Fatalf("begin registry broker invocation: %v", err)
	}
	response, err := invocation.Do(context.Background(), extensionbroker.Request{RequestID: "registry-http",
		Method: http.MethodGet, URL: "https://api.themoviedb.org/3/movie/11", CredentialHandle: "provider-api"})
	if err != nil || response.StatusCode != http.StatusOK || string(response.Body) != "ok" {
		t.Fatalf("execute registry broker request: %#v %v", response, err)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "undeclared-credential",
		Method: http.MethodGet, URL: "https://api.themoviedb.org/3/movie/11", CredentialHandle: "other"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("undeclared credential handle was not denied: %v", err)
	}
	if _, err := registry.Disable(context.Background(), manifest.ID); err != nil {
		t.Fatalf("disable broker extension: %v", err)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "after-disable",
		Method: http.MethodGet, URL: "https://api.themoviedb.org/3/movie/11"})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("disabled extension retained an active HTTP broker invocation: %v", err)
	}
}

func TestWASIExtensionUsesBrokerContinuationWithoutReceivingCredential(t *testing.T) {
	t.Setenv("VELVET_PLUGIN_CREDENTIAL_FIXTURE", "provider-secret")
	credentials, err := extensionbroker.NewEnvironmentCredentialStore([]extensionbroker.EnvironmentCredentialBinding{{
		ExtensionID: "app.velvetproject.example", Handle: "provider-api", EnvReference: "VELVET_PLUGIN_CREDENTIAL_FIXTURE",
		HeaderName: "Authorization", Prefix: "Bearer ",
	}})
	if err != nil {
		t.Fatalf("create credential store: %v", err)
	}
	broker, err := extensionbroker.New(extensionbroker.Config{SelfPorts: []int{8080}, Credentials: credentials, Audit: extensionBrokerAudit{},
		RoundTripper: extensionBrokerRoundTrip(func(request *http.Request) (*http.Response, error) {
			if request.Header.Get("Authorization") != "Bearer provider-secret" {
				t.Fatal("broker did not inject the credential outside the WASI process")
			}
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"id":11}`)), Request: request}, nil
		}), MaxConcurrentRequests: 1})
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	registry.SetHTTPBroker(broker)
	manifest := testManifest()
	manifest.Tasks = append(manifest.Tasks, "broker-fetch")
	manifest.Permissions = append(manifest.Permissions, PermissionHTTPFetch, PermissionProviderCredential)
	manifest.HTTPBroker = &HTTPBrokerDeclaration{AllowedHosts: []string{"api.themoviedb.org"},
		AllowedMethods: []string{http.MethodGet}, CredentialHandles: []string{"provider-api"}, MaxRequests: 1,
		MaxRequestBytes: 0, MaxResponseBytes: 64, TimeoutSeconds: 2, MaxRedirects: 0}
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest); err != nil {
		t.Fatalf("install broker extension: %v", err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest,
		[]Permission{PermissionTasksRun, PermissionHTTPFetch, PermissionProviderCredential}); err != nil {
		t.Fatalf("activate broker extension: %v", err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatalf("complete activation: %v", err)
	}
	response, err := registry.InvokeCapability(context.Background(), manifest.ID, "task", "broker-fetch",
		Invocation{Payload: json.RawMessage(`{}`)})
	if err != nil || !response.OK {
		t.Fatalf("invoke brokered WASI task: %#v %v", response, err)
	}
	var payload struct {
		ProviderStatus int    `json:"providerStatus"`
		ProviderBody   string `json:"providerBody"`
		ProviderError  string `json:"providerError"`
	}
	if err := json.Unmarshal(response.Payload, &payload); err != nil || payload.ProviderStatus != http.StatusOK ||
		payload.ProviderBody != `{"id":11}` || payload.ProviderError != "" {
		t.Fatalf("unexpected broker continuation payload: %#v %v", payload, err)
	}
	if bytes.Contains(response.Payload, []byte("provider-secret")) {
		t.Fatal("credential crossed the WASI broker boundary")
	}
}

// testTimeoutSeconds scales a success-path manifest timeout for the race detector
// and a slow or shared machine, while staying within the manifest maximum.
func testTimeoutSeconds(seconds int) int {
	return min(seconds*raceSlowdown*sharedMachineSlowdown(), 300)
}

// Parallelism in this package. A test calls t.Parallel only when it shares no
// process state and runs no WASM worker. Tests that run a worker stay serial
// unless they were already parallel: each worker compiles its module under a
// success-path deadline (the manifest timeout or the user-data timeout), and
// running them side by side made those deadlines expire. Tests that change the
// environment or the default logger, or that assert a short timing bound, also
// stay serial.
func TestMain(m *testing.M) {
	if len(os.Args) >= 4 && os.Args[1] == "extension-worker" {
		if err := runTestWorkerCommand(os.Args[2:]); err != nil {
			_, _ = os.Stderr.WriteString(err.Error())
			os.Exit(1)
		}
		os.Exit(0)
	}
	// One compilation cache for every registry the tests make, so each guest
	// module compiles once per test process rather than once per test
	// (sharedTestCompilationCache).
	cache, err := os.MkdirTemp("", "extension-compilation-cache-")
	if err != nil {
		_, _ = os.Stderr.WriteString("create the shared compilation cache: " + err.Error() + "\n")
		os.Exit(1)
	}
	sharedTestCompilationCache = cache
	code := m.Run()
	_ = os.RemoveAll(cache)
	os.Exit(code)
}

func TestExtensionActorIsStableAndScopedWithoutExposingSubject(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	registry, err := NewRegistry(root)
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	if err := registry.ensureIdentityKey(); err != nil {
		t.Fatalf("create identity key: %v", err)
	}
	first, err := registry.extensionActor("app.velvetproject.user-data", "oidc-private-subject", "user")
	if err != nil {
		t.Fatalf("derive actor: %v", err)
	}
	repeated, _ := registry.extensionActor("app.velvetproject.user-data", "oidc-private-subject", "user")
	otherExtension, _ := registry.extensionActor("app.velvetproject.other", "oidc-private-subject", "user")
	restarted, err := NewRegistry(root)
	if err != nil {
		t.Fatalf("restart registry: %v", err)
	}
	afterRestart, _ := restarted.extensionActor("app.velvetproject.user-data", "oidc-private-subject", "user")
	if first.ID != repeated.ID || first.ID != afterRestart.ID {
		t.Fatalf("actor identity was not stable: %#v %#v %#v", first, repeated, afterRestart)
	}
	if first.ID == otherExtension.ID || strings.Contains(first.ID, "oidc-private-subject") ||
		len(first.ID) != 64 || first.Role != "user" {
		t.Fatalf("actor identity was not safely extension-scoped: %#v %#v", first, otherExtension)
	}
}

func TestExtensionActorAllowsOnlyItsHostScheduledSystemIdentity(t *testing.T) {
	t.Parallel()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	if err := registry.ensureIdentityKey(); err != nil {
		t.Fatalf("create identity key: %v", err)
	}
	actor, err := registry.extensionActor("app.velvetproject.people-identification",
		"system:extension:app.velvetproject.people-identification", "system")
	if err != nil || actor.Role != "system" || len(actor.ID) != 64 {
		t.Fatalf("derive scheduled extension actor: actor=%#v err=%v", actor, err)
	}
	for _, subject := range []string{"system", "system:extension:app.velvetproject.other", "admin-subject"} {
		if _, err := registry.extensionActor("app.velvetproject.people-identification", subject, "system"); err == nil {
			t.Fatalf("accepted untrusted system subject %q", subject)
		}
	}
}

func TestCapabilityReceivesOnlyTrustedPseudonymousActorContext(t *testing.T) {
	registry, _ := NewRegistry(t.TempDir())
	manifest := testManifest()
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest); err != nil {
		t.Fatalf("install actor fixture: %v", err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest, []Permission{PermissionUserData}); err != nil {
		t.Fatalf("activate actor fixture: %v", err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatalf("complete actor fixture activation: %v", err)
	}
	response, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "profile", Invocation{
		Method: "PUT", Subject: "private-oidc-subject", Role: "user", Payload: json.RawMessage(`{"favorite":true}`),
	})
	if err != nil || !response.OK {
		t.Fatalf("invoke actor fixture: %#v %v", response, err)
	}
	if bytes.Contains(response.Payload, []byte("private-oidc-subject")) || !bytes.Contains(response.Payload, []byte(`"role":"user"`)) ||
		!bytes.Contains(response.Payload, []byte(`"method":"PUT"`)) {
		t.Fatalf("worker actor context was unsafe or incomplete: %s", response.Payload)
	}
}

func TestMissingPersistedIdentityKeyFailsClosedAfterUserDataActivation(t *testing.T) {
	t.Parallel()
	registry, _ := NewRegistry(t.TempDir())
	manifest := testManifest()
	digest := hex.EncodeToString(make([]byte, 32))
	_, _ = registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest)
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest, []Permission{PermissionUserData}); err != nil {
		t.Fatalf("activate user-data extension: %v", err)
	}
	registry.identityKey = nil
	if err := os.Remove(filepath.Join(registry.root, ".identity-key")); err != nil {
		t.Fatalf("remove identity key fixture: %v", err)
	}
	if _, err := registry.extensionActor(manifest.ID, "subject", "user"); err == nil {
		t.Fatal("missing persisted identity key silently rotated user identities")
	}
}

func testWASM(t *testing.T) []byte {
	return buildExampleWASM(t, "catalog-counter")
}

func buildExampleWASM(t *testing.T, name string) []byte {
	t.Helper()
	return builtGuest(t, "../../examples/extensions/"+name, 0)
}

// guestBuild is one WASM guest package compiled for this test process.
type guestBuild struct {
	once    sync.Once
	payload []byte
	err     error
}

// guestBuilds maps a guest package path to its *guestBuild.
var guestBuilds sync.Map

// builtGuest compiles the guest package once per test process and gives each
// caller its own copy of the module bytes, so no test sees another test's
// changes. Compilation is deterministic for an unchanged tree, so one build
// replaces an identical `go build` in every test. A positive timeout bounds the
// compile.
func builtGuest(t *testing.T, packagePath string, timeout time.Duration) []byte {
	t.Helper()
	entry, _ := guestBuilds.LoadOrStore(packagePath, &guestBuild{})
	build := entry.(*guestBuild)
	build.once.Do(func() { build.payload, build.err = compileGuest(packagePath, timeout) })
	if build.err != nil {
		t.Fatal(build.err)
	}
	return bytes.Clone(build.payload)
}

func compileGuest(packagePath string, timeout time.Duration) ([]byte, error) {
	directory, err := os.MkdirTemp("", "extension-guest-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(directory)
	ctx := context.Background()
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	output := filepath.Join(directory, "guest.wasm")
	command := exec.CommandContext(ctx, "go", "build", "-o", output, packagePath)
	command.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if result, err := command.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build isolated extension fixture %s: %v: %s", packagePath, err, result)
	}
	payload, err := os.ReadFile(output)
	if err != nil {
		return nil, fmt.Errorf("read isolated extension fixture %s: %w", packagePath, err)
	}
	return payload, nil
}

func TestOptionalUserDataExtensionKeepsStatePrivateAndDurable(t *testing.T) {
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create extension registry: %v", err)
	}
	manifest := Manifest{ID: exampleStateExtensionID, Name: "Velvet User Data", Version: "1.0.0",
		ContractRange: ContractVersion, Executable: "user-data.wasm",
		Permissions: []Permission{PermissionTasksRun, PermissionUserData}, Tasks: []string{"migrate"},
		Resources: []string{"state"}, Migrations: []Migration{{ID: "20260812120000_initialize_user_state", Task: "migrate"}},
		Limits: Limits{TimeoutSeconds: testTimeoutSeconds(10), MaxConcurrentTasks: 2, MaxEventRetries: 3,
			MaxStorageBytes: 64 << 20, MaxResponseBytes: 1 << 20}}
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, buildExampleWASM(t, "user-data"), digest); err != nil {
		t.Fatalf("install user-data extension: %v", err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest,
		[]Permission{PermissionTasksRun, PermissionUserData}); err != nil {
		t.Fatalf("activate user-data extension: %v", err)
	}
	if _, err := registry.RunPendingMigrations(context.Background(), manifest.ID); err != nil {
		t.Fatalf("run user-data migration: %v", err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatalf("complete user-data activation: %v", err)
	}

	write, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "oidc-user-a", Role: "user",
		Payload: json.RawMessage(`{"operation":"replace","expectedRevision":0,"state":{"favorites":["scene-a"],
			"playlists":[{"id":"playlist-1","name":"Ordered","items":[{"sceneId":"scene-b"},{"sceneId":"scene-a"}]}]}}`),
	})
	if err != nil || !write.OK {
		t.Fatalf("write user state: %#v %v", write, err)
	}
	other, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "GET", Subject: "oidc-user-b", Role: "user", Payload: json.RawMessage(`{}`),
	})
	if err != nil || !other.OK || bytes.Contains(other.Payload, []byte("scene-a")) {
		t.Fatalf("another user observed private state: %s %v", other.Payload, err)
	}
	owner, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "GET", Subject: "oidc-user-a", Role: "user", Payload: json.RawMessage(`{}`),
	})
	if err != nil || !owner.OK || !bytes.Contains(owner.Payload, []byte("scene-a")) ||
		!bytes.Contains(owner.Payload, []byte(`"revision":1`)) {
		t.Fatalf("owner state did not round-trip: %s %v", owner.Payload, err)
	}
	if first, second := bytes.Index(owner.Payload, []byte("scene-b")), bytes.LastIndex(owner.Payload, []byte("scene-a")); first < 0 || second < 0 || first >= second {
		t.Fatalf("playlist item order did not round-trip: %s", owner.Payload)
	}
	if _, err := registry.Disable(context.Background(), manifest.ID); err != nil {
		t.Fatalf("disable user-data extension: %v", err)
	}
	if _, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "GET", Subject: "oidc-user-a", Role: "user", Payload: json.RawMessage(`{}`),
	}); err == nil {
		t.Fatal("disabled user-data extension still collected or returned state")
	}
	if _, err := registry.Enable(context.Background(), manifest.ID); err != nil {
		t.Fatalf("re-enable user-data extension: %v", err)
	}
	restored, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "GET", Subject: "oidc-user-a", Role: "user", Payload: json.RawMessage(`{}`),
	})
	if err != nil || !restored.OK || !bytes.Contains(restored.Payload, []byte("scene-a")) {
		t.Fatalf("retained state did not survive disable: %s %v", restored.Payload, err)
	}
}

func TestUserDataMigrationDryRunIsExplainableAndImportIsIdempotent(t *testing.T) {
	registry, manifest := activatedUserDataExtension(t)
	dryRunPayload := json.RawMessage(`{"operation":"migration_dry_run","references":[
		{"kind":"favorite","sourceId":"stash-1","canonicalSceneId":"scene-a"},
		{"kind":"history","sourceId":"stash-2","candidateSceneIds":["scene-b","scene-c"]},
		{"kind":"resume","sourceId":"stash-3"},
		{"kind":"playlist","sourceId":"stash-4","canonicalSceneId":"scene-d","conflict":true}
	]}`)
	dryRun, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "migration-user", Role: "user", Payload: dryRunPayload,
	})
	if err != nil || !dryRun.OK || !bytes.Contains(dryRun.Payload, []byte(`"resolvable":1`)) ||
		!bytes.Contains(dryRun.Payload, []byte(`"ambiguous":1`)) ||
		!bytes.Contains(dryRun.Payload, []byte(`"orphaned":1`)) ||
		!bytes.Contains(dryRun.Payload, []byte(`"conflicting":1`)) {
		t.Fatalf("migration dry-run was not explainable: %s %v", dryRun.Payload, err)
	}
	var report struct {
		Digest string `json:"digest"`
	}
	if json.Unmarshal(dryRun.Payload, &report) != nil || len(report.Digest) != 64 {
		t.Fatalf("migration dry-run did not return a stable digest: %s", dryRun.Payload)
	}
	importDryRun, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "migration-user", Role: "user",
		Payload: json.RawMessage(`{"operation":"migration_dry_run","references":[
			{"kind":"favorite","sourceId":"stash-1","canonicalSceneId":"scene-a"}
		]}`),
	})
	if err != nil || !importDryRun.OK || json.Unmarshal(importDryRun.Payload, &report) != nil {
		t.Fatalf("import dry-run failed: %s %v", importDryRun.Payload, err)
	}
	importPayload, _ := json.Marshal(map[string]any{"operation": "migration_import", "idempotencyKey": "stash-import-1",
		"dryRunDigest": report.Digest, "expectedRevision": 0, "references": []map[string]any{{
			"kind": "favorite", "sourceId": "stash-1", "canonicalSceneId": "scene-a",
		}}})
	first, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "migration-user", Role: "user", Payload: importPayload,
	})
	if err != nil || !first.OK || !bytes.Contains(first.Payload, []byte(`"revision":1`)) ||
		!bytes.Contains(first.Payload, []byte("scene-a")) {
		t.Fatalf("migration import did not apply: %s %v", first.Payload, err)
	}
	repeated, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "migration-user", Role: "user", Payload: importPayload,
	})
	if err != nil || !repeated.OK || !bytes.Equal(first.Payload, repeated.Payload) {
		t.Fatalf("migration import was not idempotent: first=%s repeated=%s err=%v", first.Payload, repeated.Payload, err)
	}
	rolledBack, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "migration-user", Role: "user",
		Payload: json.RawMessage(`{"operation":"migration_rollback","idempotencyKey":"stash-import-1","expectedRevision":1}`),
	})
	if err != nil || !rolledBack.OK || bytes.Contains(rolledBack.Payload, []byte("scene-a")) ||
		!bytes.Contains(rolledBack.Payload, []byte(`"revision":2`)) {
		t.Fatalf("migration rollback did not restore the prior state: %s %v", rolledBack.Payload, err)
	}
	secondImportPayload, _ := json.Marshal(map[string]any{"operation": "migration_import", "idempotencyKey": "stash-import-2",
		"dryRunDigest": report.Digest, "expectedRevision": 2, "references": []map[string]any{{
			"kind": "favorite", "sourceId": "stash-1", "canonicalSceneId": "scene-a",
		}}})
	acceptedImport, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "migration-user", Role: "user", Payload: secondImportPayload,
	})
	if err != nil || !acceptedImport.OK {
		t.Fatalf("second migration import failed: %s %v", acceptedImport.Payload, err)
	}
	accepted, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "migration-user", Role: "user",
		Payload: json.RawMessage(`{"operation":"migration_accept","idempotencyKey":"stash-import-2","expectedRevision":3}`),
	})
	if err != nil || !accepted.OK {
		t.Fatalf("migration cutover acceptance failed: %#v %v", accepted, err)
	}
	tooLate, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "migration-user", Role: "user",
		Payload: json.RawMessage(`{"operation":"migration_rollback","idempotencyKey":"stash-import-2","expectedRevision":3}`),
	})
	if err != nil || tooLate.OK {
		t.Fatalf("accepted cutover remained reversible: %#v %v", tooLate, err)
	}
}

func TestUserDataMigrationPreservesTheMappedCanonicalDocument(t *testing.T) {
	registry, manifest := activatedUserDataExtension(t)
	references := []map[string]any{
		{"kind": "favorite", "sourceId": "stash-favorite", "canonicalSceneId": "scene-a"},
		{"kind": "history", "sourceId": "stash-history", "canonicalSceneId": "scene-b"},
		{"kind": "playlist", "sourceId": "stash-playlist-item", "canonicalSceneId": "scene-c"},
	}
	dryRunPayload, _ := json.Marshal(map[string]any{"operation": "migration_dry_run", "references": references})
	dryRun, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "mapped-user", Role: "user", Payload: dryRunPayload,
	})
	var report struct {
		Digest string `json:"digest"`
	}
	if err != nil || !dryRun.OK || json.Unmarshal(dryRun.Payload, &report) != nil {
		t.Fatalf("dry-run mapped document: %s %v", dryRun.Payload, err)
	}
	mappedState := map[string]any{
		"favorites": []string{"scene-a"},
		"history":   []map[string]any{{"sceneId": "scene-b", "viewedAt": "2026-08-12T12:00:00Z"}},
		"resume":    map[string]any{"scene-b": 12000},
		"playlists": []map[string]any{{"id": "playlist-1", "items": []map[string]any{
			{"sceneId": "scene-c"}, {"sceneId": "scene-a"},
		}}},
		"preferences": map[string]any{"autoplay": false},
		"exclusions":  []string{"scene-d"},
		"savedViews":  []map[string]any{{"id": "recent", "sort": "updated_at"}},
	}
	importPayload, _ := json.Marshal(map[string]any{
		"operation": "migration_import", "idempotencyKey": "complete-mapping-1",
		"dryRunDigest": report.Digest, "expectedRevision": 0, "references": references,
		"state": mappedState,
	})
	imported, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "mapped-user", Role: "user", Payload: importPayload,
	})
	if err != nil || !imported.OK || !bytes.Contains(imported.Payload, []byte(`"sceneId":"scene-b"`)) ||
		!bytes.Contains(imported.Payload, []byte(`"savedViews"`)) || bytes.Contains(imported.Payload, []byte("stash-")) {
		t.Fatalf("mapped canonical document did not round-trip without legacy IDs: %s %v", imported.Payload, err)
	}
	if first, second := bytes.Index(imported.Payload, []byte("scene-c")), bytes.LastIndex(imported.Payload, []byte("scene-a")); first < 0 || second < 0 || first >= second {
		t.Fatalf("mapped playlist order changed: %s", imported.Payload)
	}
}

func TestUserCanInspectExportAndEraseOnlyTheirOwnPluginState(t *testing.T) {
	registry, manifest := activatedUserDataExtension(t)
	if response, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "privacy-user", Role: "user",
		Payload: json.RawMessage(`{"operation":"replace","expectedRevision":0,"state":{"history":[{"sceneId":"scene-private"}]}}`),
	}); err != nil || !response.OK {
		t.Fatalf("seed private state: %#v %v", response, err)
	}
	usage, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "privacy-user", Role: "user", Payload: json.RawMessage(`{"operation":"usage"}`),
	})
	if err != nil || !usage.OK || !bytes.Contains(usage.Payload, []byte(`"revision":1`)) ||
		!bytes.Contains(usage.Payload, []byte(`"bytes"`)) {
		t.Fatalf("user could not inspect storage use: %s %v", usage.Payload, err)
	}
	exported, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "privacy-user", Role: "user", Payload: json.RawMessage(`{"operation":"export"}`),
	})
	if err != nil || !exported.OK || !bytes.Contains(exported.Payload, []byte("scene-private")) {
		t.Fatalf("user could not export their state: %s %v", exported.Payload, err)
	}
	erased, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "PUT", Subject: "privacy-user", Role: "user",
		Payload: json.RawMessage(`{"operation":"erase","expectedRevision":1}`),
	})
	if err != nil || !erased.OK || !bytes.Contains(erased.Payload, []byte(`"revision":2`)) {
		t.Fatalf("user could not erase their state: %s %v", erased.Payload, err)
	}
	state, err := registry.InvokeCapability(context.Background(), manifest.ID, "resource", "state", Invocation{
		Method: "GET", Subject: "privacy-user", Role: "user", Payload: json.RawMessage(`{}`),
	})
	if err != nil || !state.OK || bytes.Contains(state.Payload, []byte("scene-private")) {
		t.Fatalf("erased state remained available: %s %v", state.Payload, err)
	}
}

// exampleStateExtensionID installs the reference state package
// (examples/extensions/user-data) under an ID the generic resource path
// serves: the user-data plugin's own resources are reserved for Core.
const exampleStateExtensionID = "app.velvetproject.state-example"

func activatedUserDataExtension(t *testing.T) (*Registry, Manifest) {
	t.Helper()
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create extension registry: %v", err)
	}
	manifest := Manifest{ID: exampleStateExtensionID, Name: "Velvet User Data", Version: "1.0.0",
		ContractRange: ContractVersion, Executable: "user-data.wasm",
		Permissions: []Permission{PermissionTasksRun, PermissionUserData}, Tasks: []string{"migrate"},
		Resources: []string{"state"}, Migrations: []Migration{{ID: "20260812120000_initialize_user_state", Task: "migrate"}},
		Limits: Limits{TimeoutSeconds: testTimeoutSeconds(10), MaxConcurrentTasks: 2, MaxEventRetries: 3,
			MaxStorageBytes: 64 << 20, MaxResponseBytes: 1 << 20}}
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, buildExampleWASM(t, "user-data"), digest); err != nil {
		t.Fatalf("install user-data extension: %v", err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest,
		[]Permission{PermissionTasksRun, PermissionUserData}); err != nil {
		t.Fatalf("activate user-data extension: %v", err)
	}
	if _, err := registry.RunPendingMigrations(context.Background(), manifest.ID); err != nil {
		t.Fatalf("run user-data migration: %v", err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatalf("complete user-data activation: %v", err)
	}
	return registry, manifest
}

func TestBackupPackageRestoresDisabledExactExtensionWithoutCredentials(t *testing.T) {
	ctx := context.Background()
	source, manifest := activatedUserDataExtension(t)
	var archive bytes.Buffer
	if err := source.ExportBackupPackage(ctx, manifest.ID, &archive); err != nil {
		t.Fatal(err)
	}
	target, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var identity bytes.Buffer
	if err = source.ExportIdentity(ctx, &identity); err != nil {
		t.Fatal(err)
	}
	if err = target.RestoreIdentity(ctx, bytes.NewReader(identity.Bytes())); err != nil {
		t.Fatal(err)
	}
	if err = target.RestoreBackupPackage(ctx, bytes.NewReader(archive.Bytes())); err != nil {
		t.Fatal(err)
	}
	items, err := target.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Manifest.ID != manifest.ID || items[0].State != StateAwaitingReview || items[0].CredentialDigest != "" || len(items[0].GrantedPermissions) != 0 || len(items[0].AppliedMigrations) != 1 {
		t.Fatalf("unsafe restored installation: %#v", items)
	}
	sourceActor, err := source.extensionActor(manifest.ID, "subject-1", "user")
	if err != nil {
		t.Fatal(err)
	}
	targetActor, err := target.extensionActor(manifest.ID, "subject-1", "user")
	if err != nil || sourceActor.ID != targetActor.ID {
		t.Fatalf("restored actor identity changed: %#v %#v %v", sourceActor, targetActor, err)
	}
	var repeated bytes.Buffer
	if err = source.ExportBackupPackage(ctx, manifest.ID, &repeated); err != nil {
		t.Fatal(err)
	}
	if err = target.RestoreBackupPackage(ctx, bytes.NewReader(repeated.Bytes())); err != nil {
		t.Fatalf("exact package restore was not resumable: %v", err)
	}
}

func TestBackupBundleResumesOnlyFromAnEmptyDurablePlaceholder(t *testing.T) {
	ctx := context.Background()
	source, manifest := activatedUserDataExtension(t)
	var packageArchive, ownedArchive bytes.Buffer
	if err := source.ExportBackupPackage(ctx, manifest.ID, &packageArchive); err != nil {
		t.Fatal(err)
	}
	if err := source.Export(ctx, manifest.ID, &ownedArchive); err != nil {
		t.Fatal(err)
	}
	ownedSum := sha256.Sum256(ownedArchive.Bytes())
	ownedDigest := hex.EncodeToString(ownedSum[:])
	target, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err = target.RestoreBackupBundle(ctx, bytes.NewReader(packageArchive.Bytes()), bytes.NewReader(ownedArchive.Bytes()), ownedDigest); err != nil {
		t.Fatal(err)
	}
	if err = os.RemoveAll(target.extensionRoot(manifest.ID)); err != nil {
		t.Fatal(err)
	}
	resumable, err := target.CanResumeBackupBundle(ctx, manifest.ID, manifestDigest(t, source, manifest.ID))
	if err != nil || !resumable {
		t.Fatalf("missing extension root was not safely resumable: %v %v", resumable, err)
	}
	if err = target.RestoreBackupBundle(ctx, bytes.NewReader(packageArchive.Bytes()), bytes.NewReader(ownedArchive.Bytes()), ownedDigest); err != nil {
		t.Fatalf("resume bundle: %v", err)
	}
	if _, err = os.Stat(target.extensionRoot(manifest.ID)); err != nil {
		t.Fatalf("resumed extension root: %v", err)
	}
	changed := filepath.Join(target.extensionRoot(manifest.ID), "data", "operator-change.json")
	if err = os.MkdirAll(filepath.Dir(changed), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(changed, []byte(`{"kept":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err = target.RestoreBackupBundle(ctx, bytes.NewReader(packageArchive.Bytes()), bytes.NewReader(ownedArchive.Bytes()), ownedDigest); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected changed owned data conflict, got %v", err)
	}
	if _, err = os.Stat(changed); err != nil {
		t.Fatalf("conflicting owned data was overwritten: %v", err)
	}
}

func TestProtectedOwnedDataExportAndRestoreIncludesBrokerNamespace(t *testing.T) {
	ctx := context.Background()
	registry, manifest := activatedUserDataExtension(t)
	broker := &transferableCapabilityBroker{snapshot: []byte(`{"version":"vector-snapshot-v1","references":[]}`)}
	registry.SetCapabilityMux(dataOwnerMux(t, broker))
	var archive bytes.Buffer
	if err := registry.Export(ctx, manifest.ID, &archive); err != nil {
		t.Fatalf("export protected data: %v", err)
	}
	broker.snapshot = []byte(`{"changed":true}`)
	if err := registry.ImportOwnedData(ctx, manifest.ID, bytes.NewReader(archive.Bytes())); err != nil {
		t.Fatalf("restore protected data: %v", err)
	}
	if !bytes.Equal(broker.imported, []byte(`{"version":"vector-snapshot-v1","references":[]}`)) {
		t.Fatalf("broker namespace was not restored: %s", broker.imported)
	}
}

func TestProtectedOwnedDataRestoreRollsBackWorkspaceAndBrokerTogether(t *testing.T) {
	ctx := context.Background()
	registry, manifest := activatedUserDataExtension(t)
	broker := &transferableCapabilityBroker{snapshot: []byte(`{"state":"new"}`)}
	registry.SetCapabilityMux(dataOwnerMux(t, broker))
	dataPath := filepath.Join(registry.extensionRoot(manifest.ID), "data", "profile.json")
	if err := os.MkdirAll(filepath.Dir(dataPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataPath, []byte(`{"state":"new"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	if err := registry.Export(ctx, manifest.ID, &archive); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataPath, []byte(`{"state":"old"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	broker.snapshot = []byte(`{"state":"old"}`)
	broker.failNext = true
	if err := registry.ImportOwnedData(ctx, manifest.ID, bytes.NewReader(archive.Bytes())); err == nil {
		t.Fatal("injected broker failure did not fail protected restore")
	}
	data, err := os.ReadFile(dataPath)
	if err != nil || string(data) != `{"state":"old"}` || string(broker.snapshot) != `{"state":"old"}` {
		t.Fatalf("failed protected restore exposed mixed state: data=%s broker=%s err=%v", data, broker.snapshot, err)
	}
}

func TestProtectedExportRecoversAnInterruptedRestoreBeforeReading(t *testing.T) {
	ctx := context.Background()
	registry, manifest := activatedUserDataExtension(t)
	broker := &transferableCapabilityBroker{snapshot: []byte(`{"state":"old"}`)}
	registry.SetCapabilityMux(dataOwnerMux(t, broker))
	items, err := registry.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	item := items[findInstallation(items, manifest.ID)]
	if err := registry.beginProtectedRestore(ctx, item, broker); err != nil {
		t.Fatal(err)
	}
	broker.snapshot = []byte(`{"state":"partial"}`)
	var archive bytes.Buffer
	if err := registry.Export(ctx, manifest.ID, &archive); err != nil {
		t.Fatalf("export after interrupted restore: %v", err)
	}
	if string(broker.snapshot) != `{"state":"old"}` {
		t.Fatalf("export observed an interrupted broker generation: %s", broker.snapshot)
	}
}

func TestProtectedExportRejectsDanglingRestoreEvidence(t *testing.T) {
	for _, name := range []string{"previous-data", "protected-restore-broker.json"} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			registry, manifest := activatedUserDataExtension(t)
			broker := &transferableCapabilityBroker{snapshot: []byte(`{"state":"old"}`)}
			registry.SetCapabilityMux(dataOwnerMux(t, broker))
			items, err := registry.List(ctx)
			if err != nil {
				t.Fatal(err)
			}
			item := items[findInstallation(items, manifest.ID)]
			if err := registry.beginProtectedRestore(ctx, item, broker); err != nil {
				t.Fatal(err)
			}
			journalPath, brokerPath := registry.protectedRestorePaths(manifest.ID)
			evidencePath := brokerPath
			if name == "previous-data" {
				evidencePath = filepath.Join(registry.extensionRoot(manifest.ID), "runtime", name)
			}
			if err := os.Remove(evidencePath); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if err := os.Symlink("missing-evidence", evidencePath); err != nil {
				t.Fatal(err)
			}
			if err := registry.Export(ctx, manifest.ID, &bytes.Buffer{}); !errors.Is(err, ErrInvalid) {
				t.Fatalf("dangling %s silently completed restore: %v", name, err)
			}
			if _, err := os.Lstat(journalPath); err != nil {
				t.Fatalf("failed recovery removed journal: %v", err)
			}
		})
	}
}

func manifestDigest(t *testing.T, registry *Registry, id string) string {
	t.Helper()
	items, err := registry.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	index := findInstallation(items, id)
	if index < 0 {
		t.Fatal("extension missing")
	}
	return items[index].Digest
}

func TestPackageRequiresIntegrityAndExplicitGrantBeforeStorage(t *testing.T) {
	t.Parallel()
	manifestBytes, _ := json.Marshal(testManifest())
	executable := testWASM(t)
	hash := sha256.New()
	_, _ = hash.Write(manifestBytes)
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write(executable)
	digest := hash.Sum(nil)
	envelope, _ := json.Marshal(PackageEnvelope{Manifest: manifestBytes, Executable: base64.StdEncoding.EncodeToString(executable),
		Digest: hex.EncodeToString(digest)})
	manifest, executablePayload, digestText, err := VerifyPackage(envelope)
	if err != nil {
		t.Fatalf("verify package: %v", err)
	}
	registry, err := NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	installed, err := registry.Install(context.Background(), testOrigin, manifest, executablePayload, digestText)
	if err != nil || installed.State != StateAwaitingReview {
		t.Fatalf("install for review: %#v %v", installed, err)
	}
	if _, err := os.Stat(filepath.Join(registry.extensionRoot(manifest.ID), "data")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unreviewed extension received storage: %v", err)
	}
	active, credential, err := registry.Activate(context.Background(), manifest.ID, digestText, []Permission{PermissionUserData})
	if err == nil {
		active, err = registry.CompleteActivation(context.Background(), manifest.ID)
	}
	if err != nil || active.State != StateEnabled || credential == "" ||
		!registry.VerifyCredential(context.Background(), manifest.ID, credential, PermissionUserData) {
		t.Fatalf("activate explicit grant: %#v %q %v", active, credential, err)
	}
	if _, err := os.Stat(filepath.Join(registry.extensionRoot(manifest.ID), "data")); err != nil {
		t.Fatalf("activate extension-owned data: %v", err)
	}
	if registry.VerifyCredential(context.Background(), manifest.ID, credential, PermissionCatalogRead) {
		t.Fatal("undeclared grant was usable")
	}
}

func TestLifecycleRetainsOrDeletesOnlyNamespacedData(t *testing.T) {
	t.Parallel()
	registry, _ := NewRegistry(t.TempDir())
	broker := &deletingCapabilityBroker{}
	registry.SetCapabilityMux(dataOwnerMux(t, broker))
	manifest := testManifest()
	digest := hex.EncodeToString(make([]byte, 32))
	_, _ = registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest)
	_, _, _ = registry.Activate(context.Background(), manifest.ID, digest, []Permission{PermissionUserData})
	_, _ = registry.CompleteActivation(context.Background(), manifest.ID)
	ownedFile := filepath.Join(registry.extensionRoot(manifest.ID), "data", "profile.json")
	if err := os.WriteFile(ownedFile, []byte(`{"local":true}`), 0o600); err != nil {
		t.Fatalf("write owned data: %v", err)
	}
	if err := registry.Uninstall(context.Background(), manifest.ID, false); err != nil {
		t.Fatalf("uninstall and retain: %v", err)
	}
	if len(broker.deleted) != 0 {
		t.Fatalf("retaining plugin data erased broker state: %#v", broker.deleted)
	}
	if _, err := os.Stat(ownedFile); err != nil {
		t.Fatalf("retained data disappeared: %v", err)
	}
	_, _ = registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest)
	if err := registry.Uninstall(context.Background(), manifest.ID, true); err != nil {
		t.Fatalf("uninstall and delete: %v", err)
	}
	if _, err := os.Stat(ownedFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owned data survived delete: %v", err)
	}
	if len(broker.deleted) != 1 || broker.deleted[0] != manifest.ID {
		t.Fatalf("permanent uninstall did not erase broker-owned state: %#v", broker.deleted)
	}
}

func TestCapabilityMuxIncludesLifecycleOnlyDataErasers(t *testing.T) {
	t.Parallel()
	mux := NewCapabilityMux()
	eraser := &deletingCapabilityBroker{}
	if err := mux.RegisterDataOwner(eraser); err != nil {
		t.Fatal(err)
	}
	if err := mux.DeleteExtensionData(context.Background(), "app.velvetproject.people-identification"); err != nil {
		t.Fatal(err)
	}
	if len(eraser.deleted) != 1 || eraser.deleted[0] != "app.velvetproject.people-identification" {
		t.Fatalf("lifecycle-only eraser was not invoked: %#v", eraser.deleted)
	}
}

func TestEventCycleAndCancellationAreBounded(t *testing.T) {
	t.Parallel()
	event := Event{ID: "event-1", Type: "catalog.changed", Origin: "core", Transaction: "tx-1",
		OrderingKey: "scene-1", Sequence: 1, OccurredAt: time.Now(), Payload: json.RawMessage(`{}`),
		Trace: []string{"app.velvetproject.example"}}
	if err := event.ValidateFor("app.velvetproject.example"); err == nil {
		t.Fatal("event cycle was accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	registry, _ := NewRegistry(t.TempDir())
	if _, err := registry.List(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled registry operation continued: %v", err)
	}
}

func TestOutOfProcessExampleHonorsAuthorizationDisableAndTimeout(t *testing.T) {
	registry, _ := NewRegistry(t.TempDir())
	manifest := testManifest()
	digest := hex.EncodeToString(make([]byte, 32))
	executable := testWASM(t)
	if _, err := registry.Install(context.Background(), testOrigin, manifest, executable, digest); err != nil {
		t.Fatalf("install example: %v", err)
	}
	_, credential, err := registry.Activate(context.Background(), manifest.ID, digest, []Permission{PermissionUserData})
	if err == nil {
		_, err = registry.CompleteActivation(context.Background(), manifest.ID)
	}
	if err != nil {
		t.Fatalf("activate example: %v", err)
	}
	runner := NewRunner(registry)
	request := Request{Version: ContractVersion, RequestID: "request-1", Kind: "task", Name: "rebuild", Payload: json.RawMessage(`{}`)}
	response, err := runner.Invoke(context.Background(), manifest.ID, credential, PermissionUserData, request)
	if err != nil || !response.OK {
		t.Fatalf("invoke example: %#v %v", response, err)
	}
	if _, err := registry.Disable(context.Background(), manifest.ID); err != nil {
		t.Fatalf("disable example: %v", err)
	}
	if _, err := runner.Invoke(context.Background(), manifest.ID, credential, PermissionUserData, request); !errors.Is(err, ErrInvalid) {
		t.Fatalf("disabled credential remained active: %v", err)
	}
	if _, err := registry.Enable(context.Background(), manifest.ID); err != nil {
		t.Fatalf("enable example: %v", err)
	}
	request.Name = "timeout"
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if _, err := runner.Invoke(ctx, manifest.ID, credential, PermissionUserData, request); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed out process was not canceled: %v", err)
	}
}

func TestRejectedAndMalformedInvocationsDoNotCommitOwnedData(t *testing.T) {
	registry, _ := NewRegistry(t.TempDir())
	manifest := testManifest()
	manifest.Tasks = append(manifest.Tasks, "reject", "malformed")
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest); err != nil {
		t.Fatalf("install rejection fixture: %v", err)
	}
	_, credential, err := registry.Activate(context.Background(), manifest.ID, digest, []Permission{PermissionUserData})
	if err == nil {
		_, err = registry.CompleteActivation(context.Background(), manifest.ID)
	}
	if err != nil {
		t.Fatalf("activate rejection fixture: %v", err)
	}
	for _, name := range []string{"reject", "malformed"} {
		request := Request{Version: ContractVersion, RequestID: "request-" + name, Kind: "task", Name: name,
			Payload: json.RawMessage(`{}`)}
		response, invokeErr := NewRunner(registry).Invoke(context.Background(), manifest.ID, credential,
			PermissionUserData, request)
		if name == "reject" && (invokeErr != nil || response.OK) {
			t.Fatalf("rejected response was not returned cleanly: %#v %v", response, invokeErr)
		}
		if name == "malformed" && invokeErr == nil {
			t.Fatal("malformed response was accepted")
		}
		if _, statErr := os.Stat(filepath.Join(registry.extensionRoot(manifest.ID), "data", "uncommitted.json")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("%s invocation committed owned data: %v", name, statErr)
		}
	}
}

func TestMigrationAndResourceGrantsPersistOwnedDataWithoutUserDataGrant(t *testing.T) {
	for _, testCase := range []struct {
		name       string
		permission Permission
		kind       string
		capability string
	}{
		{name: "migration", permission: PermissionTasksRun, kind: "migration", capability: "migrate"},
		{name: "resource", permission: PermissionResourcesWrite, kind: "resource", capability: "profile"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			registry, _ := NewRegistry(t.TempDir())
			manifest := testManifest()
			manifest.Permissions = append(manifest.Permissions, PermissionResourcesWrite)
			if testCase.kind == "migration" {
				manifest.Migrations = []Migration{{ID: "20260812040000_owned_data", Task: "migrate"}}
			}
			digest := hex.EncodeToString(make([]byte, 32))
			if _, err := registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest); err != nil {
				t.Fatalf("install fixture: %v", err)
			}
			_, credential, err := registry.Activate(context.Background(), manifest.ID, digest,
				[]Permission{testCase.permission})
			if err != nil {
				t.Fatalf("activate fixture: %v", err)
			}
			if testCase.kind == "migration" {
				if _, err := registry.ApplyPendingMigrations(context.Background(), NewRunner(registry), manifest.ID,
					credential); err != nil {
					t.Fatalf("apply migration: %v", err)
				}
			} else {
				if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
					t.Fatalf("complete activation: %v", err)
				}
				request := Request{Version: ContractVersion, RequestID: "resource-owned-data", Kind: testCase.kind,
					Name: testCase.capability, Payload: json.RawMessage(`{"persisted":true}`)}
				if _, err := NewRunner(registry).Invoke(context.Background(), manifest.ID, credential,
					testCase.permission, request); err != nil {
					t.Fatalf("invoke resource: %v", err)
				}
			}
			payload, err := os.ReadFile(filepath.Join(registry.extensionRoot(manifest.ID), "data", "owned.json"))
			if err != nil || len(payload) == 0 {
				t.Fatalf("owned data was discarded: %s %v", payload, err)
			}
		})
	}
}

func TestUpgradeRunsOnlyPendingOwnedMigrationsAndExportsWithoutSecrets(t *testing.T) {
	root := t.TempDir()
	registry, _ := NewRegistry(root)
	manifest := testManifest()
	manifest.Migrations = []Migration{{ID: "20260812010000_create_profiles", Task: "migrate"}}
	digestV1 := hex.EncodeToString(make([]byte, 32))
	executable := testWASM(t)
	if _, err := registry.Install(context.Background(), testOrigin, manifest, executable, digestV1); err != nil {
		t.Fatalf("install v1: %v", err)
	}
	_, credentialV1, err := registry.Activate(context.Background(), manifest.ID, digestV1,
		[]Permission{PermissionTasksRun, PermissionUserData, PermissionEventsRead})
	if err != nil {
		t.Fatalf("activate v1: %v", err)
	}
	runner := NewRunner(registry)
	applied, err := registry.ApplyPendingMigrations(context.Background(), runner, manifest.ID, credentialV1)
	if err != nil || len(applied) != 1 || applied[0] != manifest.Migrations[0].ID {
		t.Fatalf("apply v1 migrations: %#v %v", applied, err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatalf("complete v1 activation: %v", err)
	}
	ownedFile := filepath.Join(registry.extensionRoot(manifest.ID), "data", "profile.json")
	if err := os.WriteFile(ownedFile, []byte(`{"local":true}`), 0o600); err != nil {
		t.Fatalf("write owned data: %v", err)
	}
	queued := Event{ID: "upgrade-pending", Type: "catalog.changed", Origin: "core", Transaction: "upgrade-pending",
		OrderingKey: "catalog", Sequence: 1, OccurredAt: time.Now().UTC(), Payload: json.RawMessage(`{}`)}
	if err := registry.PublishCommitted(context.Background(), queued); err != nil {
		t.Fatalf("queue event before upgrade: %v", err)
	}

	manifest.Version = "2.0.0"
	manifest.Migrations = append(manifest.Migrations, Migration{ID: "20260812020000_add_preferences", Task: "migrate"})
	digestV2 := hex.EncodeToString(bytes.Repeat([]byte{1}, 32))
	upgraded, err := registry.Upgrade(context.Background(), testOrigin, manifest, executable, digestV2)
	if err != nil || upgraded.State != StateAwaitingReview {
		t.Fatalf("stage reviewed upgrade: %#v %v", upgraded, err)
	}
	if registry.VerifyCredential(context.Background(), manifest.ID, credentialV1, PermissionTasksRun) {
		t.Fatal("upgrade retained the old credential")
	}
	if _, err := os.Stat(ownedFile); err != nil {
		t.Fatalf("upgrade removed owned data: %v", err)
	}
	queuedEvents, err := os.ReadDir(filepath.Join(registry.extensionRoot(manifest.ID), "runtime", "events", "pending"))
	if err != nil || len(queuedEvents) != 1 {
		t.Fatalf("upgrade lost durable event state: %d %v", len(queuedEvents), err)
	}
	_, credentialV2, err := registry.Activate(context.Background(), manifest.ID, digestV2,
		[]Permission{PermissionTasksRun, PermissionUserData})
	if err != nil {
		t.Fatalf("activate v2: %v", err)
	}
	applied, err = registry.ApplyPendingMigrations(context.Background(), NewRunner(registry), manifest.ID, credentialV2)
	if err != nil || len(applied) != 1 || applied[0] != manifest.Migrations[1].ID {
		t.Fatalf("apply only pending v2 migration: %#v %v", applied, err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatalf("complete v2 activation: %v", err)
	}

	restarted, err := NewRegistry(root)
	if err != nil {
		t.Fatalf("restart registry: %v", err)
	}
	items, err := restarted.List(context.Background())
	if err != nil || len(items) != 1 || len(items[0].AppliedMigrations) != 2 {
		t.Fatalf("restart lost migration ledger: %#v %v", items, err)
	}
	var export bytes.Buffer
	if err := restarted.Export(context.Background(), manifest.ID, &export); err != nil {
		t.Fatalf("export owned data: %v", err)
	}
	archive, err := zip.NewReader(bytes.NewReader(export.Bytes()), int64(export.Len()))
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	for _, file := range archive.File {
		if strings.HasPrefix(file.Name, "package/") || strings.Contains(file.Name, "credential") {
			t.Fatalf("export disclosed package or credential: %s", file.Name)
		}
	}
}

func TestCommittedEventsAreDurableOrderedAndCycleSafeAcrossRestart(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	registry, _ := NewRegistry(root)
	manifest := testManifest()
	digest := hex.EncodeToString(make([]byte, 32))
	executable := testWASM(t)
	if _, err := registry.Install(context.Background(), testOrigin, manifest, executable, digest); err != nil {
		t.Fatalf("install event extension: %v", err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest,
		[]Permission{PermissionEventsRead, PermissionUserData}); err != nil {
		t.Fatalf("activate event grant: %v", err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatalf("complete event activation: %v", err)
	}
	now := time.Now().UTC()
	second := Event{ID: "event-2", Type: "catalog.changed", Origin: "core", Transaction: "tx-2",
		OrderingKey: "scene-1", Sequence: 2, OccurredAt: now, Payload: json.RawMessage(`{"value":2}`)}
	first := second
	first.ID, first.Transaction, first.Sequence, first.Payload = "event-1", "tx-1", 1, json.RawMessage(`{"value":1}`)
	if err := registry.PublishCommitted(context.Background(), first); err != nil {
		t.Fatalf("queue first event: %v", err)
	}
	if err := registry.PublishCommitted(context.Background(), second); err != nil {
		t.Fatalf("queue second event: %v", err)
	}

	restarted, _ := NewRegistry(root)
	delivered, err := restarted.DeliverEvents(context.Background(), manifest.ID)
	if err != nil || delivered != 2 {
		t.Fatalf("deliver restarted event queue: %d %v", delivered, err)
	}
	logPayload, err := os.ReadFile(filepath.Join(restarted.extensionRoot(manifest.ID), "data", "events.log"))
	if err != nil {
		t.Fatalf("read delivered event log: %v", err)
	}
	if firstIndex, secondIndex := bytes.Index(logPayload, []byte("event-1")), bytes.Index(logPayload, []byte("event-2")); firstIndex < 0 || secondIndex < 0 || firstIndex >= secondIndex {
		t.Fatalf("event order was not preserved: %s", logPayload)
	}
	cycle := first
	cycle.ID, cycle.Sequence, cycle.Trace = "event-cycle", 3, []string{manifest.ID}
	if err := restarted.PublishCommitted(context.Background(), cycle); err != nil {
		t.Fatalf("cycle publication should be safely ignored for its origin: %v", err)
	}
	if delivered, err := restarted.DeliverEvents(context.Background(), manifest.ID); err != nil || delivered != 0 {
		t.Fatalf("cycle was delivered: %d %v", delivered, err)
	}
	late := first
	late.ID = "event-late"
	if err := restarted.PublishCommitted(context.Background(), late); err != nil {
		t.Fatalf("late event should be safely ignored: %v", err)
	}
	if delivered, err := restarted.DeliverEvents(context.Background(), manifest.ID); err != nil || delivered != 0 {
		t.Fatalf("regressed event sequence was delivered: %d %v", delivered, err)
	}
}

// Every runner of a registry shares an extension's concurrency slots: while a
// request holds the one slot, a request through another runner is refused
// (ErrConflict). It catches a runner admitting past the limit. The slow
// request's guest runs until canceled and the admission seam says when it
// holds the slot, so the test neither races the clock nor depends on how long
// a compile takes. One registry, under a second.
func TestSharedRunnerEnforcesConcurrencyAcrossCapabilityCalls(t *testing.T) {
	registry, _ := NewRegistry(t.TempDir())
	manifest := testManifest()
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest); err != nil {
		t.Fatalf("install concurrent fixture: %v", err)
	}
	_, credential, err := registry.Activate(context.Background(), manifest.ID, digest, []Permission{PermissionUserData})
	if err == nil {
		_, err = registry.CompleteActivation(context.Background(), manifest.ID)
	}
	if err != nil {
		t.Fatalf("activate concurrent fixture: %v", err)
	}
	// The slow request holds the extension's one slot until the test cancels
	// it: its guest runs until stopped. The seam says when the slot is held,
	// so nothing waits on time.
	admitted := make(chan struct{})
	invocationAdmitted = func(id, requestID string) {
		if id == manifest.ID && requestID == "slow-request" {
			close(admitted)
		}
	}
	t.Cleanup(func() { invocationAdmitted = nil })
	slow, stop := context.WithCancel(context.Background())
	defer stop()
	firstDone := make(chan error, 1)
	go func() {
		_, invokeErr := NewRunner(registry).Invoke(slow, manifest.ID, credential, PermissionUserData,
			Request{Version: ContractVersion, RequestID: "slow-request", Kind: "task", Name: "timeout", Payload: json.RawMessage(`{}`)})
		firstDone <- invokeErr
	}()
	select {
	case <-admitted:
	case err := <-firstDone:
		t.Fatalf("the slow request ended before it held its slot: %v", err)
	}
	_, secondErr := NewRunner(registry).Invoke(context.Background(), manifest.ID, credential, PermissionUserData,
		Request{Version: ContractVersion, RequestID: "second-request", Kind: "task", Name: "rebuild", Payload: json.RawMessage(`{}`)})
	if !errors.Is(secondErr, ErrConflict) {
		t.Fatalf("shared concurrency limit was bypassed: %v", secondErr)
	}
	stop()
	if firstErr := <-firstDone; !errors.Is(firstErr, context.Canceled) {
		t.Fatalf("the slow fixture did not end when canceled: %v", firstErr)
	}
}

func TestFailedMigrationCannotBeBypassedByEnable(t *testing.T) {
	registry, _ := NewRegistry(t.TempDir())
	manifest := testManifest()
	manifest.Tasks = append(manifest.Tasks, "timeout")
	manifest.Migrations = []Migration{{ID: "20260812030000_timeout", Task: "timeout"}}
	digest := hex.EncodeToString(make([]byte, 32))
	if _, err := registry.Install(context.Background(), testOrigin, manifest, testWASM(t), digest); err != nil {
		t.Fatalf("install migration failure fixture: %v", err)
	}
	_, _, err := registry.Activate(context.Background(), manifest.ID, digest, []Permission{PermissionTasksRun})
	if err != nil {
		t.Fatalf("activate migration failure fixture: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	if _, err := registry.RunPendingMigrations(ctx, manifest.ID); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("migration did not fail as expected: %v", err)
	}
	if _, err := registry.Disable(context.Background(), manifest.ID); err != nil {
		t.Fatalf("disable after failed migration: %v", err)
	}
	if _, err := registry.Enable(context.Background(), manifest.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("pending migration was bypassed by enable: %v", err)
	}
}
