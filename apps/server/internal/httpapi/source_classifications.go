package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type sourceTypeStore interface {
	ReviewSourceTypes(context.Context, string) ([]storage.SourceSuggestion, error)
	ApplySourceTypes(context.Context, string, []storage.SourceChoice) error
}

func (handler *Handler) sourceClassifications(w http.ResponseWriter, r *http.Request) {
	store, ok := handler.librarySources.(sourceTypeStore)
	if !ok {
		writeAPIError(w, r, http.StatusServiceUnavailable, "service_unavailable", "Location review is unavailable.")
		return
	}
	libraryID := r.PathValue("libraryId")
	var err error
	if r.Method == http.MethodGet {
		var items []storage.SourceSuggestion
		items, err = store.ReviewSourceTypes(r.Context(), libraryID)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]any{"items": items})
			return
		}
	} else {
		var input struct {
			Items []storage.SourceChoice `json:"items"`
		}
		if decodeJSONBody(w, r, &input) != nil {
			writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "The request body is not valid.")
			return
		}
		for _, choice := range input.Items {
			if !isSceneUUID(choice.SourceID) {
				writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "The location ID is not valid.")
				return
			}
		}
		err = store.ApplySourceTypes(r.Context(), libraryID, input.Items)
		if err == nil {
			writeJSON(w, http.StatusOK, map[string]int{"updated": len(input.Items)})
			return
		}
	}
	switch {
	case errors.Is(err, storage.ErrLibraryNotFound):
		writeAPIError(w, r, http.StatusNotFound, "library_not_found", "The library was not found.")
	case errors.Is(err, storage.ErrSourceReviewChanged):
		writeAPIError(w, r, http.StatusConflict, "source_review_changed", "A location changed. Review the locations again. No changes were applied.")
	case errors.Is(err, storage.ErrInvalidLibrarySource):
		writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "The selected locations or types are invalid.")
	default:
		writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "The location review could not be completed.")
	}
}

func (handler *Handler) resolveSourceConflict(w http.ResponseWriter, r *http.Request) {
	store, ok := handler.librarySources.(interface {
		ResolveSourceConflict(context.Context, string, string, string) error
	})
	if !ok {
		writeAPIError(w, r, http.StatusServiceUnavailable, "service_unavailable", "Location review is unavailable.")
		return
	}
	var input struct {
		SceneID     string `json:"sceneId"`
		ContentType string `json:"contentType"`
	}
	if decodeJSONBody(w, r, &input) != nil || !isSceneUUID(input.SceneID) || (input.ContentType != "scene" && input.ContentType != "film") {
		writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "Select a conflicting title and a valid type.")
		return
	}
	err := store.ResolveSourceConflict(r.Context(), r.PathValue("libraryId"), input.SceneID, input.ContentType)
	switch {
	case errors.Is(err, storage.ErrSourceReviewChanged):
		writeAPIError(w, r, http.StatusConflict, "source_review_changed", "This title no longer has a conflict. Refresh the review.")
	case err != nil:
		writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "The conflict could not be resolved.")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
