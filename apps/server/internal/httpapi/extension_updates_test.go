package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
)

func updatePackage(t *testing.T, version string, permissions []extensions.Permission,
	migrations []extensions.Migration) (extensions.Manifest, []byte, string) {
	t.Helper()
	manifest := extensions.Manifest{
		ID: "app.velvetproject.user-data", Name: "User data", Version: version, ContractRange: extensions.ContractVersion,
		Executable: "user-data.wasm", Permissions: permissions, Tasks: []string{"migrate"}, Migrations: migrations,
		Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1, MaxEventRetries: 3,
			MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20},
	}
	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	executable := []byte("\x00asm fixture " + version)
	hash := sha256.New()
	hash.Write(manifestBytes)
	hash.Write([]byte{0})
	hash.Write(executable)
	envelope, err := json.Marshal(extensions.PackageEnvelope{Manifest: manifestBytes,
		Executable: base64.StdEncoding.EncodeToString(executable), Digest: hex.EncodeToString(hash.Sum(nil))})
	if err != nil {
		t.Fatal(err)
	}
	verified, verifiedExecutable, digest, err := extensions.VerifyPackage(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return verified, verifiedExecutable, digest
}

func extensionList(t *testing.T, routes http.Handler) []map[string]any {
	t.Helper()
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/extensions", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("list extensions: %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || len(body.Items) != 1 {
		t.Fatalf("decode extensions: %s %v", response.Body.String(), err)
	}
	return body.Items
}

func activateDigest(t *testing.T, routes http.Handler, id, digest string, permissions []extensions.Permission) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"digest": digest, "permissions": permissions})
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/"+id+"/activate", strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	routes.ServeHTTP(response, request)
	return response
}

// An update that asks for more waits for review beside the running
// version; activating its digest applies it, and a failed one keeps the
// running version and says why.
func TestStagedExtensionUpdateIsReviewedBesideTheRunningVersion(t *testing.T) {
	ctx := context.Background()
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	runTasks := []extensions.Permission{extensions.PermissionTasksRun}
	more := []extensions.Permission{extensions.PermissionTasksRun, extensions.PermissionCatalogRead}
	manifest, executable, digest := updatePackage(t, "0.1.0", runTasks, nil)
	if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, executable, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Approve(ctx, manifest.ID, digest, runTasks); err != nil {
		t.Fatal(err)
	}
	next, nextExecutable, nextDigest := updatePackage(t, "0.2.0", more, nil)
	if _, err := registry.StageUpdate(ctx, extensions.BundledOrigin(), next, nextExecutable, nextDigest); err != nil {
		t.Fatal(err)
	}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Extensions: registry, Audit: acceptingAuditStore{},
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "extension-admin", Roles: []string{"admin"},
		}},
	}).Routes()

	item := extensionList(t, routes)[0]
	pending, _ := item["pendingUpdate"].(map[string]any)
	if item["state"] != "enabled" || item["digest"] != digest || pending == nil || pending["digest"] != nextDigest ||
		pending["manifest"].(map[string]any)["version"] != "0.2.0" {
		t.Fatalf("listed extension with a staged update = %#v", item)
	}
	applied := activateDigest(t, routes, manifest.ID, nextDigest, more)
	if applied.Code != http.StatusOK || !strings.Contains(applied.Body.String(), `"version":"0.2.0"`) ||
		!strings.Contains(applied.Body.String(), `"state":"enabled"`) || strings.Contains(applied.Body.String(), "pendingUpdate") {
		t.Fatalf("approving the staged update: %d %s", applied.Code, applied.Body.String())
	}

	// A staged update whose migration fails is not rolled back: it is left
	// disabled at 0.3.0, failed at that digest, for Retry update.
	failing, failingExecutable, failingDigest := updatePackage(t, "0.3.0", append(more, extensions.PermissionEventsRead),
		[]extensions.Migration{{ID: "20261119000000_reshape", Task: "migrate"}})
	if _, err := registry.StageUpdate(ctx, extensions.BundledOrigin(), failing, failingExecutable, failingDigest); err != nil {
		t.Fatal(err)
	}
	refused := activateDigest(t, routes, manifest.ID, failingDigest,
		append(more, extensions.PermissionEventsRead))
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"extension_update_failed"`) ||
		!strings.Contains(refused.Body.String(), "disabled at the new version") {
		t.Fatalf("failed update: %d %s", refused.Code, refused.Body.String())
	}
	item = extensionList(t, routes)[0]
	failure, _ := item["updateFailure"].(map[string]any)
	if item["state"] != "disabled" || item["manifest"].(map[string]any)["version"] != "0.3.0" ||
		item["digest"] != failingDigest || failure == nil || failure["version"] != "0.3.0" ||
		failure["digest"] != failingDigest || failure["reason"] != "activation_failed" ||
		item["pendingUpdate"] != nil || item["updateInProgress"] != nil || item["updateTarget"] != nil {
		t.Fatalf("extension after a failed update = %#v", item)
	}
	// Retry update is the same activation of the installed digest; it fails
	// the same way and stays retryable, never migrating.
	retried := activateDigest(t, routes, manifest.ID, failingDigest, append(more, extensions.PermissionEventsRead))
	item = extensionList(t, routes)[0]
	if retried.Code != http.StatusConflict || item["state"] != "disabled" || item["updateFailure"] == nil {
		t.Fatalf("retried update: %d %s; %#v", retried.Code, retried.Body.String(), item)
	}
}
