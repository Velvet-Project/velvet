package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// A person's own scene ratings live in the user-data plugin (home-rails.v10).
// Core checks that the caller lists the library and that the scene is in it,
// then forwards; it stores nothing.

type sceneRatingRequest struct {
	Rating *float64 `json:"rating"`
}

type sceneRatingResponse struct {
	Rating    *float64   `json:"rating"`
	UpdatedAt *time.Time `json:"updatedAt"`
}

type ratingItemResponse struct {
	SceneID   string    `json:"sceneId"`
	Rating    float64   `json:"rating"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// sceneRatingAnswer is the rating, or nulls for an unrated scene.
func sceneRatingAnswer(item *userdata.SceneRating) sceneRatingResponse {
	if item == nil {
		return sceneRatingResponse{}
	}
	value, updated := item.Value, item.UpdatedAt
	return sceneRatingResponse{Rating: &value, UpdatedAt: &updated}
}

func (handler *Handler) getSceneRating(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok || !handler.requireListedLibrary(response, request, request.PathValue("libraryId")) ||
		!handler.requireHomeRailScene(response, request) {
		return
	}
	result, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpGetRating,
		LibraryID: request.PathValue("libraryId"), SceneID: request.PathValue("sceneId")})
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, sceneRatingAnswer(result.RatingItem))
}

func (handler *Handler) putSceneRating(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A write made for another account is refused before Account Scope and the plugin.
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) ||
		!handler.requireListedLibrary(response, request, request.PathValue("libraryId")) {
		return
	}
	var input sceneRatingRequest
	if err := decodeJSONBody(response, request, &input); err != nil || input.Rating == nil ||
		!userdata.ValidRating(*input.Rating) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The rating is not valid.")
		return
	}
	if !handler.requireHomeRailScene(response, request) {
		return
	}
	result, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpPutRating,
		At: time.Now().UTC(), LibraryID: request.PathValue("libraryId"), SceneID: request.PathValue("sceneId"),
		Rating: input.Rating, ClearGeneration: generation})
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	if result.RatingItem == nil {
		writeHomeRailError(response, request, userdata.ErrUnavailable)
		return
	}
	writeJSON(response, http.StatusOK, sceneRatingAnswer(result.RatingItem))
}

func (handler *Handler) deleteSceneRating(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	generation, ok := clearGenerationQuery(response, request)
	// A removal made for another account is refused before the plugin is invoked.
	if !ok || !requireExpectedAccount(response, request, principal, queryExpectedAccount(request)) ||
		!handler.requireListedLibrary(response, request, request.PathValue("libraryId")) {
		return
	}
	if _, err := handler.invokeHomeRails(response, request, principal, userdata.Request{Operation: userdata.OpDeleteRating,
		LibraryID: request.PathValue("libraryId"), SceneID: request.PathValue("sceneId"),
		ClearGeneration: generation}); err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

// listLibraryRatings pages the caller's ratings in one library, newest first.
// A rating whose scene is no longer in the library is left out; the cursor
// still follows the plugin's page, so a filtered page keeps advancing.
func (handler *Handler) listLibraryRatings(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireOIDCHomeRails(response, request)
	if !ok {
		return
	}
	libraryID := request.PathValue("libraryId")
	// Ratings page by updatedAt, as Continue does, so they share its cursor.
	params, ok := handler.homeRailListParams(response, request, principal.Subject, libraryID, true)
	if !ok {
		return
	}
	params.Operation = userdata.OpListRatings
	page, err := handler.invokeHomeRails(response, request, principal, params)
	if errors.Is(err, userdata.ErrInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
		return
	}
	if err != nil {
		writeHomeRailError(response, request, err)
		return
	}
	owners := map[string]string{}
	if len(page.Ratings) > 0 {
		sceneIDs := make([]string, 0, len(page.Ratings))
		for _, record := range page.Ratings {
			sceneIDs = append(sceneIDs, record.SceneID)
		}
		owners, err = handler.accountScope.SceneLibraries(request.Context(), sceneIDs)
		if err != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog items could not be checked.")
			return
		}
	}
	items := make([]ratingItemResponse, 0, len(page.Ratings))
	for _, record := range page.Ratings {
		if owners[record.SceneID] == libraryID {
			items = append(items, ratingItemResponse{SceneID: record.SceneID, Rating: record.Value, UpdatedAt: record.UpdatedAt})
		}
	}
	var nextCursor *string
	if page.HasMore && len(page.Ratings) > 0 {
		last := page.Ratings[len(page.Ratings)-1]
		encoded := encodeCursor(continueCursor{UpdatedAt: last.UpdatedAt, ID: last.SceneID})
		nextCursor = &encoded
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "nextCursor": nextCursor})
}
