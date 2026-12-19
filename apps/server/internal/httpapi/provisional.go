package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func (h *Handler) listProvisionalTitles(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !h.requireListedLibrary(w, r, r.PathValue("libraryId")) {
		return
	}
	q := r.URL.Query()
	kind := q.Get("contentType")
	limit, err := parseCatalogLimit(q.Get("limit"))
	cursor := q.Get("cursor")
	search := strings.TrimSpace(q.Get("q"))
	if err != nil || limit < 1 || limit > 200 || len(cursor) > 80 || utf8.RuneCountInString(search) > 200 || strings.ContainsRune(search, 0) || (kind != "scene" && kind != "film") {
		writeAPIError(w, r, http.StatusBadRequest, "invalid_request", "Choose scenes or films and a valid page.")
		return
	}
	items, err := h.libraryScans.ListProvisionalTitles(r.Context(), r.PathValue("libraryId"), storage.ProvisionalTitleQuery{Kind: kind, Search: search, After: cursor, Limit: limit + 1})
	if err != nil {
		writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "New titles could not be listed.")
		return
	}
	var next *string
	if len(items) > limit {
		items = items[:limit]
		next = &items[limit-1].ID
	}
	writeJSON(w, http.StatusOK, struct {
		Items []storage.ProvisionalTitle `json:"items"`
		Next  *string                    `json:"nextCursor"`
	}{items, next})
}

func (h *Handler) provisionalPlayback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	if !h.requireListedLibrary(w, r, r.PathValue("libraryId")) {
		return
	}
	title, err := h.libraryScans.ProvisionalPlayback(r.Context(), r.PathValue("libraryId"), r.PathValue("titleId"), r.Method == http.MethodPost)
	if errors.Is(err, storage.ErrScanJobNotFound) {
		writeAPIError(w, r, http.StatusNotFound, "title_not_found", "This title is no longer available.")
		return
	}
	if err != nil {
		writeAPIError(w, r, http.StatusInternalServerError, "internal_error", "Verification status could not be read.")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Status  string `json:"status"`
		SceneID string `json:"sceneId,omitempty"`
	}{title.Status, title.SceneID})
}
