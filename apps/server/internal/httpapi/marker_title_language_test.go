package httpapi_test

import (
	"net/http"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
)

func TestMarkerTitleLanguageComesFromTheEditor(t *testing.T) {
	database, _, scene := createHTTPCatalogFixture(t)
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "catalog-admin", Roles: []string{"admin"},
		}},
		Audit: database, Entities: database, Catalog: catalogread.New(database),
	}).Routes()
	path := "/api/v1/scenes/" + scene.ID + "/markers"

	marker := performJSONRequest(t, routes, http.MethodPost, path, map[string]any{
		"title": "Début", "titleLanguage": "fr-ca", "startMs": 0, "tagIds": []string{},
	}, http.StatusCreated)
	if marker["titleLanguage"] != "fr-CA" {
		t.Fatalf("created = %#v", marker)
	}
	id := marker["id"].(string)
	performJSONRequest(t, routes, http.MethodPost, path, map[string]any{
		"title": "Bad", "titleLanguage": "french", "startMs": 1, "tagIds": []string{},
	}, http.StatusBadRequest)
	untagged := performJSONRequest(t, routes, http.MethodPost, path, map[string]any{
		"title": "Unknown", "startMs": 2, "tagIds": []string{},
	}, http.StatusCreated)
	if value, present := untagged["titleLanguage"]; !present || value != nil {
		t.Fatalf("undetermined = %#v", untagged)
	}
	updated := performJSONRequest(t, routes, http.MethodPatch, path+"/"+id,
		map[string]any{"title": "Opening", "titleLanguage": "en"}, http.StatusOK)
	if updated["titleLanguage"] != "en" {
		t.Fatalf("updated = %#v", updated)
	}
	bulk := performJSONRequest(t, routes, http.MethodPatch, path+"/bulk", map[string]any{"items": []any{
		map[string]any{"id": id, "title": "Inicio", "titleLanguage": "es"},
	}}, http.StatusOK)
	if bulk["items"].([]any)[0].(map[string]any)["titleLanguage"] != "es" {
		t.Fatalf("bulk = %#v", bulk)
	}
}
