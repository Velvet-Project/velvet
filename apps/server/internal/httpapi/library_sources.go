package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const maxJSONBodyBytes = 1 << 20

// defaultRetryAfterSeconds is the Retry-After of a 429 that names no delay.
const defaultRetryAfterSeconds = "5"

type librarySourceResponse struct {
	Organization *storage.SourceOrganization `json:"organization,omitempty"`
	ContentType  string                      `json:"contentType"`
	ID           string                      `json:"id"`
	LibraryID    string                      `json:"libraryId"`
	Name         string                      `json:"name"`
	Kind         storage.LibrarySourceKind   `json:"kind"`
	Locator      string                      `json:"locator"`
	Enabled      bool                        `json:"enabled"`
	Writable     bool                        `json:"writable"`
	VRLibrary    bool                        `json:"vrLibrary"`
	CreatedAt    time.Time                   `json:"createdAt"`
	UpdatedAt    time.Time                   `json:"updatedAt"`
	// DisabledReason says why Velvet disabled the source itself
	// (unresolved_locator), when it did.
	DisabledReason string `json:"disabledReason,omitempty"`
}

type createLibrarySourceRequest struct {
	Organization *storage.SourceOrganization `json:"organization,omitempty"`
	ContentType  *string                     `json:"contentType"`
	Name         string                      `json:"name"`
	Kind         storage.LibrarySourceKind   `json:"kind"`
	Locator      string                      `json:"locator"`
	Enabled      bool                        `json:"enabled"`
	Writable     bool                        `json:"writable"`
	VRLibrary    bool                        `json:"vrLibrary"`
}

type updateLibrarySourceRequest struct {
	Organization *storage.SourceOrganization `json:"organization,omitempty"`
	ContentType  *string                     `json:"contentType"`
	Name         *string                     `json:"name"`
	Kind         *storage.LibrarySourceKind  `json:"kind"`
	Locator      *string                     `json:"locator"`
	Enabled      *bool                       `json:"enabled"`
	Writable     *bool                       `json:"writable"`
	VRLibrary    *bool                       `json:"vrLibrary"`
}

// Omission lets storage default new locations to mixed and preserve existing
// settings atomically on update. An explicitly empty type is invalid.
func locationContentType(response http.ResponseWriter, request *http.Request, input *string) (string, bool) {
	if input == nil {
		return "", true
	}
	if *input == "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The location content type is not valid.")
		return "", false
	}
	return *input, true
}

func (handler *Handler) createLibrarySource(response http.ResponseWriter, request *http.Request) {
	handler.createLibrarySourceForLibrary(response, request, storage.DefaultLibraryID)
}

func (handler *Handler) createLibrarySourceForLibrary(response http.ResponseWriter, request *http.Request, libraryID string) {

	var input createLibrarySourceRequest
	if err := decodeJSONBody(response, request, &input); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The request body is not valid.")
		return
	}
	contentType, ok := locationContentType(response, request, input.ContentType)
	if !ok {
		return
	}
	source, err := handler.librarySources.CreateLibrarySource(request.Context(), storage.CreateLibrarySourceParams{
		LibraryID: libraryID, Name: input.Name, Kind: input.Kind, Locator: input.Locator, Enabled: input.Enabled, Writable: input.Writable,
		VRLibrary: input.VRLibrary, ContentType: contentType, Organization: input.Organization,
	})
	if errors.Is(err, storage.ErrLibraryNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
		return
	}
	if errors.Is(err, storage.ErrInvalidLibrarySource) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The library source is not valid.")
		return
	}
	if errors.Is(err, storage.ErrLibrarySourceConflict) {
		writeAPIError(response, request, http.StatusConflict, "library_source_conflict", "A library source with that name or location already exists.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The library source could not be created.")
		return
	}
	writeJSON(response, http.StatusCreated, toLibrarySourceResponse(source))
}

func (handler *Handler) listLibrarySources(response http.ResponseWriter, request *http.Request) {
	handler.listLibrarySourcesForLibrary(response, request, "")
}

func (handler *Handler) listLibrarySourcesForLibrary(response http.ResponseWriter, request *http.Request, libraryID string) {
	var sources []storage.LibrarySource
	var err error
	if libraryID == "" {
		sources, err = handler.librarySources.ListLibrarySources(request.Context())
	} else {
		sources, err = handler.librarySources.ListLibrarySourcesByLibrary(request.Context(), libraryID)
	}
	if errors.Is(err, storage.ErrLibraryNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Library sources could not be listed.")
		return
	}
	items := make([]librarySourceResponse, 0, len(sources))
	for _, source := range sources {
		if source.SystemManaged {
			continue
		}
		items = append(items, toLibrarySourceResponse(source))
	}
	writeJSON(response, http.StatusOK, struct {
		Items      []librarySourceResponse `json:"items"`
		NextCursor *string                 `json:"nextCursor"`
	}{Items: items})
}

func (handler *Handler) getLibrarySource(response http.ResponseWriter, request *http.Request) {
	source, err := handler.librarySources.GetLibrarySource(request.Context(), request.PathValue("id"))
	if err == nil && source.SystemManaged {
		err = storage.ErrLibrarySourceNotFound
	}
	if err != nil {
		writeLibrarySourceOperationError(response, request, err, "retrieved")
		return
	}
	writeJSON(response, http.StatusOK, toLibrarySourceResponse(source))
}

func (handler *Handler) updateLibrarySource(response http.ResponseWriter, request *http.Request) {
	source, err := handler.librarySources.GetLibrarySource(request.Context(), request.PathValue("id"))
	if err != nil {
		writeLibrarySourceOperationError(response, request, err, "updated")
		return
	}
	if source.SystemManaged {
		writeLibrarySourceOperationError(response, request, storage.ErrLibrarySourceManaged, "updated")
		return
	}
	var input updateLibrarySourceRequest
	if err := decodeJSONBody(response, request, &input); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The request body is not valid.")
		return
	}
	if input.Name == nil && input.Kind == nil && input.Locator == nil && input.Enabled == nil && input.Writable == nil &&
		input.VRLibrary == nil && input.ContentType == nil && input.Organization == nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "At least one library source field must be provided.")
		return
	}
	wasEnabled, previousLocator := source.Enabled, source.Locator
	if input.Name != nil {
		source.Name = *input.Name
	}
	if input.Kind != nil {
		source.Kind = *input.Kind
	}
	if input.Locator != nil {
		source.Locator = *input.Locator
	}
	if input.Enabled != nil {
		source.Enabled = *input.Enabled
	}
	if input.Writable != nil {
		source.Writable = *input.Writable
	}
	if input.VRLibrary != nil {
		source.VRLibrary = *input.VRLibrary
	}
	contentType, ok := locationContentType(response, request, input.ContentType)
	if !ok {
		return
	}
	updated, err := handler.librarySources.UpdateLibrarySource(request.Context(), source.ID, storage.CreateLibrarySourceParams{
		Name: source.Name, Kind: source.Kind, Locator: source.Locator, Enabled: source.Enabled, Writable: source.Writable,
		SystemManaged: source.SystemManaged, VRLibrary: source.VRLibrary, ContentType: contentType, Organization: input.Organization,
	})
	if err != nil {
		writeLibrarySourceOperationError(response, request, err, "updated")
		return
	}
	if updated.Enabled && !wasEnabled && handler.inspectionNotifier != nil {
		// Inspections pending on the source can run again now.
		handler.inspectionNotifier()
	}
	if updated.Locator != previousLocator {
		handler.forgetLibrarySourceLocator(previousLocator)
	}
	writeJSON(response, http.StatusOK, toLibrarySourceResponse(updated))
}

func (handler *Handler) deleteLibrarySource(response http.ResponseWriter, request *http.Request) {
	source, err := handler.librarySources.GetLibrarySource(request.Context(), request.PathValue("id"))
	if err != nil && !errors.Is(err, storage.ErrLibrarySourceNotFound) {
		// Without its locator the media inspector could not forget it: delete nothing.
		writeLibrarySourceOperationError(response, request, err, "deleted")
		return
	}
	if err := handler.librarySources.DeleteLibrarySource(request.Context(), request.PathValue("id")); err != nil {
		writeLibrarySourceOperationError(response, request, err, "deleted")
		return
	}
	handler.forgetLibrarySourceLocator(source.Locator)
	response.WriteHeader(http.StatusNoContent)
}

// forgetLibrarySourceLocator tells the media inspector a locator is no longer
// a source's, so what its lookups learned about it is dropped.
func (handler *Handler) forgetLibrarySourceLocator(locator string) {
	if locator != "" {
		handler.librarySourceRemoved(locator)
	}
}

func writeLibrarySourceOperationError(response http.ResponseWriter, request *http.Request, err error, operation string) {
	switch {
	case errors.Is(err, storage.ErrLibrarySourceUnresolved):
		writeAPIError(response, request, http.StatusBadRequest, "source_locator_unresolved",
			"An enabled filesystem source needs an absolute local path.")
	case errors.Is(err, storage.ErrLibrarySourceNotFound):
		writeAPIError(response, request, http.StatusNotFound, "library_source_not_found", "The library source was not found.")
	case errors.Is(err, storage.ErrInvalidLibrarySource):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The library source is not valid.")
	case errors.Is(err, storage.ErrLibrarySourceConflict):
		writeAPIError(response, request, http.StatusConflict, "library_source_conflict", "A library source with that name or location already exists.")
	case errors.Is(err, storage.ErrLibrarySourceManaged):
		writeAPIError(response, request, http.StatusConflict, "library_source_managed", "This storage source is managed by Velvet.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The library source could not be "+operation+".")
	}
}

func toLibrarySourceResponse(source storage.LibrarySource) librarySourceResponse {
	return librarySourceResponse{
		ID: source.ID, LibraryID: source.LibraryID, Name: source.Name, Kind: source.Kind, Locator: source.Locator,
		Enabled: source.Enabled, Writable: source.Writable, VRLibrary: source.VRLibrary, ContentType: source.ContentType, Organization: source.Organization,
		CreatedAt: source.CreatedAt, UpdatedAt: source.UpdatedAt,
		DisabledReason: source.DisabledReason,
	}
}

func (handler *Handler) createNestedLibrarySource(response http.ResponseWriter, request *http.Request) {
	handler.createLibrarySourceForLibrary(response, request, request.PathValue("libraryId"))
}

func (handler *Handler) listNestedLibrarySources(response http.ResponseWriter, request *http.Request) {
	handler.listLibrarySourcesForLibrary(response, request, request.PathValue("libraryId"))
}

func (handler *Handler) getNestedLibrarySource(response http.ResponseWriter, request *http.Request) {
	source, ok := handler.nestedLibrarySource(response, request)
	if !ok {
		return
	}
	writeJSON(response, http.StatusOK, toLibrarySourceResponse(source))
}

func (handler *Handler) updateNestedLibrarySource(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.nestedLibrarySource(response, request); !ok {
		return
	}
	request.SetPathValue("id", request.PathValue("sourceId"))
	handler.updateLibrarySource(response, request)
}

func (handler *Handler) deleteNestedLibrarySource(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.nestedLibrarySource(response, request); !ok {
		return
	}
	request.SetPathValue("id", request.PathValue("sourceId"))
	handler.deleteLibrarySource(response, request)
}

func (handler *Handler) nestedLibrarySource(response http.ResponseWriter, request *http.Request) (storage.LibrarySource, bool) {
	source, err := handler.librarySources.GetLibrarySource(request.Context(), request.PathValue("sourceId"))
	if err != nil || source.SystemManaged || source.LibraryID != request.PathValue("libraryId") {
		if err == nil {
			err = storage.ErrLibrarySourceNotFound
		}
		writeLibrarySourceOperationError(response, request, err, "retrieved")
		return storage.LibrarySource{}, false
	}
	return source, true
}

func decodeJSONBody(response http.ResponseWriter, request *http.Request, destination any) error {
	request.Body = http.MaxBytesReader(response, request.Body, maxJSONBodyBytes)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(destination); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request body must contain one JSON object")
	}
	return nil
}

func writeAPIError(response http.ResponseWriter, request *http.Request, status int, code, message string) {
	requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
	// A disconnected reader can cancel database or plugin work. Keep timeouts,
	// authorization failures and mutation errors distinct from abandoned reads.
	if status >= 500 && request.Method == http.MethodGet && errors.Is(request.Context().Err(), context.Canceled) {
		status, code, message = statusClientClosedRequest, "client_closed_request", "The client closed the request."
	}
	recordAPIErrorCode(request, code)
	// Every 429 tells clients when to retry; a refusal without its own delay
	// gets a short default.
	if status == http.StatusTooManyRequests && response.Header().Get("Retry-After") == "" {
		response.Header().Set("Retry-After", defaultRetryAfterSeconds)
	}
	writeJSON(response, status, struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			RequestID string `json:"requestId"`
		} `json:"error"`
	}{Error: struct {
		Code      string `json:"code"`
		Message   string `json:"message"`
		RequestID string `json:"requestId"`
	}{Code: code, Message: message, RequestID: requestID}})
}
