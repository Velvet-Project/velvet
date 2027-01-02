package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// scenesChoiceCatalog lists a scene only in the full graph.
type scenesChoiceCatalog struct{ canonicalSceneStoreStub }

func (scenesChoiceCatalog) CatalogEntityLibrary(context.Context, string) (string, error) {
	return "library-1", nil
}

func (scenesChoiceCatalog) GetCatalogEntityGraph(ctx context.Context, id string) (storage.CatalogEntityGraph, error) {
	graph, err := scenesChoiceCatalog{}.GetCatalogEntityGraphWithoutScenes(ctx, id)
	graph.Scenes = []storage.Scene{{ID: "scene-1", Title: "Listed"}}
	return graph, err
}

func (scenesChoiceCatalog) GetCatalogEntityGraphWithoutScenes(_ context.Context, id string) (storage.CatalogEntityGraph, error) {
	return storage.CatalogEntityGraph{SceneCount: 7, Entity: storage.CatalogEntity{ID: id, LibraryID: "library-1", Kind: storage.CatalogEntityStudio}}, nil
}

func TestEntityScenesAreLeftOutOnlyOnRequest(t *testing.T) {
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Catalog: catalogread.New(scenesChoiceCatalog{}),
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "reader", Roles: []string{"user"}}}}).Routes()
	for _, path := range []string{"/api/v1/entities/studio-1", "/api/v1/libraries/library-1/entities/studio-1"} {
		for query, listed := range map[string]bool{"": true, "?includeScenes=true": true, "?includeScenes=": true, "?includeScenes=no": true, "?includeScenes=false": false} {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, path+query, nil))
			body := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(body, `"sceneCount":7`) ||
				strings.Contains(body, `"scenes":[]`) == listed || strings.Contains(body, `"scene-1"`) != listed {
				t.Errorf("%s%s: %d %s; scenes listed should be %v", path, query, response.Code, body, listed)
			}
		}
	}
}
