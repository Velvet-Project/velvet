package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// ServerIdentityStore keeps the name an administrator gives the server.
type ServerIdentityStore interface {
	ServerName(context.Context) (string, error)
	SetServerName(context.Context, string) (string, error)
}

var _ ServerIdentityStore = (*storage.Database)(nil)

type serverIdentityBody struct {
	ServerName string `json:"serverName"`
}

func (handler *Handler) requireServerIdentity(response http.ResponseWriter, request *http.Request) bool {
	if handler.serverIdentity == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "server_identity_unavailable",
			"Server settings are unavailable.")
		return false
	}
	return true
}

func (handler *Handler) getServerIdentity(response http.ResponseWriter, request *http.Request) {
	if !handler.requireServerIdentity(response, request) {
		return
	}
	name, err := handler.serverIdentity.ServerName(request.Context())
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The server name could not be read.")
		return
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, serverIdentityBody{ServerName: name})
}

func (handler *Handler) putServerIdentity(response http.ResponseWriter, request *http.Request) {
	if !handler.requireServerIdentity(response, request) {
		return
	}
	var body serverIdentityBody
	if err := decodeStrictJSON(http.MaxBytesReader(response, request.Body, 4<<10), &body); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The server settings are invalid.")
		return
	}
	name, err := handler.serverIdentity.SetServerName(request.Context(), body.ServerName)
	if errors.Is(err, storage.ErrServerNameInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_server_name",
			"The server name is at most 64 characters, on one line, without control characters.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The server name could not be saved.")
		return
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, serverIdentityBody{ServerName: name})
}

// signedInServerName is the server name for a caller who may read the
// catalog. System info is public, and a name can identify its owner, so an
// anonymous caller never learns it.
func (handler *Handler) signedInServerName(response http.ResponseWriter, request *http.Request) string {
	if handler.serverIdentity == nil {
		return ""
	}
	name, err := handler.serverIdentity.ServerName(request.Context())
	if err != nil {
		// System info stays available without it.
		slog.Warn("read server name", "error_code", "server_name_read_failed")
		return ""
	}
	if name == "" {
		return ""
	}
	// The answer now depends on the caller.
	response.Header().Set("Cache-Control", "private, no-store")
	if _, err := handler.authorizePrincipal(request, CommandReadCatalog); err != nil {
		return ""
	}
	return name
}
