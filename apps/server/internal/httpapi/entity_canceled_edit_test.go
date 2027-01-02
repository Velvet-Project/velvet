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

// canceledEditStore finds the performer only while the request lasts, and counts the writes.
type canceledEditStore struct {
	httpapi.CatalogEntityStore
	writes int
}

func (store *canceledEditStore) GetCatalogEntity(ctx context.Context, id string) (storage.CatalogEntity, error) {
	return storage.CatalogEntity{ID: id, LibraryID: "library-1", Kind: storage.CatalogEntityPerformer}, ctx.Err()
}

func (store *canceledEditStore) UpdateCatalogEntity(context.Context, string, storage.UpdateCatalogEntityParams) (storage.CatalogEntity, error) {
	store.writes++
	return storage.CatalogEntity{}, nil
}

func (store *canceledEditStore) DeleteCatalogEntity(context.Context, string) error {
	store.writes++
	return nil
}

func (store *canceledEditStore) MergeCatalogEntities(context.Context, string, string, string) (storage.CatalogEntityGraph, error) {
	store.writes++
	return storage.CatalogEntityGraph{}, nil
}

func TestACanceledEntityEditChangesNothing(t *testing.T) {
	const path = "/api/v1/libraries/library-1/entities/performer-1"
	for _, edit := range []struct{ method, path, body string }{
		{http.MethodPatch, path, `{"name":"Renamed"}`},
		{http.MethodDelete, path, ""},
		{http.MethodPost, path + "/merge", `{"sourceId":"performer-2","reason":"duplicate"}`},
	} {
		for _, canceled := range []bool{false, true} {
			store := &canceledEditStore{}
			handler := httpapi.NewTestHandler(t, httpapi.Dependencies{Entities: store, Audit: acceptingAuditStore{},
				Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "admin", Roles: []string{"admin"}}}})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if canceled {
				cancel()
			}
			request := httptest.NewRequestWithContext(ctx, edit.method, edit.path, strings.NewReader(edit.body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.Routes().ServeHTTP(response, request)
			if canceled && (response.Code != http.StatusInternalServerError || store.writes != 0) || !canceled && (response.Code >= 300 || store.writes != 1) {
				t.Errorf("%s %s, canceled %v: %d %s, %d writes", edit.method, edit.path, canceled, response.Code, response.Body, store.writes)
			}
		}
	}
}
