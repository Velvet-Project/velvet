package httpapi

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// libraryCheckStore knows a performer and a studio of the library, a performer of
// another library, a performer merged into the first and one merged into the last.
type libraryCheckStore struct {
	CatalogEntityStore
	CanonicalSceneStore
	err error
}

func (store *libraryCheckStore) GetCatalogEntity(ctx context.Context, id string) (storage.CatalogEntity, error) {
	if err := errors.Join(ctx.Err(), store.err); err != nil {
		return storage.CatalogEntity{}, err
	}
	switch id {
	case "own":
		return storage.CatalogEntity{ID: id, LibraryID: "library", Kind: storage.CatalogEntityPerformer}, nil
	case "own-studio":
		return storage.CatalogEntity{ID: id, LibraryID: "library", Kind: storage.CatalogEntityStudio}, nil
	case "foreign":
		return storage.CatalogEntity{ID: id, LibraryID: "other", Kind: storage.CatalogEntityPerformer}, nil
	}
	return storage.CatalogEntity{}, storage.ErrCatalogEntityNotFound
}

func (store *libraryCheckStore) ResolveMergedCatalogEntity(ctx context.Context, _, id string) (string, error) {
	if err := errors.Join(ctx.Err(), store.err); err != nil {
		return "", err
	}
	if survivor, merged := map[string]string{"merged": "own", "merged-foreign": "foreign"}[id]; merged {
		return survivor, nil
	}
	return "", storage.ErrCatalogEntityNotFound
}

func (store *libraryCheckStore) GetCanonicalSceneGraph(_ context.Context, id string) (storage.CanonicalSceneGraph, error) {
	graph := storage.CanonicalSceneGraph{}
	if id != "scene" {
		return graph, storage.ErrSceneNotFound
	}
	graph.Scene.LibraryID = "library"
	return graph, nil
}

func TestEntityLibraryChecksAnswerFromTheEntityAlone(t *testing.T) {
	broken := errors.New("connection lost")
	tmdb := storage.MetadataProvider{Key: "tmdb", Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataTMDBPluginID}
	for _, test := range []struct {
		id       string
		canceled bool
		err      error
		// What each check answers: nothing when the entity may be used, else status and code.
		path, merged, metadata, target string
		// What TMDB, for films and performers only, answers where it differs from target.
		tmdb string
	}{
		{id: "own"},
		{id: "own-studio", tmdb: "400 invalid_job_request"},
		{id: "foreign", path: "404 catalog_entity_not_found", merged: "404 catalog_entity_not_found", metadata: "404 metadata_not_found", target: "404 metadata_not_found"},
		{id: "unknown", path: "404 catalog_entity_not_found", merged: "404 catalog_entity_not_found", metadata: "404 metadata_not_found", target: "404 metadata_not_found"},
		{id: "merged", path: "404 catalog_entity_not_found", metadata: "404 metadata_not_found", target: "404 metadata_not_found"},
		{id: "merged-foreign", path: "404 catalog_entity_not_found", merged: "404 catalog_entity_not_found", metadata: "404 metadata_not_found", target: "404 metadata_not_found"},
		{id: "scene", path: "404 catalog_entity_not_found", merged: "404 catalog_entity_not_found", metadata: "404 metadata_not_found", tmdb: "400 invalid_job_request"},
		{id: "own", err: broken, path: "500 internal_error", merged: "500 internal_error", metadata: "500 internal_error", target: "500 internal_error"},
		{id: "own", canceled: true, path: "499 client_closed_request", merged: "499 client_closed_request", metadata: "499 client_closed_request", target: "499 client_closed_request"},
	} {
		store := &libraryCheckStore{err: test.err}
		handler := &Handler{catalogEntities: store, canonicalScenes: store}
		for name, check := range map[string]struct {
			run  func(http.ResponseWriter, *http.Request) bool
			want string
		}{
			"path":   {handler.entityBelongsToPath, test.path},
			"merged": {handler.mergedEntityBelongsToPath, test.merged},
			"metadata": {func(w http.ResponseWriter, r *http.Request) bool {
				return handler.catalogEntityBelongsToLibrary(w, r, test.id)
			}, test.metadata},
			"target": {func(w http.ResponseWriter, r *http.Request) bool {
				return handler.metadataTargetBelongsToLibrary(w, r, storage.MetadataProvider{}, test.id)
			}, test.target},
			"TMDB target": {func(w http.ResponseWriter, r *http.Request) bool {
				return handler.metadataTargetBelongsToLibrary(w, r, tmdb, test.id)
			}, cmp.Or(test.tmdb, test.target)},
		} {
			ctx, cancel := context.WithCancel(t.Context())
			if test.canceled {
				cancel()
			}
			request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			request.SetPathValue("libraryId", "library")
			request.SetPathValue("entityId", test.id)
			response := httptest.NewRecorder()
			allowed := check.run(response, request)
			cancel()
			got := ""
			if !allowed {
				var body struct{ Error struct{ Code string } }
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				got = fmt.Sprintf("%d %s", response.Code, body.Error.Code)
			}
			if got != check.want {
				t.Errorf("%s check of %q (error %v, canceled %v): answered %q, want %q", name, test.id, test.err, test.canceled, got, check.want)
			}
		}
	}
}
