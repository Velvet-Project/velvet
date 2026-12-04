package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type extensionProposalResponse struct {
	ID             string     `json:"id"`
	ExtensionID    string     `json:"extensionId"`
	LibraryID      string     `json:"libraryId"`
	TargetKind     string     `json:"targetKind"`
	TargetID       string     `json:"targetId"`
	EntityID       string     `json:"entityId"`
	DetectionID    string     `json:"detectionId"`
	EvidenceDigest string     `json:"evidenceDigest"`
	Confidence     float64    `json:"confidence"`
	Separation     float64    `json:"separation"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"createdAt"`
	UpdatedAt      time.Time  `json:"updatedAt"`
	ReviewedAt     *time.Time `json:"reviewedAt"`
}

type providerPortraitCandidateResponse struct {
	LibraryID      string `json:"libraryId"`
	ImageID        string `json:"imageId"`
	PerformerID    string `json:"performerId"`
	ProviderID     string `json:"providerId"`
	ProviderName   string `json:"providerName"`
	EvidenceDigest string `json:"evidenceDigest"`
	ImageURL       string `json:"imageUrl"`
	// Namespace and ExternalID are the provider record the image came from.
	Namespace  string `json:"namespace,omitempty"`
	ExternalID string `json:"externalId,omitempty"`
}

type extensionProposalPaginator interface {
	ListExtensionRelationshipProposalPage(context.Context, string, string, string, string, int) ([]storage.ExtensionRelationshipProposal, string, error)
}

type providerPortraitPaginator interface {
	ListProviderPortraitCandidatePage(context.Context, string, string, int) ([]storage.ProviderPortraitCandidate, string, error)
}

type performerPortraitPaginator interface {
	ListProviderPortraitCandidatePageForPerformer(context.Context, string, string, string, int) ([]storage.ProviderPortraitCandidate, string, error)
}

func (handler *Handler) listProviderPortraitCandidates(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.requireAuthorization(response, request, CommandAdmin); !ok {
		return
	}
	cursor := strings.TrimSpace(request.URL.Query().Get("cursor"))
	if len(cursor) > 1024 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_cursor", "The portrait cursor is invalid.")
		return
	}
	const limit = 100
	performerID := strings.TrimSpace(request.URL.Query().Get("performerId"))
	items := []storage.ProviderPortraitCandidate{}
	nextCursor := ""
	var err error
	if performerID != "" {
		paginator, ok := handler.extensionProposals.(performerPortraitPaginator)
		if !ok {
			err = storage.ErrMetadataClaimInvalid
		} else {
			items, nextCursor, err = paginator.ListProviderPortraitCandidatePageForPerformer(request.Context(),
				request.PathValue("libraryId"), performerID, cursor, limit)
		}
	} else if paginator, ok := handler.extensionProposals.(providerPortraitPaginator); ok {
		items, nextCursor, err = paginator.ListProviderPortraitCandidatePage(request.Context(), request.PathValue("libraryId"), cursor, limit)
	} else if cursor == "" {
		items, err = handler.extensionProposals.ListProviderPortraitCandidates(request.Context(), request.PathValue("libraryId"), limit)
	} else {
		err = storage.ErrMetadataClaimInvalid
	}
	if err != nil {
		writeExtensionProposalError(response, request, err)
		return
	}
	result := make([]providerPortraitCandidateResponse, 0, len(items))
	for _, item := range items {
		result = append(result, providerPortraitCandidateResponse{LibraryID: item.LibraryID, ImageID: item.ImageID,
			PerformerID: item.PerformerID, ProviderID: item.ProviderID, ProviderName: item.ProviderName,
			EvidenceDigest: item.EvidenceDigest, ImageURL: "/api/v1/libraries/" + item.LibraryID + "/images/" + item.ImageID + "/original",
			Namespace: item.Namespace, ExternalID: item.ExternalID})
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": result, "nextCursor": nextCursor})
}

func (handler *Handler) listExtensionRelationshipProposals(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.requireAuthorization(response, request, CommandAdmin); !ok {
		return
	}
	limit := 50
	if raw := strings.TrimSpace(request.URL.Query().Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 200 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The proposal limit must be between 1 and 200.")
			return
		}
		limit = value
	}
	cursor := strings.TrimSpace(request.URL.Query().Get("cursor"))
	if len(cursor) > 1024 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_cursor", "The proposal cursor is invalid.")
		return
	}
	items := []storage.ExtensionRelationshipProposal{}
	nextCursor := ""
	var err error
	if paginator, ok := handler.extensionProposals.(extensionProposalPaginator); ok {
		items, nextCursor, err = paginator.ListExtensionRelationshipProposalPage(request.Context(),
			request.PathValue("libraryId"), legacyAwareID(request.URL.Query().Get("extensionId")),
			strings.TrimSpace(request.URL.Query().Get("status")), cursor, limit)
	} else if cursor == "" {
		items, err = handler.extensionProposals.ListExtensionRelationshipProposals(request.Context(),
			request.PathValue("libraryId"), legacyAwareID(request.URL.Query().Get("extensionId")),
			strings.TrimSpace(request.URL.Query().Get("status")), limit)
	} else {
		err = storage.ErrInvalidJob
	}
	if err != nil {
		writeExtensionProposalError(response, request, err)
		return
	}
	result := make([]extensionProposalResponse, 0, len(items))
	for _, item := range items {
		result = append(result, toExtensionProposalResponse(item))
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": result, "nextCursor": nextCursor})
}

func (handler *Handler) reviewExtensionRelationshipProposal(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandAdmin)
	if !ok {
		return
	}
	var input struct {
		Decision string `json:"decision"`
	}
	if decodeJSONBody(response, request, &input) != nil || (input.Decision != "confirmed" && input.Decision != "rejected") {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "Decision must be confirmed or rejected.")
		return
	}
	digest := sha256.Sum256([]byte(principal.Subject))
	actor := hex.EncodeToString(digest[:])
	item, err := handler.extensionProposals.ReviewExtensionRelationshipProposal(request.Context(),
		request.PathValue("libraryId"), request.PathValue("proposalId"), input.Decision, actor)
	if err != nil {
		writeExtensionProposalError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toExtensionProposalResponse(item))
}

func toExtensionProposalResponse(item storage.ExtensionRelationshipProposal) extensionProposalResponse {
	return extensionProposalResponse{ID: item.ID, ExtensionID: item.ExtensionID, LibraryID: item.LibraryID,
		TargetKind: item.TargetKind, TargetID: item.TargetID, EntityID: item.EntityID, DetectionID: item.DetectionID,
		EvidenceDigest: item.EvidenceDigest, Confidence: item.Confidence, Separation: item.Separation,
		Status: item.Status, CreatedAt: item.CreatedAt, UpdatedAt: item.UpdatedAt, ReviewedAt: item.ReviewedAt}
}

func writeExtensionProposalError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrInvalidJob):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The extension proposal request is not valid.")
	case errors.Is(err, storage.ErrJobNotFound):
		writeAPIError(response, request, http.StatusNotFound, "not_found", "The extension proposal was not found.")
	case errors.Is(err, storage.ErrJobConflict):
		writeAPIError(response, request, http.StatusConflict, "conflict", "The extension proposal has already been reviewed differently.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The extension proposal operation failed.")
	}
}
