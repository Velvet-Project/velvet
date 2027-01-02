package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type catalogEntityRequest struct {
	Kind        storage.CatalogEntityKind    `json:"kind"`
	Name        string                       `json:"name"`
	Description string                       `json:"description"`
	ParentID    string                       `json:"parentId"`
	Aliases     []catalogEntityAliasRequest  `json:"externalAliases"`
	Claims      []createMetadataClaimRequest `json:"metadataClaims"`
}

type catalogEntityAliasRequest struct {
	Namespace  string `json:"namespace"`
	ExternalID string `json:"externalId"`
}

type createMetadataClaimRequest struct {
	Field           string          `json:"field"`
	Value           json.RawMessage `json:"value"`
	Provider        string          `json:"provider"`
	ProviderVersion string          `json:"providerVersion"`
	Evidence        json.RawMessage `json:"evidence"`
	Confidence      float64         `json:"confidence"`
	Authority       int64           `json:"authority"`
	// ObservedAt is accepted for older clients and ignored: Core stamps when a
	// manual claim was observed.
	ObservedAt time.Time `json:"observedAt"`
}

type bulkCatalogEntityRequest struct {
	Items []catalogEntityRequest `json:"items"`
}

type bulkCatalogEntityUpdateRequest struct {
	Items []catalogEntityUpdateItemRequest `json:"items"`
}

type catalogEntityUpdateItemRequest struct {
	ID          string  `json:"id"`
	Name        *string `json:"name"`
	Description *string `json:"description"`
	ParentID    *string `json:"parentId"`
}

type updateCatalogEntityRequest struct {
	Name        *string `json:"name"`
	Description *string `json:"description"`
	ParentID    *string `json:"parentId"`
}

func (handler *Handler) resolveCatalogEntityAlias(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.requireAuthorization(response, request, CommandReadCatalog); !ok {
		return
	}
	namespace, externalID := strings.TrimSpace(request.URL.Query().Get("namespace")), strings.TrimSpace(request.URL.Query().Get("externalId"))
	if namespace == "" || externalID == "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "Namespace and external ID are required.")
		return
	}
	entityID, err := handler.catalogEntities.ResolveCatalogEntityAlias(request.Context(), request.PathValue("libraryId"), namespace, externalID)
	if err != nil {
		if errors.Is(err, storage.ErrCatalogEntityNotFound) {
			writeAPIError(response, request, http.StatusNotFound, "catalog_entity_not_found", "The catalog entity was not found.")
			return
		}
		writeAPIError(response, request, http.StatusInternalServerError, "catalog_error", "The catalog entity could not be resolved.")
		return
	}
	writeJSON(response, http.StatusOK, map[string]string{"entityId": entityID})
}

type mergeCatalogEntityRequest struct {
	SourceID string `json:"sourceId"`
	Reason   string `json:"reason"`
	// DryRun checks the merge and changes nothing.
	DryRun bool `json:"dryRun"`
}

type identityListRequest struct {
	IDs []string `json:"ids"`
}

type sceneMarkerRequest struct {
	Title          string                            `json:"title"`
	TitleLanguage  string                            `json:"titleLanguage"`
	StartMS        int64                             `json:"startMs"`
	EndMS          *int64                            `json:"endMs"`
	TagIDs         []string                          `json:"tagIds"`
	EditionTimings []sceneMarkerEditionTimingRequest `json:"editionTimings"`
}

type updateSceneMarkerRequest struct {
	Title          *string                            `json:"title"`
	TitleLanguage  *string                            `json:"titleLanguage"`
	StartMS        *int64                             `json:"startMs"`
	EndMS          nullableInt64Patch                 `json:"endMs"`
	TagIDs         *[]string                          `json:"tagIds"`
	EditionTimings *[]sceneMarkerEditionTimingRequest `json:"editionTimings"`
}

type bulkSceneMarkerRequest struct {
	Items []sceneMarkerRequest `json:"items"`
}

type bulkSceneMarkerUpdateRequest struct {
	Items []sceneMarkerUpdateItemRequest `json:"items"`
}

type sceneMarkerUpdateItemRequest struct {
	ID             string                             `json:"id"`
	Title          *string                            `json:"title"`
	TitleLanguage  *string                            `json:"titleLanguage"`
	StartMS        *int64                             `json:"startMs"`
	EndMS          nullableInt64Patch                 `json:"endMs"`
	TagIDs         *[]string                          `json:"tagIds"`
	EditionTimings *[]sceneMarkerEditionTimingRequest `json:"editionTimings"`
}

type sceneMarkerEditionTimingRequest struct {
	EditionID string `json:"editionId"`
	StartMS   int64  `json:"startMs"`
	EndMS     *int64 `json:"endMs"`
}

type nullableInt64Patch struct {
	Set   bool
	Value *int64
}

type catalogEntityCursor struct {
	CreatedAt time.Time `json:"createdAt"`
	ID        string    `json:"id"`
}

type sceneMarkerCursor struct {
	StartMS int64  `json:"startMs"`
	ID      string `json:"id"`
}

func (value *nullableInt64Patch) UnmarshalJSON(encoded []byte) error {
	value.Set = true
	if string(encoded) == "null" {
		value.Value = nil
		return nil
	}
	var parsed int64
	if err := json.Unmarshal(encoded, &parsed); err != nil {
		return err
	}
	value.Value = &parsed
	return nil
}

type catalogEntityResponse struct {
	ID           string                    `json:"id"`
	LibraryID    string                    `json:"libraryId"`
	Kind         storage.CatalogEntityKind `json:"kind"`
	Name         string                    `json:"name"`
	Description  string                    `json:"description"`
	SceneCount   int64                     `json:"sceneCount"`
	ArtworkState string                    `json:"artworkState"`
	ArtworkURL   string                    `json:"artworkUrl"`
	// ArtworkTone is how a transparent logo at ArtworkURL reads:
	// light, dark or mixed; absent for anything else.
	ArtworkTone string `json:"artworkTone,omitempty"`
	// MarkURL is a studio's ready square mark, and MarkTone how
	// a transparent one reads, by the logo's rule; both absent otherwise.
	MarkURL   string    `json:"markUrl,omitempty"`
	MarkTone  string    `json:"markTone,omitempty"`
	ParentID  *string   `json:"parentId"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
	// LinkSource is set only on a scene's relationship list answered to an
	// administrator.
	LinkSource *storage.SceneLinkSource `json:"linkSource,omitempty"`
	// MatchedAlias is set only on a directory search's alias match.
	MatchedAlias string `json:"matchedAlias,omitempty"`
}

type catalogEntityGraphResponse struct {
	Entity      catalogEntityResponse        `json:"entity"`
	Parent      *catalogEntityResponse       `json:"parent"`
	Children    []catalogEntityResponse      `json:"children"`
	Scenes      []relatedSceneResponse       `json:"scenes"`
	Markers     []sceneMarkerResponse        `json:"markers"`
	ChildCount  int64                        `json:"childCount"`
	SceneCount  int64                        `json:"sceneCount"`
	MarkerCount int64                        `json:"markerCount"`
	AliasCount  int64                        `json:"externalAliasCount"`
	ClaimCount  int64                        `json:"metadataClaimCount"`
	Aliases     []catalogEntityAliasResponse `json:"externalAliases"`
	Claims      []metadataClaimResponse      `json:"metadataClaims"`
	// AliasDetails and AliasDetailsIncomplete are set only on an entity
	// graph answered to an administrator who may manage the catalog;
	// externalAliases stays the same for every caller.
	AliasDetails           []providerAliasDetailResponse `json:"externalAliasDetails,omitempty"`
	AliasDetailsIncomplete *bool                         `json:"externalAliasDetailsIncomplete,omitempty"`
}

type relatedSceneResponse struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type catalogEntityAliasResponse struct {
	Namespace  string `json:"namespace"`
	ExternalID string `json:"externalId"`
	// RetiredInto is set on an ID the provider merged into another.
	RetiredInto string `json:"retiredInto,omitempty"`
}

// providerAliasDetailResponse says what the provider record behind one
// external alias is.
type providerAliasDetailResponse struct {
	Namespace            string                      `json:"namespace"`
	ExternalID           string                      `json:"externalId"`
	Status               storage.ProviderAliasStatus `json:"status"`
	MergedIntoExternalID string                      `json:"mergedIntoExternalId,omitempty"`
	Name                 string                      `json:"name,omitempty"`
	Disambiguation       string                      `json:"disambiguation,omitempty"`
	LastSeenAt           *time.Time                  `json:"lastSeenAt,omitempty"`
	URL                  string                      `json:"url,omitempty"`
	// ImageURL is an image already imported from this provider record,
	// served by the library's image endpoint.
	ImageURL string `json:"imageUrl,omitempty"`
}

func toProviderAliasDetailResponses(details storage.ProviderAliasDetails, libraryID string) ([]providerAliasDetailResponse, *bool) {
	result := make([]providerAliasDetailResponse, len(details.Items))
	for index, detail := range details.Items {
		result[index] = providerAliasDetailResponse{Namespace: detail.Namespace, ExternalID: detail.ExternalID,
			Status: detail.Status, MergedIntoExternalID: detail.MergedIntoExternalID, Name: detail.Name,
			Disambiguation: detail.Disambiguation, LastSeenAt: detail.LastSeenAt, URL: detail.URL}
		if detail.ImageID != "" {
			result[index].ImageURL = "/api/v1/libraries/" + libraryID + "/images/" + detail.ImageID + "/original"
		}
	}
	incomplete := details.Incomplete
	return result, &incomplete
}

type metadataClaimResponse struct {
	ID              string          `json:"id"`
	Field           string          `json:"field"`
	Provider        string          `json:"provider"`
	ProviderVersion string          `json:"providerVersion"`
	ValueJSON       json.RawMessage `json:"value"`
	EvidenceJSON    json.RawMessage `json:"evidence"`
	Confidence      float64         `json:"confidence"`
	Authority       int64           `json:"authority"`
	ObservedAt      time.Time       `json:"observedAt"`
	// Status states whether Claim Resolution may use the claim; ExpiredAt is
	// when an expired claim expired, and null for every other claim.
	Status    storage.MetadataClaimStatus `json:"status"`
	ExpiredAt *time.Time                  `json:"expiredAt"`
}

// toMetadataClaimResponse maps one listed claim to its public shape.
func toMetadataClaimResponse(claim storage.MetadataClaim) metadataClaimResponse {
	return metadataClaimResponse{ID: claim.ID, Field: claim.Field, Provider: claim.Provider,
		ProviderVersion: claim.ProviderVersion, ValueJSON: claim.ValueJSON, EvidenceJSON: claim.EvidenceJSON,
		Confidence: claim.Confidence, Authority: claim.Authority, ObservedAt: claim.ObservedAt, Status: claim.Status,
		ExpiredAt: claim.ExpiredAt}
}

type sceneMarkerResponse struct {
	ID             string                             `json:"id"`
	SceneID        string                             `json:"sceneId"`
	Title          string                             `json:"title"`
	TitleLanguage  *string                            `json:"titleLanguage"`
	StartMS        int64                              `json:"startMs"`
	EndMS          *int64                             `json:"endMs"`
	Tags           []catalogEntityResponse            `json:"tags"`
	Artwork        imageAssetResponse                 `json:"artwork"`
	EditionTimings []sceneMarkerEditionTimingResponse `json:"editionTimings"`
	CreatedAt      time.Time                          `json:"createdAt"`
	UpdatedAt      time.Time                          `json:"updatedAt"`
}

type sceneMarkerEditionTimingResponse struct {
	EditionID string `json:"editionId"`
	StartMS   int64  `json:"startMs"`
	EndMS     *int64 `json:"endMs"`
}

func (handler *Handler) createCatalogEntity(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body catalogEntityRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	params := body.toStorage(request.PathValue("libraryId"))
	if params.Kind == storage.CatalogEntityPerformer {
		// A performer holds one StashDB ID.
		if err := storage.CheckNewPerformerProviderIDs(params.Aliases); err != nil {
			handler.writeCatalogEntityError(response, request, err)
			return
		}
	}
	created, err := handler.catalogEntities.CreateCatalogEntity(request.Context(), params)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, toCatalogEntityResponse(created))
}

func (handler *Handler) bulkCreateCatalogEntities(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body bulkCatalogEntityRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	params := make([]storage.CreateCatalogEntityParams, len(body.Items))
	for index, item := range body.Items {
		params[index] = item.toStorage(request.PathValue("libraryId"))
		if params[index].Kind == storage.CatalogEntityPerformer {
			if err := storage.CheckNewPerformerProviderIDs(params[index].Aliases); err != nil {
				handler.writeCatalogEntityError(response, request, err)
				return
			}
		}
	}
	created, err := handler.catalogEntities.BulkCreateCatalogEntities(request.Context(), params)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, map[string]any{"items": mapCatalogEntities(created)})
}

func (handler *Handler) bulkUpdateCatalogEntities(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body bulkCatalogEntityUpdateRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	updates := make([]storage.CatalogEntityUpdate, len(body.Items))
	ids := make([]string, len(body.Items))
	for index, item := range body.Items {
		ids[index] = item.ID
		updates[index] = storage.CatalogEntityUpdate{ID: item.ID, Params: storage.UpdateCatalogEntityParams{
			Name: item.Name, Description: item.Description, ParentID: item.ParentID,
		}}
	}
	if !handler.catalogEntityIDsBelongToLibrary(response, request, ids) {
		return
	}
	updated, err := handler.catalogEntities.BulkUpdateCatalogEntities(request.Context(), updates)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": mapCatalogEntities(updated)})
}

func (handler *Handler) bulkDeleteCatalogEntities(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body identityListRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if !handler.catalogEntityIDsBelongToLibrary(response, request, body.IDs) {
		return
	}
	if err := handler.catalogEntities.BulkDeleteCatalogEntities(request.Context(), body.IDs); err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) listCatalogEntities(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandReadCatalogScene) {
		return
	}
	params, err := parseCatalogEntityPageParams(request)
	if err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The catalog page request is not valid.")
		return
	}
	if raw := strings.TrimSpace(request.URL.Query().Get("organization")); raw != "" {
		organized, ok := handler.parseOrganizationFilter(response, request, raw, "The catalog page request is not valid.")
		if !ok {
			return
		}
		params.Organized = &organized
	}
	page, err := handler.catalogEntities.ListCatalogEntitiesPage(request.Context(), params)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	var nextCursor *string
	if page.HasMore && len(page.Items) > 0 {
		last := page.Items[len(page.Items)-1]
		encoded := encodeCursor(catalogEntityCursor{CreatedAt: last.CreatedAt, ID: last.ID})
		nextCursor = &encoded
	}
	targets := make([]discoveryTarget, len(page.Items))
	for index, entity := range page.Items {
		targets[index] = discoveryNavigationTarget(storage.DiscoveryKind(entity.Kind), entity.ID)
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": mapCatalogEntities(page.Items), "targets": targets,
		"total": page.Total, "nextCursor": nextCursor})
}

func (handler *Handler) getCatalogEntity(response http.ResponseWriter, request *http.Request) {
	if err := handler.authorize(request, CommandReadCatalogScene); err != nil {
		writeAuthorizationError(response, request, err)
		return
	}
	var graph storage.CatalogEntityGraph
	var err error
	withScenes := request.URL.Query().Get("includeScenes") != "false"
	if libraryID := request.PathValue("libraryId"); libraryID != "" {
		graph, err = handler.catalog.Entity(request.Context(), libraryID, request.PathValue("entityId"), withScenes)
	} else {
		graph, err = handler.catalog.EntityByID(request.Context(), request.PathValue("entityId"), withScenes)
	}
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	if handler.metadataInterest != nil && graph.Entity.Kind == storage.CatalogEntityPerformer {
		// Interest is a hint; the page never waits on or fails for it.
		ctx, cancel := context.WithTimeout(request.Context(), 250*time.Millisecond)
		defer cancel()
		_ = handler.metadataInterest.RecordMetadataInterest(ctx, []string{graph.Entity.ID}, time.Now().UTC())
	}
	result := toCatalogEntityGraphResponse(graph)
	// Provider ID details are part of the match panel, so they take its
	// checks: an administrator who may manage the catalog.
	// Every caller gets the same externalAliases; the details are a separate
	// field, never computed for other callers.
	if handler.catalogEntities != nil && handler.authorize(request, CommandAdmin) == nil &&
		handler.authorize(request, CommandManageCatalog) == nil {
		details, err := handler.catalogEntities.CatalogEntityAliasDetails(request.Context(), graph.Entity.ID)
		if err != nil {
			handler.writeCatalogEntityError(response, request, err)
			return
		}
		result.AliasDetails, result.AliasDetailsIncomplete = toProviderAliasDetailResponses(details, graph.Entity.LibraryID)
	}
	writeJSON(response, http.StatusOK, result)
}

func (handler *Handler) updateCatalogEntity(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	if !handler.entityBelongsToPath(response, request) {
		return
	}
	var body updateCatalogEntityRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	updated, err := handler.catalogEntities.UpdateCatalogEntity(request.Context(), request.PathValue("entityId"),
		storage.UpdateCatalogEntityParams{Name: body.Name, Description: body.Description, ParentID: body.ParentID})
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toCatalogEntityResponse(updated))
}

func (handler *Handler) deleteCatalogEntity(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	if !handler.entityBelongsToPath(response, request) {
		return
	}
	if err := handler.catalogEntities.DeleteCatalogEntity(request.Context(), request.PathValue("entityId")); err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) mergeCatalogEntity(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	if !handler.entityBelongsToPath(response, request) {
		return
	}
	var body mergeCatalogEntityRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if body.DryRun {
		checked, err := handler.catalogEntities.CheckCatalogEntityMerge(request.Context(), request.PathValue("entityId"), body.SourceID, body.Reason)
		if err != nil {
			handler.writeCatalogEntityError(response, request, err)
			return
		}
		writeJSON(response, http.StatusOK, toCatalogEntityGraphResponse(checked))
		return
	}
	merged, err := handler.catalogEntities.MergeCatalogEntities(request.Context(), request.PathValue("entityId"), body.SourceID, body.Reason)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toCatalogEntityGraphResponse(merged))
}

func (handler *Handler) listCatalogEntityMerges(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	if !handler.entityBelongsToPath(response, request) {
		return
	}
	merges, err := handler.catalogEntities.ListCatalogEntityMerges(request.Context(), request.PathValue("entityId"))
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	items := make([]map[string]any, 0, len(merges))
	for _, merge := range merges {
		items = append(items, map[string]any{
			"id": merge.ID, "sourceId": merge.SourceID, "sourceName": merge.SourceName,
			"occurredAt": merge.OccurredAt,
		})
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

// listCatalogEntitySplits lists the performer's recorded splits.
func (handler *Handler) listCatalogEntitySplits(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	if !handler.entityBelongsToPath(response, request) {
		return
	}
	splits, err := handler.catalogEntities.ListPerformerSplits(request.Context(), request.PathValue("entityId"))
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	items := make([]map[string]any, 0, len(splits))
	for _, split := range splits {
		item := map[string]any{"id": split.ID, "entityId": split.EntityID, "newEntityId": split.NewEntityID,
			"newEntityName": split.NewEntityName, "reason": split.Reason, "occurredAt": split.OccurredAt}
		if split.ReversedAt != nil {
			item["reversedAt"] = *split.ReversedAt
		}
		items = append(items, item)
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

// unsplitCatalogEntity undoes one of the performer's splits: the performer it made is merged back.
func (handler *Handler) unsplitCatalogEntity(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	// The path's performer may have been merged away since the split: it is read through its merges.
	if !handler.mergedEntityBelongsToPath(response, request) {
		return
	}
	restored, err := handler.catalogEntities.UnsplitCatalogEntity(request.Context(), request.PathValue("entityId"),
		request.PathValue("splitId"))
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toCatalogEntityGraphResponse(restored))
}

func (handler *Handler) unmergeCatalogEntity(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	if !handler.mergedEntityBelongsToPath(response, request) {
		return
	}
	restored, err := handler.catalogEntities.UnmergeCatalogEntity(request.Context(), request.PathValue("entityId"))
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toCatalogEntityGraphResponse(restored))
}

func (handler *Handler) setSceneCatalogEntities(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body identityListRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	err := handler.catalogEntities.SetSceneCatalogEntities(request.Context(), request.PathValue("sceneId"),
		storage.CatalogEntityKind(request.PathValue("kind")), body.IDs)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) listSceneCatalogEntities(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalogScene)
	if !ok {
		return
	}
	kind := storage.CatalogEntityKind(request.PathValue("kind"))
	entities, err := handler.catalogEntities.ListSceneCatalogEntities(request.Context(), request.PathValue("sceneId"), kind)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	items := mapCatalogEntities(entities)
	// Link provenance is administrator-only: other callers get the
	// plain entities, and the field is never computed for them.
	if isAdministrativePrincipal(principal) && kind != storage.CatalogEntityGroup {
		sources, err := handler.catalogEntities.ListSceneLinkSources(request.Context(), request.PathValue("sceneId"), kind)
		if err != nil {
			handler.writeCatalogEntityError(response, request, err)
			return
		}
		for index := range items {
			if source, found := sources[items[index].ID]; found {
				items[index].LinkSource = sceneLinkSourceForRequest(request, source)
			}
		}
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

// The original contract has an optional link source and two source kinds.
func sceneLinkSourceForRequest(request *http.Request, source storage.SceneLinkSource) *storage.SceneLinkSource {
	if request.URL.Query().Get("linkSourceVersion") == "2" {
		return &source
	}
	if source.Kind == storage.SceneLinkSourceImported {
		return nil
	}
	source.Providers = nil
	return &source
}

func (handler *Handler) replaceGroupScenes(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body identityListRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if err := handler.catalogEntities.ReplaceGroupScenes(request.Context(), request.PathValue("groupId"), body.IDs); err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) listSceneMarkers(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandReadCatalogScene) {
		return
	}
	params, err := parseSceneMarkerPageParams(request)
	if err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The marker page request is not valid.")
		return
	}
	page, err := handler.catalogEntities.ListSceneMarkersPage(request.Context(), params)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	result := make([]sceneMarkerResponse, len(page.Items))
	for index, marker := range page.Items {
		result[index] = toSceneMarkerResponse(marker)
	}
	var nextCursor *string
	if page.HasMore && len(page.Items) > 0 {
		last := page.Items[len(page.Items)-1]
		encoded := encodeCursor(sceneMarkerCursor{StartMS: last.StartMS, ID: last.ID})
		nextCursor = &encoded
	}
	targets := make([]discoveryTarget, len(page.Items))
	for index, marker := range page.Items {
		targets[index] = discoveryNavigationTarget(storage.DiscoveryMarker, marker.ID)
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": result, "targets": targets,
		"total": page.Total, "nextCursor": nextCursor})
}

func (handler *Handler) createSceneMarker(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body sceneMarkerRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	marker, err := handler.catalogEntities.CreateSceneMarker(request.Context(), storage.CreateSceneMarkerParams{
		SceneID: request.PathValue("sceneId"), Title: body.Title, TitleLanguage: body.TitleLanguage, StartMS: body.StartMS,
		EndMS: body.EndMS, TagIDs: body.TagIDs, EditionTimings: toStorageEditionTimings(body.EditionTimings),
	})
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, toSceneMarkerResponse(marker))
}

func (handler *Handler) bulkCreateSceneMarkers(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body bulkSceneMarkerRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	params := make([]storage.CreateSceneMarkerParams, len(body.Items))
	for index, item := range body.Items {
		params[index] = storage.CreateSceneMarkerParams{SceneID: request.PathValue("sceneId"), Title: item.Title,
			TitleLanguage: item.TitleLanguage, StartMS: item.StartMS, EndMS: item.EndMS, TagIDs: item.TagIDs,
			EditionTimings: toStorageEditionTimings(item.EditionTimings)}
	}
	markers, err := handler.catalogEntities.BulkCreateSceneMarkers(request.Context(), params)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, map[string]any{"items": mapSceneMarkers(markers)})
}

func (handler *Handler) bulkUpdateSceneMarkers(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body bulkSceneMarkerUpdateRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	updates := make([]storage.SceneMarkerUpdate, len(body.Items))
	ids := make([]string, len(body.Items))
	for index, item := range body.Items {
		ids[index] = item.ID
		var endMS **int64
		if item.EndMS.Set {
			endMS = &item.EndMS.Value
		}
		updates[index] = storage.SceneMarkerUpdate{ID: item.ID, Params: storage.UpdateSceneMarkerParams{
			Title: item.Title, TitleLanguage: item.TitleLanguage, StartMS: item.StartMS, EndMS: endMS, TagIDs: item.TagIDs,
			EditionTimings: toStorageEditionTimingsPatch(item.EditionTimings),
		}}
	}
	if !handler.markerIDsBelongToScene(response, request, ids) {
		return
	}
	markers, err := handler.catalogEntities.BulkUpdateSceneMarkers(request.Context(), updates)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": mapSceneMarkers(markers)})
}

func (handler *Handler) bulkDeleteSceneMarkers(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	var body identityListRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if !handler.markerIDsBelongToScene(response, request, body.IDs) {
		return
	}
	if err := handler.catalogEntities.BulkDeleteSceneMarkers(request.Context(), body.IDs); err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) updateSceneMarker(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) || !handler.markerBelongsToScene(response, request) {
		return
	}
	var body updateSceneMarkerRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	var endMS **int64
	if body.EndMS.Set {
		endMS = &body.EndMS.Value
	}
	marker, err := handler.catalogEntities.UpdateSceneMarker(request.Context(), request.PathValue("markerId"),
		storage.UpdateSceneMarkerParams{Title: body.Title, TitleLanguage: body.TitleLanguage, StartMS: body.StartMS,
			EndMS: endMS, TagIDs: body.TagIDs, EditionTimings: toStorageEditionTimingsPatch(body.EditionTimings)})
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toSceneMarkerResponse(marker))
}

func (handler *Handler) deleteSceneMarker(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) || !handler.markerBelongsToScene(response, request) {
		return
	}
	if err := handler.catalogEntities.DeleteSceneMarker(request.Context(), request.PathValue("markerId")); err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) requireCatalog(response http.ResponseWriter, request *http.Request, command Command) bool {
	if err := handler.authorize(request, command); err != nil {
		writeAuthorizationError(response, request, err)
		return false
	}
	return true
}

func (handler *Handler) decodeCatalogBody(response http.ResponseWriter, request *http.Request, destination any) bool {
	if err := decodeJSONBody(response, request, destination); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The request body is not valid.")
		return false
	}
	return true
}

func parseCatalogEntityPageParams(request *http.Request) (storage.ListCatalogEntitiesPageParams, error) {
	limit, err := parseCatalogLimit(request.URL.Query().Get("limit"))
	if err != nil {
		return storage.ListCatalogEntitiesPageParams{}, err
	}
	params := storage.ListCatalogEntitiesPageParams{LibraryID: request.PathValue("libraryId"),
		Kind: storage.CatalogEntityKind(request.URL.Query().Get("kind")), Query: request.URL.Query().Get("q"), Limit: limit}
	if encoded := request.URL.Query().Get("cursor"); encoded != "" {
		var cursor catalogEntityCursor
		if err := decodeCursor(encoded, &cursor); err != nil || cursor.ID == "" || cursor.CreatedAt.IsZero() {
			return storage.ListCatalogEntitiesPageParams{}, errors.New("invalid catalog entity cursor")
		}
		params.AfterCreatedAt, params.AfterID = cursor.CreatedAt, cursor.ID
	}
	return params, nil
}

func parseSceneMarkerPageParams(request *http.Request) (storage.ListSceneMarkersPageParams, error) {
	limit, err := parseCatalogLimit(request.URL.Query().Get("limit"))
	if err != nil {
		return storage.ListSceneMarkersPageParams{}, err
	}
	params := storage.ListSceneMarkersPageParams{SceneID: request.PathValue("sceneId"), Limit: limit}
	if encoded := request.URL.Query().Get("cursor"); encoded != "" {
		var cursor sceneMarkerCursor
		if err := decodeCursor(encoded, &cursor); err != nil || cursor.ID == "" || cursor.StartMS < 0 {
			return storage.ListSceneMarkersPageParams{}, errors.New("invalid scene marker cursor")
		}
		params.AfterStartMS, params.AfterID, params.HasCursor = cursor.StartMS, cursor.ID, true
	}
	return params, nil
}

func parseCatalogLimit(value string) (int, error) {
	if strings.TrimSpace(value) == "" {
		return 50, nil
	}
	limit, err := strconv.Atoi(value)
	if err != nil || limit < 1 || limit > 200 {
		return 0, errors.New("invalid catalog page size")
	}
	return limit, nil
}

func encodeCursor(value any) string {
	encoded, _ := json.Marshal(value)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeCursor(encoded string, destination any) error {
	value, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return err
	}
	return json.Unmarshal(value, destination)
}

// mergedEntityBelongsToPath is entityBelongsToPath for a performer that may have been merged into
// another since: its survivor must belong to the path's library.
func (handler *Handler) mergedEntityBelongsToPath(response http.ResponseWriter, request *http.Request) bool {
	if _, err := handler.catalogEntities.GetCatalogEntity(request.Context(), request.PathValue("entityId")); err == nil {
		return handler.entityBelongsToPath(response, request)
	}
	survivor, err := handler.catalogEntities.ResolveMergedCatalogEntity(request.Context(), request.PathValue("libraryId"),
		request.PathValue("entityId"))
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return false
	}
	return handler.catalogEntityIDBelongsToLibrary(response, request, survivor)
}

func (handler *Handler) entityBelongsToPath(response http.ResponseWriter, request *http.Request) bool {
	return handler.catalogEntityIDBelongsToLibrary(response, request, request.PathValue("entityId"))
}

func (handler *Handler) catalogEntityIDBelongsToLibrary(response http.ResponseWriter, request *http.Request, id string) bool {
	entity, err := handler.catalogEntities.GetCatalogEntity(request.Context(), id)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return false
	}
	if entity.LibraryID != request.PathValue("libraryId") {
		writeAPIError(response, request, http.StatusNotFound, "catalog_entity_not_found", "The catalog entity was not found.")
		return false
	}
	return true
}

func (handler *Handler) catalogEntityIDsBelongToLibrary(response http.ResponseWriter, request *http.Request, ids []string) bool {
	belongs, err := handler.catalogEntities.CatalogEntityIDsBelongToLibrary(request.Context(),
		request.PathValue("libraryId"), ids)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return false
	}
	if !belongs {
		writeAPIError(response, request, http.StatusNotFound, "catalog_entity_not_found", "A catalog entity was not found.")
		return false
	}
	return true
}

func (handler *Handler) markerBelongsToScene(response http.ResponseWriter, request *http.Request) bool {
	return handler.markerIDBelongsToScene(response, request, request.PathValue("markerId"))
}

func (handler *Handler) markerIDBelongsToScene(response http.ResponseWriter, request *http.Request, id string) bool {
	marker, err := handler.catalogEntities.GetSceneMarker(request.Context(), id)
	if err == nil && marker.SceneID == request.PathValue("sceneId") {
		return true
	}
	if err != nil && !errors.Is(err, storage.ErrSceneMarkerNotFound) {
		handler.writeCatalogEntityError(response, request, err)
		return false
	}
	writeAPIError(response, request, http.StatusNotFound, "scene_marker_not_found", "The scene marker was not found.")
	return false
}

func (handler *Handler) markerIDsBelongToScene(response http.ResponseWriter, request *http.Request, ids []string) bool {
	belongs, err := handler.catalogEntities.SceneMarkerIDsBelongToScene(request.Context(), request.PathValue("sceneId"), ids)
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return false
	}
	if !belongs {
		writeAPIError(response, request, http.StatusNotFound, "scene_marker_not_found", "A scene marker was not found.")
		return false
	}
	return true
}

// writePerformerIdentityConflict reports a merge refused by the performer identity rules.
func writePerformerIdentityConflict(response http.ResponseWriter, request *http.Request, err error) bool {
	if writePerformerProviderIDsStay(response, request, err) {
		return true
	}
	if errors.Is(err, storage.ErrTMDBPersonConflict) {
		writeAPIError(response, request, http.StatusConflict, "tmdb_person_conflict",
			"These TMDB IDs identify different people. Unlink the incorrect person before continuing.")
		return true
	}
	if errors.Is(err, storage.ErrPerformerStashDBAmbiguous) {
		writeAPIError(response, request, http.StatusConflict, "ambiguous_stashdb_performer",
			"Multiple StashDB performers match. Review the credits on each scene and re-home or split them before merging.")
		return true
	}
	var conflict *storage.PerformerProviderIDsError
	if !errors.As(err, &conflict) {
		return false
	}
	// Upstream decides StashDB identity: the answer names both StashDB performers.
	people, named := []map[string]string{}, []string{}
	for _, person := range conflict.People {
		people = append(people, map[string]string{"externalId": person.ExternalID, "name": person.Name})
		label := person.ExternalID
		if person.Name != "" {
			label = person.Name + " (" + person.ExternalID + ")"
		}
		named = append(named, label)
	}
	requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
	writeJSON(response, http.StatusConflict, map[string]any{"error": map[string]any{
		"code": "performer_stashdb_identity_conflict",
		"message": fmt.Sprintf("StashDB lists these as different performers: %s. Merge them on StashDB first; Velvet follows StashDB.",
			strings.Join(named, " and ")),
		"requestId": requestID, "details": map[string]any{"stashdbPeople": people},
	}})
	return true
}

// writePerformerProviderIDsStay reports provider IDs a decision left with the record whose
// profile they match: a Move ID that moved only the card's other IDs, or a Move ID
// or not-same refused because an ID on the card stays. The answer names both.
func writePerformerProviderIDsStay(response http.ResponseWriter, request *http.Request, err error) bool {
	var stays *storage.PerformerProviderIDsStayError
	if !errors.As(err, &stays) {
		return false
	}
	ids := func(list []storage.PerformerProposalProviderID) ([]map[string]string, []string) {
		out, named := []map[string]string{}, []string{}
		for _, id := range list {
			out = append(out, map[string]string{"namespace": id.Namespace, "externalId": id.ExternalID})
			named = append(named, id.Namespace+":"+id.ExternalID)
		}
		return out, named
	}
	stayed, named := ids(stays.Stayed)
	moved, _ := ids(stays.Moved)
	message := fmt.Sprintf("These provider IDs stay with the record whose profile they match: %s. ", strings.Join(named, ", "))
	if len(moved) > 0 {
		message += "The card's other provider IDs were moved."
	} else {
		message += "Nothing was changed. The provider likely lists this person twice; the fix is a merge there."
	}
	const code = "performer_provider_id_stays"
	recordAPIErrorCode(request, code)
	requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
	writeJSON(response, http.StatusConflict, map[string]any{"error": map[string]any{
		"code": code, "message": message, "requestId": requestID,
		"details": map[string]any{"stayedProviderIds": stayed, "movedProviderIds": moved},
	}})
	return true
}

func (handler *Handler) writeCatalogEntityError(response http.ResponseWriter, request *http.Request, err error) {
	if writePerformerIdentityConflict(response, request, err) {
		return
	}
	var order *storage.CatalogUnmergeOrderError
	if errors.As(err, &order) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_catalog_request",
			fmt.Sprintf("Unmerge %s first to restore %s.", order.SurvivorID, order.DestinationID))
		return
	}
	var merged *storage.PerformerSplitMergedError
	if errors.As(err, &merged) {
		requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
		writeJSON(response, http.StatusConflict, map[string]any{"error": map[string]any{
			"code": "performer_split_participant_merged",
			"message": fmt.Sprintf("A performer of this split was merged into %s since. Unmerge it from %s first, then join the split again.",
				merged.MergedIntoName, merged.MergedIntoName),
			"requestId": requestID,
			"details":   map[string]any{"performerId": merged.PerformerID, "mergedIntoId": merged.MergedIntoID, "mergedIntoName": merged.MergedIntoName},
		}})
		return
	}
	switch {
	case errors.Is(err, storage.ErrCatalogEntityNotFound):
		writeAPIError(response, request, http.StatusNotFound, "catalog_entity_not_found", "The catalog entity was not found.")
	case errors.Is(err, storage.ErrCatalogEntityInUse):
		writeAPIError(response, request, http.StatusConflict, "catalog_entity_in_use", "Remove relationships before deleting this catalog entity.")
	case errors.Is(err, storage.ErrSceneMarkerNotFound):
		writeAPIError(response, request, http.StatusNotFound, "scene_marker_not_found", "The scene marker was not found.")
	case errors.Is(err, storage.ErrCatalogHierarchyCycle), errors.Is(err, storage.ErrCatalogRelationshipInvalid),
		errors.Is(err, storage.ErrCatalogEntityInvalid), errors.Is(err, storage.ErrSceneMarkerInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_catalog_request", "The catalog request is not valid.")
	default:
		slog.Error("catalog operation failed", "error", err)
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The catalog operation failed.")
	}
}

func (value catalogEntityRequest) toStorage(libraryID string) storage.CreateCatalogEntityParams {
	aliases := make([]storage.CreateCatalogEntityAliasParams, len(value.Aliases))
	for index, alias := range value.Aliases {
		aliases[index] = storage.CreateCatalogEntityAliasParams{Namespace: alias.Namespace, ExternalID: alias.ExternalID}
	}
	claims := make([]storage.CreateMetadataClaimParams, len(value.Claims))
	for index, claim := range value.Claims {
		claims[index] = storage.CreateMetadataClaimParams{Field: claim.Field, ValueJSON: claim.Value,
			Provider: claim.Provider, ProviderVersion: claim.ProviderVersion, EvidenceJSON: claim.Evidence,
			Confidence: claim.Confidence, Authority: claim.Authority}
	}
	return storage.CreateCatalogEntityParams{LibraryID: libraryID, Kind: value.Kind, Name: value.Name,
		Description: value.Description, ParentID: value.ParentID, Aliases: aliases, Claims: claims}
}

func toCatalogEntityResponse(value storage.CatalogEntity) catalogEntityResponse {
	if value.ArtworkState == "" {
		value.ArtworkState = "missing"
	}
	artworkURL := readyArtworkURL(value.LibraryID, value.ArtworkAssetID, value.ArtworkState)
	artworkState := value.ArtworkState
	// The tone describes the bound artwork only, never the source image
	// shown in its place.
	artworkTone := ""
	if artworkURL != "" {
		artworkTone = value.ArtworkTone
	}
	if artworkURL == "" && value.SourceImageID != "" {
		artworkURL = "/api/v1/libraries/" + value.LibraryID + "/images/" + value.SourceImageID + "/original"
		artworkState = string(storage.GeneratedAssetReady)
	}
	// A studio's mark is never stood in for: no mark is no URL, and the
	// client letterboxes the logo or draws a monogram.
	markURL := readyArtworkURL(value.LibraryID, value.MarkAssetID, value.MarkState)
	markTone := ""
	if markURL != "" {
		markTone = value.MarkTone
	}
	return catalogEntityResponse{ID: value.ID, LibraryID: value.LibraryID, Kind: value.Kind, Name: value.Name,
		Description: value.Description, SceneCount: value.SceneCount, ArtworkState: artworkState,
		ArtworkURL: artworkURL, ArtworkTone: artworkTone, MarkURL: markURL, MarkTone: markTone,
		ParentID: value.ParentID, MatchedAlias: value.MatchedAlias, CreatedAt: value.CreatedAt, UpdatedAt: value.UpdatedAt}
}

func mapCatalogEntities(values []storage.CatalogEntity) []catalogEntityResponse {
	result := make([]catalogEntityResponse, len(values))
	for index, value := range values {
		result[index] = toCatalogEntityResponse(value)
	}
	return result
}

func toCatalogEntityGraphResponse(value storage.CatalogEntityGraph) catalogEntityGraphResponse {
	result := catalogEntityGraphResponse{Entity: toCatalogEntityResponse(value.Entity), Children: mapCatalogEntities(value.Children),
		ChildCount: value.ChildCount, SceneCount: value.SceneCount, MarkerCount: value.MarkerCount,
		AliasCount: value.AliasCount, ClaimCount: value.ClaimCount, Aliases: make([]catalogEntityAliasResponse, len(value.Aliases)),
		Claims: make([]metadataClaimResponse, len(value.Claims)), Scenes: make([]relatedSceneResponse, len(value.Scenes)),
		Markers: mapSceneMarkers(value.Markers)}
	if value.Parent != nil {
		parent := toCatalogEntityResponse(*value.Parent)
		result.Parent = &parent
	}
	for index, scene := range value.Scenes {
		result.Scenes[index] = relatedSceneResponse{ID: scene.ID, Title: scene.Title}
	}
	for index, alias := range value.Aliases {
		result.Aliases[index] = catalogEntityAliasResponse{Namespace: alias.Namespace, ExternalID: alias.ExternalID,
			RetiredInto: alias.RetiredInto}
	}
	for index, claim := range value.Claims {
		result.Claims[index] = toMetadataClaimResponse(claim)
	}
	return result
}

func toSceneMarkerResponse(value storage.SceneMarker) sceneMarkerResponse {
	editionTimings := make([]sceneMarkerEditionTimingResponse, len(value.EditionTimings))
	for index, timing := range value.EditionTimings {
		editionTimings[index] = sceneMarkerEditionTimingResponse{EditionID: timing.EditionID,
			StartMS: timing.StartMS, EndMS: timing.EndMS}
	}
	var language *string
	if value.TitleLanguage != "" {
		language = &value.TitleLanguage
	}
	return sceneMarkerResponse{ID: value.ID, SceneID: value.SceneID, Title: value.Title, TitleLanguage: language,
		StartMS: value.StartMS, EndMS: value.EndMS, Tags: mapCatalogEntities(value.Tags),
		Artwork:        toImageAssetResponse("", value.Artwork),
		EditionTimings: editionTimings, CreatedAt: value.CreatedAt, UpdatedAt: value.UpdatedAt}
}

func toStorageEditionTimings(values []sceneMarkerEditionTimingRequest) []storage.SceneMarkerEditionTiming {
	result := make([]storage.SceneMarkerEditionTiming, len(values))
	for index, value := range values {
		result[index] = storage.SceneMarkerEditionTiming{EditionID: value.EditionID,
			StartMS: value.StartMS, EndMS: value.EndMS}
	}
	return result
}

func toStorageEditionTimingsPatch(values *[]sceneMarkerEditionTimingRequest) *[]storage.SceneMarkerEditionTiming {
	if values == nil {
		return nil
	}
	result := toStorageEditionTimings(*values)
	return &result
}

func mapSceneMarkers(values []storage.SceneMarker) []sceneMarkerResponse {
	result := make([]sceneMarkerResponse, len(values))
	for index, value := range values {
		result[index] = toSceneMarkerResponse(value)
	}
	return result
}
