package httpapi

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// The possible-same-performer list, administrator only.

type performerProposalProviderID struct {
	Namespace   string `json:"namespace"`
	ExternalID  string `json:"externalId"`
	RetiredInto string `json:"retiredInto,omitempty"`
	URL         string `json:"url,omitempty"`
}

type performerProposalPerformer struct {
	ID             string                        `json:"id"`
	Name           string                        `json:"name"`
	Missing        bool                          `json:"missing"`
	Aliases        []string                      `json:"aliases"`
	ArtworkURL     string                        `json:"artworkUrl,omitempty"`
	Country        string                        `json:"country,omitempty"`
	BirthDate      string                        `json:"birthDate,omitempty"`
	Disambiguation string                        `json:"disambiguation,omitempty"`
	SceneCount     int64                         `json:"sceneCount"`
	ProviderIDs    []performerProposalProviderID `json:"providerIds"`
	// Profile and ProviderProfiles are what the review queue compares.
	Profile          performerProposalProfile           `json:"profile"`
	ProviderProfiles []performerProposalProviderProfile `json:"providerProfiles"`
}

type performerProposalProfile struct {
	Name            string   `json:"name,omitempty"`
	Disambiguation  string   `json:"disambiguation,omitempty"`
	Country         string   `json:"country,omitempty"`
	BirthDate       string   `json:"birthDate,omitempty"`
	Gender          string   `json:"gender,omitempty"`
	HeightCm        int      `json:"heightCm,omitempty"`
	HairColor       string   `json:"hairColor,omitempty"`
	EyeColor        string   `json:"eyeColor,omitempty"`
	Measurements    string   `json:"measurements,omitempty"`
	CareerStartYear int      `json:"careerStartYear,omitempty"`
	CareerEndYear   int      `json:"careerEndYear,omitempty"`
	AKACount        int      `json:"akaCount"`
	Links           []string `json:"links"`
	Studios         []string `json:"studios"`
	SceneCount      *int     `json:"sceneCount,omitempty"`
}

type performerProposalProviderProfile struct {
	Namespace  string                   `json:"namespace"`
	ExternalID string                   `json:"externalId"`
	URL        string                   `json:"url,omitempty"`
	Profile    performerProposalProfile `json:"profile"`
}

type performerProposalScene struct {
	ID      string                         `json:"id"`
	Title   string                         `json:"title"`
	Studio  string                         `json:"studio,omitempty"`
	Credits []performerProposalSceneCredit `json:"credits"`
}

type performerProposalSceneCredit struct {
	Provider    string `json:"provider"`
	Namespace   string `json:"namespace"`
	ExternalID  string `json:"externalId"`
	Name        string `json:"name,omitempty"`
	PerformerID string `json:"performerId,omitempty"`
}

func toPerformerProposalProfile(profile storage.PerformerProposalProfile) performerProposalProfile {
	response := performerProposalProfile{Name: profile.Name, Disambiguation: profile.Disambiguation, Country: profile.Country,
		BirthDate: profile.BirthDate, Gender: profile.Gender, HeightCm: profile.HeightCm, HairColor: profile.HairColor,
		EyeColor: profile.EyeColor, Measurements: profile.Measurements, CareerStartYear: profile.CareerStartYear,
		CareerEndYear: profile.CareerEndYear, AKACount: profile.AKACount, Links: profile.Links, Studios: profile.Studios}
	if response.Links == nil {
		response.Links = []string{}
	}
	if response.Studios == nil {
		response.Studios = []string{}
	}
	if profile.HasSceneCount {
		count := profile.SceneCount
		response.SceneCount = &count
	}
	return response
}

type performerProposalStashDBPerson struct {
	ExternalID string `json:"externalId"`
	URL        string `json:"url"`
}

type performerProposalResponse struct {
	ID              string                                    `json:"id"`
	Kind            string                                    `json:"kind"`
	Reason          string                                    `json:"reason"`
	Status          string                                    `json:"status"`
	SceneID         string                                    `json:"sceneId,omitempty"`
	NameKeys        []string                                  `json:"nameKeys"`
	Corroborations  []string                                  `json:"corroborations"`
	Contradictions  []string                                  `json:"contradictions"`
	StashDBPeople   []performerProposalStashDBPerson          `json:"stashdbPeople"`
	Mergeable       bool                                      `json:"mergeable"`
	ObservedAt      time.Time                                 `json:"observedAt"`
	Performers      []performerProposalPerformer              `json:"performers"`
	ProviderIDMoves []storage.PerformerProposalProviderIDMove `json:"providerIdMoves,omitempty"`
	// StaysFingerprint is set on a pending provider ID move card whose every ID stays: Match
	// Review sends it back with "Seen".
	StaysFingerprint string                   `json:"staysFingerprint,omitempty"`
	Scenes           []performerProposalScene `json:"scenes"`
}

// The proposal can be owned by another provider. Resolve the StashDB connection
// from the library's configuration, including its imported endpoint namespace.
func performerProposalStashDBProvider(providers []storage.MetadataProvider) storage.MetadataProvider {
	var stashDB storage.MetadataProvider
	for _, provider := range providers {
		if !provider.Capabilities().RecordPages {
			continue
		}
		if provider.Key == "stashdb" {
			stashDB = provider
			break
		}
		namespace := storage.StashBoxEndpointNamespace(provider.Endpoint, string(storage.CatalogEntityPerformer))
		if stashDB.ID == "" && storage.IsStashDBNamespace(namespace) {
			stashDB = provider
		}
	}
	return performerProposalPageProvider(stashDB)
}

// performerProposalPageProvider is the provider with an endpoint its record pages can be linked
// from, or none.
func performerProposalPageProvider(provider storage.MetadataProvider) storage.MetadataProvider {
	endpoint, err := url.Parse(strings.TrimSpace(provider.Endpoint))
	if err != nil || endpoint.User != nil || endpoint.Host == "" ||
		(endpoint.Scheme != "https" && endpoint.Scheme != "http") {
		return storage.MetadataProvider{}
	}
	// Keep the path, so a stash-box mounted under a prefix links there; RecordPageURL drops the
	// GraphQL suffix and trailing slash. A query or fragment never belongs in a
	// record page link.
	endpoint.RawQuery, endpoint.Fragment = "", ""
	provider.Endpoint = endpoint.String()
	return provider
}

// performerProposalPages links a provider ID to its provider's page: StashDB's IDs to the
// library's StashDB, another provider's to the provider with record pages whose key or endpoint
// names the ID's provider.
type performerProposalPages struct {
	stashDB storage.MetadataProvider
	others  map[string]storage.MetadataProvider
}

func newPerformerProposalPages(providers []storage.MetadataProvider) performerProposalPages {
	pages := performerProposalPages{stashDB: performerProposalStashDBProvider(providers),
		others: map[string]storage.MetadataProvider{}}
	for _, provider := range providers {
		if !provider.Capabilities().RecordPages {
			continue
		}
		linked := performerProposalPageProvider(provider)
		if linked.Endpoint == "" {
			continue
		}
		for _, namespace := range []string{provider.Key,
			storage.StashBoxEndpointNamespace(provider.Endpoint, string(storage.CatalogEntityPerformer))} {
			key := storage.PerformerIDProvider(strings.TrimSpace(namespace))
			if _, seen := pages.others[key]; key != "" && key != "stashdb" && !seen {
				pages.others[key] = linked
			}
		}
	}
	return pages
}

func (pages performerProposalPages) url(namespace, externalID string) string {
	if page := storage.TMDBPersonURL(namespace, externalID); page != "" {
		return page
	}
	if storage.IsStashDBNamespace(namespace) {
		return pages.stashDB.RecordPageURL(string(storage.CatalogEntityPerformer), externalID)
	}
	provider, ok := pages.others[storage.PerformerIDProvider(strings.TrimSpace(namespace))]
	if !ok {
		return ""
	}
	return provider.RecordPageURL(string(storage.CatalogEntityPerformer), externalID)
}

func toPerformerProposalResponse(item storage.PerformerIdentityProposal, pages performerProposalPages) performerProposalResponse {
	stashDB := pages.stashDB
	response := performerProposalResponse{ID: item.ID, Kind: item.Kind, Reason: item.Reason, Status: item.Status,
		SceneID: item.SceneID, NameKeys: item.NameKeys, Corroborations: item.Corroborations,
		Contradictions: item.Contradictions, StashDBPeople: []performerProposalStashDBPerson{}, Mergeable: item.Mergeable,
		ObservedAt: item.ObservedAt, Performers: []performerProposalPerformer{}, ProviderIDMoves: item.ProviderIDMoves,
		StaysFingerprint: item.StaysFingerprint}
	for _, id := range item.StashDBPeople {
		response.StashDBPeople = append(response.StashDBPeople, performerProposalStashDBPerson{ExternalID: id, URL: stashDB.RecordPageURL(string(storage.CatalogEntityPerformer), id)})
	}
	for _, side := range item.Performers {
		performer := performerProposalPerformer{ID: side.Entity.ID, Name: side.Entity.Name, Missing: side.Missing,
			Aliases: side.Aliases, Country: side.Country, BirthDate: side.BirthDate, Disambiguation: side.Disambiguation,
			SceneCount: side.Entity.SceneCount, ProviderIDs: []performerProposalProviderID{},
			Profile: toPerformerProposalProfile(side.Profile), ProviderProfiles: []performerProposalProviderProfile{}}
		if !side.Missing {
			performer.ArtworkURL = toCatalogEntityResponse(side.Entity).ArtworkURL
		}
		for _, alias := range side.ProviderIDs {
			id := performerProposalProviderID{Namespace: alias.Namespace, ExternalID: alias.ExternalID, RetiredInto: alias.RetiredInto}
			id.URL = pages.url(alias.Namespace, alias.ExternalID)
			performer.ProviderIDs = append(performer.ProviderIDs, id)
		}
		for _, profile := range side.ProviderProfiles {
			performer.ProviderProfiles = append(performer.ProviderProfiles, performerProposalProviderProfile{
				Namespace: profile.Namespace, ExternalID: profile.ExternalID, URL: pages.url(profile.Namespace, profile.ExternalID),
				Profile: toPerformerProposalProfile(profile.Profile)})
		}
		response.Performers = append(response.Performers, performer)
	}
	response.Scenes = []performerProposalScene{}
	for _, scene := range item.Scenes {
		shown := performerProposalScene{ID: scene.ID, Title: scene.Title, Studio: scene.Studio,
			Credits: []performerProposalSceneCredit{}}
		for _, credit := range scene.Credits {
			shown.Credits = append(shown.Credits, performerProposalSceneCredit{Provider: credit.Provider,
				Namespace: credit.Namespace, ExternalID: credit.ExternalID, Name: credit.Name, PerformerID: credit.PerformerID})
		}
		response.Scenes = append(response.Scenes, shown)
	}
	return response
}

func (handler *Handler) listPerformerProposals(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	query := request.URL.Query()
	limit := 20
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The request is not valid.")
			return
		}
		limit = parsed
	}
	// reasons includes several reasons (comma-separated); reason, one.
	reasons := []string{}
	for _, reason := range strings.Split(query.Get("reasons"), ",") {
		if reason = strings.TrimSpace(reason); reason != "" {
			reasons = append(reasons, reason)
		}
	}
	page, err := handler.catalogEntities.ListPerformerIdentityProposals(request.Context(), storage.PerformerProposalParams{
		LibraryID: request.PathValue("libraryId"), Status: strings.TrimSpace(query.Get("status")),
		Reason: strings.TrimSpace(query.Get("reason")), Reasons: reasons, Cursor: strings.TrimSpace(query.Get("cursor")),
		Limit: limit})
	switch {
	case errors.Is(err, storage.ErrPerformerProposalInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The request is not valid.")
		return
	case errors.Is(err, storage.ErrLibraryNotFound):
		writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
		return
	case err != nil:
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	var pages performerProposalPages
	if len(page.Items) > 0 && handler.metadataStore != nil {
		providers, err := handler.metadataStore.ListMetadataProviders(request.Context(), request.PathValue("libraryId"))
		if err != nil {
			handler.writeCatalogEntityError(response, request, err)
			return
		}
		pages = newPerformerProposalPages(providers)
	}
	items := make([]performerProposalResponse, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, toPerformerProposalResponse(item, pages))
	}
	body := map[string]any{"items": items, "total": page.Total}
	if page.NextCursor != "" {
		body["nextCursor"] = page.NextCursor
	}
	writeJSON(response, http.StatusOK, body)
}

func (handler *Handler) countPerformerProposals(response http.ResponseWriter, request *http.Request) {
	if !handler.requireCatalog(response, request, CommandManageCatalog) {
		return
	}
	count, err := handler.catalogEntities.CountPerformerIdentityProposals(request.Context(), request.PathValue("libraryId"))
	if err != nil {
		handler.writeCatalogEntityError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"pending": count})
}

type performerProposalDecisionRequest struct {
	Decision string `json:"decision"`
	// What Match Review showed of a move_id card (optional): its destination and provider IDs.
	ExpectedDestinationID *string                        `json:"expectedDestinationId"`
	ExpectedProviderIDs   *[]performerProposalExpectedID `json:"expectedProviderIds"`
}

type performerProposalExpectedID struct {
	Namespace  string `json:"namespace"`
	ExternalID string `json:"externalId"`
}

// shown is the request's expectation of a move_id card, or nil when it sends none. An empty or
// over-long value is not valid.
func (body performerProposalDecisionRequest) shown() (*storage.PerformerProposalShown, bool) {
	if body.ExpectedDestinationID == nil && body.ExpectedProviderIDs == nil {
		return nil, true
	}
	shown := &storage.PerformerProposalShown{}
	if body.ExpectedDestinationID != nil {
		shown.DestinationID = strings.TrimSpace(*body.ExpectedDestinationID)
		if shown.DestinationID == "" || len(shown.DestinationID) > 64 {
			return nil, false
		}
	}
	if body.ExpectedProviderIDs != nil {
		if len(*body.ExpectedProviderIDs) > 100 {
			return nil, false
		}
		shown.ProviderIDs = []storage.PerformerProposalProviderID{}
		for _, id := range *body.ExpectedProviderIDs {
			if id.Namespace == "" || id.ExternalID == "" || len(id.Namespace) > 120 || len(id.ExternalID) > 191 {
				return nil, false
			}
			shown.ProviderIDs = append(shown.ProviderIDs, storage.PerformerProposalProviderID{Namespace: id.Namespace,
				ExternalID: id.ExternalID})
		}
	}
	return shown, true
}

func (handler *Handler) decidePerformerProposal(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	var body performerProposalDecisionRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	shown, valid := body.shown()
	if !valid {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The request body is not valid.")
		return
	}
	actor := principal.Subject
	if actor == "" {
		actor = "administrator"
	}
	err := handler.catalogEntities.DecidePerformerIdentityProposalAsShown(request.Context(), request.PathValue("libraryId"),
		request.PathValue("proposalId"), body.Decision, actor, shown)
	switch {
	case err == nil:
		response.WriteHeader(http.StatusNoContent)
	case errors.Is(err, storage.ErrMetadataMatchNotFound):
		writeAPIError(response, request, http.StatusNotFound, "performer_proposal_not_found", "The proposal was not found.")
	case errors.Is(err, storage.ErrMetadataClaimInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The decision is not valid for this proposal.")
	case errors.Is(err, storage.ErrMetadataMatchStale):
		writeAPIError(response, request, http.StatusConflict, "metadata_match_stale",
			"The provider ID or its evidence changed. A new check was queued; review the updated proposal when it appears.")
	default:
		handler.writeCatalogEntityError(response, request, err)
	}
}

type performerProposalSeenRequest struct {
	Fingerprint string `json:"fingerprint"`
}

// markPerformerProposalSeen records "Seen" on a stays card: an acknowledgment only,
// which keeps the card out of the pending list while the evidence it showed is unchanged.
func (handler *Handler) markPerformerProposalSeen(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandManageCatalog)
	if !ok {
		return
	}
	var body performerProposalSeenRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	actor := principal.Subject
	if actor == "" {
		actor = "administrator"
	}
	err := handler.catalogEntities.MarkPerformerStaysCardSeen(request.Context(), request.PathValue("libraryId"),
		request.PathValue("proposalId"), body.Fingerprint, actor)
	switch {
	case err == nil:
		response.WriteHeader(http.StatusNoContent)
	case errors.Is(err, storage.ErrPerformerStaysSeenInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The request body is not valid.")
	case errors.Is(err, storage.ErrMetadataMatchNotFound):
		writeAPIError(response, request, http.StatusNotFound, "performer_proposal_not_found", "The proposal was not found.")
	case errors.Is(err, storage.ErrMetadataMatchStale):
		writeAPIError(response, request, http.StatusConflict, "metadata_match_stale",
			"The card changed since it was shown. Review it again.")
	default:
		handler.writeCatalogEntityError(response, request, err)
	}
}
