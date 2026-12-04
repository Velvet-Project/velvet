package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
)

func uploadHandler(t *testing.T) (http.Handler, *extensions.Registry) {
	t.Helper()
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Extensions: registry,
		Audit:      acceptingAuditStore{},
		Identity:   identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}},
	})
	return handler.Routes(), registry
}

func uploadPackage(t *testing.T, routes http.Handler, method, path string, payload []byte, acknowledged bool) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"package": json.RawMessage(payload), "acknowledgeUnlistedSource": acknowledged})
	request := httptest.NewRequest(method, path, strings.NewReader(string(body)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	return response
}

func TestManualPluginUploadRequiresAcknowledgementAndAcceptsLegacyPackage(t *testing.T) {
	routes, _ := uploadHandler(t)
	payload, _ := signedExtensionPackageWithID(t, uploadedExtensionID)
	for _, acknowledged := range []bool{false, true} {
		response := uploadPackage(t, routes, http.MethodPost, "/api/v1/extensions", payload, acknowledged)
		if !acknowledged {
			if response.Code != 400 || !strings.Contains(response.Body.String(), "extension_unlisted_source_acknowledgement_required") {
				t.Fatalf("unacknowledged upload: %d %s", response.Code, response.Body.String())
			}
		} else if response.Code != 201 || !strings.Contains(response.Body.String(), `"state":"awaiting_review"`) ||
			!strings.Contains(response.Body.String(), `"kind":"third-party"`) {
			t.Fatalf("legacy upload: %d %s", response.Code, response.Body.String())
		}
	}
}

func TestUploadCannotInstallOrReplaceAReservedPlugin(t *testing.T) {
	routes, registry := uploadHandler(t)
	for _, id := range []string{"app.velvetproject.user-data", "app.velvetproject.user-data"} {
		payload, _ := signedExtensionPackageWithID(t, id)
		response := uploadPackage(t, routes, http.MethodPost, "/api/v1/extensions", payload, true)
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "extension_reserved_id") {
			t.Fatalf("upload of %s: %d %s", id, response.Code, response.Body.String())
		}
	}
	// An official installation cannot be replaced by an upload either.
	official, _ := signedExtensionPackage(t)
	manifest, executable, digest, err := extensions.VerifyPackage(official)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Install(t.Context(), extensions.OfficialOrigin("official", "release"), manifest, executable,
		digest); err != nil {
		t.Fatal(err)
	}
	replacement := sourcePackageVersion(t, official, "9.0.0")
	response := uploadPackage(t, routes, http.MethodPut, "/api/v1/extensions/"+manifest.ID, replacement, true)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "extension_reserved_id") {
		t.Fatalf("upload upgrade of an official plugin: %d %s", response.Code, response.Body.String())
	}
	items, err := registry.List(t.Context())
	if err != nil || len(items) != 1 || items[0].Manifest.Version != manifest.Version ||
		items[0].Origin.Kind != extensions.OriginOfficial {
		t.Fatalf("official installation changed: %+v %v", items, err)
	}
}
