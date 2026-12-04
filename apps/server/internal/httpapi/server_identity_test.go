package httpapi_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestServerNameIsAnAdministratorSettingShownOnlyToSignedInCallers(t *testing.T) {
	database := storagetest.Open(t)
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{ServerIdentity: database, Audit: database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "server-admin", Roles: []string{"admin"}}}}).Routes()
	user := httpapi.NewTestHandler(t, httpapi.Dependencies{ServerIdentity: database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "server-user", Roles: []string{"user"}}}}).Routes()
	anonymous := httpapi.NewTestHandler(t, httpapi.Dependencies{ServerIdentity: database,
		Identity: identityResolverStub{err: httpapi.ErrUnauthenticated}}).Routes()

	if body := performJSONRequest(t, admin, http.MethodGet, "/api/v1/admin/server-identity", nil, http.StatusOK); body["serverName"] != "" {
		t.Fatalf("unset server name = %#v", body)
	}
	if info := performJSONRequest(t, user, http.MethodGet, "/api/v1/system/info", nil, http.StatusOK); info["serverName"] != nil {
		t.Fatalf("system info named an unnamed server: %#v", info["serverName"])
	}
	performJSONRequest(t, user, http.MethodPut, "/api/v1/admin/server-identity",
		map[string]any{"serverName": "Den"}, http.StatusForbidden)

	saved := performJSONRequest(t, admin, http.MethodPut, "/api/v1/admin/server-identity",
		map[string]any{"serverName": "  Living room  "}, http.StatusOK)
	if saved["serverName"] != "Living room" {
		t.Fatalf("saved server name = %#v", saved)
	}
	info := performJSONRequest(t, user, http.MethodGet, "/api/v1/system/info", nil, http.StatusOK)
	if info["serverName"] != "Living room" || info["name"] != "Velvet Server" {
		t.Fatalf("signed-in system info = name %#v, serverName %#v", info["name"], info["serverName"])
	}
	response := httptest.NewRecorder()
	anonymous.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/system/info", nil))
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "Living room") ||
		strings.Contains(response.Body.String(), "serverName") || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("anonymous system info = %d %q, Cache-Control %q", response.Code, response.Body.String(),
			response.Header().Get("Cache-Control"))
	}

	for _, invalid := range []string{strings.Repeat("n", 65), "Line\nbreak", "Tab\there", "Bell\a",
		"Right\u202eleft", "Para\u2029graph"} {
		body := performJSONRequest(t, admin, http.MethodPut, "/api/v1/admin/server-identity",
			map[string]any{"serverName": invalid}, http.StatusBadRequest)
		if body["error"].(map[string]any)["code"] != "invalid_server_name" {
			t.Fatalf("%q answered %#v", invalid, body)
		}
	}
	for _, valid := range []string{strings.Repeat("ñ", 64), "家のサーバー", "Den 🎬"} {
		if body := performJSONRequest(t, admin, http.MethodPut, "/api/v1/admin/server-identity",
			map[string]any{"serverName": valid}, http.StatusOK); body["serverName"] != valid {
			t.Fatalf("%q saved as %#v", valid, body)
		}
	}
	if body := performJSONRequest(t, admin, http.MethodGet, "/api/v1/admin/server-identity", nil, http.StatusOK); body["serverName"] != "Den 🎬" {
		t.Fatalf("an invalid name replaced the saved one: %#v", body)
	}

	cleared := performJSONRequest(t, admin, http.MethodPut, "/api/v1/admin/server-identity",
		map[string]any{"serverName": "   "}, http.StatusOK)
	if cleared["serverName"] != "" {
		t.Fatalf("cleared server name = %#v", cleared)
	}
	if info := performJSONRequest(t, user, http.MethodGet, "/api/v1/system/info", nil, http.StatusOK); info["serverName"] != nil {
		t.Fatalf("system info kept a cleared name: %#v", info["serverName"])
	}
}

func TestServerNameIsUnavailableWithoutItsStore(t *testing.T) {
	database := storagetest.Open(t)
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{Audit: database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "server-admin", Roles: []string{"admin"}}}}).Routes()
	body := performJSONRequest(t, admin, http.MethodPut, "/api/v1/admin/server-identity",
		map[string]any{"serverName": "Den"}, http.StatusServiceUnavailable)
	if body["error"].(map[string]any)["code"] != "server_identity_unavailable" {
		t.Fatalf("missing store answered %#v", body)
	}
	if info := performJSONRequest(t, admin, http.MethodGet, "/api/v1/system/info", nil, http.StatusOK); info["serverName"] != nil {
		t.Fatalf("system info without a store = %#v", info["serverName"])
	}
}
