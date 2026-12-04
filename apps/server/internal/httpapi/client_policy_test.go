package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestServerManagedClientPolicyIsVersionedAuditedAndBlocksDirectImageAPI(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Restricted"})
	if err != nil {
		t.Fatal(err)
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ClientPolicies:  database,
		ImageGalleries:  database,
		Audit:           database,
		Scenes:          canonicalSceneStoreStub{graph: playbackSceneGraphFixture()},
		PlaybackPlanner: playback.New(canonicalSceneStoreStub{graph: playbackSceneGraphFixture()}, playbackCapabilityStub{}),
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "policy-admin", Roles: []string{"admin"}}},
	})
	routes := handler.Routes()
	updated := performJSONRequest(t, routes, http.MethodPut, "/api/v1/client-policy/scopes/library/"+library.ID,
		map[string]any{"expectedRevision": 0, "policy": map[string]any{"imagesAllowed": false,
			"maxDownloadItems": 2}}, http.StatusOK)
	if updated["revision"].(float64) < 1 {
		t.Fatalf("policy revision missing: %#v", updated)
	}
	effective := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/client-policy?libraryId="+library.ID+"&deviceClass=ios", nil, http.StatusOK)
	rules := effective["rules"].(map[string]any)
	if rules["imagesAllowed"] != false || rules["maxDownloadItems"] != float64(2) || effective["version"] != "v1" {
		t.Fatalf("effective policy mismatch: %#v", effective)
	}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/libraries/"+library.ID+"/images", nil)
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "images_disabled_by_policy") {
		t.Fatalf("direct image API bypassed policy: status=%d body=%s", response.Code, response.Body.String())
	}
	events, err := database.ListAuthorizationAuditEvents(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, event := range events {
		if event.Action == "client_policy.update.library" && event.ActorSubjectDigest != "policy-admin" {
			found = true
		}
	}
	if !found {
		t.Fatalf("redacted policy mutation audit was not recorded: %#v", events)
	}

	spatialAllowed := false
	if _, err := database.UpsertClientPolicyScope(ctx, "production", "device_class", "xr",
		storage.ClientPolicyPatch{SpatialSensingAllowed: &spatialAllowed}, 0); err != nil {
		t.Fatal(err)
	}
	body := `{"xrMode":"mixed_reality","capabilities":{"containers":["mp4"],"videoCodecs":["hevc"],"audioCodecs":["aac"],"maxWidth":4096,"maxHeight":4096,"maxBitrate":30000000,"projections":["equirectangular_180"],"stereoLayouts":["side_by_side"],"vrViewModes":["immersive"],"preferredSourceIds":[],"allowRemux":true,"allowTranscode":true}}`
	xrRequest := httptest.NewRequest(http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", strings.NewReader(body))
	xrRequest.Header.Set("Velvet-Device-Class", "xr")
	xrResponse := httptest.NewRecorder()
	routes.ServeHTTP(xrResponse, xrRequest)
	if xrResponse.Code != http.StatusForbidden || !strings.Contains(xrResponse.Body.String(), "playback_denied_by_policy") {
		t.Fatalf("mixed reality bypassed spatial-sensing policy: %d %s", xrResponse.Code, xrResponse.Body.String())
	}
}

func TestAdminCanPersistMacOSDeviceClassPolicy(t *testing.T) {
	database, err := storage.Open(context.Background(), storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ClientPolicies: database,
		Audit:          database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "policy-admin", Roles: []string{"admin"}}},
	})
	routes := handler.Routes()
	updated := performJSONRequest(t, routes, http.MethodPut, "/api/v1/client-policy/scopes/device_class/macos",
		map[string]any{"expectedRevision": 0, "policy": map[string]any{"castingAllowed": false}}, http.StatusOK)
	if updated["kind"] != "device_class" || updated["id"] != "macos" {
		t.Fatalf("admin could not persist macos device_class: %#v", updated)
	}
	listed := performJSONRequest(t, routes, http.MethodGet, "/api/v1/client-policy/scopes", nil, http.StatusOK)
	items, _ := listed["items"].([]any)
	found := false
	for _, raw := range items {
		scope := raw.(map[string]any)
		if scope["kind"] == "device_class" && scope["id"] == "macos" {
			found = true
			policy := scope["policy"].(map[string]any)
			if policy["castingAllowed"] != false {
				t.Fatalf("macos policy did not round-trip: %#v", scope)
			}
		}
	}
	if !found {
		t.Fatalf("macos device_class missing from listed scopes: %#v", listed)
	}
}

func TestAdminSetsTranscodeLimitsAndTheEffectivePolicyShowsThem(t *testing.T) {
	database, err := storage.Open(context.Background(), storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{ClientPolicies: database, Audit: database,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "policy-admin", Roles: []string{"admin"}}}}).Routes()
	rules := func() map[string]any {
		t.Helper()
		effective := performJSONRequest(t, routes, http.MethodGet, "/api/v1/client-policy", nil, http.StatusOK)
		return effective["rules"].(map[string]any)
	}
	if got := rules(); got["maxTranscodeHeight"] != float64(-1) || got["maxVRTranscodeWidth"] != float64(-1) {
		t.Fatalf("default rules = %#v", got)
	}
	performJSONRequest(t, routes, http.MethodPut, "/api/v1/client-policy/scopes/installation/default",
		map[string]any{"expectedRevision": 0, "policy": map[string]any{"maxTranscodeHeight": 2160,
			"maxVRTranscodeWidth": 0}}, http.StatusOK)
	if got := rules(); got["maxTranscodeHeight"] != float64(2160) || got["maxVRTranscodeWidth"] != float64(0) {
		t.Fatalf("installation rules = %#v", got)
	}
	performJSONRequest(t, routes, http.MethodPut, "/api/v1/client-policy/scopes/role/user",
		map[string]any{"expectedRevision": 0, "policy": map[string]any{"maxTranscodeHeight": 720}},
		http.StatusBadRequest)
}
