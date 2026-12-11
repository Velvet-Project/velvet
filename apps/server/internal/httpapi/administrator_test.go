package httpapi_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/adminauth"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
)

func TestAdministratorHTTPLoginSessionAndSignOut(t *testing.T) {
	admin, err := adminauth.New("owner", "a-long-test-password")
	if err != nil {
		t.Fatal(err)
	}
	identity := httpapi.NewBearerIdentityResolver(nil, "")
	identity.Administrator = admin
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identity, Administrator: admin, Audit: acceptingAuditStore{}}).Routes()
	request := func(method, path, body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		return response
	}
	const sessionPath = "/api/v1/auth/administrator/session"
	if response := request(http.MethodGet, sessionPath, "", ""); response.Code != 401 {
		t.Fatalf("anonymous status = %d", response.Code)
	}
	if response := request(http.MethodPost, "/api/v1/auth/administrator", `{"username":"other","password":"a-long-test-password"}`, ""); response.Code != 401 {
		t.Fatalf("wrong user status = %d", response.Code)
	}
	response := request(http.MethodPost, "/api/v1/auth/administrator", `{"username":"owner","password":"a-long-test-password"}`, "")
	var signedIn struct {
		AccessToken string
		Subject     string
		Issuer      string
		AccountID   string
		AccountPin  string
		Roles       []string
	}
	if response.Code != 200 || json.Unmarshal(response.Body.Bytes(), &signedIn) != nil || signedIn.AccessToken == "" ||
		signedIn.Subject != "administrator" || signedIn.Issuer != adminauth.Issuer || len(signedIn.AccountPin) != 64 ||
		len(signedIn.Roles) != 1 || signedIn.Roles[0] != "admin" || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("administrator login failed: status %d", response.Code)
	}
	if response := request(http.MethodGet, sessionPath, "", signedIn.AccessToken); response.Code != 200 || strings.Contains(response.Body.String(), signedIn.AccessToken) {
		t.Fatalf("session check failed or echoed credential: status %d", response.Code)
	}
	policy := request(http.MethodGet, "/api/v1/client-policy", "", signedIn.AccessToken)
	if policy.Code != 200 || !strings.Contains(policy.Body.String(), signedIn.AccountID) || len(signedIn.AccountID) != 64 {
		t.Fatalf("administrator policy did not retain its account: status %d", policy.Code)
	}
	// The owner reaches administrator-only operations, even with no OIDC provider.
	if response := request(http.MethodGet, "/api/v1/extensions", "", signedIn.AccessToken); response.Code != 503 {
		t.Fatalf("administrator did not reach optional extension service: status %d", response.Code)
	}

	if response := request(http.MethodDelete, sessionPath, "", signedIn.AccessToken); response.Code != 204 {
		t.Fatalf("logout = %d %s", response.Code, response.Body.String())
	}
	if response := request(http.MethodGet, sessionPath, "", signedIn.AccessToken); response.Code != 401 {
		t.Fatalf("logged-out session = %d", response.Code)
	}
}

func TestAdministratorLoginBudgetsThePeerAndDoesNotTrustForwardedAddresses(t *testing.T) {
	admin, err := adminauth.New("owner", "a-long-test-password")
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Administrator: admin, Audit: acceptingAuditStore{}}).Routes()
	for attempt := 0; attempt < 11; attempt++ {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/administrator", strings.NewReader(`{"username":"owner","password":"wrong"}`))
		req.Header.Set("X-Forwarded-For", "192.0.2."+string(rune('a'+attempt)))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if attempt < 10 && response.Code != 401 {
			t.Fatalf("attempt %d = %d", attempt, response.Code)
		}
		if attempt == 10 && (response.Code != 429 || response.Header().Get("Retry-After") == "") {
			t.Fatalf("unbounded password guessing: status %d", response.Code)
		}
	}
}

func TestDeveloperBypassIsExplicitAndDoesNotAcceptInvalidCredentials(t *testing.T) {
	resolver := httpapi.NewBearerIdentityResolver(nil, "")
	req := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
	if _, err := resolver.ResolveIdentity(req); err == nil {
		t.Fatal("anonymous access without developer mode")
	}
	resolver.DevelopmentAuth = true
	principal, err := resolver.ResolveIdentity(req)
	if err != nil || principal.Kind != httpapi.PrincipalLocalAdmin || len(principal.Roles) != 1 || principal.Roles[0] != "admin" {
		t.Fatal("developer mode did not resolve the single administrator")
	}
	req.Header.Set("Authorization", "Bearer invalid")
	if _, err := resolver.ResolveIdentity(req); err == nil {
		t.Fatal("developer mode hid invalid credentials")
	}
}

func TestAdministratorMediaPlayerKeepsTheOwnersAccountWithoutAdminAuthority(t *testing.T) {
	principal := httpapi.Principal{Kind: httpapi.PrincipalLocalAdmin, Issuer: adminauth.Issuer,
		Subject: adminauth.Subject, Roles: []string{"admin"}}
	fixture := newCredentialFixture(t, fixtureOptions{identities: bearerIdentities{"owner": principal}})
	player := fixture.create(map[string]any{"deviceName": "Owner TV"})
	current := expectStatus(t, fixture.player(http.MethodGet, currentPath, player, "jellyfin", "192.0.2.1", nil),
		http.StatusOK, "administrator's player")
	if current["accountId"] != httpapi.PrincipalIdentityDigest(principal) {
		t.Fatal("player did not retain its administrator owner's account")
	}
	policy := fixture.player(http.MethodGet, "/api/v1/client-policy", player, "jellyfin", "192.0.2.1", nil)
	if policy.Code != http.StatusOK || !strings.Contains(policy.Body.String(), httpapi.PrincipalIdentityDigest(principal)) {
		t.Fatalf("player policy lost its owner: status %d", policy.Code)
	}
	expectStatus(t, fixture.player(http.MethodGet, credentialsPath, player, "jellyfin", "192.0.2.1", nil),
		http.StatusForbidden, "player cannot manage credentials")
	if response := fixture.player(http.MethodGet, "/api/v1/extensions", player, "jellyfin", "192.0.2.1", nil); response.Code != http.StatusForbidden {
		t.Fatalf("player inherited administrator authority: status %d", response.Code)
	}
}
