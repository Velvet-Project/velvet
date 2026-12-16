package httpapi_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/offlineauthorization"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const (
	grantInstallation      = "0a0a0a0a-0000-4000-8000-000000000001"
	otherGrantInstallation = "0a0a0a0a-0000-4000-8000-000000000002"
	grantsPath             = "/api/v1/offline-playback-grants"
	grantStatusPath        = "/api/v1/offline-playback-grants/status"
	grantRevokePath        = "/api/v1/offline-playback-grants/revoke"
	adminGrantRevokePath   = "/api/v1/admin/offline-playback-grants/revoke"
	downloadAuthorization  = "/api/v1/scenes/scene-a/renditions/rendition-a/offline-authorization"
)

type offlineGrantFixture struct {
	handler  http.Handler
	identity *identityResolverStub
	database *storage.Database
	library  storage.Library
	trusted  offlineauthorization.Context
}

func newOfflineGrantFixture(t *testing.T) offlineGrantFixture {
	return grantFixtureWithProgress(t, nil)
}

type grantProgressStore struct{ userDataForwarder }

func (*grantProgressStore) Capabilities(context.Context) userdata.Capabilities {
	return userdata.Capabilities{Available: true, Enabled: true, Sync: true}
}
func grantFixtureWithProgress(t *testing.T, progress *grantProgressStore) offlineGrantFixture {
	t.Helper()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Offline grants"})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := offlineauthorization.Open(filepath.Join(t.TempDir(), "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	identity := &identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "grant-owner", Roles: []string{"admin"}}}
	media := &playbackSessionStoreStub{original: storage.OriginalMediaLocation{
		LibraryID: library.ID, EditionID: "edition-a", PresentationID: "presentation-a", BlobID: "blob-a", SHA256: strings.Repeat("a", 64),
		SourceRoot: t.TempDir(), RelativePath: "neutral.mp4", SizeBytes: 10, Width: 1920, Height: 1080, Bitrate: 1000000,
	}}
	deps := httpapi.Dependencies{OfflineAuthorization: signer, OfflineGrants: database, Identity: identity,
		Audit: database, ClientPolicies: database, PlaybackSessions: media}
	if progress != nil {
		deps.HomeRails = progress
	}
	handler := httpapi.NewTestHandler(t, deps)
	fixture := offlineGrantFixture{handler: handler.Routes(), identity: identity, database: database, library: library}
	encoded, _ := json.Marshal(performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/offline-authorization", nil, http.StatusOK))
	if err := json.Unmarshal(encoded, &fixture.trusted); err != nil {
		t.Fatal(err)
	}
	return fixture
}

func grantRequest(installation string) map[string]any {
	return map[string]any{"installationId": installation, "sceneId": "scene-a", "renditionId": "rendition-a"}
}

func (fixture offlineGrantFixture) statuses(t *testing.T, installation string, ids ...string) map[string][2]string {
	t.Helper()
	response := performJSONRequest(t, fixture.handler, http.MethodPost, grantStatusPath, map[string]any{"installationId": installation, "grantIds": ids}, http.StatusOK)
	result := map[string][2]string{}
	for _, item := range response["grants"].([]any) {
		entry := item.(map[string]any)
		reason, _ := entry["reason"].(string)
		result[entry["grantId"].(string)] = [2]string{entry["status"].(string), reason}
	}
	if len(result) != len(ids) {
		t.Fatalf("status list has %d entries for %d grants", len(result), len(ids))
	}
	return result
}

// verifyGrantToken checks the signature against the pinned context key and returns the claims.
func verifyGrantToken(t *testing.T, token string, trusted offlineauthorization.Context) offlineauthorization.GrantClaims {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatal("grant is not compact JWS")
	}
	decode := func(value string) []byte {
		t.Helper()
		bytes, err := base64.RawURLEncoding.DecodeString(value)
		if err != nil {
			t.Fatal(err)
		}
		return bytes
	}
	key, err := x509.ParsePKIXPublicKey(decode(trusted.PublicKey))
	if err != nil {
		t.Fatal(err)
	}
	signature := decode(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if len(signature) != 64 || !ecdsa.Verify(key.(*ecdsa.PublicKey), sum[:], new(big.Int).SetBytes(signature[:32]), new(big.Int).SetBytes(signature[32:])) {
		t.Fatal("grant signature invalid")
	}
	var header map[string]string
	if err := json.Unmarshal(decode(parts[0]), &header); err != nil {
		t.Fatal(err)
	}
	if header["alg"] != "ES256" || header["typ"] != offlineauthorization.GrantType || header["kid"] != trusted.ServerID || len(header) != 3 {
		t.Fatalf("incorrect grant header: %#v", header)
	}
	var claims offlineauthorization.GrantClaims
	if err := json.Unmarshal(decode(parts[1]), &claims); err != nil {
		t.Fatal(err)
	}
	return claims
}

func TestOfflinePlaybackGrantIsBoundToAccountInstallationAndContentAndNeedsADownloadAuthorization(t *testing.T) {
	fixture := newOfflineGrantFixture(t)
	// No download authorization yet: no grant.
	performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(grantInstallation), http.StatusForbidden)
	performJSONRequest(t, fixture.handler, http.MethodPost, downloadAuthorization, nil, http.StatusOK)

	before := time.Now().UTC().Truncate(time.Second)
	issued := performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(grantInstallation), http.StatusOK)
	claims := verifyGrantToken(t, issued["token"].(string), fixture.trusted)
	policy := performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/client-policy", nil, http.StatusOK)
	if policy["accountId"] != fixture.trusted.Subject || policy["accountId"] != httpapi.PrincipalIdentityDigest(fixture.identity.principal) {
		t.Fatalf("policy account %v does not match the offline context %s", policy["accountId"], fixture.trusted.Subject)
	}
	if claims.Version != "v1" || claims.ID != issued["grantId"] || claims.Issuer != fixture.trusted.ServerID || claims.Subject != fixture.trusted.Subject ||
		claims.Installation != grantInstallation || claims.Environment != "production" || claims.LibraryID != fixture.library.ID ||
		claims.SceneID != "scene-a" || claims.EditionID != "edition-a" || claims.PresentationID != "presentation-a" || claims.RenditionID != "rendition-a" ||
		claims.SHA256 != strings.Repeat("a", 64) || claims.SizeBytes != 10 || claims.IssuedAt < before.Unix() ||
		claims.ExpiresAt-claims.IssuedAt != int64(offlineauthorization.GrantLifetime/time.Second) {
		t.Fatalf("incorrect grant claims: %#v", claims)
	}
	issuedAt, _ := time.Parse(time.RFC3339, issued["issuedAt"].(string))
	expiresAt, _ := time.Parse(time.RFC3339, issued["expiresAt"].(string))
	refreshAfter, _ := time.Parse(time.RFC3339, issued["refreshAfter"].(string))
	if issuedAt.Unix() != claims.IssuedAt || expiresAt.Unix() != claims.ExpiresAt || refreshAfter.Unix() != claims.IssuedAt+(claims.ExpiresAt-claims.IssuedAt)/2 {
		t.Fatalf("response times disagree with the token: %v", issued)
	}
	// The token never carries a path, URL or the server key.
	payload, _ := base64.RawURLEncoding.DecodeString(strings.Split(issued["token"].(string), ".")[1])
	for _, leak := range []string{"/", "neutral.mp4", fixture.trusted.PublicKey} {
		if strings.Contains(string(payload), leak) {
			t.Fatalf("grant payload contains %q", leak)
		}
	}

	// A download authorization ending sooner caps the grant.
	retention := int64(2)
	if _, err := fixture.database.UpsertClientPolicyScope(context.Background(), "production", "installation", "default",
		storage.ClientPolicyPatch{DownloadRetentionHours: &retention}, 0); err != nil {
		t.Fatal(err)
	}
	short := performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(otherGrantInstallation), http.StatusOK)
	if claims := verifyGrantToken(t, short["token"].(string), fixture.trusted); claims.ExpiresAt-claims.IssuedAt != 2*3600 {
		t.Fatalf("policy retention did not cap the grant: %d", claims.ExpiresAt-claims.IssuedAt)
	}

	// UUID hex digits are case-insensitive: generated clients may send uppercase,
	// and the grant carries the canonical lowercase installation.
	upper := performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(strings.ToUpper(grantInstallation)), http.StatusOK)
	if claims := verifyGrantToken(t, upper["token"].(string), fixture.trusted); claims.Installation != grantInstallation {
		t.Fatalf("uppercase installation was not canonicalized: %q", claims.Installation)
	}

	// Invalid requests.
	for _, body := range []map[string]any{
		{"installationId": "not-a-uuid", "sceneId": "scene-a", "renditionId": "rendition-a"},
		{"installationId": grantInstallation, "sceneId": "", "renditionId": "rendition-a"},
		{"installationId": grantInstallation, "sceneId": "scene-a", "renditionId": "rendition-a", "sourcePath": "/media"},
	} {
		performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, body, http.StatusBadRequest)
	}
	// Without download authority there is no grant; without credentials neither.
	fixture.identity.principal.Roles = []string{"user"}
	performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(grantInstallation), http.StatusForbidden)
	fixture.identity.err = httpapi.ErrUnauthenticated
	performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(grantInstallation), http.StatusUnauthorized)
}

func TestOfflinePlaybackGrantStatusReportsRefreshRevocationPolicyAndAuthority(t *testing.T) {
	fixture := newOfflineGrantFixture(t)
	performJSONRequest(t, fixture.handler, http.MethodPost, downloadAuthorization, nil, http.StatusOK)
	issue := func(installation string) string {
		t.Helper()
		return performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(installation), http.StatusOK)["grantId"].(string)
	}
	first := issue(grantInstallation)
	stranger := "0b0b0b0b-0000-4000-8000-000000000009"
	if got := fixture.statuses(t, grantInstallation, first, stranger); got[first] != [2]string{"active", ""} || got[stranger] != [2]string{"unknown", ""} {
		t.Fatalf("initial statuses: %v", got)
	}
	// Another installation of the same account learns nothing about this one's grants.
	if got := fixture.statuses(t, otherGrantInstallation, first); got[first][0] != "unknown" {
		t.Fatalf("another installation saw the grant: %v", got)
	}
	// A refresh replaces the grant.
	refreshed := issue(grantInstallation)
	if got := fixture.statuses(t, grantInstallation, first, refreshed); got[first][0] != "unknown" || got[refreshed][0] != "active" || first == refreshed {
		t.Fatalf("refresh statuses: %v", got)
	}

	// Another account cannot see or revoke it.
	owner := fixture.identity.principal
	fixture.identity.principal = httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "someone-else", Roles: []string{"admin"}}
	if got := fixture.statuses(t, grantInstallation, refreshed); got[refreshed][0] != "unknown" {
		t.Fatalf("another account saw the grant: %v", got)
	}
	revoked := performJSONRequest(t, fixture.handler, http.MethodPost, grantRevokePath,
		map[string]any{"scope": "grants", "installationId": grantInstallation, "grantIds": []string{refreshed}}, http.StatusOK)
	if revoked["revoked"] != float64(0) {
		t.Fatalf("another account revoked a grant: %v", revoked)
	}
	fixture.identity.principal = owner

	// Status accepts uppercase ids and answers with the canonical ones.
	if got := fixture.statuses(t, strings.ToUpper(grantInstallation), strings.ToUpper(refreshed)); got[refreshed][0] != "active" {
		t.Fatalf("uppercase status: %v", got)
	}
	// The account revokes its own grant, here with uppercase ids.
	revoked = performJSONRequest(t, fixture.handler, http.MethodPost, grantRevokePath,
		map[string]any{"scope": "grants", "installationId": strings.ToUpper(grantInstallation), "grantIds": []string{strings.ToUpper(refreshed)}}, http.StatusOK)
	if revoked["revoked"] != float64(1) {
		t.Fatalf("own revocation: %v", revoked)
	}
	if got := fixture.statuses(t, grantInstallation, refreshed); got[refreshed] != [2]string{"revoked", "revoked"} {
		t.Fatalf("revoked status: %v", got)
	}

	// An administrator revokes one installation of an account.
	second := issue(otherGrantInstallation)
	account := httpapi.PrincipalIdentityDigest(owner)
	revoked = performJSONRequest(t, fixture.handler, http.MethodPost, adminGrantRevokePath,
		map[string]any{"accountId": account, "installationId": otherGrantInstallation}, http.StatusOK)
	if revoked["revoked"] != float64(1) {
		t.Fatalf("administrator revocation: %v", revoked)
	}
	if got := fixture.statuses(t, otherGrantInstallation, second); got[second][0] != "revoked" {
		t.Fatalf("administrator revocation not reported: %v", got)
	}

	// Account-wide self revocation (a lost device).
	third := issue(grantInstallation)
	revoked = performJSONRequest(t, fixture.handler, http.MethodPost, grantRevokePath, map[string]any{"scope": "account"}, http.StatusOK)
	if revoked["revoked"] != float64(1) {
		t.Fatalf("account revocation: %v", revoked)
	}

	// The policy no longer allowing offline storage reports live grants revoked.
	fourth := issue(grantInstallation)
	denied := false
	if _, err := fixture.database.UpsertClientPolicyScope(context.Background(), "production", "library", fixture.library.ID,
		storage.ClientPolicyPatch{OfflineStorageAllowed: &denied}, 0); err != nil {
		t.Fatal(err)
	}
	if got := fixture.statuses(t, grantInstallation, third, fourth); got[fourth] != [2]string{"revoked", "policy"} || got[third] != [2]string{"revoked", "revoked"} {
		t.Fatalf("policy revocation: %v", got)
	}
	performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(grantInstallation), http.StatusForbidden)

	// Losing download authority reports them revoked too.
	fixture.identity.principal.Roles = []string{"user"}
	if got := fixture.statuses(t, grantInstallation, fourth); got[fourth] != [2]string{"revoked", "authority"} {
		t.Fatalf("authority revocation: %v", got)
	}
	// Only administrators revoke for other accounts.
	performJSONRequest(t, fixture.handler, http.MethodPost, adminGrantRevokePath, map[string]any{"accountId": account}, http.StatusForbidden)

	// Invalid status and revocation requests.
	for _, body := range []map[string]any{
		{"installationId": grantInstallation, "grantIds": []string{}},
		{"installationId": grantInstallation, "grantIds": []string{fourth, fourth}},
		{"installationId": grantInstallation, "grantIds": []string{fourth, strings.ToUpper(fourth)}},
		{"installationId": "bad", "grantIds": []string{fourth}},
	} {
		performJSONRequest(t, fixture.handler, http.MethodPost, grantStatusPath, body, http.StatusBadRequest)
	}
	for _, body := range []map[string]any{
		{"scope": "account", "installationId": grantInstallation},
		{"scope": "installation"},
		{"scope": "grants", "installationId": grantInstallation},
		{"scope": "everything"},
	} {
		performJSONRequest(t, fixture.handler, http.MethodPost, grantRevokePath, body, http.StatusBadRequest)
	}
}

func TestOfflinePlaybackGrantInstallationLimitAndUnavailableStore(t *testing.T) {
	fixture := newOfflineGrantFixture(t)
	performJSONRequest(t, fixture.handler, http.MethodPost, downloadAuthorization, nil, http.StatusOK)
	for index := 0; index < storage.MaxOfflineGrantInstallations; index++ {
		performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(fmt.Sprintf("0c0c0c0c-0000-4000-8000-%012d", index)), http.StatusOK)
	}
	performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest("0d0d0d0d-0000-4000-8000-000000000000"), http.StatusForbidden)
	// A known installation still refreshes.
	performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest("0c0c0c0c-0000-4000-8000-000000000000"), http.StatusOK)

	signer, err := offlineauthorization.Open(filepath.Join(t.TempDir(), "key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	withoutStore := httpapi.NewTestHandler(t, httpapi.Dependencies{OfflineAuthorization: signer, Identity: fixture.identity,
		Audit: fixture.database, ClientPolicies: fixture.database})
	for _, path := range []string{grantsPath, grantStatusPath, grantRevokePath} {
		performJSONRequest(t, withoutStore.Routes(), http.MethodPost, path, grantRequest(grantInstallation), http.StatusServiceUnavailable)
	}
}

// An administrator revocation records its target account, installation
// and count, never a token.
func TestAdminOfflineGrantRevocationAuditsItsTarget(t *testing.T) {
	fixture := newOfflineGrantFixture(t)
	performJSONRequest(t, fixture.handler, http.MethodPost, downloadAuthorization, nil, http.StatusOK)
	issued := performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(grantInstallation), http.StatusOK)
	account := httpapi.PrincipalIdentityDigest(fixture.identity.principal)
	performJSONRequest(t, fixture.handler, http.MethodPost, adminGrantRevokePath,
		map[string]any{"accountId": account, "installationId": grantInstallation}, http.StatusOK)
	performJSONRequest(t, fixture.handler, http.MethodPost, grantRevokePath, map[string]any{"scope": "account"}, http.StatusOK)
	events, err := fixture.database.ListAuthorizationAuditEvents(context.Background(), 50)
	if err != nil {
		t.Fatal(err)
	}
	targets := map[string]string{}
	for _, event := range events {
		targets[event.Action] = event.Target
		if strings.Contains(event.Target, issued["token"].(string)) || strings.Contains(event.Target, issued["grantId"].(string)) {
			t.Fatalf("audit target carries grant material: %q", event.Target)
		}
	}
	if targets["offline_grant.admin_revoke"] != "account="+account+" installation="+grantInstallation+" revoked=1" {
		t.Fatalf("administrator revocation target: %q", targets["offline_grant.admin_revoke"])
	}
	if targets["offline_grant.revoke.account"] != "account="+account+" installation=all revoked=0" {
		t.Fatalf("account revocation target: %q", targets["offline_grant.revoke.account"])
	}
	listed := performJSONRequest(t, fixture.handler, http.MethodGet, "/api/v1/audit/events?limit=50", nil, http.StatusOK)
	found := false
	for _, item := range listed["items"].([]any) {
		if entry := item.(map[string]any); entry["action"] == "offline_grant.admin_revoke" {
			found = entry["target"] == targets["offline_grant.admin_revoke"] && entry["outcome"] == "succeeded"
		}
	}
	if !found {
		t.Fatal("the audit list does not show the revocation target")
	}
}

// Issue and revocation are rate limited per principal.
func TestOfflineGrantIssueAndRevocationAreRateLimited(t *testing.T) {
	fixture := newOfflineGrantFixture(t)
	performJSONRequest(t, fixture.handler, http.MethodPost, downloadAuthorization, nil, http.StatusOK)
	for index := 0; index < 300; index++ {
		performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(grantInstallation), http.StatusOK)
	}
	performJSONRequest(t, fixture.handler, http.MethodPost, grantsPath, grantRequest(grantInstallation), http.StatusTooManyRequests)
	for index := 0; index < 30; index++ {
		performJSONRequest(t, fixture.handler, http.MethodPost, grantRevokePath, map[string]any{"scope": "account"}, http.StatusOK)
	}
	performJSONRequest(t, fixture.handler, http.MethodPost, grantRevokePath, map[string]any{"scope": "account"}, http.StatusTooManyRequests)
	// Another principal has its own budget.
	fixture.identity.principal.Subject = "someone-else"
	performJSONRequest(t, fixture.handler, http.MethodPost, grantRevokePath, map[string]any{"scope": "account"}, http.StatusOK)
}

func TestOfflineProgressIsOptInAndBoundToObservedClears(t *testing.T) {
	store := &grantProgressStore{}
	fixture := grantFixtureWithProgress(t, store)
	performJSONRequest(t, fixture.handler, http.MethodPost, downloadAuthorization, nil, http.StatusOK)
	issue := func(optIn bool) *offlineauthorization.Progress {
		data, _ := json.Marshal(grantRequest(grantInstallation))
		req := httptest.NewRequest(http.MethodPost, grantsPath, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		if optIn {
			req.Header.Set("Velvet-Offline-Progress", "v1")
		}
		response := httptest.NewRecorder()
		fixture.handler.ServeHTTP(response, req)
		if response.Code != http.StatusOK {
			t.Fatalf("issue: %d", response.Code)
		}
		return verifyGrantToken(t, decodeAnswer(t, response)["token"].(string), fixture.trusted).Progress
	}
	if issue(false) != nil {
		t.Fatal("legacy clients must receive the old grant shape")
	}
	if p := issue(true); p == nil || p.Resume != 0 || p.History != 2 || store.request.Operation != userdata.OpGetClearGenerations {
		t.Fatalf("wrong progress permission: %+v", p)
	}
	store.result.ClearGenerations = userdata.ClearGenerations{"resume": 4}
	if issue(true) != nil {
		t.Fatal("incomplete generations enabled progress")
	}
}
