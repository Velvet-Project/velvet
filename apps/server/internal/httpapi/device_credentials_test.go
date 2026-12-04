package httpapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/devicecredential"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

const (
	credentialsPath = "/api/v1/account/device-credentials"
	currentPath     = "/api/v1/account/device-credentials/current"
	ownerIssuer     = "https://issuer.example"
)

// bearerIdentities resolves each bearer token to a fixed principal.
type bearerIdentities map[string]httpapi.Principal

func (identities bearerIdentities) ResolveIdentity(request *http.Request) (httpapi.Principal, error) {
	token, found := strings.CutPrefix(request.Header.Get("Authorization"), "Bearer ")
	if principal, ok := identities[token]; found && ok {
		return principal, nil
	}
	return httpapi.Principal{}, httpapi.ErrUnauthenticated
}

type credentialFixture struct {
	t        *testing.T
	routes   http.Handler
	database *storage.Database
	store    *outageStore
	service  *devicecredential.Service
	userData *userDataForwarder
	now      time.Time
}

// outageStore fails credential lookups while down, as a lost database would.
type outageStore struct {
	*storage.Database
	down bool
}

func (store *outageStore) DeviceCredentialByDigest(ctx context.Context, environment, digest string) (storage.DeviceCredential, bool, error) {
	if store.down {
		return storage.DeviceCredential{}, false, errors.New("database is unreachable")
	}
	return store.Database.DeviceCredentialByDigest(ctx, environment, digest)
}

// fixtureOptions adds a logout token verifier and principals to the fixture.
type fixtureOptions struct {
	logout     httpapi.OIDCLogoutTokenVerifier
	identities bearerIdentities
}

func newCredentialFixture(t *testing.T, options ...fixtureOptions) *credentialFixture {
	t.Helper()
	database, err := storage.Open(context.Background(), storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	store := &outageStore{Database: database}
	service, err := devicecredential.New(store, []byte("fedcba9876543210fedcba9876543210"), "production", 0)
	if err != nil {
		t.Fatal(err)
	}
	fixture := &credentialFixture{t: t, database: database, store: store, service: service, now: time.Now().UTC().Truncate(time.Second),
		userData: &userDataForwarder{result: userdata.Result{Sync: &userdata.SyncResult{Status: "applied",
			Revision: "v1:" + strings.Repeat("a", 32) + ":" + strings.Repeat("b", 64)}}}}
	service.SetClock(func() time.Time { return fixture.now })
	identities := bearerIdentities{
		"owner":     {Kind: httpapi.PrincipalOIDCUser, Issuer: ownerIssuer, Subject: "alice", Roles: []string{"user"}, Scopes: []string{"media:download"}},
		"admin":     {Kind: httpapi.PrincipalOIDCUser, Issuer: ownerIssuer, Subject: "root", Roles: []string{"admin"}},
		"other":     {Kind: httpapi.PrincipalOIDCUser, Issuer: ownerIssuer, Subject: "bob", Roles: []string{"user"}},
		"disabled":  {Kind: httpapi.PrincipalOIDCUser, Issuer: ownerIssuer, Subject: "alice"},
		"service":   {Kind: httpapi.PrincipalDeviceToken, Subject: httpapi.ProtocolServiceSubject, Scopes: []string{"catalog:read", "media:download"}},
		"bootstrap": {Kind: httpapi.PrincipalDeviceToken, Subject: "bootstrap-device", Scopes: []string{"catalog:read", "server:admin"}},
	}
	var logout httpapi.OIDCLogoutTokenVerifier
	for _, option := range options {
		logout = option.logout
		for token, principal := range option.identities {
			identities[token] = principal
		}
	}
	fixture.routes = httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identities, Audit: database,
		DeviceCredentials: service, HomeRails: fixture.userData, OIDCLogoutTokens: logout}).Routes()
	return fixture
}

func (fixture *credentialFixture) do(method, path, bearer string, headers map[string]string, body any) *httptest.ResponseRecorder {
	fixture.t.Helper()
	var encoded []byte
	if body != nil {
		encoded, _ = json.Marshal(body)
	}
	request := httptest.NewRequest(method, path, bytes.NewReader(encoded))
	request.RemoteAddr = "10.0.0.2:41000"
	request.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	fixture.routes.ServeHTTP(response, request)
	return response
}

func decodeBody(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	result := map[string]any{}
	if response.Body.Len() > 0 {
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatalf("decode %q: %v", response.Body.String(), err)
		}
	}
	return result
}

func expectStatus(t *testing.T, response *httptest.ResponseRecorder, want int, label string) map[string]any {
	t.Helper()
	if response.Code != want {
		t.Fatalf("%s: status %d, want %d: %s", label, response.Code, want, response.Body.String())
	}
	if got := response.Header().Get("Cache-Control"); !strings.Contains(got, "no-store") {
		t.Fatalf("%s: Cache-Control %q, want no-store", label, got)
	}
	return decodeBody(t, response)
}

type issuedCredential struct {
	ID, Username, Code string
}

func (fixture *credentialFixture) create(body map[string]any) issuedCredential {
	fixture.t.Helper()
	result := expectStatus(fixture.t, fixture.do(http.MethodPost, credentialsPath, "owner", nil, body), http.StatusCreated, "create")
	credential := result["credential"].(map[string]any)
	return issuedCredential{ID: credential["id"].(string), Username: result["username"].(string), Code: result["code"].(string)}
}

// player sends a request the way the gateway's adapter does on a player's behalf.
func (fixture *credentialFixture) player(method, path string, credential issuedCredential, protocol, source string, body any) *httptest.ResponseRecorder {
	fixture.t.Helper()
	return fixture.do(method, path, "service", map[string]string{
		httpapi.DeviceCredentialHeader: base64.StdEncoding.EncodeToString([]byte(credential.Username + ":" + credential.Code)),
		httpapi.DeviceProtocolHeader:   protocol,
		httpapi.DeviceSourceHeader:     source,
	}, body)
}

func (fixture *credentialFixture) auditEvents(action string) []storage.AuthorizationAuditEvent {
	fixture.t.Helper()
	events, err := fixture.database.ListAuthorizationAuditEvents(context.Background(), 200)
	if err != nil {
		fixture.t.Fatal(err)
	}
	var matching []storage.AuthorizationAuditEvent
	for _, event := range events {
		if event.Action == action {
			matching = append(matching, event)
		}
	}
	return matching
}

func TestDeviceCredentialsAreManagedOnlyByTheSignedInAccount(t *testing.T) {
	fixture := newCredentialFixture(t)
	created := fixture.do(http.MethodPost, credentialsPath, "owner", nil, map[string]any{"deviceName": "  Living room TV  "})
	result := expectStatus(t, created, http.StatusCreated, "create")
	credential := result["credential"].(map[string]any)
	code, username := result["code"].(string), result["username"].(string)
	if !regexp.MustCompile(`^[a-z2-9]{4}-[a-z2-9]{4}-[a-z2-9]{4}$`).MatchString(code) || !strings.HasPrefix(username, "velvet-") ||
		credential["deviceName"] != "Living room TV" || credential["purpose"] != "general" || credential["lastUsedAt"] != nil {
		t.Fatalf("create answered %#v", result)
	}
	if expires, _ := time.Parse(time.RFC3339, credential["expiresAt"].(string)); expires.Sub(fixture.now) != 180*24*time.Hour {
		t.Fatalf("default lifetime ends %v", expires)
	}

	listed := expectStatus(t, fixture.do(http.MethodGet, credentialsPath, "owner", nil, nil), http.StatusOK, "list")
	items := listed["items"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["id"] != credential["id"] {
		t.Fatalf("listed %#v", listed)
	}
	listedBody := fixture.do(http.MethodGet, credentialsPath, "owner", nil, nil).Body.String()
	if strings.Contains(listedBody, `"code"`) || strings.Contains(listedBody, strings.ReplaceAll(code, "-", "")) {
		t.Fatal("the code was answered again")
	}
	if other := expectStatus(t, fixture.do(http.MethodGet, credentialsPath, "other", nil, nil), http.StatusOK, "other list"); len(other["items"].([]any)) != 0 {
		t.Fatal("another account sees the credential")
	}
	id := credential["id"].(string)
	expectStatus(t, fixture.do(http.MethodDelete, credentialsPath+"/"+id, "other", nil, nil), http.StatusNotFound, "other revoke")

	player := issuedCredential{ID: id, Username: username, Code: code}
	device := map[string]string{httpapi.DeviceCredentialHeader: base64.StdEncoding.EncodeToString([]byte(username + ":" + code)),
		httpapi.DeviceProtocolHeader: "jellyfin"}
	for _, attempt := range []struct {
		label, method, path, bearer string
		headers                     map[string]string
		want                        int
	}{
		{"device token list", http.MethodGet, credentialsPath, "bootstrap", nil, http.StatusForbidden},
		{"device token create", http.MethodPost, credentialsPath, "bootstrap", nil, http.StatusForbidden},
		{"device token revoke", http.MethodDelete, credentialsPath + "/" + id, "bootstrap", nil, http.StatusForbidden},
		{"player list", http.MethodGet, credentialsPath, "service", device, http.StatusForbidden},
		{"player create", http.MethodPost, credentialsPath, "service", device, http.StatusForbidden},
		{"player revoke", http.MethodDelete, credentialsPath + "/" + id, "service", device, http.StatusForbidden},
		{"anonymous list", http.MethodGet, credentialsPath, "", nil, http.StatusUnauthorized},
		{"owner current", http.MethodGet, currentPath, "owner", nil, http.StatusForbidden},
	} {
		expectStatus(t, fixture.do(attempt.method, attempt.path, attempt.bearer, attempt.headers, map[string]any{"deviceName": "x"}),
			attempt.want, attempt.label)
	}
	if listed := expectStatus(t, fixture.do(http.MethodGet, credentialsPath, "owner", nil, nil), http.StatusOK, "list"); len(listed["items"].([]any)) != 1 {
		t.Fatal("a device created or revoked a credential")
	}

	expectStatus(t, fixture.do(http.MethodDelete, credentialsPath+"/"+id, "owner", nil, nil), http.StatusNoContent, "revoke")
	expectStatus(t, fixture.do(http.MethodDelete, credentialsPath+"/"+id, "owner", nil, nil), http.StatusNotFound, "revoke again")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, player, "jellyfin", "192.0.2.1", nil), http.StatusUnauthorized, "revoked player")

	for _, action := range []string{"device_credential.create", "device_credential.revoke"} {
		events := fixture.auditEvents(action)
		if len(events) != 1 || events[0].Outcome != "succeeded" || !strings.Contains(events[0].Target, "credential="+id) ||
			strings.Contains(events[0].Target, strings.ReplaceAll(code, "-", "")) || strings.Contains(events[0].Target, username) {
			t.Fatalf("%s audit = %+v", action, events)
		}
	}
}

func TestDeviceCredentialLimitsAndValidation(t *testing.T) {
	fixture := newCredentialFixture(t)
	for range 3 {
		fixture.create(map[string]any{"deviceName": "Quest", "purpose": "deovr"})
	}
	conflict := expectStatus(t, fixture.do(http.MethodPost, credentialsPath, "owner", nil, map[string]any{"deviceName": "Quest", "purpose": "deovr"}),
		http.StatusConflict, "fourth deovr")
	if apiErrorCode(conflict) != "device_credential_limit" {
		t.Fatalf("conflict = %#v", conflict)
	}
	for _, body := range []map[string]any{
		{}, {"deviceName": ""}, {"deviceName": strings.Repeat("x", 101)}, {"deviceName": "TV", "purpose": "jellyfin"},
		{"deviceName": "TV", "expiresInDays": 366}, {"deviceName": "TV", "expiresInDays": 0},
		{"deviceName": "Quest", "purpose": "deovr", "expiresInDays": 31}, {"deviceName": "TV", "username": "chosen"},
	} {
		response := expectStatus(t, fixture.do(http.MethodPost, credentialsPath, "owner", nil, body), http.StatusBadRequest, "invalid create")
		if apiErrorCode(response) != "invalid_device_credential_request" {
			t.Fatalf("%v answered %#v", body, response)
		}
	}
	year := fixture.create(map[string]any{"deviceName": "TV", "expiresInDays": 365})
	listed := expectStatus(t, fixture.do(http.MethodGet, credentialsPath, "owner", nil, nil), http.StatusOK, "list")
	for _, item := range listed["items"].([]any) {
		entry := item.(map[string]any)
		if entry["id"] == year.ID {
			if expires, _ := time.Parse(time.RFC3339, entry["expiresAt"].(string)); expires.Sub(fixture.now) != 365*24*time.Hour {
				t.Fatalf("365-day credential expires %v", expires)
			}
		}
	}
}

func TestDeviceCredentialCreationIsLimitedPerAccountAndRateLimitedPerPrincipal(t *testing.T) {
	fixture := newCredentialFixture(t)
	statuses := map[int]int{}
	for range 30 {
		statuses[fixture.do(http.MethodPost, credentialsPath, "owner", nil, map[string]any{"deviceName": "TV"}).Code]++
	}
	if statuses[http.StatusCreated] != 20 || statuses[http.StatusConflict] != 10 {
		t.Fatalf("30 creates answered %v; want 20 created and 10 over the account limit", statuses)
	}
	limited := fixture.do(http.MethodPost, credentialsPath, "owner", nil, map[string]any{"deviceName": "TV"})
	if apiErrorCode(expectStatus(t, limited, http.StatusTooManyRequests, "rate limited")) != "device_credential_rate_limited" ||
		limited.Header().Get("Retry-After") == "" {
		t.Fatalf("rate limit answered %d %s", limited.Code, limited.Body.String())
	}
	// Another account has its own budget.
	expectStatus(t, fixture.do(http.MethodPost, credentialsPath, "other", nil, map[string]any{"deviceName": "TV"}), http.StatusCreated, "other create")
}

func TestAMediaPlayerActsAsItsOwnerThroughTheProtocolService(t *testing.T) {
	fixture := newCredentialFixture(t)
	credential := fixture.create(map[string]any{"deviceName": "Living room TV"})
	current := expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "jellyfin", "192.0.2.1", nil), http.StatusOK, "current")
	ownerPolicy := decodeBody(t, fixture.do(http.MethodGet, "/api/v1/client-policy", "owner", nil, nil))
	if current["accountId"] != ownerPolicy["accountId"] || current["credential"].(map[string]any)["id"] != credential.ID {
		t.Fatalf("current = %#v, owner's account %v", current, ownerPolicy["accountId"])
	}
	playerPolicy := decodeBody(t, fixture.player(http.MethodGet, "/api/v1/client-policy", credential, "jellyfin", "192.0.2.1", nil))
	if playerPolicy["accountId"] != ownerPolicy["accountId"] {
		t.Fatalf("the player's account %v is not its owner's %v", playerPolicy["accountId"], ownerPolicy["accountId"])
	}
	// The owner's user data, through the plugin, as the owner with the user role.
	apply := map[string]any{"target": map[string]any{"kind": "setting", "id": "visual"}, "operationId": "operation-1",
		"expectedRevision": fixture.userData.result.Sync.Revision, "value": map[string]any{"value": map[string]any{"theme": "dark"}},
		"clearGeneration": 0}
	if response := fixture.player(http.MethodPost, "/api/v1/account-sync/apply", credential, "jellyfin", "192.0.2.1", apply); response.Code != http.StatusOK {
		t.Fatalf("account sync as the player = %d %s", response.Code, response.Body.String())
	}
	if fixture.userData.subject != extensions.ActorSubject(true, ownerIssuer, "alice") || fixture.userData.role != "user" {
		t.Fatalf("user data forwarded as %q (%s)", fixture.userData.subject, fixture.userData.role)
	}
	listed := expectStatus(t, fixture.do(http.MethodGet, credentialsPath, "owner", nil, nil), http.StatusOK, "list")
	if listed["items"].([]any)[0].(map[string]any)["lastUsedAt"] == nil {
		t.Fatal("the use was not recorded")
	}
	// Only catalog reads: no writes, administration, downloads or extensions,
	// whatever the owner's own authority.
	for _, attempt := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/libraries"},
		{http.MethodGet, "/api/v1/audit/events"},
		{http.MethodGet, "/api/v1/offline-authorization"},
		{http.MethodGet, "/api/v1/extensions/app.velvetproject.user-data/resources/favorites"},
	} {
		if response := fixture.player(attempt.method, attempt.path, credential, "jellyfin", "192.0.2.1", map[string]any{}); response.Code != http.StatusForbidden {
			t.Fatalf("%s %s as a player = %d", attempt.method, attempt.path, response.Code)
		}
	}
}

func TestADeviceCredentialIsAcceptedOnlyFromTheProtocolService(t *testing.T) {
	fixture := newCredentialFixture(t)
	credential := fixture.create(map[string]any{"deviceName": "TV"})
	deovr := fixture.create(map[string]any{"deviceName": "Quest", "purpose": "deovr"})
	header := base64.StdEncoding.EncodeToString([]byte(credential.Username + ":" + credential.Code))
	for _, bearer := range []string{"", "owner", "bootstrap", "admin"} {
		response := fixture.do(http.MethodGet, currentPath, bearer, map[string]string{httpapi.DeviceCredentialHeader: header,
			httpapi.DeviceProtocolHeader: "jellyfin"}, nil)
		expectStatus(t, response, http.StatusUnauthorized, "credential without the protocol service ("+bearer+")")
	}
	for _, malformed := range []string{"not base64!", base64.StdEncoding.EncodeToString([]byte(credential.Username)),
		base64.StdEncoding.EncodeToString([]byte(":" + credential.Code)), strings.Repeat("A", 400)} {
		response := fixture.do(http.MethodGet, currentPath, "service", map[string]string{httpapi.DeviceCredentialHeader: malformed}, nil)
		if body := expectStatus(t, response, http.StatusUnauthorized, "malformed"); apiErrorCode(body) != "authentication_required" {
			t.Fatalf("malformed credential answered %#v", body)
		}
	}
	expectStatus(t, fixture.player(http.MethodGet, currentPath, deovr, "jellyfin", "192.0.2.1", nil), http.StatusUnauthorized, "deovr credential via jellyfin")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, deovr, "deovr", "192.0.2.1", nil), http.StatusOK, "deovr credential via deovr")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "deovr", "192.0.2.1", nil), http.StatusOK, "general credential via deovr")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, deovr, "heresphere", "192.0.2.1", nil), http.StatusOK, "deovr credential via heresphere")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "heresphere", "192.0.2.1", nil), http.StatusOK, "general credential via heresphere")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, deovr, "otherplayer", "192.0.2.1", nil), http.StatusUnauthorized, "deovr credential via an unknown protocol")
	// The service token alone is not a user.
	expectStatus(t, fixture.do(http.MethodGet, currentPath, "service", nil, nil), http.StatusForbidden, "service without a credential")
}

func TestRevocationExpiryAndOwnerRevalidationApplyOnTheNextUse(t *testing.T) {
	fixture := newCredentialFixture(t)
	credential := fixture.create(map[string]any{"deviceName": "TV", "expiresInDays": 60})
	use := func(label string, want int) {
		t.Helper()
		expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "jellyfin", "192.0.2.1", nil), want, label)
	}
	use("fresh", http.StatusOK)
	fixture.now = fixture.now.Add(31 * 24 * time.Hour)
	use("owner gone for 31 days", http.StatusUnauthorized)
	fixture.do(http.MethodGet, credentialsPath, "owner", nil, nil)
	use("owner signed in again", http.StatusOK)
	fixture.now = fixture.now.Add(30 * 24 * time.Hour)
	fixture.do(http.MethodGet, credentialsPath, "owner", nil, nil)
	use("expired", http.StatusUnauthorized)

	second := fixture.create(map[string]any{"deviceName": "Tablet"})
	expectStatus(t, fixture.player(http.MethodGet, currentPath, second, "jellyfin", "192.0.2.1", nil), http.StatusOK, "second")
	// The owner signs in without a user or admin role: disabled at the identity provider.
	fixture.now = fixture.now.Add(11 * time.Minute)
	fixture.do(http.MethodGet, "/api/v1/client-policy", "disabled", nil, nil)
	expectStatus(t, fixture.player(http.MethodGet, currentPath, second, "jellyfin", "192.0.2.1", nil), http.StatusUnauthorized, "disabled owner")
	if listed := expectStatus(t, fixture.do(http.MethodGet, credentialsPath, "owner", nil, nil), http.StatusOK, "list"); len(listed["items"].([]any)) != 0 {
		t.Fatal("a disabled owner kept a credential")
	}
}

func TestGuessingCodesIsThrottledAndAuditedWithoutRevealingAnything(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	fixture := newCredentialFixture(t)
	credential := fixture.create(map[string]any{"deviceName": "TV"})
	var throttled *httptest.ResponseRecorder
	for attempt := range 25 {
		guess := issuedCredential{Username: credential.Username, Code: "aaaa-aaaa-aaaa"}
		if attempt >= 10 {
			guess.Username = "velvet-guess" + string(rune('a'+attempt))
		}
		response := fixture.player(http.MethodGet, currentPath, guess, "jellyfin", "198.51.100.7", nil)
		switch response.Code {
		case http.StatusUnauthorized:
			if body := decodeBody(t, response); apiErrorCode(body) != "authentication_required" {
				t.Fatalf("wrong guess answered %#v", body)
			}
		case http.StatusTooManyRequests:
			throttled = response
		default:
			t.Fatalf("guess %d answered %d", attempt, response.Code)
		}
	}
	if throttled == nil || throttled.Header().Get("Retry-After") == "" || apiErrorCode(decodeBody(t, throttled)) != "device_credential_throttled" {
		t.Fatal("25 wrong guesses from one source were never throttled")
	}
	expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "jellyfin", "198.51.100.7", nil), http.StatusTooManyRequests,
		"valid credential from the throttled source")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "jellyfin", "203.0.113.9", nil), http.StatusOK,
		"valid credential from another source")

	bursts := fixture.auditEvents("device_credential.authenticate")
	if len(bursts) != 2 {
		t.Fatalf("burst audit events = %+v", bursts)
	}
	for _, event := range bursts {
		if event.Outcome != "failure_burst" || event.ActorKind != "anonymous" ||
			!regexp.MustCompile(`^scope=(client|source) key=[0-9a-f]{16} failures=\d+$`).MatchString(event.Target) {
			t.Fatalf("burst event %+v", event)
		}
	}
	plain := strings.ReplaceAll(credential.Code, "-", "")
	for _, secret := range []string{credential.Code, plain, "aaaa-aaaa-aaaa", base64.StdEncoding.EncodeToString([]byte(credential.Username + ":" + credential.Code))} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("the logs contain %q", secret)
		}
	}
	if !strings.Contains(logs.String(), "HTTP request") {
		t.Fatal("no request was logged; the log capture is not working")
	}
}

func TestTheProtocolServiceTellsAnUnusableCredentialFromAGuess(t *testing.T) {
	fixture := newCredentialFixture(t)
	revoked := fixture.create(map[string]any{"deviceName": "Old TV"})
	sibling := fixture.create(map[string]any{"deviceName": "New TV"})
	deovr := fixture.create(map[string]any{"deviceName": "Quest", "purpose": "deovr"})
	expectStatus(t, fixture.do(http.MethodDelete, credentialsPath+"/"+revoked.ID, "owner", nil, nil), http.StatusNoContent, "revoke")

	// A revoked player behind the household's address keeps retrying: each
	// answer is unusable, never a guess, and spends no budget.
	for attempt := range 50 {
		response := fixture.player(http.MethodGet, currentPath, revoked, "jellyfin", "192.0.2.10", nil)
		if body := expectStatus(t, response, http.StatusUnauthorized, "revoked retry"); apiErrorCode(body) != "device_credential_unusable" {
			t.Fatalf("retry %d answered %#v", attempt, body)
		}
	}
	expectStatus(t, fixture.player(http.MethodGet, currentPath, sibling, "jellyfin", "192.0.2.10", nil), http.StatusOK,
		"sibling after fifty revoked retries")
	if body := decodeBody(t, fixture.player(http.MethodGet, currentPath, deovr, "jellyfin", "192.0.2.10", nil)); apiErrorCode(body) != "device_credential_unusable" {
		t.Fatalf("deovr credential through jellyfin answered %#v", body)
	}
	wrong := issuedCredential{Username: sibling.Username, Code: "aaaa-aaaa-aaaa"}
	if body := decodeBody(t, fixture.player(http.MethodGet, currentPath, wrong, "jellyfin", "192.0.2.10", nil)); apiErrorCode(body) != "authentication_required" {
		t.Fatalf("a wrong guess answered %#v", body)
	}
	if len(fixture.auditEvents("device_credential.authenticate")) != 0 {
		t.Fatal("unusable retries were audited as a guessing burst")
	}
}

func TestACredentialStoreOutageAnswers503AndIsNotAGuess(t *testing.T) {
	fixture := newCredentialFixture(t)
	credential := fixture.create(map[string]any{"deviceName": "TV"})
	fixture.store.down = true
	for range 30 {
		response := fixture.player(http.MethodGet, currentPath, credential, "jellyfin", "192.0.2.20", nil)
		if body := expectStatus(t, response, http.StatusServiceUnavailable, "outage"); apiErrorCode(body) != "device_credentials_unavailable" {
			t.Fatalf("outage answered %#v", body)
		}
	}
	fixture.store.down = false
	expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "jellyfin", "192.0.2.20", nil), http.StatusOK,
		"after the outage, from the same source")
}

func TestAServerWithoutTheKeyAnswers503ToAPresentedCredential(t *testing.T) {
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: bearerIdentities{
		"service": {Kind: httpapi.PrincipalDeviceToken, Subject: httpapi.ProtocolServiceSubject, Scopes: []string{"catalog:read"}},
	}}).Routes()
	request := httptest.NewRequest(http.MethodGet, currentPath, nil)
	request.Header.Set("Authorization", "Bearer service")
	request.Header.Set(httpapi.DeviceCredentialHeader, base64.StdEncoding.EncodeToString([]byte("velvet-x:abcd-efgh-jkmn")))
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusServiceUnavailable || apiErrorCode(decodeBody(t, response)) != "device_credentials_unavailable" {
		t.Fatalf("answered %d %s", response.Code, response.Body.String())
	}
}

func TestAnIPv6SourceIsBudgetedByItsForwardedPrefix(t *testing.T) {
	fixture := newCredentialFixture(t)
	credential := fixture.create(map[string]any{"deviceName": "TV"})
	for attempt := range 25 {
		guess := issuedCredential{Username: "velvet-guess" + string(rune('a'+attempt)), Code: "aaaa-aaaa-aaaa"}
		fixture.player(http.MethodGet, currentPath, guess, "jellyfin", "2001:db8:1:2::/64", nil)
	}
	expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "jellyfin", "2001:db8:1:2::/64", nil),
		http.StatusTooManyRequests, "the guessing prefix")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "jellyfin", "2001:db8:1:3::/64", nil),
		http.StatusOK, "another prefix")
}

func TestOnlyAnAdministratorRevokesANamedAccount(t *testing.T) {
	fixture := newCredentialFixture(t)
	first := fixture.create(map[string]any{"deviceName": "TV"})
	second := fixture.create(map[string]any{"deviceName": "Quest", "purpose": "deovr"})
	account := decodeBody(t, fixture.do(http.MethodGet, "/api/v1/client-policy", "owner", nil, nil))["accountId"].(string)
	const revokePath = "/api/v1/admin/device-credentials/revoke"
	body := map[string]any{"accountId": account}

	// The protocol service can no longer name an account, nor can users or players.
	for _, bearer := range []string{"service", "owner", "other", "unknown"} {
		response := fixture.do(http.MethodPost, revokePath, bearer, nil, body)
		if response.Code != http.StatusForbidden && response.Code != http.StatusUnauthorized {
			t.Fatalf("%s revoked an account: %d", bearer, response.Code)
		}
	}
	device := map[string]string{httpapi.DeviceCredentialHeader: base64.StdEncoding.EncodeToString([]byte(first.Username + ":" + first.Code)),
		httpapi.DeviceProtocolHeader: "jellyfin"}
	expectStatus(t, fixture.do(http.MethodPost, revokePath, "service", device, body), http.StatusForbidden, "a player")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, first, "jellyfin", "192.0.2.1", nil), http.StatusOK,
		"nothing was revoked by the refused callers")

	expectStatus(t, fixture.do(http.MethodPost, revokePath, "admin", nil, map[string]any{"accountId": "not-an-account"}),
		http.StatusBadRequest, "malformed account")
	result := expectStatus(t, fixture.do(http.MethodPost, revokePath, "admin", nil, body), http.StatusOK, "administrator")
	if result["revoked"] != float64(2) {
		t.Fatalf("administrator revoked %v", result)
	}
	for _, credential := range []issuedCredential{first, second} {
		expectStatus(t, fixture.player(http.MethodGet, currentPath, credential, "deovr", "192.0.2.1", nil),
			http.StatusUnauthorized, "a revoked player")
	}
	targets := map[string]string{}
	for _, event := range fixture.auditEvents("device_credential.revoke_account") {
		targets[event.Outcome+" "+event.ActorKind] = event.Target
	}
	if targets["succeeded oidc_user"] != "account="+account+" revoked=2" {
		t.Fatalf("revocations audited as %#v", targets)
	}
}

func TestTheGatewayRevokesOnlyTheAccountAVerifiedLogoutTokenNames(t *testing.T) {
	provider := newTestIdentityProvider(t)
	fixture := newCredentialFixture(t, fixtureOptions{logout: provider.verifier(t), identities: bearerIdentities{
		"carol": {Kind: httpapi.PrincipalOIDCUser, Issuer: provider.issuer, Subject: "carol", Roles: []string{"user"}},
	}})
	create := func(bearer, name string) issuedCredential {
		t.Helper()
		result := expectStatus(t, fixture.do(http.MethodPost, credentialsPath, bearer, nil, map[string]any{"deviceName": name}),
			http.StatusCreated, "create")
		credential := result["credential"].(map[string]any)
		return issuedCredential{ID: credential["id"].(string), Username: result["username"].(string), Code: result["code"].(string)}
	}
	carolsTV := create("carol", "Carol's TV")
	alicesTV := create("owner", "Alice's TV")
	const logoutPath = "/api/v1/device-credentials/logout-revocations"
	logout := func(bearer string, body any) *httptest.ResponseRecorder {
		return fixture.do(http.MethodPost, logoutPath, bearer, nil, body)
	}
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	signed := func(change func(map[string]any)) string {
		claims := provider.logoutClaims("carol", "jti-"+strings.Repeat("x", 1)+time.Now().Format("150405.000000000"))
		if change != nil {
			change(claims)
		}
		return provider.sign(t, claims, provider.key)
	}
	for name, body := range map[string]any{
		"no token":       map[string]any{},
		"empty token":    map[string]any{"logoutToken": ""},
		"an account":     map[string]any{"accountId": strings.Repeat("a", 64)},
		"both":           map[string]any{"logoutToken": signed(nil), "accountId": strings.Repeat("a", 64)},
		"bad signature":  map[string]any{"logoutToken": provider.sign(t, provider.logoutClaims("carol", "jti-forged"), otherKey)},
		"wrong issuer":   map[string]any{"logoutToken": signed(func(c map[string]any) { c["iss"] = "https://other.example" })},
		"wrong audience": map[string]any{"logoutToken": signed(func(c map[string]any) { c["aud"] = "another-client" })},
		"stale":          map[string]any{"logoutToken": signed(func(c map[string]any) { c["iat"] = time.Now().Add(-20 * time.Minute).Unix() })},
		"sid only": map[string]any{"logoutToken": signed(func(c map[string]any) {
			delete(c, "sub")
			c["sid"] = "op-session-7"
		})},
		"nonce": map[string]any{"logoutToken": signed(func(c map[string]any) { c["nonce"] = "n" })},
	} {
		if body := expectStatus(t, logout("service", body), http.StatusBadRequest, name); apiErrorCode(body) != "invalid_logout_token" {
			t.Fatalf("%s answered %#v", name, body)
		}
	}
	expectStatus(t, fixture.player(http.MethodGet, currentPath, carolsTV, "jellyfin", "192.0.2.1", nil), http.StatusOK,
		"nothing was revoked by refused tokens")

	valid := provider.sign(t, provider.logoutClaims("carol", "jti-valid"), provider.key)
	for _, bearer := range []string{"owner", "admin", "carol"} {
		if response := logout(bearer, map[string]any{"logoutToken": valid}); response.Code != http.StatusForbidden {
			t.Fatalf("%s relayed a logout: %d", bearer, response.Code)
		}
	}
	result := expectStatus(t, logout("service", map[string]any{"logoutToken": valid}), http.StatusOK, "valid logout")
	if result["revoked"] != float64(1) {
		t.Fatalf("logout revoked %v", result)
	}
	expectStatus(t, fixture.player(http.MethodGet, currentPath, carolsTV, "jellyfin", "192.0.2.1", nil),
		http.StatusUnauthorized, "carol's player after her logout")
	expectStatus(t, fixture.player(http.MethodGet, currentPath, alicesTV, "jellyfin", "192.0.2.1", nil),
		http.StatusOK, "another account's player")
	// Carol pairs a new player; replaying the old logout token touches nothing.
	carolsNewTV := create("carol", "Carol's new TV")
	if body := expectStatus(t, logout("service", map[string]any{"logoutToken": valid}), http.StatusConflict, "replay"); apiErrorCode(body) != "logout_token_replayed" {
		t.Fatalf("replay answered %#v", body)
	}
	expectStatus(t, fixture.player(http.MethodGet, currentPath, carolsNewTV, "jellyfin", "192.0.2.1", nil),
		http.StatusOK, "a player paired after the logout, after a replay")
	targets := map[string]string{}
	for _, event := range fixture.auditEvents("device_credential.revoke_on_logout") {
		targets[event.Outcome] = event.Target
	}
	carol := decodeBody(t, fixture.do(http.MethodGet, "/api/v1/client-policy", "carol", nil, nil))["accountId"].(string)
	if targets["succeeded"] != "account="+carol+" revoked=1" || targets["replayed"] != "account="+carol {
		t.Fatalf("logout revocations audited as %#v", targets)
	}
}

func TestLogoutRevocationNeedsAVerifier(t *testing.T) {
	fixture := newCredentialFixture(t)
	response := fixture.do(http.MethodPost, "/api/v1/device-credentials/logout-revocations", "service", nil,
		map[string]any{"logoutToken": "x.y.z"})
	if body := expectStatus(t, response, http.StatusServiceUnavailable, "no verifier"); apiErrorCode(body) != "logout_revocation_unavailable" {
		t.Fatalf("answered %#v", body)
	}
}

func TestARetiredCredentialStaysKnownAfterItsOwnerPairsAReplacement(t *testing.T) {
	fixture := newCredentialFixture(t)
	old := fixture.create(map[string]any{"deviceName": "Old TV"})
	sibling := fixture.create(map[string]any{"deviceName": "Bedroom TV"})
	expectStatus(t, fixture.do(http.MethodDelete, credentialsPath+"/"+old.ID, "owner", nil, nil), http.StatusNoContent, "revoke")
	// Pairing the replacement purges the revoked row; its digest is retired, not forgotten.
	fixture.create(map[string]any{"deviceName": "New TV"})
	for attempt := range 50 {
		response := fixture.player(http.MethodGet, currentPath, old, "jellyfin", "192.0.2.30", nil)
		if body := expectStatus(t, response, http.StatusUnauthorized, "old TV"); apiErrorCode(body) != "device_credential_unusable" {
			t.Fatalf("retry %d answered %#v", attempt, body)
		}
	}
	expectStatus(t, fixture.player(http.MethodGet, currentPath, sibling, "jellyfin", "192.0.2.30", nil), http.StatusOK,
		"a sibling after fifty retries of the replaced TV")
}
