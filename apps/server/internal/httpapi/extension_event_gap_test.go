package httpapi_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
)

func TestExtensionEventGapRequiresAdminAcknowledgement(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	registry, err := extensions.NewRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	manifest := extensions.Manifest{ID: "app.velvetproject.event-gap", Name: "Event gap", Version: "1.0.0",
		ContractRange: extensions.ContractVersion, Executable: "event-gap.wasm",
		Permissions: []extensions.Permission{extensions.PermissionEventsRead}, Events: []string{"catalog.changed"},
		Limits: extensions.Limits{TimeoutSeconds: 5, MaxConcurrentTasks: 1, MaxEventRetries: 0,
			MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
	digest := hex.EncodeToString(make([]byte, sha256.Size))
	if _, err := registry.Install(ctx, extensions.BundledOrigin(), manifest, []byte("fixture"), digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(ctx, manifest.ID, digest, manifest.Permissions); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(ctx, manifest.ID); err != nil {
		t.Fatal(err)
	}
	event := extensions.Event{ID: "private-event-id", Type: "catalog.changed", Origin: "core",
		Transaction: "tx-1", OrderingKey: "scene-1", Sequence: 1,
		OccurredAt: time.Now().UTC(), Payload: json.RawMessage(`{"private":"customer title"}`)}
	if err := registry.PublishCommitted(ctx, event); err != nil {
		t.Fatal(err)
	}
	pending := filepath.Join(root, "installed", manifest.ID, "runtime", "events", "pending")
	entries, err := os.ReadDir(pending)
	if err != nil || len(entries) != 1 {
		t.Fatalf("pending queue: %v %v", entries, err)
	}
	old := time.Now().Add(-31 * 24 * time.Hour)
	if err := os.Chtimes(filepath.Join(pending, entries[0].Name()), old, old); err != nil {
		t.Fatal(err)
	}
	event.ID, event.Transaction, event.Sequence = "second-event", "tx-2", 2
	if err := registry.PublishCommitted(ctx, event); err != nil {
		t.Fatal(err)
	}
	audit := &recoveryAudit{}
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{Extensions: registry, Audit: audit,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}}}).Routes()
	base := "/api/v1/extensions/" + manifest.ID + "/events/gap/resolve"
	call := func(routes http.Handler, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		routes.ServeHTTP(response, request)
		return response
	}
	listed := call(admin, http.MethodGet, "/api/v1/extensions", "")
	if listed.Code != 200 || !strings.Contains(listed.Body.String(), `"eventQueueGap"`) ||
		strings.Contains(listed.Body.String(), "customer title") || strings.Contains(listed.Body.String(), "private-event-id") {
		t.Fatalf("admin gap status missing or leaked event data: %d %s", listed.Code, listed.Body.String())
	}
	items, err := registry.List(ctx)
	if err != nil || len(items) != 1 || items[0].EventQueueGap == nil {
		t.Fatalf("persisted gap: %+v %v", items, err)
	}
	token := items[0].EventQueueGap.FirstEventDigest
	valid := `{"expectedFirstEventDigest":"` + token + `","acknowledgeDiscardedEvents":true}`
	for _, body := range []string{`{}`, strings.Replace(valid, `true`, `false`, 1), valid + `{}`,
		strings.Replace(valid, `"expectedFirstEventDigest"`, `"EXPECTEDFIRSTEVENTDIGEST"`, 1),
		strings.TrimSuffix(valid, "}") + `,"acknowledgeDiscardedEvents":true}`} {
		response := call(admin, http.MethodPost, base, body)
		if response.Code != 400 {
			t.Fatalf("accepted invalid acknowledgment %q: %d %s", body, response.Code, response.Body.String())
		}
	}
	reader := httpapi.NewTestHandler(t, httpapi.Dependencies{Extensions: registry, Audit: audit,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"}}}}).Routes()
	if response := call(reader, http.MethodPost, base, valid); response.Code != 403 {
		t.Fatalf("reader resolved event gap: %d %s", response.Code, response.Body.String())
	}
	priorAudits := len(audit.attempts)
	response := call(admin, http.MethodPost, base, valid)
	if response.Code != 200 || !strings.Contains(response.Body.String(), `"resolvedAt"`) {
		t.Fatalf("event gap was not resolved: %d %s", response.Code, response.Body.String())
	}
	if len(audit.attempts) != priorAudits+2 || audit.attempts[priorAudits].Outcome != "attempted" ||
		audit.attempts[priorAudits+1].Outcome != "succeeded" {
		t.Fatalf("gap resolution lacked a complete administrator audit: %+v", audit.attempts[priorAudits:])
	}
	if retry := call(admin, http.MethodPost, base, valid); retry.Code != 200 {
		t.Fatalf("exact retry was not idempotent: %d %s", retry.Code, retry.Body.String())
	}
}
