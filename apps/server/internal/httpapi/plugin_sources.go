package httpapi

import (
	"errors"
	"github.com/Velvet-Project/velvet-server/internal/pluginsign"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
	"net/http"
)

func (handler *Handler) listPluginSources(w http.ResponseWriter, r *http.Request) {
	items, err := handler.pluginCatalog.Sources(r.Context())
	if err != nil {
		writePluginSourceError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"items": items})
}
func (handler *Handler) addPluginSource(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if decodeJSONBody(w, r, &input) != nil {
		return
	}
	item, err := handler.pluginCatalog.AddSource(r.Context(), input.Name, input.URL)
	if errors.Is(err, pluginsources.ErrInvalidSource) {
		writeAPIError(w, r, 400, "invalid_plugin_source", "The plugin source is invalid.")
		return
	}
	if err != nil {
		writePluginSourceError(w, r, err)
		return
	}
	writeJSON(w, 201, item)
}
func (handler *Handler) updatePluginSource(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if decodeJSONBody(w, r, &input) != nil {
		return
	}
	if input.Enabled == nil {
		writeAPIError(w, r, 400, "invalid_plugin_source", "An enabled value is required.")
		return
	}
	item, err := handler.pluginCatalog.SetSourceEnabled(r.Context(), r.PathValue("sourceId"), *input.Enabled)
	if err != nil {
		writePluginSourceError(w, r, err)
		return
	}
	writeJSON(w, 200, item)
}
func (handler *Handler) removePluginSource(w http.ResponseWriter, r *http.Request) {
	if err := handler.pluginCatalog.RemoveSource(r.Context(), r.PathValue("sourceId")); err != nil {
		writePluginSourceError(w, r, err)
		return
	}
	w.WriteHeader(204)
}

// apiError is one translated error response.
type apiError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writePluginSourceError translates plugin catalog errors to responses.
func writePluginSourceError(w http.ResponseWriter, r *http.Request, err error) {
	translated := pluginSourceAPIError(err)
	writeAPIError(w, r, translated.Status, translated.Code, translated.Message)
}

func pluginSourceAPIError(err error) apiError {
	switch {
	case errors.Is(err, pluginsources.ErrInstaller):
		return extensionAPIError(err)
	case errors.Is(err, pluginsources.ErrSourcesUnavailable):
		return apiError{503, "plugin_source_failed", "Plugin sources are unavailable."}
	case errors.Is(err, pluginsources.ErrExtensionsUnavailable):
		return apiError{503, "extensions_unavailable", "Extension management is unavailable."}
	case errors.Is(err, pluginsources.ErrSourceRequired):
		return apiError{400, "plugin_source_required", "Choose a source explicitly before installing a plugin."}
	case errors.Is(err, pluginsources.ErrInvalidRequest):
		return apiError{400, "invalid_extension", "Choose a plugin and version explicitly."}
	case errors.Is(err, pluginsources.ErrVersionNotFound):
		return apiError{404, "plugin_version_not_found", "The selected plugin version was not found."}
	case errors.Is(err, pluginsources.ErrIncompatible):
		return apiError{400, "plugin_server_version_incompatible", "The selected plugin requires a newer server version."}
	case errors.Is(err, pluginsources.ErrChecksum):
		return apiError{400, "plugin_checksum_mismatch", "The package checksum does not match the source index."}
	case errors.Is(err, pluginsign.ErrMissingBundle):
		return apiError{400, "plugin_signature_missing", "The official release is not signed. Velvet installs official plugins only from signed releases."}
	case errors.Is(err, pluginsign.ErrWrongSigner):
		return apiError{400, "plugin_signature_untrusted", "The official release is signed by an identity this server does not trust."}
	case errors.Is(err, pluginsign.ErrInvalidSignature):
		return apiError{400, "plugin_signature_invalid", "The official release signature does not verify."}
	case errors.Is(err, pluginsources.ErrIndexRollback), errors.Is(err, pluginsources.ErrIndexExpired):
		return apiError{503, "plugin_index_stale", "The official plugin index is expired or older than one this server already saw. Try again later."}
	case errors.Is(err, pluginsources.ErrVersionRevoked):
		return apiError{409, "plugin_version_revoked", "The publisher revoked this plugin version. Choose another version."}
	case errors.Is(err, pluginsources.ErrPackageInvalid):
		return apiError{400, "extension_verification_failed", "The package is invalid or does not match the selected identity and version."}
	case errors.Is(err, pluginsources.ErrOfficial):
		return apiError{409, "plugin_official_source_required", "The official source is always enabled and cannot be disabled or deleted."}
	case errors.Is(err, pluginsources.ErrPrivate):
		return apiError{409, "plugin_private_source_read_only", "The private plugin source is managed by server configuration."}
	case errors.Is(err, pluginsources.ErrBundled):
		return apiError{409, "plugin_bundled_source_read_only", "The bundled source ships with the server and cannot be disabled or deleted."}
	case errors.Is(err, pluginsources.ErrNotFound):
		return apiError{404, "plugin_source_not_found", "The plugin source was not found."}
	case errors.Is(err, pluginsources.ErrConflict):
		return apiError{409, "plugin_source_conflict", "The plugin source already exists."}
	default:
		return apiError{503, "plugin_source_failed", "The plugin source operation failed."}
	}
}
