package httpapi

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/stashimport"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const maxStashImportRequestBytes = 90 << 20
const maxStashConnectionRequestBytes = 32 << 10

var stashVersionPattern = regexp.MustCompile(`^v?[0-9][0-9A-Za-z.+-]{0,39}$`)

const stashConnectionPlanWriteTimeout = 125 * time.Second
const stashConnectionApplyWriteTimeout = 29 * time.Minute

type stashImportRequest struct {
	DeploymentKey  string            `json:"deploymentKey"`
	ArchiveBase64  string            `json:"archiveBase64"`
	SourceRemap    map[string]string `json:"sourceRemap"`
	PathRemap      map[string]string `json:"pathRemap"`
	ExpectedDigest string            `json:"expectedDigest"`
}

type stashConnectionRequest struct {
	Endpoint string `json:"endpoint"`
	APIKey   string `json:"apiKey"`
}

type stashConnectionPlanRequest struct {
	Endpoint      string            `json:"endpoint"`
	APIKey        string            `json:"apiKey"`
	DeploymentKey string            `json:"deploymentKey"`
	SourceRemap   map[string]string `json:"sourceRemap"`
	PathRemap     map[string]string `json:"pathRemap"`
}

type stashConnectionApplyRequest struct {
	stashConnectionPlanRequest
	ExpectedDigest string `json:"expectedDigest"`
}

func (handler *Handler) testStashConnection(response http.ResponseWriter, request *http.Request) {
	if !handler.requireStashConnectionService(response, request) {
		return
	}
	var body stashConnectionRequest
	if !decodeStashConnectionBody(response, request, &body) || strings.TrimSpace(body.Endpoint) == "" || strings.TrimSpace(body.APIKey) == "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The Stash connection request is not valid.")
		return
	}
	result, err := handler.stashImports.TestConnection(request.Context(), stashimport.ConnectionRequest{Endpoint: body.Endpoint, APIKey: body.APIKey})
	if err != nil {
		writeStashImportError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, result)
}

func (handler *Handler) planStashConnection(response http.ResponseWriter, request *http.Request) {
	if err := http.NewResponseController(response).SetWriteDeadline(time.Now().Add(stashConnectionPlanWriteTimeout)); err != nil {
		requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
		slog.Warn("extend Stash migration preview write deadline", "request_id", requestID, "error", err)
	}
	if !handler.requireStashConnectionService(response, request) {
		return
	}
	var body stashConnectionPlanRequest
	if !decodeStashConnectionBody(response, request, &body) || strings.TrimSpace(body.Endpoint) == "" ||
		strings.TrimSpace(body.APIKey) == "" || strings.TrimSpace(body.DeploymentKey) == "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The Stash connection preview request is not valid.")
		return
	}
	plan, err := handler.stashImports.PlanConnection(request.Context(), stashimport.ConnectionPlanRequest{
		LibraryID: request.PathValue("libraryId"), DeploymentKey: body.DeploymentKey, Endpoint: body.Endpoint,
		APIKey: body.APIKey, SourceRemap: body.SourceRemap, PathRemap: body.PathRemap})
	if err != nil {
		requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
		slog.Warn("Stash migration preview failed", "request_id", requestID, "error", err)
		writeStashImportError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, stashimport.SummarizeConnectionPlan(plan))
}

func (handler *Handler) applyStashConnection(response http.ResponseWriter, request *http.Request) {
	if err := http.NewResponseController(response).SetWriteDeadline(time.Now().Add(stashConnectionApplyWriteTimeout)); err != nil {
		requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
		slog.Warn("extend Stash migration apply write deadline", "request_id", requestID, "error", err)
	}
	if !handler.requireStashConnectionService(response, request) {
		return
	}
	var body stashConnectionApplyRequest
	if !decodeStashConnectionBody(response, request, &body) || strings.TrimSpace(body.Endpoint) == "" ||
		strings.TrimSpace(body.APIKey) == "" || strings.TrimSpace(body.DeploymentKey) == "" ||
		!validStashPreviewDigest(strings.TrimSpace(body.ExpectedDigest)) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The Stash migration request is not valid.")
		return
	}
	result, err := handler.stashImports.ImportConnection(request.Context(), stashimport.ConnectionApplyRequest{
		ConnectionPlanRequest: stashimport.ConnectionPlanRequest{LibraryID: request.PathValue("libraryId"),
			DeploymentKey: body.DeploymentKey, Endpoint: body.Endpoint, APIKey: body.APIKey,
			SourceRemap: body.SourceRemap, PathRemap: body.PathRemap}, ExpectedDigest: body.ExpectedDigest})
	if err != nil {
		writeStashImportError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, result)
}

func validStashPreviewDigest(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(decoded) == 32 && value == strings.ToLower(value)
}

func (handler *Handler) requireStashConnectionService(response http.ResponseWriter, request *http.Request) bool {
	if _, authorized := handler.requireAuthorization(response, request, CommandManageCatalog); !authorized {
		return false
	}
	return true
}

func decodeStashConnectionBody(response http.ResponseWriter, request *http.Request, destination any) bool {
	request.Body = http.MaxBytesReader(response, request.Body, maxStashConnectionRequestBytes)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	return decoder.Decode(destination) == nil
}

func (handler *Handler) planStashImport(response http.ResponseWriter, request *http.Request) {
	parsed, ok := handler.decodeStashImportRequest(response, request)
	if !ok {
		return
	}
	plan, err := handler.stashImports.Plan(request.Context(), parsed)
	if err != nil {
		writeStashImportError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, plan)
}

func (handler *Handler) applyStashImport(response http.ResponseWriter, request *http.Request) {
	parsed, ok := handler.decodeStashImportRequest(response, request)
	if !ok {
		return
	}
	if !validStashPreviewDigest(strings.TrimSpace(parsed.ExpectedDigest)) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request",
			"Preview this Stash archive before importing it.")
		return
	}
	result, err := handler.stashImports.Import(request.Context(), parsed)
	if err != nil {
		writeStashImportError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, result)
}

func (handler *Handler) decodeStashImportRequest(response http.ResponseWriter, request *http.Request) (stashimport.Request, bool) {
	if _, authorized := handler.requireAuthorization(response, request, CommandManageCatalog); !authorized {
		return stashimport.Request{}, false
	}
	extendLargeUploadDeadlines(response, request)
	request.Body = http.MaxBytesReader(response, request.Body, maxStashImportRequestBytes)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	var body stashImportRequest
	if err := decoder.Decode(&body); err != nil || strings.TrimSpace(body.DeploymentKey) == "" || strings.TrimSpace(body.ArchiveBase64) == "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The Stash import request is not valid.")
		return stashimport.Request{}, false
	}
	archive, err := base64.StdEncoding.DecodeString(body.ArchiveBase64)
	if err != nil || len(archive) > 64<<20 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The Stash export archive is invalid or too large.")
		return stashimport.Request{}, false
	}
	return stashimport.Request{LibraryID: request.PathValue("libraryId"), DeploymentKey: body.DeploymentKey,
		Archive: archive, SourceRemap: body.SourceRemap, PathRemap: body.PathRemap,
		ExpectedDigest: body.ExpectedDigest}, true
}

func acceptedStashVersions() string {
	versions := stashimport.SupportedVersions()
	return strings.Join(versions[:len(versions)-1], ", ") + " or " + versions[len(versions)-1]
}

// unsupportedStashVersionMessage repeats the version only when it looks like one: it comes from
// the other server or from the archive.
func unsupportedStashVersionMessage(found string) string {
	message := "Velvet can import from Stash " + acceptedStashVersions() + "."
	if stashVersionPattern.MatchString(found) {
		message += " This Stash is " + found + "."
	}
	return message
}

func writeStashImportError(response http.ResponseWriter, request *http.Request, err error) {
	var unsupported *stashimport.UnsupportedVersionError
	switch {
	case errors.Is(err, stashimport.ErrStashImportTooLarge):
		writeAPIError(response, request, http.StatusBadRequest, "stash_import_too_large",
			"This Stash catalog exceeds the connected import size limit. Use a smaller source or an export archive.")
	case errors.Is(err, stashimport.ErrStashAuthentication):
		writeAPIError(response, request, http.StatusBadGateway, "stash_authentication_failed",
			"Stash rejected this API key. Use the API key from Stash Settings.")
	case errors.Is(err, stashimport.ErrStashUnavailable):
		writeAPIError(response, request, http.StatusBadGateway, "stash_unavailable",
			"Velvet could not reach Stash at this URL. Check the address and network access.")
	case errors.Is(err, stashimport.ErrStashSchema):
		writeAPIError(response, request, http.StatusBadGateway, "stash_api_incompatible",
			"Stash responded, but its API is not compatible with this migration.")
	case errors.Is(err, stashimport.ErrStashConnection):
		writeAPIError(response, request, http.StatusBadGateway, "stash_connection_failed",
			"Velvet could not read the Stash API. Check the URL, API key, and Stash version.")
	case errors.As(err, &unsupported):
		writeAPIError(response, request, http.StatusBadRequest, "unsupported_stash_version", unsupportedStashVersionMessage(unsupported.Found))
	case errors.Is(err, stashimport.ErrInvalidExport), errors.Is(err, stashimport.ErrUnsupportedVersion):
		writeAPIError(response, request, http.StatusBadRequest, "unsupported_stash_version",
			"Velvet could not read this Stash export. It needs Stash's JSON export as a ZIP, with a velvet-manifest.json, from Stash "+acceptedStashVersions()+".")
	case errors.Is(err, stashimport.ErrStashPreviewChanged):
		writeAPIError(response, request, http.StatusConflict, "stash_preview_changed",
			"Stash changed after this preview. Preview the migration again before importing.")
	case errors.Is(err, storage.ErrPortableCatalogPartlyPresent):
		writeAPIError(response, request, http.StatusConflict, "stash_already_imported",
			"Part of this was imported from Stash before, and a later import can't add to it. Nothing was changed.")
	case errors.Is(err, stashimport.ErrVerificationPending):
		writeAPIError(response, request, http.StatusConflict, "stash_verification_pending",
			"Velvet is still verifying discovered files. Preview the migration again after scanning progresses.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "stash_import_failed",
			"The Stash import could not be completed.")
	}
}
