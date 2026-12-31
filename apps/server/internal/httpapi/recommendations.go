package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/recommendations"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func (handler *Handler) listRecommendations(response http.ResponseWriter, request *http.Request) {
	if handler.recommendations == nil {
		writeAPIError(response, request, 503, "recommendations_unavailable", "Recommendations are unavailable.")
		return
	}
	params, ok := recommendationRequest(response, request)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(request.Context(), params.Budget())
	defer cancel()
	request = request.WithContext(ctx)
	if strings.HasSuffix(request.Pattern, "/account-recommendations") {
		principal, ok := handler.requireOIDCHomeRails(response, request)
		if !ok {
			return
		}
		// Seeds come only from in-scope favorites, chosen after filtering so
		// an out-of-scope favorite never takes a seed slot.
		scope, ok := handler.resolveAccountScope(response, request)
		if !ok {
			return
		}
		if params.LibraryID == "default" {
			params.LibraryID = scope.BrowseLibrary()
		}
		if !scope.Contains(params.LibraryID) {
			writeAPIError(response, request, 404, "not_found", "The recommendation context was not found.")
			return
		}
		// The provider reads are independent. Keep actor scope and seed order
		// fixed, and write headers only on the handler goroutine.
		subject, role := handler.accountActor(principal)
		kinds := [...]string{"performers", "studios", "tags"}
		var results [len(kinds)]userdata.Result
		var errs [len(kinds)]error
		var wg sync.WaitGroup
		for i, kind := range kinds {
			wg.Go(func() {
				results[i], errs[i] = handler.entityFavoriteRead(ctx, subject, role, kind)
			})
		}
		wg.Wait()
		groups := make([][]userdata.EntityFavorite, len(kinds))
		for i, result := range results {
			reportClearGenerations(response, result.ClearGenerations, errs[i])
			if errs[i] != nil {
				writeHomeRailError(response, request, errs[i])
				return
			}
			groups[i] = result.EntityFavorites
		}
		seeds, err := scope.RecommendationSeeds(ctx, groups)
		if err != nil {
			if writeRecommendationTimeout(response, request, err) {
				return
			}
			writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog summaries could not be retrieved.")
			return
		}
		params.EntityIDs = seeds
	}
	// Neither a list nor a late answer may be kept: the next one can be better.
	response.Header().Set("Cache-Control", "private, no-store")
	page, err := handler.recommendations.List(request.Context(), params)
	if err != nil {
		switch {
		case errors.Is(err, recommendations.ErrInvalid):
			writeAPIError(response, request, 400, "invalid_request", "The recommendation parameters are invalid.")
		case errors.Is(err, recommendations.ErrChanged):
			writeAPIError(response, request, 409, "recommendations_changed", "The catalog changed. Refresh recommendations.")
		case errors.Is(err, storage.ErrLibraryNotFound), errors.Is(err, storage.ErrSceneNotFound):
			writeAPIError(response, request, 404, "not_found", "The recommendation context was not found.")
		case errors.Is(err, storage.ErrCatalogEntityNotFound):
			writeAPIError(response, request, 404, "catalog_entity_not_found", "The catalog entity was not found.")
		default:
			if !writeRecommendationTimeout(response, request, err) {
				writeAPIError(response, request, 500, "internal_error", "Recommendations could not be loaded.")
			}
		}
		return
	}
	type item struct {
		Scene   canonicalSceneListItemResponse `json:"scene"`
		Score   float64                        `json:"score"`
		Reasons []recommendations.Reason       `json:"reasons"`
		Sources []string                       `json:"sources"`
	}
	cards := request.URL.Query().Get("view") == "card" && params.SceneID == "" && params.PerformerID == ""
	items := make([]item, 0, len(page.Items))
	for _, v := range page.Items {
		scene := sceneListItem(v.Scene)
		if cards {
			// Preserve required fields for existing SDK decoders.
			scene.Description, scene.ContentTypeOverride, scene.VersionCount = "", "", 0
			v.Reasons = []recommendations.Reason{}
		}
		items = append(items, item{scene, v.Score, v.Reasons, v.Sources})
	}
	body := map[string]any{"items": items, "nextCursor": page.NextCursor, "revision": page.Revision, "algorithmVersion": page.Version, "diagnostics": page.Diagnostics}
	if request.PathValue("libraryId") == "default" {
		body["libraryId"] = params.LibraryID
	}
	writeJSON(response, 200, body)
}

// Home can surface a wrapped deadline directly, while related scenes
// report ErrLate. Both are transient and safe for clients to retry.
func writeRecommendationTimeout(response http.ResponseWriter, request *http.Request, err error) bool {
	if !errors.Is(err, recommendations.ErrLate) && !errors.Is(err, context.DeadlineExceeded) && !storage.OutOfTime(request.Context(), err) {
		return false
	}
	response.Header().Set("Cache-Control", "private, no-store")
	response.Header().Set("Retry-After", "2")
	writeAPIError(response, request, http.StatusServiceUnavailable, "recommendations_unavailable", "Recommendations took too long to load. Try again.")
	return true
}

// recommendationRequest reads the query parameters every recommendation
// operation shares and the context its path names: a scene, a performer
// entity (non-performers answer catalog_entity_not_found), or neither.
func recommendationRequest(response http.ResponseWriter, request *http.Request) (recommendations.Request, bool) {
	q := request.URL.Query()
	limit := 60
	if q.Get("limit") != "" {
		var err error
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil {
			writeAPIError(response, request, 400, "invalid_request", "The recommendation limit is invalid.")
			return recommendations.Request{}, false
		}
	}
	// Related scenes stay unfiltered: that operation has no category
	// parameter, so one sent there is ignored like any undeclared parameter.
	category := contentcategory.All
	if request.PathValue("sceneId") == "" {
		var ok bool
		if category, ok = parseContentCategory(response, request, q, "The recommendation category is invalid."); !ok {
			return recommendations.Request{}, false
		}
	}
	return recommendations.Request{
		LibraryID:   request.PathValue("libraryId"),
		SceneID:     request.PathValue("sceneId"),
		PerformerID: request.PathValue("entityId"),
		Seed:        q.Get("seed"),
		Video:       q.Get("video"),
		Cursor:      q.Get("cursor"),
		Limit:       limit,
		Category:    category,
	}, true
}

// parseContentCategory reads the optional category parameter (straight, gay
// or trans; omitted is all). It writes a 400 and returns false otherwise.
func parseContentCategory(response http.ResponseWriter, request *http.Request, values url.Values, invalid string) (contentcategory.Category, bool) {
	category, ok := contentcategory.Parse(values.Get("category"))
	if !ok {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", invalid)
	}
	return category, ok
}

func (handler *Handler) recommendationDiagnostics(response http.ResponseWriter, request *http.Request) {
	if handler.recommendations == nil {
		writeAPIError(response, request, 503, "recommendations_unavailable", "Recommendations are unavailable.")
		return
	}
	writeJSON(response, 200, handler.recommendations.Diagnostics())
}
