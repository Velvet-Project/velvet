package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// searchTimeLimits bound a search's parts, waiting for a database connection included: what it must know, from the
// start of the request, then the extras of its cards, then the policy on images. Together they stay below the 30
// seconds a response may take.
type searchTimeLimits struct{ search, extras, policy time.Duration }

var defaultSearchTimeLimits = searchTimeLimits{search: 20 * time.Second, extras: 5 * time.Second, policy: 2 * time.Second}

type discoveryCursor struct {
	SortValue string                `json:"sortValue"`
	Kind      storage.DiscoveryKind `json:"kind"`
	ID        string                `json:"id"`
	// Score is set on a relevance page's cursor.
	Score *int64 `json:"score,omitempty"`
	// Corrections are the first page's corrections for mistyped words, kept for every later page.
	Corrections map[string][]storage.DiscoveryCorrection `json:"corrections,omitempty"`
}

type discoveryResultResponse struct {
	ContentType string                `json:"contentType,omitempty"`
	Kind        storage.DiscoveryKind `json:"kind"`
	ID          string                `json:"id"`
	Title       string                `json:"title"`
	Subtitle    string                `json:"subtitle"`
	CreatedAt   string                `json:"createdAt"`
	UpdatedAt   string                `json:"updatedAt"`
	Target      discoveryTarget       `json:"target"`
	// MatchedAlias is set only on an entity the query matched by an alias.
	MatchedAlias string `json:"matchedAlias,omitempty"`
	// The card fields below are additive and absent when unknown, on kinds
	// without them, and on older servers. Imagery is also absent when the
	// effective client policy forbids images.
	ArtworkURL string `json:"artworkUrl,omitempty"`
	// Gender and SceneCount are set on performers only.
	Gender     string `json:"gender,omitempty"`
	SceneCount *int64 `json:"sceneCount,omitempty"`
	// PreviewURL, StudioName and ReleaseDate are set on scenes only.
	PreviewURL  string `json:"previewUrl,omitempty"`
	StudioName  string `json:"studioName,omitempty"`
	ReleaseDate string `json:"releaseDate,omitempty"`
}

type discoveryTarget struct {
	Type       string                `json:"type"`
	EntityKind storage.DiscoveryKind `json:"entityKind"`
	EntityID   string                `json:"entityId"`
}

func discoveryResult(kind storage.DiscoveryKind, id, title, subtitle string, createdAt, updatedAt time.Time) discoveryResultResponse {
	return discoveryResultResponse{Kind: kind, ID: id, Title: title, Subtitle: subtitle,
		CreatedAt: createdAt.Format(time.RFC3339Nano), UpdatedAt: updatedAt.Format(time.RFC3339Nano),
		Target: discoveryNavigationTarget(kind, id)}
}

func (handler *Handler) searchCatalog(response http.ResponseWriter, request *http.Request) {
	ctx, cancel := context.WithTimeout(request.Context(), handler.searchLimits.search)
	defer cancel()
	timed := request.WithContext(ctx)
	principal, err := handler.authorizePrincipal(timed, CommandReadCatalog)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		writeSearchOutOfTime(response, request)
		return
	}
	if err != nil {
		writeAuthorizationError(response, request, err)
		return
	}
	isAdmin := isAccountSession(principal) && containsValue(principal.Roles, string(RoleAdmin))
	kinds, err := parseDiscoveryKinds(request.URL.Query()["kind"], isAdmin)
	if err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The discovery kinds are not valid.")
		return
	}
	if !isAdmin && containsPhysicalDiscoveryKind(kinds) {
		writeAPIError(response, request, http.StatusForbidden, "command_forbidden", "Physical library discovery requires administrator access.")
		return
	}
	kinds, ok := handler.discoveryKindsAllowedByPolicy(response, timed, principal, kinds)
	if !ok {
		return
	}
	limit, err := parseCatalogLimit(request.URL.Query().Get("limit"))
	if err != nil || limit > 200 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
		return
	}
	params := storage.SearchCatalogParams{LibraryID: request.PathValue("libraryId"),
		TargetID:   request.URL.Query().Get("targetId"),
		ResultMode: request.URL.Query().Get("resultMode"),
		Query:      request.URL.Query().Get("q"), QueryMode: request.URL.Query().Get("qMode"),
		DescriptionState: request.URL.Query().Get("description"), ParentID: request.URL.Query().Get("parentId"),
		Kinds: kinds, Sort: request.URL.Query().Get("sort"), Direction: request.URL.Query().Get("direction"), Limit: limit}
	values := request.URL.Query()
	if encoded := strings.TrimSpace(values.Get("perKindLimit")); encoded != "" {
		if params.PerKindLimit, err = strconv.Atoi(encoded); err != nil || params.PerKindLimit < 1 || params.PerKindLimit > 50 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The discovery filters are not valid.")
			return
		}
	}
	if params.Category, ok = parseContentCategory(response, request, values, "The discovery filters are not valid."); !ok {
		return
	}
	if !exclusionsInBounds(response, request, values, "The discovery filters are not valid") {
		return
	}
	params.ExcludeSceneIDs, params.ExcludePerformerIDs = lowerIDs(values["excludeSceneId"]), lowerIDs(values["excludePerformerId"])
	params.ExcludeStudioIDs, params.ExcludeTagIDs = lowerIDs(values["excludeStudioId"]), lowerIDs(values["excludeTagId"])
	if encoded := strings.TrimSpace(request.URL.Query().Get("includeDescendants")); encoded != "" {
		params.IncludeDescendants, err = strconv.ParseBool(encoded)
		if err != nil {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The discovery filters are not valid.")
			return
		}
	}
	if encoded := strings.TrimSpace(request.URL.Query().Get("cursor")); encoded != "" {
		var cursor discoveryCursor
		// A relevance cursor carries a score; its sort value may be empty.
		if err := decodeCursor(encoded, &cursor); err != nil || (cursor.SortValue == "" && cursor.Score == nil) ||
			cursor.Kind == "" || cursor.ID == "" || (cursor.Score != nil) != discoveryRelevance(params) {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
			return
		}
		params.HasCursor = true
		params.AfterValue, params.AfterKind, params.AfterID = cursor.SortValue, cursor.Kind, cursor.ID
		if cursor.Score != nil {
			params.AfterScore = *cursor.Score
		}
		params.Corrections = cursor.Corrections
	}
	page, err := handler.catalogDiscovery.SearchCatalog(ctx, params)
	if err != nil {
		if storage.OutOfTime(ctx, err) {
			writeSearchOutOfTime(response, request)
			return
		}
		if errors.Is(err, storage.ErrLibraryNotFound) {
			writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
			return
		}
		if errors.Is(err, storage.ErrCatalogEntityNotFound) {
			writeAPIError(response, request, http.StatusNotFound, "catalog_entity_not_found", "The catalog entity was not found.")
			return
		}
		if errors.Is(err, storage.ErrDiscoveryInvalid) {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The discovery parameters are not valid.")
			return
		}
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog discovery failed.")
		return
	}
	startExtras := func() (context.Context, context.CancelFunc) {
		return context.WithTimeout(request.Context(), handler.searchLimits.extras)
	}
	cards, complete, err := handler.catalogDiscovery.DiscoveryCards(ctx, startExtras, params.LibraryID, page.Items)
	if err != nil {
		if storage.OutOfTime(ctx, err) {
			writeSearchOutOfTime(response, request)
			return
		}
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog discovery failed.")
		return
	}
	// Whatever came of the extras, the policy decides about every image, in time of its own.
	policy, cancelPolicy := context.WithTimeout(request.Context(), handler.searchLimits.policy)
	defer cancelPolicy()
	imagesAllowed := handler.discoveryImagesAllowed(request.WithContext(policy), principal, cards)
	if !complete || policy.Err() != nil {
		response.Header().Set("Cache-Control", "no-store")
	}
	items := make([]discoveryResultResponse, 0, len(page.Items))
	for index, item := range page.Items {
		result := discoveryResult(item.Kind, item.ID, item.Title, item.Subtitle, item.CreatedAt, item.UpdatedAt)
		result.MatchedAlias = item.MatchedAlias
		applyDiscoveryCard(&result, cards[index], imagesAllowed)
		items = append(items, result)
	}
	counts := make(map[storage.DiscoveryKind]int64, len(kinds))
	if params.ResultMode != "items" {
		for _, kind := range kinds {
			counts[kind] = 0
		}
	}
	for _, count := range page.Counts {
		counts[count.Kind] = count.Total
	}
	var nextCursor *string
	if page.HasMore && len(page.Items) != 0 {
		last := page.Items[len(page.Items)-1]
		cursor := discoveryCursor{SortValue: last.SortValue, Kind: last.Kind, ID: last.ID, Corrections: page.Corrections}
		if discoveryRelevance(params) {
			cursor.Score = &last.Score
		}
		encoded := encodeCursor(cursor)
		nextCursor = &encoded
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "counts": counts, "nextCursor": nextCursor})
}

// writeSearchOutOfTime answers a search that did not finish, which must not look like one without matches.
func writeSearchOutOfTime(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	response.Header().Set("Retry-After", "1")
	writeAPIError(response, request, http.StatusServiceUnavailable, "search_timeout",
		"The search took too long. Try again.")
}

// lowerIDs writes UUIDs in lower case, as Core stores them; some clients send them upper case.
func lowerIDs(ids []string) []string {
	lowered := make([]string, len(ids))
	for index, id := range ids {
		lowered[index] = strings.ToLower(id)
	}
	return lowered
}

// discoveryRelevance reports whether a search reads best match first: asked for, or by default
// with a query.
func discoveryRelevance(params storage.SearchCatalogParams) bool {
	sort := strings.TrimSpace(params.Sort)
	return sort == storage.DiscoverySortRelevance || (sort == "" && strings.TrimSpace(params.Query) != "")
}

// discoveryImagesAllowed resolves the effective client policy once per page,
// only when a card has imagery; a policy that cannot be read allows none.
func (handler *Handler) discoveryImagesAllowed(request *http.Request, principal Principal, cards []storage.DiscoveryCard) bool {
	if handler.clientPolicies == nil {
		return true
	}
	for _, card := range cards {
		if card.Entity != nil || card.Scene != nil {
			denied, _ := handler.clientPolicyDenied(request, principal, "images")
			return !denied
		}
	}
	return true
}

// applyDiscoveryCard copies a card onto its result with the entity and scene
// lists' own URL and field rules.
func applyDiscoveryCard(result *discoveryResultResponse, card storage.DiscoveryCard, imagesAllowed bool) {
	if card.Entity != nil {
		entity := toCatalogEntityResponse(*card.Entity)
		if imagesAllowed {
			result.ArtworkURL = entity.ArtworkURL
		}
		if card.Entity.Kind == storage.CatalogEntityPerformer {
			if !card.Uncounted {
				count := entity.SceneCount
				result.SceneCount = &count
			}
			result.Gender = card.Gender
		}
	}
	if card.Scene != nil {
		scene := sceneListItem(*card.Scene)
		if imagesAllowed {
			result.ArtworkURL = scene.ArtworkURL
			// A card has no eye crop, so it takes only a flat clip.
			if !stereoPackedPreview(card.Scene.PreviewSource) {
				result.PreviewURL = scene.PreviewURL
			}
		}
		if len(scene.Studios) > 0 {
			result.StudioName = scene.Studios[0].Name
		}
		result.ReleaseDate = scene.ReleaseDate
		result.ContentType = scene.ContentType
	}
}

// stereoPackedPreview reports a preview cut from a frame holding both eyes.
func stereoPackedPreview(source *storage.PreviewSourceLayout) bool {
	return source != nil && (source.StereoLayout == "side_by_side" || source.StereoLayout == "top_bottom")
}

func (handler *Handler) getCatalogStatistics(response http.ResponseWriter, request *http.Request) {
	stats, err := handler.catalogDiscovery.GetCatalogStatistics(request.Context(), request.PathValue("libraryId"))
	if err != nil {
		if errors.Is(err, storage.ErrLibraryNotFound) {
			writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
			return
		}
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog statistics could not be calculated.")
		return
	}
	writeJSON(response, http.StatusOK, stats)
}

// getContentCategoryDiagnostics answers what content category rule v2 decided in a library:
// administrators only, numbers only.
func (handler *Handler) getContentCategoryDiagnostics(response http.ResponseWriter, request *http.Request) {
	diagnostics, err := handler.catalogDiscovery.ContentCategoryDiagnostics(request.Context(), request.PathValue("libraryId"))
	if err != nil {
		if errors.Is(err, storage.ErrLibraryNotFound) {
			writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
			return
		}
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error",
			"Content category diagnostics could not be read.")
		return
	}
	writeJSON(response, http.StatusOK, diagnostics)
}

func parseDiscoveryKinds(values []string, includePhysical bool) ([]storage.DiscoveryKind, error) {
	if len(values) == 0 {
		result := []storage.DiscoveryKind{storage.DiscoveryScene, storage.DiscoveryImage, storage.DiscoveryGallery,
			storage.DiscoveryPerformer, storage.DiscoveryStudio, storage.DiscoveryTag, storage.DiscoveryGroup,
			storage.DiscoveryMarker}
		if includePhysical {
			result = append(result, storage.DiscoveryFile, storage.DiscoveryFolder)
		}
		return result, nil
	}
	result := []storage.DiscoveryKind{}
	seen := map[storage.DiscoveryKind]bool{}
	for _, value := range values {
		for _, part := range strings.Split(value, ",") {
			kind := storage.DiscoveryKind(strings.TrimSpace(part))
			if !isDiscoveryKind(kind) || seen[kind] {
				return nil, storage.ErrDiscoveryInvalid
			}
			seen[kind] = true
			result = append(result, kind)
		}
	}
	return result, nil
}

func isDiscoveryKind(kind storage.DiscoveryKind) bool {
	switch kind {
	case storage.DiscoveryScene, storage.DiscoveryImage, storage.DiscoveryGallery, storage.DiscoveryPerformer,
		storage.DiscoveryStudio, storage.DiscoveryTag, storage.DiscoveryGroup, storage.DiscoveryMarker,
		storage.DiscoveryFile, storage.DiscoveryFolder:
		return true
	default:
		return false
	}
}

func (handler *Handler) discoveryKindsAllowedByPolicy(response http.ResponseWriter, request *http.Request, principal Principal, kinds []storage.DiscoveryKind) ([]storage.DiscoveryKind, bool) {
	if handler.clientPolicies == nil {
		return kinds, true
	}
	filtered := make([]storage.DiscoveryKind, 0, len(kinds))
	deniedCode := ""
	for _, kind := range kinds {
		capability := ""
		if kind == storage.DiscoveryImage {
			capability = "images"
		} else if kind == storage.DiscoveryGallery {
			capability = "galleries"
		}
		if capability != "" {
			denied, code := handler.clientPolicyDenied(request, principal, capability)
			if errors.Is(request.Context().Err(), context.DeadlineExceeded) {
				writeSearchOutOfTime(response, request)
				return nil, false
			}
			if code == "client_policy_unavailable" {
				writeAPIError(response, request, http.StatusForbidden, code,
					"The effective server policy does not allow this operation.")
				return nil, false
			}
			if denied {
				if deniedCode == "" {
					deniedCode = code
				}
				continue
			}
		}
		filtered = append(filtered, kind)
	}
	if len(filtered) == 0 {
		if deniedCode == "" {
			deniedCode = "command_forbidden"
		}
		writeAPIError(response, request, http.StatusForbidden, deniedCode,
			"The effective server policy does not allow this operation.")
		return nil, false
	}
	return filtered, true
}

func containsPhysicalDiscoveryKind(kinds []storage.DiscoveryKind) bool {
	for _, kind := range kinds {
		if kind == storage.DiscoveryFile || kind == storage.DiscoveryFolder {
			return true
		}
	}
	return false
}

func discoveryNavigationTarget(kind storage.DiscoveryKind, id string) discoveryTarget {
	return discoveryTarget{Type: "detail", EntityKind: kind, EntityID: id}
}
