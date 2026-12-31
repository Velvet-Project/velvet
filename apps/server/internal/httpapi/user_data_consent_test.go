package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

type choiceStore struct {
	*extensions.Registry
	subject string
	enabled bool
	changes int
	readErr error
}

func (s *choiceStore) UserDataConsent(_ context.Context, subject string, change *bool) (bool, error) {
	s.subject = subject
	if change == nil && s.readErr != nil {
		return false, s.readErr
	}
	if change != nil {
		s.changes++
		s.enabled = *change
	}
	return s.enabled, nil
}

func TestPrivateConsentRequiresOwnAccount(t *testing.T) {
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	store := &choiceStore{Registry: registry}
	principal := alicePrincipal
	principal.Roles = []string{"user", "admin"}
	recorder := &userDataRecorder{}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: principal}, Audit: acceptingAuditStore{}, Extensions: store, HomeRails: recorder}).Routes()
	subject := extensions.ActorSubject(true, principal.Issuer, principal.Subject)
	pin := accountOf(subject)
	const endpoint = "/api/v1/user-data/consent"
	get := serveClearJSON(handler, http.MethodGet, endpoint, nil)
	if get.Code != 200 || get.Header().Get("Cache-Control") != "private, no-store" || decodeAnswer(t, get)["enabled"] != false || decodeAnswer(t, get)["accountPin"] != pin || store.changes != 0 || store.subject != subject {
		t.Fatalf("invalid consent read: %d %s", get.Code, get.Body)
	}
	put := func(expected string, on, erase bool, code int) {
		t.Helper()
		resp := serveClearJSON(handler, http.MethodPut, endpoint, map[string]any{"expectedAccount": expected, "enabled": on, "erase": erase})
		if resp.Code != code {
			t.Fatalf("want %d got %d %s", code, resp.Code, resp.Body)
		}
	}
	put("", true, false, 400)
	put(accountOf("other"), true, false, 409)
	put(pin, true, true, 400)
	if store.changes != 0 {
		t.Fatal("invalid request changed consent")
	}
	put(pin, true, false, 200)
	if !store.enabled || store.subject != subject {
		t.Fatal("consent missing")
	}
	for _, route := range []struct{ method, action string }{{"GET", "export"}, {"POST", "restore"}} {
		resp := serveClearJSON(handler, route.method, "/api/v1/extensions/"+extensions.UserDataPluginID+"/"+route.action, nil)
		if resp.Code != 403 || decodeAnswer(t, resp)["error"] == nil {
			t.Fatalf("admin %s status %d: %s", route.action, resp.Code, resp.Body)
		}
	}
	put(pin, false, false, 200)
	if store.enabled || len(recorder.requests) != 0 {
		t.Fatal("opt out erased records")
	}
	put(pin, false, true, 200)
	if store.enabled || len(recorder.requests) != 1 || recorder.requests[0].Operation != userdata.OpEraseAll || recorder.subject != subject {
		t.Fatal("erase was not scoped to signed in account")
	}
}

func TestUserDataAdminSeesReviewAndStorageReadinessSeparately(t *testing.T) {
	ctx := t.Context()
	r, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	m := extensions.Manifest{ID: extensions.UserDataPluginID, Name: "User Data", Version: "0.10.0", ContractRange: extensions.ContractVersion, Executable: "user-data.wasm", Permissions: []extensions.Permission{extensions.PermissionUserData}, Resources: []string{extensions.UserDataResource}, Limits: extensions.Limits{TimeoutSeconds: 10, MaxConcurrentTasks: 1, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20}}
	digest := strings.Repeat("a", 64)
	if _, err = r.Install(ctx, extensions.BundledOrigin(), m, []byte("wasm"), digest); err != nil {
		t.Fatal(err)
	}
	// An older installation may already hold the grant without a warning.
	if _, err = r.Approve(ctx, m.ID, digest, m.Permissions); err != nil {
		t.Fatal(err)
	}
	principal := alicePrincipal
	principal.Roles = []string{"admin"}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: principal}, Audit: acceptingAuditStore{}, Extensions: r}).Routes()
	check := func(reviewed, ready bool) {
		t.Helper()
		resp := serveClearJSON(routes, http.MethodGet, "/api/v1/extensions", nil)
		var list struct {
			Items []map[string]any `json:"items"`
		}
		if resp.Code != 200 || json.Unmarshal(resp.Body.Bytes(), &list) != nil || len(list.Items) != 1 {
			t.Fatal("admin list", resp.Code)
		}
		if list.Items[0]["storageReviewed"] != reviewed || list.Items[0]["privateStorageReady"] != ready {
			t.Fatalf("expected reviewed=%t ready=%t", reviewed, ready)
		}
	}
	if err = r.ConfigureUserDataPrivacy(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	check(false, false)
	if err = r.ConfigureUserDataPrivacy(ctx, bytes.Repeat([]byte{6}, 32), nil); err != nil {
		t.Fatal(err)
	}
	check(false, true)
	if _, err = r.Approve(extensions.WithStorageReview(ctx), m.ID, digest, m.Permissions); err != nil {
		t.Fatal(err)
	}
	check(true, true)
	if err = r.ConfigureUserDataPrivacy(ctx, nil, nil); err == nil {
		t.Fatal("missing key accepted")
	}
	check(true, false)
}

func TestUserDataStatusChecksConsentBeforeInvokingProvider(t *testing.T) {
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer registry.Close()
	store := &choiceStore{Registry: registry}
	recorder := &userDataRecorder{}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{Identity: identityResolverStub{principal: alicePrincipal}, Audit: acceptingAuditStore{}, Extensions: store, HomeRails: recorder}).Routes()
	check := func(want int, calls int) {
		t.Helper()
		reply := serveClearJSON(routes, http.MethodGet, "/api/v1/user-data", nil)
		if reply.Code != want || len(recorder.requests) != calls || reply.Header().Get("Cache-Control") != "private, no-store" {
			t.Fatalf("status %d, provider calls %d: %s", reply.Code, len(recorder.requests), reply.Body.String())
		}
		if want != 200 && (reply.Header().Get(userdata.ClearGenerationsHeader) != "" || strings.Contains(reply.Body.String(), "clearGenerations")) {
			t.Fatal("exposed generations without authority")
		}
	}
	check(http.StatusForbidden, 0)
	if store.subject != extensions.ActorSubject(true, alicePrincipal.Issuer, alicePrincipal.Subject) || store.changes != 0 {
		t.Fatal("status must only check the caller's own choice")
	}
	store.readErr = userdata.ErrUnavailable
	check(http.StatusServiceUnavailable, 0)
	store.readErr = nil
	store.enabled = true
	check(http.StatusOK, 1)
	store.enabled = false
	check(http.StatusForbidden, 1)
}
