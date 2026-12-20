package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type recoveryAudit struct {
	acceptingAuditStore
	attempts []storage.RecordAuthorizationAuditEventParams
}

func (audit *recoveryAudit) RecordAuthorizationAuditEvent(_ context.Context, params storage.RecordAuthorizationAuditEventParams) (storage.AuthorizationAuditEvent, error) {
	audit.attempts = append(audit.attempts, params)
	return storage.AuthorizationAuditEvent{}, nil
}

func TestExtensionInvocationAbortPublicContract(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	envelope, _ := signedExtensionPackage(t)
	manifest, executable, digest, err := extensions.VerifyPackage(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, executable, digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	audit := &recoveryAudit{}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Extensions: registry, Audit: audit, Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}}}).Routes()
	base := "/api/v1/extensions/" + manifest.ID
	call := func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		result := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		routes.ServeHTTP(result, request)
		return result
	}
	journal := []byte(`{"phase":"resume","private":"private-subject-and-broker-result"}`)
	journalPath := filepath.Join(root, "installed", manifest.ID, "runtime", "invocation.json")
	if err := os.WriteFile(journalPath, journal, 0600); err != nil {
		t.Fatal(err)
	}
	enabledList := call("GET", "/api/v1/extensions", "")
	if strings.Contains(enabledList.Body.String(), "invocationRecovery") {
		t.Fatal("enabled journal exposed admin recovery action")
	}
	disabled := call("POST", base+"/disable", "")
	if disabled.Code != 200 {
		t.Fatalf("disable: %d %s", disabled.Code, disabled.Body.String())
	}
	var item struct {
		Digest             string
		UpdatedAt          string
		InvocationRecovery *extensions.InvocationRecovery
	}
	if err := json.Unmarshal(disabled.Body.Bytes(), &item); err != nil || item.InvocationRecovery == nil {
		t.Fatalf("disable projection: %s %v", disabled.Body.String(), err)
	}
	hash := sha256.Sum256(journal)
	token := hex.EncodeToString(hash[:])
	if item.InvocationRecovery.JournalToken != token || item.InvocationRecovery.Phase != "resume" {
		t.Fatalf("wrong recovery: %+v", item.InvocationRecovery)
	}
	listed := call("GET", "/api/v1/extensions", "")
	for _, private := range []string{"credential", "private-subject", "broker-result", root} {
		if strings.Contains(listed.Body.String(), private) {
			t.Fatalf("list leaked %q", private)
		}
	}
	var closed struct{ Items []map[string]json.RawMessage }
	if err := json.Unmarshal(listed.Body.Bytes(), &closed); err != nil || len(closed.Items) != 1 {
		t.Fatal("invalid list")
	}
	for key := range closed.Items[0] {
		switch key {
		case "storageReviewed", "privateStorageReady":
			if value := string(closed.Items[0][key]); value != "true" && value != "false" {
				t.Fatalf("expected a boolean for %s", key)
			}
		case "manifest", "digest", "origin", "state", "grantedPermissions", "appliedMigrations", "installedAt", "updatedAt", "userDataStorage", "invocationRecovery":
		default:
			t.Fatalf("unexpected public field: %s", key)
		}
	}
	for _, suffix := range []string{"/enable", "/activate"} {
		body := ""
		if suffix == "/activate" {
			encoded, _ := json.Marshal(map[string]any{"digest": digest, "permissions": manifest.Permissions})
			body = string(encoded)
		}
		result := call("POST", base+suffix, body)
		if result.Code != 409 || !strings.Contains(result.Body.String(), "extension_recovery_required") {
			t.Fatalf("missing fence error: %d %s", result.Code, result.Body.String())
		}
	}
	input := map[string]any{"expectedDigest": digest, "expectedUpdatedAt": item.UpdatedAt, "journalToken": token, "acknowledgePreservedEffects": true}
	encode := func(input map[string]any) string { value, _ := json.Marshal(input); return string(value) }
	valid := encode(input)
	wrong := strings.Replace(valid, token, strings.Repeat("0", 64), 1)
	for _, body := range []string{`null`, `[]`, `{}`, strings.TrimSuffix(valid, "}") + `,"extra":1}`, valid + ` {}`, strings.Replace(valid, `true`, `false`, 1), strings.Replace(valid, item.UpdatedAt, "invalid-time", 1),
		strings.Replace(wrong, `"expectedDigest"`, `"EXPECTEDDIGEST"`, 1), strings.TrimSuffix(wrong, "}") + `,"acknowledgePreservedEffects":true}`} {
		result := call("POST", base+"/invocation/abort", body)
		if result.Code != 400 || !strings.Contains(result.Body.String(), "invalid_extension_recovery") {
			t.Fatalf("strict body: %d %s", result.Code, result.Body.String())
		}
	}
	result := call("POST", base+"/invocation/abort", wrong)
	if result.Code != 409 || !strings.Contains(result.Body.String(), "extension_recovery_conflict") {
		t.Fatalf("wrong token: %d %s", result.Code, result.Body.String())
	}
	user := httpapi.NewTestHandler(t, httpapi.Dependencies{Extensions: registry, Audit: audit, Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"}}}}).Routes()
	denied := httptest.NewRecorder()
	user.ServeHTTP(denied, httptest.NewRequest("POST", base+"/invocation/abort", strings.NewReader(valid)))
	if denied.Code != 403 {
		t.Fatalf("reader abort: %d", denied.Code)
	}
	unsupported := httptest.NewRecorder()
	request := httptest.NewRequest("POST", base+"/invocation/abort", strings.NewReader(valid))
	request.Header.Set("Velvet-API-Version", "v999")
	routes.ServeHTTP(unsupported, request)
	if unsupported.Code != 426 {
		t.Fatalf("version negotiation: %d", unsupported.Code)
	}
	failing := httpapi.NewTestHandler(t, httpapi.Dependencies{Extensions: registry, Audit: failingAuditStore{}, Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}}}).Routes()
	unavailable := httptest.NewRecorder()
	failing.ServeHTTP(unavailable, httptest.NewRequest("POST", base+"/invocation/abort", strings.NewReader(valid)))
	if unavailable.Code != 503 {
		t.Fatalf("audit did not fail closed: %d", unavailable.Code)
	}
	before, err := os.ReadFile(journalPath)
	if err != nil || !bytes.Equal(journal, before) {
		t.Fatal("denied requests changed evidence")
	}
	priorAudits := len(audit.attempts)
	completed := call("POST", base+"/invocation/abort", valid)
	if completed.Code != 200 {
		t.Fatalf("abort: %d %s", completed.Code, completed.Body.String())
	}
	if len(audit.attempts) != priorAudits+2 || audit.attempts[priorAudits].Outcome != "attempted" || audit.attempts[priorAudits+1].Outcome != "succeeded" {
		t.Fatal("abort command was not audited")
	}
	for _, private := range []string{"credential", "private-subject", root, "acknowledgePreservedEffects"} {
		if strings.Contains(completed.Body.String(), private) {
			t.Fatalf("receipt leaked %s", private)
		}
	}
	if enabled := call("POST", base+"/enable", ""); enabled.Code != 200 {
		t.Fatalf("explicit Enable: %d %s", enabled.Code, enabled.Body.String())
	}
	retry := call("POST", base+"/invocation/abort", valid)
	if retry.Code != 200 || retry.Body.String() != completed.Body.String() {
		t.Fatalf("exact receipt retry: %d %s", retry.Code, retry.Body.String())
	}
	// Migrating rows retain their automatic recovery authority and omit the admin action.
	if _, _, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	// A disabled row whose live data is absent has no actionable token.
	if err := os.WriteFile(journalPath, journal, 0600); err != nil {
		t.Fatal(err)
	}
	if listed := call("GET", "/api/v1/extensions", ""); strings.Contains(listed.Body.String(), "invocationRecovery") {
		t.Fatal("migrating journal projected abort")
	}
	if err := os.RemoveAll(filepath.Join(root, "installed", manifest.ID, "data")); err != nil {
		t.Fatal(err)
	}
	disabled = call("POST", base+"/disable", "")
	if !strings.Contains(disabled.Body.String(), `"status":"invalid"`) || strings.Contains(disabled.Body.String(), "journalToken") {
		t.Fatalf("unsafe projection: %s", disabled.Body.String())
	}
}
