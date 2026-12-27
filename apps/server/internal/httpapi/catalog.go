package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/contentcategory"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type canonicalSceneResponse struct {
	ContentType         string                     `json:"contentType,omitempty"`
	ContentTypeOverride string                     `json:"contentTypeOverride,omitempty"`
	ID                  string                     `json:"id"`
	Library             canonicalLibraryResponse   `json:"library"`
	Title               string                     `json:"title"`
	Description         string                     `json:"description"`
	ReleaseDate         string                     `json:"releaseDate"`
	StudioCode          string                     `json:"studioCode"`
	Director            string                     `json:"director"`
	URLs                []string                   `json:"urls"`
	CustomFields        map[string]string          `json:"customFields"`
	MetadataOverrides   []string                   `json:"metadataOverrides"`
	CreatedAt           time.Time                  `json:"createdAt"`
	UpdatedAt           time.Time                  `json:"updatedAt"`
	Editions            []canonicalEditionResponse `json:"editions"`
	Aliases             []sceneAliasResponse       `json:"externalAliases"`
	ArtworkState        string                     `json:"artworkState"`
	ArtworkURL          string                     `json:"artworkUrl"`
	// ArtworkWaiting is set while the cover is held for an agent's:
	// show its backup still until the cover lands.
	ArtworkWaiting *artworkWaitingResponse `json:"artworkWaiting,omitempty"`
	// NumericID is the scene's stable number, on scene reads.
	NumericID int64 `json:"numericId,omitempty"`
	// Credits are the scene's cast and crew, on scene reads.
	Credits []sceneCreditResponse `json:"credits,omitempty"`
}

type canonicalLibraryResponse struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type canonicalEditionResponse struct {
	ID            string                          `json:"id"`
	Name          string                          `json:"name"`
	Position      int64                           `json:"position"`
	Presentations []canonicalPresentationResponse `json:"presentations"`
}

type canonicalPresentationResponse struct {
	ID                 string                                `json:"id"`
	Position           int64                                 `json:"position"`
	Kind               string                                `json:"kind"`
	Projection         string                                `json:"projection"`
	HorizontalFOV      float64                               `json:"horizontalFov"`
	VerticalFOV        float64                               `json:"verticalFov"`
	StereoLayout       string                                `json:"stereoLayout"`
	EyeOrder           string                                `json:"eyeOrder"`
	LensProfile        string                                `json:"lensProfile"`
	Rendering          storage.PresentationRenderingMetadata `json:"rendering"`
	FlatViewMode       string                                `json:"flatViewMode"`
	ProjectionEvidence *projectionEvidenceResponse           `json:"projectionEvidence"`
	Renditions         []canonicalRenditionResponse          `json:"renditions"`
}

type projectionEvidenceResponse struct {
	Value        string    `json:"value"`
	Origin       string    `json:"origin"`
	Confidence   float64   `json:"confidence"`
	ReviewStatus string    `json:"reviewStatus"`
	ObservedAt   time.Time `json:"observedAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type canonicalRenditionResponse struct {
	ID            string                         `json:"id"`
	Position      int64                          `json:"position"`
	Label         string                         `json:"label"`
	Container     string                         `json:"container"`
	VideoCodec    string                         `json:"videoCodec"`
	AudioCodec    string                         `json:"audioCodec"`
	SubtitleCodec string                         `json:"subtitleCodec"`
	HDRFormat     string                         `json:"hdrFormat"`
	BitDepth      int64                          `json:"bitDepth"`
	Width         int64                          `json:"width"`
	Height        int64                          `json:"height"`
	Bitrate       int64                          `json:"bitrate"`
	DurationMS    int64                          `json:"durationMs"`
	FrameRate     string                         `json:"frameRate"`
	VideoProfile  string                         `json:"videoProfile,omitempty"`
	VideoLevel    string                         `json:"videoLevel,omitempty"`
	DolbyVision   *renditionDolbyVisionResponse  `json:"dolbyVision,omitempty"`
	Chroma        string                         `json:"chromaSubsampling,omitempty"`
	Colour        *renditionColourResponse       `json:"colour,omitempty"`
	Blob          blobResponse                   `json:"blob"`
	Availability  []locationAvailabilityResponse `json:"availability"`
	SeekAssets    []renditionSeekAssetResponse   `json:"seekAssets"`
	TimedActions  []renditionTimedActionResponse `json:"timedActions"`
	// NominalFrameRate is the inspected r_frame_rate; omitted when unknown.
	NominalFrameRate string `json:"nominalFrameRate,omitempty"`
}

// renditionDolbyVisionResponse is a Dolby Vision stream's configuration, so a
// client can probe the exact dvh1/dav1 codec string.
type renditionDolbyVisionResponse struct {
	Profile       int64  `json:"profile"`
	Level         *int64 `json:"level,omitempty"`
	Compatibility *int64 `json:"compatibility,omitempty"`
}

// renditionColourResponse is the first video stream's inspected color
// properties in FFprobe's names; empty fields are omitted.
type renditionColourResponse struct {
	Primaries string `json:"primaries,omitempty"`
	Transfer  string `json:"transfer,omitempty"`
	Matrix    string `json:"matrix,omitempty"`
	Range     string `json:"range,omitempty"`
}

func toRenditionColour(colour storage.VideoColour) *renditionColourResponse {
	if colour == (storage.VideoColour{}) {
		return nil
	}
	return &renditionColourResponse{Primaries: colour.Primaries, Transfer: colour.Transfer, Matrix: colour.Matrix,
		Range: colour.Range}
}

func toRenditionDolbyVision(rendition storage.Rendition) *renditionDolbyVisionResponse {
	if rendition.HDRFormat != "dolby_vision" || rendition.DolbyVisionProfile < 0 {
		return nil
	}
	response := &renditionDolbyVisionResponse{Profile: rendition.DolbyVisionProfile}
	if rendition.DolbyVisionLevel >= 0 {
		level := rendition.DolbyVisionLevel
		response.Level = &level
	}
	if rendition.DolbyVisionCompatibility >= 0 {
		compatibility := rendition.DolbyVisionCompatibility
		response.Compatibility = &compatibility
	}
	return response
}

type renditionTimedActionResponse struct {
	AssetID         string                     `json:"assetId"`
	Axis            string                     `json:"axis"`
	Variant         string                     `json:"variant"`
	Label           string                     `json:"label"`
	IsDefault       bool                       `json:"isDefault"`
	Status          string                     `json:"status"`
	DiagnosticCode  string                     `json:"diagnosticCode"`
	ParserVersion   string                     `json:"parserVersion"`
	DetectedVersion string                     `json:"detectedVersion"`
	ActionCount     int64                      `json:"actionCount"`
	BindingOffsetMS int64                      `json:"bindingOffsetMs"`
	Enabled         bool                       `json:"enabled"`
	Confidence      float64                    `json:"confidence"`
	Summary         timedActionSummaryResponse `json:"summary"`
}

type timedActionSummaryResponse struct {
	Version          string  `json:"version"`
	Heatmap          []int   `json:"heatmap"`
	AverageSpeed     float64 `json:"averageSpeed"`
	PeakSpeed        float64 `json:"peakSpeed"`
	ActiveDurationMS int64   `json:"activeDurationMs"`
}

type renditionSeekAssetResponse struct {
	Type             string `json:"type"`
	Status           string `json:"status"`
	AssetID          string `json:"assetId"`
	GeneratorVersion string `json:"generatorVersion"`
	URL              string `json:"url"`
}

type blobResponse struct {
	ID        string `json:"id"`
	SHA256    string `json:"sha256"`
	SizeBytes int64  `json:"sizeBytes"`
}

type locationAvailabilityResponse struct {
	LocationID string                `json:"locationId"`
	LibraryID  string                `json:"libraryId"`
	SourceID   string                `json:"sourceId"`
	Source     catalogSourceResponse `json:"source"`
	Available  bool                  `json:"available"`
	MissingAt  *time.Time            `json:"missingAt"`
}

type catalogSourceResponse struct {
	ID      string                    `json:"id"`
	Name    string                    `json:"name"`
	Kind    storage.LibrarySourceKind `json:"kind"`
	Enabled bool                      `json:"enabled"`
}

type sceneAliasResponse struct {
	Namespace  string `json:"namespace"`
	ExternalID string `json:"externalId"`
}

type canonicalSceneListItemResponse struct {
	ContentType         string                       `json:"contentType,omitempty"`
	ContentTypeOverride string                       `json:"contentTypeOverride,omitempty"`
	ID                  string                       `json:"id"`
	LibraryID           string                       `json:"libraryId"`
	Title               string                       `json:"title"`
	Description         string                       `json:"description"`
	ReleaseDate         string                       `json:"releaseDate"`
	Performers          []storage.SceneEntitySummary `json:"performers"`
	Studios             []storage.SceneEntitySummary `json:"studios"`
	Tags                []storage.SceneEntitySummary `json:"tags"`
	DurationMS          int64                        `json:"durationMs"`
	Width               int64                        `json:"width"`
	Height              int64                        `json:"height"`
	VersionCount        int64                        `json:"versionCount,omitempty"`
	CardRendition       *storage.SceneCardRendition  `json:"cardRendition,omitempty"`
	IsVR                bool                         `json:"isVr"`
	Interactive         bool                         `json:"interactive"`
	Organized           bool                         `json:"organized"`
	CreatedAt           time.Time                    `json:"createdAt"`
	UpdatedAt           time.Time                    `json:"updatedAt"`
	ArtworkState        string                       `json:"artworkState"`
	ArtworkURL          string                       `json:"artworkUrl"`
	// ArtworkWaiting is set while the cover is held for an agent's:
	// show its backup still until the cover lands.
	ArtworkWaiting *artworkWaitingResponse `json:"artworkWaiting,omitempty"`
	PreviewState   string                  `json:"previewState"`
	PreviewURL     string                  `json:"previewUrl"`
	ScrubberState  string                  `json:"scrubberState"`
	ScrubberURL    string                  `json:"scrubberUrl"`
	// Projections are the scene's distinct presentation projections.
	Projections []string `json:"projections,omitempty"`
	// PresentationFormats are the scene's distinct frame formats.
	PresentationFormats []storage.PresentationFormat `json:"presentationFormats,omitempty"`
	// PreviewSource and the stereo preview fields are additive:
	// absent on scenes without them and on older servers.
	PreviewSource *previewSourceResponse `json:"previewSource,omitempty"`
	// ScrubberSource is the timeline's own layout: additive, and
	// absent without a timeline and on older servers.
	ScrubberSource     *previewSourceResponse       `json:"scrubberSource,omitempty"`
	StereoPreviewState string                       `json:"stereoPreviewState,omitempty"`
	StereoPreviewURL   string                       `json:"stereoPreviewUrl,omitempty"`
	StereoPreview      *stereoPreviewLayoutResponse `json:"stereoPreview,omitempty"`
}

// previewSourceResponse is the VR layout of the presentation a scene's
// preview was made from.
type previewSourceResponse struct {
	Projection   string `json:"projection"`
	StereoLayout string `json:"stereoLayout"`
	EyeOrder     string `json:"eyeOrder"`
}

// stereoPreviewLayoutResponse describes a stereo preview clip: two eyes
// packed left|right, each the center of a spherical source's eye (crop
// "centre", square) or a 3D film's whole eye (crop "full_eye").
type stereoPreviewLayoutResponse struct {
	Packing            string `json:"packing"`
	Crop               string `json:"crop"`
	EyeWidth           int64  `json:"eyeWidth"`
	EyeHeight          int64  `json:"eyeHeight"`
	CropDegrees        int64  `json:"cropDegrees,omitempty"`
	SourceProjection   string `json:"sourceProjection"`
	SourceStereoLayout string `json:"sourceStereoLayout"`
}

type updateCanonicalSceneRequest struct {
	ContentTypeOverride *string              `json:"contentTypeOverride"`
	Title               *string              `json:"title"`
	ExternalAliases     *[]sceneAliasRequest `json:"externalAliases,omitempty"`
	storage.SceneMetadataPatch
}

type sceneAliasRequest struct {
	Namespace  string `json:"namespace"`
	ExternalID string `json:"externalId"`
}

type sceneCursor struct {
	AvailableOnly bool   `json:"availableOnly,omitempty"`
	Portrait      bool   `json:"portrait,omitempty"`
	ContentType   string `json:"contentType,omitempty"`
	Sources       string `json:"sources,omitempty"`
	Sort          string `json:"sort"`
	Direction     string `json:"direction"`
	Value         string `json:"value"`
	ID            string `json:"id"`
	// Category is the content category the page was filtered by; omitted for
	// all, so earlier cursors stay valid there and only there.
	Category contentcategory.Category `json:"category,omitempty"`
	// Before marks a prevCursor: it reads the page ending just before this key.
	Before bool `json:"before,omitempty"`
}

func (handler *Handler) getCanonicalScene(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalogScene)
	if !ok {
		return
	}
	view, err := handler.catalog.Scene(request.Context(), request.PathValue("sceneId"))
	if errors.Is(err, storage.ErrSceneNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "scene_not_found", "The scene was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The scene could not be retrieved.")
		return
	}
	if warmer, ok := handler.playbackPlanner.(interface {
		WarmPlaybackSource(storage.CanonicalSceneGraph, string, int64)
	}); ok {
		if owner, open := sceneOpenAccount(request); open {
			warmer.WarmPlaybackSource(view.Graph, owner, 0)
		}
	}
	handler.queueSceneOpenLookups(request, view.Graph.Scene.ID)
	result := toCanonicalSceneViewResponse(view)
	result.NumericID = handler.sceneNumericID(request.Context(), view.Graph.Scene.ID)
	result.Credits = handler.sceneCredits(request.Context(), view.Graph.Scene.ID)
	writeJSON(response, http.StatusOK, result)
	handler.requestNominalFrameRates(nominalFrameRateAccount(request, principal), view.Graph)
}

// nominalFrameRateAccount uses the shared acting-account contract for probe shares.
func nominalFrameRateAccount(request *http.Request, principal Principal) string {
	if _, ok := trustedActingAccount(request, principal); ok {
		return "acting:" + actingAccountDigest(request)
	}
	return PrincipalIdentityDigest(principal)
}

// nominalFrameRateRequester is the job service's on-open nominal frame rate probe.
type nominalFrameRateRequester interface {
	RequestNominalFrameRates(account string, blobIDs []string) int
}

// requestNominalFrameRates asks, after a scene is served, for a one-file probe
// of each H.264 rendition without a recorded nominal frame rate, so a player
// that copies H.264 only within its level gets the real rate on its next
// read. It never blocks the response.
func (handler *Handler) requestNominalFrameRates(account string, graph storage.CanonicalSceneGraph) {
	requester, ok := handler.jobs.(nominalFrameRateRequester)
	if !ok || handler.jobs == nil {
		return
	}
	blobIDs := make([]string, 0, 2)
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			for _, rendition := range presentation.Renditions {
				codec := strings.ToLower(strings.TrimSpace(rendition.Rendition.VideoCodec))
				if (codec == "h264" || codec == "avc" || codec == "avc1") && rendition.Rendition.NominalFrameRate == "" &&
					rendition.Rendition.BlobID != "" {
					blobIDs = append(blobIDs, rendition.Rendition.BlobID)
				}
			}
		}
	}
	if len(blobIDs) > 0 {
		requester.RequestNominalFrameRates(account, blobIDs)
	}
}

// toCanonicalSceneViewResponse maps an assembled scene view, including cover
// artwork, seek assets, and timed actions, to the public scene response.
func toCanonicalSceneViewResponse(view catalogread.SceneView) canonicalSceneResponse {
	result := toCanonicalSceneResponse(view.Graph)
	result.ArtworkState = view.Cover.Status
	result.ArtworkWaiting = toArtworkWaitingResponse(view.Graph.Library.ID, view.CoverWait)
	if view.Cover.Status == string(storage.GeneratedAssetReady) && view.Cover.AssetID != "" {
		result.ArtworkURL = generatedAssetContentURL(view.Cover.LibraryID, view.Cover.AssetID)
	}
	for editionIndex := range result.Editions {
		for presentationIndex := range result.Editions[editionIndex].Presentations {
			renditions := result.Editions[editionIndex].Presentations[presentationIndex].Renditions
			for renditionIndex := range renditions {
				media := view.Rendition(renditions[renditionIndex].ID)
				renditions[renditionIndex].SeekAssets = toRenditionSeekAssetResponses(media.SeekAssets)
				for _, track := range media.TimedActions {
					renditions[renditionIndex].TimedActions = append(renditions[renditionIndex].TimedActions,
						renditionTimedActionResponse{
							AssetID: track.AssetID, Axis: track.Axis, Status: track.ParseStatus,
							DiagnosticCode: track.DiagnosticCode, ParserVersion: track.ParserVersion,
							DetectedVersion: track.DetectedVersion, ActionCount: track.ActionCount,
							BindingOffsetMS: track.BindingOffsetMS, Enabled: track.Enabled,
							Confidence: track.Confidence, Summary: toTimedActionSummaryResponse(track),
						})
				}
			}
		}
	}
	return result
}

func (handler *Handler) getCatalogVisibility(response http.ResponseWriter, request *http.Request) {
	libraryID := request.PathValue("libraryId")
	if !handler.requireListedLibrary(response, request, libraryID) {
		return
	}
	result, err := handler.canonicalScenes.CatalogVisibility(request.Context(), libraryID)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Catalog visibility could not be checked.")
		return
	}
	if scanner, ok := handler.libraryScans.(interface{ ScanningVideoKinds(string) (bool, bool) }); ok {
		scenes, films := scanner.ScanningVideoKinds(libraryID)
		result.Scanning = scenes || films
		result.Scenes = result.Scenes || scenes
		result.Films = result.Films || films
	}
	writeJSON(response, http.StatusOK, result)
}

func (handler *Handler) listCanonicalScenes(response http.ResponseWriter, request *http.Request) {
	limit, err := parseCatalogLimit(request.URL.Query().Get("limit"))
	if err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
		return
	}
	values := request.URL.Query()
	if modes, ok := values["countMode"]; ok && (len(modes) != 1 || (modes[0] != "page" && modes[0] != "exact")) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The count mode is not valid.")
		return
	}
	params := storage.ListScenesPageParams{LibraryID: request.PathValue("libraryId"), Limit: limit, PageCountOnly: values.Get("countMode") == "page"}
	// The headset gateway needs the filter before pagination, including its
	// batched lookups for favorites and playlists. Other clients keep offline entries.
	params.AvailableOnly = request.Header.Get("Velvet-Available-Only") == "true"
	response.Header().Add("Vary", "Velvet-Available-Only")
	response.Header().Add("Vary", "Velvet-Scene-Fields")
	if rawIDs := strings.TrimSpace(values.Get("ids")); rawIDs != "" {
		ids, parseErr := parseSceneIDs(rawIDs)
		if parseErr != nil || values.Has("orientation") {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene filters are not valid.")
			return
		}
		params.SceneIDs = ids
	} else if !handler.parseSceneBrowseFilters(response, request, values, &params) {
		return
	}
	params.LinksOnly = params.AvailableOnly && params.PageCountOnly && request.Header.Get("Velvet-Scene-Fields") == "id" &&
		len(params.SceneIDs) == 0 && !params.Before && normalizedSceneSort(params.Sort) == "created_at" && params.ContentType == ""
	if !handler.leaveOutWatched(response, request, values, &params) {
		return
	}
	page, err := handler.canonicalScenes.ListScenesPage(request.Context(), params)
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Scenes could not be listed.")
		return
	}
	if params.LinksOnly {
		type link struct {
			ID string `json:"id"`
		}
		links := make([]link, 0, len(page.Items))
		for _, item := range page.Items {
			links = append(links, link{ID: item.ID})
		}
		var next *string
		if page.HasMore && len(links) > 0 {
			next = sceneCursorFor(params, page.Items[len(links)-1], "", false)
		}
		writeJSON(response, http.StatusOK, map[string]any{"items": links, "nextCursor": next, "total": len(links)})
		return
	}
	items := make([]canonicalSceneListItemResponse, 0, len(page.Items))
	for _, scene := range page.Items {
		items = append(items, sceneListItem(scene))
	}
	var nextCursor, prevCursor *string
	if len(params.SceneIDs) == 0 && len(page.Items) > 0 {
		// A forward page has more after when HasMore says so; a backward page always ends where its
		// cursor began. Pages after the first have something before them; a backward page knows.
		hasNext, hasPrev := page.HasMore, params.AfterValue != ""
		if params.Before {
			hasNext, hasPrev = true, page.HasMore
		}
		if hasNext {
			nextCursor = sceneCursorFor(params, page.Items[len(page.Items)-1], page.LastSortValue, false)
		}
		if hasPrev {
			prevCursor = sceneCursorFor(params, page.Items[0], page.FirstSortValue, true)
		}
	}
	targets := make([]discoveryTarget, len(page.Items))
	for index, scene := range page.Items {
		targets[index] = discoveryNavigationTarget(storage.DiscoveryScene, scene.ID)
	}
	body := map[string]any{"items": items, "targets": targets, "total": page.Total, "nextCursor": nextCursor,
		"prevCursor": prevCursor}
	if page.ContentCategoriesPending {
		// The library's content categories are still being sorted: this page under a
		// category or VR choice can lack scenes not yet sorted into it.
		body["contentCategoriesPending"] = true
	}
	writeJSON(response, http.StatusOK, body)
}

// sceneCursorFor encodes the keyset cursor of one page edge scene; sortKey is the storage page's
// key for sorts it folds or resolves (title, release_date), and before marks a prevCursor.
func sceneCursorFor(params storage.ListScenesPageParams, scene storage.Scene, sortKey string, before bool) *string {
	sort := normalizedSceneSort(params.Sort)
	value := map[string]string{"created_at": scene.CreatedAt.Format(time.RFC3339Nano),
		"updated_at": scene.UpdatedAt.Format(time.RFC3339Nano), "title": sortKey,
		"duration": strconv.FormatInt(scene.DurationMS, 10), storage.SceneSortReleaseDate: sortKey}[sort]
	encoded := encodeCursor(sceneCursor{Sort: sort, Direction: normalizedSceneDirection(params.Direction), Value: value,
		ID: scene.ID, Category: params.Category, Before: before, AvailableOnly: params.AvailableOnly, Portrait: params.Portrait, ContentType: params.ContentType, Sources: strings.Join(params.SourceIDs, ",")})
	return &encoded
}

// parseSceneBrowseFilters reads the query text, sort, entity, review, and
// pagination filters for a browse listing. It writes the error response and
// returns false when a filter is invalid or not permitted.
func (handler *Handler) parseSceneBrowseFilters(response http.ResponseWriter, request *http.Request, values url.Values,
	params *storage.ListScenesPageParams) bool {
	query := strings.TrimSpace(values.Get("q"))
	if len(query) > 500 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene query is not valid.")
		return false
	}
	if review := values.Get("review"); review != "" {
		if !handler.requireAdministratorFilter(response, request, "Review filters require administrator access.") {
			return false
		}
		if review != "unmatched" && review != "ambiguous" && review != "linking" && review != "missing_artwork" {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The review filter is not valid.")
			return false
		}
	}
	params.Query, params.Review = query, values.Get("review")
	params.Sort, params.Direction = values.Get("sort"), values.Get("direction")
	params.PerformerIDs, params.StudioIDs, params.TagIDs = values["performerId"], values["studioId"], values["tagId"]
	params.AnyTagIDs = values["anyTagId"]
	params.AnyStudioIDs = values["anyStudioId"]
	params.FeaturedCategory = strings.TrimSpace(values.Get("featuredCategory"))
	if params.FeaturedCategory != "" && !isSceneUUID(params.FeaturedCategory) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request",
			"The scene filters are not valid: featuredCategory must be a tag ID (a UUID).")
		return false
	}
	// The published bounds answer 400 here, before storage.
	for name, bound := range map[string]int{"performerId": 50, "studioId": 50, "tagId": 50, "anyTagId": 50, "anyStudioId": 50,
		"excludePerformerId": 50, "excludeStudioId": 50, "excludeTagId": 50, "excludeSceneId": 200, "featuredCategory": 1, "sourceId": 50, "contentType": 1} {
		if len(values[name]) > bound {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request",
				"The scene filters are not valid: "+name+" takes at most "+strconv.Itoa(bound)+" values.")
			return false
		}
	}
	params.ContentType = values.Get("contentType")
	if values.Has("contentType") && !storage.ValidVideoContentType(params.ContentType) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The video content type is not valid.")
		return false
	}
	params.SourceIDs = lowerIDs(values["sourceId"])
	for _, id := range params.SourceIDs {
		if !isSceneUUID(id) {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The location ID is not valid.")
			return false
		}
	}
	params.ExcludeSceneIDs = lowerIDs(values["excludeSceneId"])
	params.ExcludePerformerIDs = lowerIDs(values["excludePerformerId"])
	params.ExcludeStudioIDs = lowerIDs(values["excludeStudioId"])
	params.ExcludeTagIDs = lowerIDs(values["excludeTagId"])
	params.Interactive, params.Video = values.Get("interactive") == "true", strings.TrimSpace(values.Get("video"))
	params.Portrait = values.Has("orientation")
	if params.Portrait && (len(values["orientation"]) != 1 || values.Get("orientation") != "portrait" || params.Video == "vr" || params.ContentType != "" && params.ContentType != "scene") || params.Video != "" && params.Video != "vr" && params.Video != "flat" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene filters are not valid.")
		return false
	}
	category, ok := parseContentCategory(response, request, values, "The scene filters are not valid.")
	if !ok {
		return false
	}
	params.Category = category
	if raw := strings.TrimSpace(values.Get("organization")); raw != "" {
		organized, ok := handler.parseOrganizationFilter(response, request, raw, "The scene filters are not valid.")
		if !ok {
			return false
		}
		params.Organized = &organized
	}
	if raw := strings.TrimSpace(values.Get("fingerprint")); raw != "" {
		if !handler.requireAdministratorFilter(response, request, "The fingerprint filter requires administrator access.") {
			return false
		}
		if raw != "missing" {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene filters are not valid.")
			return false
		}
		params.FingerprintMissing = true
	}
	if raw := values.Get("releaseYear"); raw != "" {
		year, err := strconv.Atoi(raw)
		if err != nil || len(raw) != 4 || year < 1000 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene filters are not valid.")
			return false
		}
		params.ReleaseYear = year
	}
	if raw := strings.TrimSpace(values.Get("createdAfter")); raw != "" {
		parsed, parseErr := time.Parse(time.RFC3339, raw)
		if parseErr != nil {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene filters are not valid.")
			return false
		}
		params.CreatedAfter = &parsed
	}
	for key, target := range map[string]**int64{"durationMinMs": &params.DurationMinMS, "durationMaxMs": &params.DurationMaxMS} {
		if raw := strings.TrimSpace(values.Get(key)); raw != "" {
			parsed, parseErr := strconv.ParseInt(raw, 10, 64)
			if parseErr != nil || parsed < 0 {
				writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene filters are not valid.")
				return false
			}
			*target = &parsed
		}
	}
	if encoded := strings.TrimSpace(values.Get("cursor")); encoded != "" {
		var cursor sceneCursor
		if err := decodeCursor(encoded, &cursor); err != nil || cursor.ID == "" || cursor.Value == "" ||
			cursor.Sort != normalizedSceneSort(params.Sort) || cursor.Direction != normalizedSceneDirection(params.Direction) ||
			cursor.AvailableOnly != params.AvailableOnly || cursor.Portrait != params.Portrait || cursor.Category != params.Category || cursor.ContentType != params.ContentType || cursor.Sources != strings.Join(params.SourceIDs, ",") {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
			return false
		}
		params.AfterValue = cursor.Value
		params.AfterID = cursor.ID
		params.Before = cursor.Before
	}
	return true
}

// requireAdministratorFilter admits a browse filter only for administrators.
// It writes the error response and returns false otherwise.
func (handler *Handler) requireAdministratorFilter(response http.ResponseWriter, request *http.Request, forbidden string) bool {
	principal, err := handler.authorizePrincipal(request, CommandReadCatalog)
	if err != nil {
		writeAuthorizationError(response, request, err)
		return false
	}
	if !isAdministrativePrincipal(principal) {
		writeAPIError(response, request, http.StatusForbidden, "command_forbidden", forbidden)
		return false
	}
	return true
}

// parseOrganizationFilter reads the administrator-only organization filter
// (organized or unorganized: with or without metadata-provider claims).
func (handler *Handler) parseOrganizationFilter(response http.ResponseWriter, request *http.Request, raw, invalid string) (bool, bool) {
	if !handler.requireAdministratorFilter(response, request, "The organization filter requires administrator access.") {
		return false, false
	}
	organized := raw == "organized"
	if !organized && raw != "unorganized" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", invalid)
		return false, false
	}
	return organized, true
}

func sceneListItem(scene storage.Scene) canonicalSceneListItemResponse {
	item := canonicalSceneListItemResponse{ID: scene.ID, LibraryID: scene.LibraryID,
		ContentType: scene.ContentType, ContentTypeOverride: scene.ContentTypeOverride,
		Title: scene.Title, Description: scene.Description,
		ReleaseDate: scene.ReleaseDate,
		Performers:  scene.Performers, Studios: scene.Studios, Tags: scene.Tags,
		DurationMS: scene.DurationMS, Width: scene.Width, Height: scene.Height, IsVR: scene.IsVR,
		VersionCount: scene.VersionCount, CardRendition: scene.CardRendition,
		Interactive: scene.Interactive, Organized: scene.Organized, CreatedAt: scene.CreatedAt, UpdatedAt: scene.UpdatedAt,
		ArtworkState: scene.ArtworkState, ArtworkURL: readyArtworkURL(scene.LibraryID, scene.ArtworkAssetID, scene.ArtworkState),
		PreviewState: scene.PreviewState, PreviewURL: readyArtworkURL(scene.LibraryID, scene.PreviewAssetID, scene.PreviewState),
		ScrubberState: scene.ScrubberState, ScrubberURL: readyArtworkURL(scene.LibraryID, scene.ScrubberAssetID, scene.ScrubberState),
		ArtworkWaiting: toArtworkWaitingResponse(scene.LibraryID, scene.CoverWait),
		Projections:    scene.Projections, PresentationFormats: scene.PresentationFormats,
		PreviewSource: toPreviewSourceResponse(scene.PreviewSource), ScrubberSource: toPreviewSourceResponse(scene.ScrubberSource)}
	if layout := scene.StereoPreview; layout != nil && scene.StereoPreviewState != "" {
		// The stereo preview is served by the same generated-content route as
		// the preview, so the same library and media policy checks apply.
		item.StereoPreviewState = scene.StereoPreviewState
		item.StereoPreviewURL = readyArtworkURL(scene.LibraryID, scene.StereoPreviewAssetID, scene.StereoPreviewState)
		item.StereoPreview = &stereoPreviewLayoutResponse{Packing: layout.Packing, Crop: layout.Crop, EyeWidth: layout.EyeWidth,
			EyeHeight: layout.EyeHeight, CropDegrees: layout.CropDegrees, SourceProjection: layout.SourceProjection,
			SourceStereoLayout: layout.SourceStereoLayout}
	}
	return item
}

func toPreviewSourceResponse(source *storage.PreviewSourceLayout) *previewSourceResponse {
	if source == nil {
		return nil
	}
	return &previewSourceResponse{Projection: source.Projection, StereoLayout: source.StereoLayout, EyeOrder: source.EyeOrder}
}

// parseSceneIDs reads the comma-separated ids filter: 1 to 50 scene UUIDs.
func parseSceneIDs(raw string) ([]string, error) {
	parts := strings.Split(raw, ",")
	ids := make([]string, 0, len(parts))
	for _, part := range parts {
		id := strings.TrimSpace(part)
		if id == "" || !isSceneUUID(id) {
			return nil, errors.New("invalid scene id")
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 || len(ids) > 50 {
		return nil, errors.New("invalid scene id list")
	}
	return ids, nil
}

func isSceneUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for index, char := range value {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			if char != '-' {
				return false
			}
			continue
		}
		if !((char >= '0' && char <= '9') || (char >= 'a' && char <= 'f') || (char >= 'A' && char <= 'F')) {
			return false
		}
	}
	return true
}

func normalizedSceneSort(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || value == "date" {
		return "created_at"
	}
	return value
}

func normalizedSceneDirection(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	if value == "" {
		return "desc"
	}
	return value
}

func (handler *Handler) resolveCanonicalSceneAlias(response http.ResponseWriter, request *http.Request) {
	namespace := strings.TrimSpace(request.URL.Query().Get("namespace"))
	externalID := strings.TrimSpace(request.URL.Query().Get("externalId"))
	libraryID := strings.TrimSpace(request.URL.Query().Get("libraryId"))
	if namespace == "" || externalID == "" || len(namespace) > 120 || len(externalID) > 240 || len(libraryID) > 36 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "A valid alias namespace and external ID are required.")
		return
	}
	var sceneID string
	var err error
	if libraryID == "" {
		sceneID, err = handler.canonicalScenes.ResolveExternalAlias(request.Context(), namespace, externalID)
	} else {
		sceneID, err = handler.canonicalScenes.ResolveExternalAliasInLibrary(request.Context(), libraryID, namespace, externalID)
	}
	if errors.Is(err, storage.ErrExternalAliasNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "scene_alias_not_found", "The scene alias was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The scene alias could not be resolved.")
		return
	}
	writeJSON(response, http.StatusOK, map[string]string{"sceneId": sceneID})
}

func (handler *Handler) updateCanonicalScene(response http.ResponseWriter, request *http.Request) {
	principal, authErr := handler.authorizePrincipal(request, CommandManageCatalog)
	if authErr != nil {
		writeAuthorizationError(response, request, authErr)
		return
	}
	var input updateCanonicalSceneRequest
	if err := decodeJSONBody(response, request, &input); err != nil || input.Title == nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "A scene title must be provided.")
		return
	}
	var aliases *[]storage.CreateExternalAliasParams
	if input.ExternalAliases != nil {
		values := make([]storage.CreateExternalAliasParams, len(*input.ExternalAliases))
		for index, alias := range *input.ExternalAliases {
			values[index] = storage.CreateExternalAliasParams{Namespace: alias.Namespace, ExternalID: alias.ExternalID}
		}
		aliases = &values
	}
	graph, err := handler.canonicalScenes.UpdateScene(request.Context(), request.PathValue("sceneId"),
		storage.UpdateSceneParams{ContentTypeOverride: input.ContentTypeOverride, Title: *input.Title, Actor: principal.Subject, Aliases: aliases,
			SceneMetadataPatch: input.SceneMetadataPatch})
	if errors.Is(err, storage.ErrSceneNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "scene_not_found", "The scene was not found.")
		return
	}
	if errors.Is(err, storage.ErrInvalidCanonicalGraph) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The scene metadata is not valid.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The scene could not be updated.")
		return
	}
	writeJSON(response, http.StatusOK, toCanonicalSceneResponse(graph))
}

func toCanonicalSceneResponse(graph storage.CanonicalSceneGraph) canonicalSceneResponse {
	result := canonicalSceneResponse{
		ID: graph.Scene.ID, Library: canonicalLibraryResponse{ID: graph.Library.ID, Name: graph.Library.Name},
		ContentType: graph.Scene.ContentType, ContentTypeOverride: graph.Scene.ContentTypeOverride,
		Title: graph.Scene.Title, Description: graph.Scene.Description,
		ReleaseDate: graph.Scene.ReleaseDate, StudioCode: graph.Scene.StudioCode,
		Director: graph.Scene.Director, URLs: append([]string{}, graph.Scene.URLs...),
		CustomFields: graph.Scene.CustomFields, MetadataOverrides: append([]string{}, graph.Scene.MetadataOverrides...),
		CreatedAt: graph.Scene.CreatedAt, UpdatedAt: graph.Scene.UpdatedAt,
		Editions:     make([]canonicalEditionResponse, 0, len(graph.Editions)),
		Aliases:      make([]sceneAliasResponse, 0, len(graph.Aliases)),
		ArtworkState: "missing",
	}
	for _, editionGraph := range graph.Editions {
		edition := canonicalEditionResponse{ID: editionGraph.Edition.ID, Name: editionGraph.Edition.Name,
			Position:      editionGraph.Edition.Position,
			Presentations: make([]canonicalPresentationResponse, 0, len(editionGraph.Presentations))}
		for _, presentationGraph := range editionGraph.Presentations {
			presentation := canonicalPresentationResponse{
				ID: presentationGraph.Presentation.ID, Position: presentationGraph.Presentation.Position,
				Kind: presentationGraph.Presentation.Kind, Projection: presentationGraph.Presentation.Projection,
				HorizontalFOV: presentationGraph.Presentation.HorizontalFOV, VerticalFOV: presentationGraph.Presentation.VerticalFOV,
				StereoLayout: presentationGraph.Presentation.StereoLayout, EyeOrder: presentationGraph.Presentation.EyeOrder,
				LensProfile: presentationGraph.Presentation.LensProfile, FlatViewMode: presentationGraph.Presentation.FlatViewMode,
				Rendering:  storage.NormalizePresentationRendering(presentationGraph.Presentation),
				Renditions: make([]canonicalRenditionResponse, 0, len(presentationGraph.Renditions)),
			}
			if evidence := presentationGraph.ProjectionEvidence; evidence != nil {
				presentation.ProjectionEvidence = &projectionEvidenceResponse{
					Value: evidence.Value, Origin: evidence.Origin, Confidence: evidence.Confidence,
					ReviewStatus: evidence.ReviewStatus, ObservedAt: evidence.ObservedAt, UpdatedAt: evidence.UpdatedAt,
				}
			}
			for _, renditionGraph := range presentationGraph.Renditions {
				rendition := canonicalRenditionResponse{
					ID: renditionGraph.Rendition.ID, Position: renditionGraph.Rendition.Position,
					Label: renditionGraph.Rendition.Label, Container: renditionGraph.Rendition.Container,
					VideoCodec: renditionGraph.Rendition.VideoCodec, AudioCodec: renditionGraph.Rendition.AudioCodec,
					SubtitleCodec: renditionGraph.Rendition.SubtitleCodec, HDRFormat: renditionGraph.Rendition.HDRFormat,
					BitDepth: renditionGraph.Rendition.BitDepth,
					Width:    renditionGraph.Rendition.Width, Height: renditionGraph.Rendition.Height,
					Bitrate: renditionGraph.Rendition.Bitrate, DurationMS: renditionGraph.Rendition.DurationMS,
					FrameRate:    renditionGraph.Rendition.FrameRate,
					VideoProfile: renditionGraph.Rendition.VideoProfile, VideoLevel: renditionGraph.Rendition.VideoLevel,
					DolbyVision:      toRenditionDolbyVision(renditionGraph.Rendition),
					Chroma:           renditionGraph.Rendition.ChromaSubsampling,
					Colour:           toRenditionColour(renditionGraph.Rendition.Colour),
					NominalFrameRate: renditionGraph.Rendition.NominalFrameRate,
					Blob: blobResponse{ID: renditionGraph.Availability.BlobID, SHA256: renditionGraph.Availability.SHA256,
						SizeBytes: renditionGraph.Availability.SizeBytes},
					Availability: make([]locationAvailabilityResponse, 0, len(renditionGraph.Availability.AvailableLocations)),
					SeekAssets:   defaultRenditionSeekAssets(),
					TimedActions: make([]renditionTimedActionResponse, 0),
				}
				for _, location := range renditionGraph.Availability.AvailableLocations {
					rendition.Availability = append(rendition.Availability, locationAvailabilityResponse{
						LocationID: location.ID, LibraryID: location.LibraryID, SourceID: location.SourceID,
						Source: catalogSourceResponse{ID: location.SourceID, Name: location.SourceName,
							Kind: location.SourceKind, Enabled: location.SourceEnabled},
						Available: location.Available, MissingAt: location.MissingAt,
					})
				}
				presentation.Renditions = append(presentation.Renditions, rendition)
			}
			edition.Presentations = append(edition.Presentations, presentation)
		}
		result.Editions = append(result.Editions, edition)
	}
	for _, alias := range graph.Aliases {
		result.Aliases = append(result.Aliases, sceneAliasResponse{Namespace: alias.Namespace, ExternalID: alias.ExternalID})
	}
	return result
}

func defaultRenditionSeekAssets() []renditionSeekAssetResponse {
	return toRenditionSeekAssetResponses(catalogread.SceneView{}.Rendition("").SeekAssets)
}

func toRenditionSeekAssetResponses(assets []storage.GeneratedAsset) []renditionSeekAssetResponse {
	result := make([]renditionSeekAssetResponse, 0, len(assets))
	for _, asset := range assets {
		item := renditionSeekAssetResponse{Type: asset.Type, Status: asset.Status, AssetID: asset.ID,
			GeneratorVersion: asset.GeneratorVersion}
		if asset.Status == string(storage.GeneratedAssetReady) {
			item.URL = generatedAssetContentURL(asset.LibraryID, asset.ID)
		}
		result = append(result, item)
	}
	return result
}
