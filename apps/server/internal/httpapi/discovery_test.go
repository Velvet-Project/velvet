package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestCatalogDiscoveryPublicSeamIsBoundedAndHidesPhysicalResultsFromUsers(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	performer, err := database.CreateCatalogEntity(context.Background(), storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Discovery Performer",
	})
	if err != nil {
		t.Fatalf("create discovery performer: %v", err)
	}

	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Discovery: database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-user", Roles: []string{"user"},
		}},
	})
	routes := handler.Routes()

	first := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/search?q=Discovery&kind=performer&limit=1", nil, http.StatusOK)
	items, ok := first["items"].([]any)
	if !ok || len(items) != 1 || first["nextCursor"] != nil {
		t.Fatalf("unexpected bounded discovery result: %#v", first)
	}
	result := items[0].(map[string]any)
	if result["kind"] != "performer" || result["title"] != "Discovery Performer" {
		t.Fatalf("unexpected normalized discovery item: %#v", result)
	}
	counts := first["counts"].(map[string]any)
	if counts["performer"] != float64(1) {
		t.Fatalf("unexpected discovery counts: %#v", counts)
	}
	url := "/api/v1/libraries/" + library.ID + "/search?kind=performer&resultMode="
	itemsOnly := performJSONRequest(t, routes, http.MethodGet, url+"items", nil, http.StatusOK)
	if len(itemsOnly["counts"].(map[string]any)) != 0 || len(itemsOnly["items"].([]any)) != 1 {
		t.Fatalf("items only: %v", itemsOnly)
	}
	countsOnly := performJSONRequest(t, routes, http.MethodGet, url+"counts", nil, http.StatusOK)
	if countsOnly["counts"].(map[string]any)["performer"] != float64(1) || len(countsOnly["items"].([]any)) != 0 || countsOnly["nextCursor"] != nil {
		t.Fatalf("counts only: %v", countsOnly)
	}
	performJSONRequest(t, routes, http.MethodGet, url+"unknown", nil, http.StatusBadRequest)
	performJSONRequest(t, routes, http.MethodGet, url+"items&q=text", nil, http.StatusBadRequest)
	targeted := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/search?targetId="+performer.ID+"&kind=performer", nil, http.StatusOK)
	if targetedItems := targeted["items"].([]any); len(targetedItems) != 1 ||
		targetedItems[0].(map[string]any)["id"] != performer.ID {
		t.Fatalf("normalized target navigation did not resolve exactly: %#v", targeted)
	}

	forbidden := httptest.NewRecorder()
	routes.ServeHTTP(forbidden, httptest.NewRequest(http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/search?kind=file", nil))
	if forbidden.Code != http.StatusForbidden || strings.Contains(forbidden.Body.String(), "/media/") {
		t.Fatalf("physical discovery was not hidden from a normal user: %d %s", forbidden.Code, forbidden.Body.String())
	}
}

func TestCatalogDiscoveryAdminCanSearchPhysicalRecordsAndReadLogicalStatistics(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Discovery: database,
		Audit:     database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-admin", Roles: []string{"admin"},
		}},
	})
	routes := handler.Routes()
	if _, err := database.SearchCatalog(context.Background(), storage.SearchCatalogParams{
		LibraryID: library.ID, Query: "scene.mp4", Kinds: []storage.DiscoveryKind{storage.DiscoveryFile},
		Sort: "name", Direction: "asc", Limit: 10,
	}); err != nil {
		t.Fatalf("search physical fixture: %v", err)
	}

	files := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/search?q=scene.mp4&kind=file&limit=10", nil, http.StatusOK)
	items, ok := files["items"].([]any)
	if !ok || len(items) != 1 || items[0].(map[string]any)["kind"] != "file" {
		t.Fatalf("admin physical discovery failed: %#v", files)
	}

	stats := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/statistics", nil, http.StatusOK)
	if stats["scenes"] != float64(1) || stats["renditions"] != float64(1) ||
		stats["locations"] != float64(1) || stats["availableBytes"] == nil {
		t.Fatalf("unexpected logical catalog statistics: %#v", stats)
	}
}

func TestCatalogDiscoveryRejectsInvalidPaginationAndMissingLibraries(t *testing.T) {
	database, _, _ := createHTTPCatalogFixture(t)
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Discovery: database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-user", Roles: []string{"user"},
		}},
	})
	routes := handler.Routes()

	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/missing/search?limit=10", nil, http.StatusNotFound)
	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/missing/search?cursor=not-a-cursor", nil, http.StatusBadRequest)
}

func TestCatalogSearchOmitsImageryDeniedByClientPolicy(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Discovery: database, ClientPolicies: database, Audit: database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "policy-admin", Roles: []string{"admin"},
		}},
	})
	performJSONRequest(t, admin.Routes(), http.MethodPut, "/api/v1/client-policy/scopes/library/"+library.ID,
		map[string]any{"expectedRevision": 0, "policy": map[string]any{"imagesAllowed": false}}, http.StatusOK)

	user := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Discovery: database, ClientPolicies: database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-user", Roles: []string{"user"},
		}},
	})
	routes := user.Routes()
	denied := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/search?kind=image", nil, http.StatusForbidden)
	if denied["error"].(map[string]any)["code"] != "images_disabled_by_policy" {
		t.Fatalf("image search ignored the policy denial: %#v", denied)
	}
	allowed := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/search?kind=performer", nil, http.StatusOK)
	if _, ok := allowed["items"].([]any); !ok {
		t.Fatalf("performer search was blocked with image policy: %#v", allowed)
	}
}

func TestCatalogDiscoveryNegotiatesThePublishedAPIVersion(t *testing.T) {
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-user", Roles: []string{"user"},
		}},
	})
	for _, path := range []string{
		"/api/v1/libraries/library-1/search", "/api/v1/libraries/library-1/statistics",
	} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Velvet-API-Version", "v2")
		response := httptest.NewRecorder()
		handler.Routes().ServeHTTP(response, request)
		if response.Code != http.StatusUpgradeRequired {
			t.Fatalf("%s did not reject an unsupported version: %d %s", path, response.Code, response.Body.String())
		}
	}
}

// A typeahead asks for the best few of each kind, without the viewer's blocked entities; a full
// search pages best match first by a cursor that carries the score.
func TestCatalogSearchRanksLimitsEachKindAndLeavesOutBlockedEntities(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	ctx := context.Background()
	ids := map[string]string{}
	for _, item := range []struct {
		kind storage.CatalogEntityKind
		name string
	}{{storage.CatalogEntityPerformer, "Harbor"}, {storage.CatalogEntityPerformer, "Harbor Lights"},
		{storage.CatalogEntityPerformer, "Old Harbor"}, {storage.CatalogEntityStudio, "Harbor Studio"},
		{storage.CatalogEntityTag, "harbor"}} {
		entity, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: library.ID, Kind: item.kind, Name: item.name})
		if err != nil {
			t.Fatal(err)
		}
		ids[item.name] = entity.ID
	}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Discovery: database,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-user", Roles: []string{"user"},
		}},
	})
	routes := handler.Routes()
	base := "/api/v1/libraries/" + library.ID + "/search?q=harbor&kind=performer&kind=studio&kind=tag"
	// Some clients write UUIDs in upper case.
	typeahead := performJSONRequest(t, routes, http.MethodGet, base+"&perKindLimit=1&limit=24"+
		"&excludeTagId="+strings.ToUpper(ids["harbor"]), nil, http.StatusOK)
	items := typeahead["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["id"] != ids["Harbor"] ||
		items[1].(map[string]any)["id"] != ids["Harbor Studio"] || typeahead["nextCursor"] != nil {
		t.Fatalf("typeahead: %#v", typeahead)
	}
	seen := []string{}
	next := base + "&limit=2"
	for range 4 {
		page := performJSONRequest(t, routes, http.MethodGet, next, nil, http.StatusOK)
		for _, item := range page["items"].([]any) {
			seen = append(seen, item.(map[string]any)["id"].(string))
		}
		if page["counts"].(map[string]any)["performer"] != float64(3) {
			t.Fatalf("counts: %#v", page["counts"])
		}
		cursor, _ := page["nextCursor"].(string)
		if cursor == "" {
			break
		}
		next = base + "&limit=2&cursor=" + cursor
	}
	if len(seen) != 5 || seen[0] != ids["Harbor"] || seen[1] != ids["harbor"] {
		t.Fatalf("relevance pages: %v", seen)
	}
	nameCursor := performJSONRequest(t, routes, http.MethodGet, base+"&sort=name&limit=1", nil, http.StatusOK)["nextCursor"].(string)
	for _, invalid := range []string{"&perKindLimit=0", "&perKindLimit=51", "&sort=name&perKindLimit=2", "&category=unknown",
		"&cursor=" + nameCursor, "&excludeTagId=" + strings.Repeat("&excludeTagId=x", 51)} {
		performJSONRequest(t, routes, http.MethodGet, base+invalid, nil, http.StatusBadRequest)
	}
}
