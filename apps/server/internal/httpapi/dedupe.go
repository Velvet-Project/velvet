package httpapi

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type dedupeEvidenceResponse struct {
	ID               string                     `json:"id"`
	Kind             storage.DedupeEvidenceKind `json:"kind"`
	Algorithm        string                     `json:"algorithm"`
	AlgorithmVersion string                     `json:"algorithmVersion"`
	Score            float64                    `json:"score"`
	Observations     json.RawMessage            `json:"observations"`
	ObservedAt       time.Time                  `json:"observedAt"`
	CreatedAt        time.Time                  `json:"createdAt"`
}

type dedupeCandidateResponse struct {
	ID                    string                     `json:"id"`
	LibraryID             string                     `json:"libraryId"`
	LeftSceneID           string                     `json:"leftSceneId"`
	RightSceneID          string                     `json:"rightSceneId"`
	SuggestedRelationship storage.DedupeRelationship `json:"suggestedRelationship"`
	Score                 float64                    `json:"score"`
	EvidenceRevision      int64                      `json:"evidenceRevision"`
	ReviewStatus          storage.DedupeReviewStatus `json:"reviewStatus"`
	Classification        storage.DedupeRelationship `json:"classification,omitempty"`
	ReviewedRevision      int64                      `json:"reviewedRevision"`
	CreatedAt             time.Time                  `json:"createdAt"`
	UpdatedAt             time.Time                  `json:"updatedAt"`
	Evidence              []dedupeEvidenceResponse   `json:"evidence"`
}

type dedupeReviewRequest struct {
	Decision                 storage.DedupeDecision     `json:"decision"`
	Classification           storage.DedupeRelationship `json:"classification"`
	EvidenceRevision         int64                      `json:"evidenceRevision"`
	ExpectedReviewedRevision int64                      `json:"expectedReviewedRevision"`
	Reason                   string                     `json:"reason"`
}

type dedupeCandidateCursor struct {
	UpdatedUnixNano int64  `json:"updatedUnixNano"`
	ID              string `json:"id"`
}

type dedupeDecisionResponse struct {
	ID               string                     `json:"id"`
	CandidateID      string                     `json:"candidateId"`
	Decision         storage.DedupeDecision     `json:"decision"`
	Classification   storage.DedupeRelationship `json:"classification,omitempty"`
	Actor            string                     `json:"actor"`
	Reason           string                     `json:"reason"`
	EvidenceRevision int64                      `json:"evidenceRevision"`
	CreatedAt        time.Time                  `json:"createdAt"`
}

func (handler *Handler) discoverDedupeCandidates(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireDedupe(response, request, CommandManageCatalog, true)
	if !ok {
		return
	}
	discover := handler.dedupeDiscovery.Discover
	switch request.URL.Query().Get("contentType") {
	case "film":
		discover = handler.dedupeDiscovery.DiscoverFilms
	case "":
	default:
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "Choose film or omit contentType.")
		return
	}
	result, err := discover(request.Context(), request.PathValue("libraryId"), principal.Subject)
	if err != nil {
		handler.writeDedupeError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, result)
}

func (handler *Handler) listDedupeCandidates(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.requireDedupe(response, request, CommandReadCatalogScene, false); !ok {
		return
	}
	limit := 20
	if raw := strings.TrimSpace(request.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 20 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_dedupe_request", "The dedupe list parameters are not valid.")
			return
		}
		limit = parsed
	}
	params := storage.ListDedupeCandidatesParams{LibraryID: request.PathValue("libraryId"),
		Status: storage.DedupeReviewStatus(request.URL.Query().Get("status")), Limit: limit}
	if encoded := request.URL.Query().Get("cursor"); encoded != "" {
		var cursor dedupeCandidateCursor
		if err := decodeCursor(encoded, &cursor); err != nil || cursor.ID == "" || cursor.UpdatedUnixNano < 1 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_dedupe_request", "The dedupe list parameters are not valid.")
			return
		}
		params.AfterUpdatedUnixNano, params.AfterID, params.HasCursor = cursor.UpdatedUnixNano, cursor.ID, true
	}
	page, err := handler.dedupeStore.ListDedupeCandidatesPage(request.Context(), params)
	if err != nil {
		handler.writeDedupeError(response, request, err)
		return
	}
	items := make([]dedupeCandidateResponse, len(page.Items))
	for index, candidate := range page.Items {
		items[index] = toDedupeCandidateResponse(candidate)
	}
	var nextCursor any
	if page.HasMore && len(page.Items) > 0 {
		last := page.Items[len(page.Items)-1]
		nextCursor = encodeCursor(dedupeCandidateCursor{UpdatedUnixNano: last.UpdatedUnixNano, ID: last.ID})
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "nextCursor": nextCursor})
}

func (handler *Handler) getDedupeCandidate(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.requireDedupe(response, request, CommandReadCatalogScene, false); !ok {
		return
	}
	candidate, ok := handler.dedupeCandidateBelongsToLibrary(response, request)
	if !ok {
		return
	}
	writeJSON(response, http.StatusOK, toDedupeCandidateResponse(candidate))
}

func (handler *Handler) reviewDedupeCandidate(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireDedupe(response, request, CommandManageCatalog, false)
	if !ok {
		return
	}
	if _, ok := handler.dedupeCandidateBelongsToLibrary(response, request); !ok {
		return
	}
	var body dedupeReviewRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	candidate, decision, err := handler.dedupeStore.ReviewDedupeCandidate(request.Context(),
		request.PathValue("candidateId"), storage.ReviewDedupeCandidateParams{Decision: body.Decision,
			Classification: body.Classification, EvidenceRevision: body.EvidenceRevision,
			ExpectedReviewedRevision: body.ExpectedReviewedRevision, Actor: principal.Subject, Reason: body.Reason})
	if err != nil {
		handler.writeDedupeError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"candidate": toDedupeCandidateResponse(candidate),
		"decision": toDedupeDecisionResponse(decision)})
}

func (handler *Handler) listDedupeDecisions(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.requireDedupe(response, request, CommandReadCatalogScene, false); !ok {
		return
	}
	if _, ok := handler.dedupeCandidateBelongsToLibrary(response, request); !ok {
		return
	}
	events, err := handler.dedupeStore.ListDedupeDecisionEvents(request.Context(), request.PathValue("candidateId"), 200)
	if err != nil {
		handler.writeDedupeError(response, request, err)
		return
	}
	items := make([]dedupeDecisionResponse, len(events))
	for index, event := range events {
		items[index] = toDedupeDecisionResponse(event)
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *Handler) requireDedupe(response http.ResponseWriter, request *http.Request, command Command, discovery bool) (Principal, bool) {
	principal, err := handler.authorizePrincipal(request, command)
	if err != nil {
		writeAuthorizationError(response, request, err)
		return Principal{}, false
	}
	return principal, true
}

func (handler *Handler) dedupeCandidateBelongsToLibrary(response http.ResponseWriter, request *http.Request) (storage.DedupeCandidate, bool) {
	candidate, err := handler.dedupeStore.GetDedupeCandidate(request.Context(), request.PathValue("candidateId"))
	if err != nil {
		handler.writeDedupeError(response, request, err)
		return storage.DedupeCandidate{}, false
	}
	if candidate.LibraryID != request.PathValue("libraryId") {
		writeAPIError(response, request, http.StatusNotFound, "dedupe_candidate_not_found", "The dedupe candidate was not found.")
		return storage.DedupeCandidate{}, false
	}
	return candidate, true
}

func (handler *Handler) writeDedupeError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrDedupeCandidateNotFound):
		writeAPIError(response, request, http.StatusNotFound, "dedupe_candidate_not_found", "The dedupe candidate was not found.")
	case errors.Is(err, storage.ErrInvalidDedupeCandidate), errors.Is(err, storage.ErrInvalidDedupeDecision):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_dedupe_request", "The dedupe request is not valid.")
	case errors.Is(err, storage.ErrDedupeReviewConflict):
		writeAPIError(response, request, http.StatusConflict, "dedupe_review_conflict", "The evidence or review state changed. Reload the candidate before deciding.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The dedupe operation failed.")
	}
}

func toDedupeCandidateResponse(candidate storage.DedupeCandidate) dedupeCandidateResponse {
	evidence := make([]dedupeEvidenceResponse, len(candidate.Evidence))
	for index, item := range candidate.Evidence {
		evidence[index] = dedupeEvidenceResponse{ID: item.ID, Kind: item.Kind, Algorithm: item.Algorithm,
			AlgorithmVersion: item.AlgorithmVersion, Score: item.Score, Observations: item.ObservationsJSON,
			ObservedAt: item.ObservedAt, CreatedAt: item.CreatedAt}
	}
	return dedupeCandidateResponse{ID: candidate.ID, LibraryID: candidate.LibraryID,
		LeftSceneID: candidate.LeftSceneID, RightSceneID: candidate.RightSceneID,
		SuggestedRelationship: candidate.SuggestedRelationship, Score: candidate.Score,
		EvidenceRevision: candidate.EvidenceRevision, ReviewStatus: candidate.ReviewStatus,
		Classification: candidate.Classification, ReviewedRevision: candidate.ReviewedRevision,
		CreatedAt: candidate.CreatedAt, UpdatedAt: candidate.UpdatedAt, Evidence: evidence}
}

func toDedupeDecisionResponse(event storage.DedupeDecisionEvent) dedupeDecisionResponse {
	return dedupeDecisionResponse{ID: event.ID, CandidateID: event.CandidateID, Decision: event.Decision,
		Classification: event.Classification, Actor: event.Actor, Reason: event.Reason,
		EvidenceRevision: event.EvidenceRevision, CreatedAt: event.CreatedAt}
}
