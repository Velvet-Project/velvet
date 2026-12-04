package httpapi_test

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
)

type capturingExtensionStore struct {
	*extensions.Registry
	invocation extensions.Invocation
}

func (store *capturingExtensionStore) InvokeCapability(_ context.Context, _, _, _ string,
	invocation extensions.Invocation) (extensions.Response, error) {
	store.invocation = invocation
	return extensions.Response{Version: extensions.ContractVersion, RequestID: "captured", OK: true,
		Payload: json.RawMessage(`{"stored":true}`)}, nil
}

func TestExtensionResourceReceivesAuthenticatedCallerContextAtPublicSeam(t *testing.T) {
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create registry: %v", err)
	}
	store := &capturingExtensionStore{Registry: registry}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Extensions: store,
		Audit:      acceptingAuditStore{},
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "private-oidc-subject", Issuer: "https://auth.test", Roles: []string{"user"},
		}},
	})
	request := httptest.NewRequest(http.MethodPut,
		"/api/v1/extensions/app.velvetproject.user-data/resources/profile", strings.NewReader(`{"payload":{"favorite":true}}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("user could not invoke extension resource: %d %s", response.Code, response.Body.String())
	}
	if store.invocation.Subject != "private-oidc-subject" || store.invocation.AccountSubject != extensions.ActorSubject(true, "https://auth.test", "private-oidc-subject") || store.invocation.Role != "user" ||
		store.invocation.Method != http.MethodPut || !json.Valid(store.invocation.Payload) {
		t.Fatalf("trusted invocation context was incomplete: %#v", store.invocation)
	}
	if strings.Contains(response.Body.String(), "private-oidc-subject") {
		t.Fatalf("private subject leaked in public response: %s", response.Body.String())
	}
}

func TestExtensionLifecycleRequiresAdminReviewAtVersionedPublicSeam(t *testing.T) {
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create extension registry: %v", err)
	}
	packagePayload, _ := signedExtensionPackageWithID(t, uploadedExtensionID)
	requestPayload, _ := json.Marshal(map[string]any{"package": json.RawMessage(packagePayload), "acknowledgeUnlistedSource": true})

	userHandler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Extensions: registry,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-user", Roles: []string{"user"},
		}},
	})
	denied := httptest.NewRecorder()
	userHandler.Routes().ServeHTTP(denied, httptest.NewRequest(http.MethodPost, "/api/v1/extensions", strings.NewReader(string(requestPayload))))
	if denied.Code != http.StatusForbidden {
		t.Fatalf("ordinary user installed an extension: %d %s", denied.Code, denied.Body.String())
	}

	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Extensions: registry,
		Audit:      acceptingAuditStore{},
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "extension-admin", Roles: []string{"admin"},
		}},
	})
	routes := handler.Routes()
	install := httptest.NewRecorder()
	installRequest := httptest.NewRequest(http.MethodPost, "/api/v1/extensions", strings.NewReader(string(requestPayload)))
	installRequest.Header.Set("Content-Type", "application/json")
	routes.ServeHTTP(install, installRequest)
	if install.Code != http.StatusCreated || !strings.Contains(install.Body.String(), `"state":"awaiting_review"`) {
		t.Fatalf("install did not stop for review: %d %s", install.Code, install.Body.String())
	}

	var installed extensions.Installation
	if err := json.Unmarshal(install.Body.Bytes(), &installed); err != nil {
		t.Fatalf("decode installed extension: %v", err)
	}
	activateBody, _ := json.Marshal(map[string]any{
		"digest": installed.Digest, "permissions": []extensions.Permission{extensions.PermissionUserData},
	})
	activate := httptest.NewRecorder()
	activateRequest := httptest.NewRequest(http.MethodPost,
		"/api/v1/extensions/"+installed.Manifest.ID+"/activate", strings.NewReader(string(activateBody)))
	activateRequest.Header.Set("Content-Type", "application/json")
	routes.ServeHTTP(activate, activateRequest)
	if activate.Code != http.StatusOK || strings.Contains(activate.Body.String(), "credential") ||
		!strings.Contains(activate.Body.String(), `"state":"enabled"`) {
		t.Fatalf("activation did not keep runtime credential server-side: %d %s", activate.Code, activate.Body.String())
	}
	exported := httptest.NewRecorder()
	routes.ServeHTTP(exported, httptest.NewRequest(http.MethodGet,
		"/api/v1/extensions/"+installed.Manifest.ID+"/export", nil))
	if exported.Code != http.StatusOK || exported.Header().Get("Content-Type") != "application/zip" ||
		strings.Contains(exported.Body.String(), "credential") {
		t.Fatalf("extension export was not safely bounded: %d %#v", exported.Code, exported.Header())
	}
	disabled := httptest.NewRecorder()
	routes.ServeHTTP(disabled, httptest.NewRequest(http.MethodPost,
		"/api/v1/extensions/"+installed.Manifest.ID+"/disable", nil))
	if disabled.Code != http.StatusOK || !strings.Contains(disabled.Body.String(), `"state":"disabled"`) {
		t.Fatalf("disable failed: %d %s", disabled.Code, disabled.Body.String())
	}
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		resource := httptest.NewRecorder()
		request := httptest.NewRequest(method,
			"/api/v1/extensions/"+installed.Manifest.ID+"/resources/profiles", strings.NewReader(`{"payload":{}}`))
		request.Header.Set("Content-Type", "application/json")
		routes.ServeHTTP(resource, request)
		if resource.Code != http.StatusNotFound || !strings.Contains(resource.Body.String(), `"extension_not_found"`) {
			t.Fatalf("disabled resource must be unavailable to clients: %s %d %s", method, resource.Code, resource.Body.String())
		}
	}
	enabled := httptest.NewRecorder()
	routes.ServeHTTP(enabled, httptest.NewRequest(http.MethodPost,
		"/api/v1/extensions/"+installed.Manifest.ID+"/enable", nil))
	if enabled.Code != http.StatusOK || !strings.Contains(enabled.Body.String(), `"state":"enabled"`) {
		t.Fatalf("enable failed: %d %s", enabled.Code, enabled.Body.String())
	}

	unsupported := httptest.NewRecorder()
	unsupportedRequest := httptest.NewRequest(http.MethodGet, "/api/v1/extensions", nil)
	unsupportedRequest.Header.Set("Velvet-API-Version", "v999")
	routes.ServeHTTP(unsupported, unsupportedRequest)
	if unsupported.Code != http.StatusUpgradeRequired {
		t.Fatalf("extension contract ignored version negotiation: %d %s", unsupported.Code, unsupported.Body.String())
	}
}

func TestSensitiveExtensionExportRequiresExplicitProtectedConfirmation(t *testing.T) {
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatalf("create extension registry: %v", err)
	}
	manifest := extensions.Manifest{ID: "app.velvetproject.people-identification", Name: "People Identification",
		Version: "0.1.0-experimental.1", ContractRange: extensions.ContractVersion,
		Executable: "people-identification.wasm", SensitiveData: true,
		Permissions: []extensions.Permission{extensions.PermissionUserData},
		Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1, MaxEventRetries: 3,
			MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
	digestBytes := sha256.Sum256([]byte("sensitive-extension"))
	if _, err := registry.Install(context.Background(), extensions.BundledOrigin(), manifest, []byte("wasm"), hex.EncodeToString(digestBytes[:])); err != nil {
		t.Fatalf("install sensitive extension: %v", err)
	}
	exportRoot := filepath.Join(t.TempDir(), "durable-backups", "extension-exports")
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Extensions:          registry,
		ExtensionExportRoot: exportRoot,
		Audit:               acceptingAuditStore{},
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "extension-admin", Roles: []string{"admin"},
		}},
	})
	path := "/api/v1/extensions/" + manifest.ID + "/export"
	denied := httptest.NewRecorder()
	handler.Routes().ServeHTTP(denied, httptest.NewRequest(http.MethodGet, path, nil))
	if denied.Code != http.StatusConflict || !strings.Contains(denied.Body.String(), "sensitive_export_confirmation_required") {
		t.Fatalf("sensitive export did not fail closed: %d %s", denied.Code, denied.Body.String())
	}
	confirmed := httptest.NewRecorder()
	handler.Routes().ServeHTTP(confirmed, httptest.NewRequest(http.MethodGet, path+"?includeSensitiveData=true", nil))
	if confirmed.Code != http.StatusOK || confirmed.Header().Get("Content-Type") != "application/zip" {
		t.Fatalf("confirmed protected export failed: %d %s", confirmed.Code, confirmed.Body.String())
	}
	if entries, err := os.ReadDir(exportRoot); err != nil || len(entries) != 0 {
		t.Fatalf("protected export did not use and clean the durable staging root: entries=%v err=%v", entries, err)
	}
}

func TestSensitiveExtensionRestoreRequiresExplicitProtectedConfirmation(t *testing.T) {
	root := t.TempDir()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatalf("create extension registry: %v", err)
	}
	manifest := extensions.Manifest{ID: "app.velvetproject.people-identification", Name: "People Identification",
		Version: "0.1.0-experimental.1", ContractRange: extensions.ContractVersion,
		Executable: "people-identification.wasm", SensitiveData: true,
		Permissions: []extensions.Permission{extensions.PermissionUserData},
		Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1, MaxEventRetries: 3,
			MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
	digestBytes := sha256.Sum256([]byte("sensitive-extension-restore"))
	if _, err := registry.Install(context.Background(), extensions.BundledOrigin(), manifest, []byte("wasm"), hex.EncodeToString(digestBytes[:])); err != nil {
		t.Fatalf("install sensitive extension: %v", err)
	}
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	entry, err := writer.Create("data/state.json")
	if err != nil {
		t.Fatalf("create restore entry: %v", err)
	}
	if _, err = entry.Write([]byte(`{"restored":true}`)); err != nil {
		t.Fatalf("write restore entry: %v", err)
	}
	if err = writer.Close(); err != nil {
		t.Fatalf("close restore archive: %v", err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Extensions: registry,
		Audit:      acceptingAuditStore{},
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "extension-admin", Roles: []string{"admin"},
		}},
	})
	path := "/api/v1/extensions/" + manifest.ID + "/restore"
	denied := httptest.NewRecorder()
	handler.Routes().ServeHTTP(denied, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(archive.Bytes())))
	if denied.Code != http.StatusConflict || !strings.Contains(denied.Body.String(), "sensitive_restore_confirmation_required") {
		t.Fatalf("sensitive restore did not fail closed: %d %s", denied.Code, denied.Body.String())
	}
	confirmed := httptest.NewRecorder()
	handler.Routes().ServeHTTP(confirmed, httptest.NewRequest(http.MethodPost, path+"?includeSensitiveData=true", bytes.NewReader(archive.Bytes())))
	if confirmed.Code != http.StatusNoContent {
		t.Fatalf("confirmed protected restore failed: %d %s", confirmed.Code, confirmed.Body.String())
	}
	restored, err := os.ReadFile(filepath.Join(root, "installed", manifest.ID, "data", "state.json"))
	if err != nil || string(restored) != `{"restored":true}` {
		t.Fatalf("protected restore did not publish owned data: %q %v", restored, err)
	}
}

// uploadedExtensionID is outside the reserved first-party namespaces, so
// uploads and third-party sources may install it.
const uploadedExtensionID = "org.example.user-profiles"

func signedExtensionPackage(t *testing.T) ([]byte, ed25519.PublicKey) {
	t.Helper()
	return signedExtensionPackageWithID(t, "app.velvetproject.user-data")
}

func signedExtensionPackageWithID(t *testing.T, id string) ([]byte, ed25519.PublicKey) {
	t.Helper()
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("create extension signing key: %v", err)
	}
	manifest := extensions.Manifest{
		ID: id, Name: "Optional user data", Version: "1.0.0",
		ContractRange: extensions.ContractVersion, Executable: "user-data.wasm", Permissions: []extensions.Permission{extensions.PermissionUserData},
		Resources: []string{"profiles"}, Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1,
			MaxEventRetries: 3, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20},
	}
	manifestPayload, _ := json.Marshal(manifest)
	executable := []byte("#!/bin/sh\nexit 0\n")
	hash := sha256.New()
	_, _ = hash.Write(manifestPayload)
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write(executable)
	digest := hash.Sum(nil)
	payload, _ := json.Marshal(map[string]any{"manifest": json.RawMessage(manifestPayload), "executable": base64.StdEncoding.EncodeToString(executable), "digest": hex.EncodeToString(digest), "signature": base64.StdEncoding.EncodeToString(ed25519.Sign(privateKey, digest)), "keyId": "test-publisher", "delegation": map[string]any{"ignored": true}})
	return payload, publicKey
}
