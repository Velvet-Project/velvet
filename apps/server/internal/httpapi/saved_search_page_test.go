package httpapi_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// The search page arrives with home-rails.v12. Clients from before it decode a
// saved search's page strictly, so a list names the search page only when the
// client asks for it.
func TestSavedSearchListsLeaveOutPagesTheClientDidNotAskFor(t *testing.T) {
	database, _, _ := createHTTPCatalogFixture(t)
	at := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	saved := func(id, page string) userdata.SavedSearch {
		return userdata.SavedSearch{ID: id, Name: id, Page: page, Filters: json.RawMessage(`{}`), CreatedAt: at, UpdatedAt: at}
	}
	provider := &userDataForwarder{result: userdata.Result{SavedSearches: []userdata.SavedSearch{
		saved("scenes-1", "scenes"), saved("search-1", "search"), saved("performers-1", "performers")}}}
	routes := accountCollectionsHandler(t, database, provider, alicePrincipal, true)
	ids := func(path string) string {
		t.Helper()
		listed := performJSONRequest(t, routes, http.MethodGet, path, nil, http.StatusOK)
		joined := ""
		for _, item := range listed["items"].([]any) {
			joined += item.(map[string]any)["id"].(string) + " "
		}
		return joined
	}
	for path, want := range map[string]string{
		"/api/v1/saved-searches":                               "scenes-1 performers-1 ",
		"/api/v1/saved-searches?page=scenes,performers,search": "scenes-1 search-1 performers-1 ",
		"/api/v1/saved-searches?page=search&page=scenes":       "scenes-1 search-1 ",
		"/api/v1/saved-searches?page=performers":               "performers-1 ",
		"/api/v1/saved-searches?page=":                         "scenes-1 performers-1 ",
		"/api/v1/saved-searches?page=search,":                  "search-1 ",
	} {
		if got := ids(path); got != want {
			t.Errorf("%s: %q, want %q", path, got, want)
		}
	}
	body := performJSONRequest(t, routes, http.MethodGet, "/api/v1/saved-searches?page=images", nil, http.StatusBadRequest)
	if apiErrorCode(body) != "invalid_request" {
		t.Fatalf("an unknown page: %#v", body)
	}

	// A search page put is forwarded like any other; Core leaves the contract to the catalog.
	provider.result = userdata.Result{SavedSearch: &userdata.SavedSearch{ID: "search-2", Name: "Harbor", Page: "search",
		Query: "harbor", Filters: json.RawMessage(`{"kind":["scene"],"qMode":"prefix"}`), CreatedAt: at, UpdatedAt: at}}
	stored := performJSONRequest(t, routes, http.MethodPut, withGeneration("/api/v1/saved-searches/search-2"),
		map[string]any{"name": "Harbor", "page": "search", "query": "harbor",
			"filters": map[string]any{"kind": []string{"scene"}, "qMode": "prefix"}}, http.StatusOK)
	if provider.request.SavedSearch == nil || provider.request.SavedSearch.Page != "search" || stored["page"] != "search" {
		t.Fatalf("search page put: %#v %#v", provider.request, stored)
	}
}
