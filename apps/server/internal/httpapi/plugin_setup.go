package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsetup"
)

// PluginSetup is the one-time, administrator-confirmed plugin step of
// first-run setup. httpapi only translates its results and errors.
type PluginSetup interface {
	Status(context.Context) (pluginsetup.Status, error)
	Skip(context.Context) (pluginsetup.Status, error)
	Confirm(context.Context, []pluginsetup.Selection) ([]pluginsetup.Result, error)
}

type pluginSetupResult struct {
	ExtensionID string              `json:"extensionId"`
	Version     string              `json:"version"`
	Outcome     pluginsetup.Outcome `json:"outcome"`
	State       extensions.State    `json:"state,omitempty"`
	Error       *apiError           `json:"error,omitempty"`
}

// pluginSetupAvailable is the one path for a server without plugin setup.
func (handler *Handler) pluginSetupAvailable(response http.ResponseWriter, request *http.Request) bool {
	if handler.pluginSetup != nil {
		return true
	}
	writeAPIError(response, request, http.StatusServiceUnavailable, "extensions_unavailable",
		"Extension management is unavailable.")
	return false
}

func (handler *Handler) getPluginSetup(response http.ResponseWriter, request *http.Request) {
	if !handler.pluginSetupAvailable(response, request) {
		return
	}
	status, err := handler.pluginSetup.Status(request.Context())
	if err != nil {
		writePluginSetupError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, status)
}

func (handler *Handler) skipPluginSetup(response http.ResponseWriter, request *http.Request) {
	if !handler.pluginSetupAvailable(response, request) {
		return
	}
	status, err := handler.pluginSetup.Skip(request.Context())
	if err != nil {
		writePluginSetupError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, status)
}

func (handler *Handler) confirmPluginSetup(response http.ResponseWriter, request *http.Request) {
	if !handler.pluginSetupAvailable(response, request) {
		return
	}
	var input struct {
		Selections []struct {
			SourceID           string                  `json:"sourceId"`
			ExtensionID        string                  `json:"extensionId"`
			Version            string                  `json:"version"`
			Permissions        []extensions.Permission `json:"permissions"`
			SensitiveData      bool                    `json:"sensitiveData"`
			AcknowledgeStorage bool                    `json:"acknowledgeStorage"`
		} `json:"selections"`
	}
	if decodeJSONBody(response, request, &input) != nil {
		return
	}
	if input.Selections == nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_plugin_setup", "A selections list is required.")
		return
	}
	selections := make([]pluginsetup.Selection, 0, len(input.Selections))
	for _, item := range input.Selections {
		selections = append(selections, pluginsetup.Selection{SourceID: item.SourceID, ExtensionID: item.ExtensionID,
			Version: item.Version, Permissions: item.Permissions, SensitiveData: item.SensitiveData, AcknowledgeStorage: item.AcknowledgeStorage})
	}
	results, err := handler.pluginSetup.Confirm(request.Context(), selections)
	if err != nil {
		writePluginSetupError(response, request, err)
		return
	}
	status, err := handler.pluginSetup.Status(request.Context())
	if err != nil {
		writePluginSetupError(response, request, err)
		return
	}
	items := make([]pluginSetupResult, 0, len(results))
	for _, result := range results {
		item := pluginSetupResult{ExtensionID: result.ExtensionID, Version: result.Version, Outcome: result.Outcome}
		if result.Installation != nil {
			item.State = result.Installation.State
		}
		if result.Err != nil {
			translated := pluginSourceAPIError(result.Err)
			if errors.Is(result.Err, pluginsetup.ErrEnable) {
				translated = extensionAPIError(result.Err)
			}
			item.Error = &translated
		}
		items = append(items, item)
	}
	writeJSON(response, http.StatusOK, map[string]any{"status": status, "results": items})
}

func writePluginSetupError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, pluginsetup.ErrFinished):
		writeAPIError(response, request, http.StatusConflict, "plugin_setup_finished",
			"First-run plugin setup is already finished. Manage plugins from plugin administration.")
	case errors.Is(err, pluginsetup.ErrInvalidSelection):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_plugin_setup",
			"Select each plugin once, from an explicit source and version.")
	default:
		writePluginSourceError(response, request, err)
	}
}
