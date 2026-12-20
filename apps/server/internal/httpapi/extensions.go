package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginid"
)

type installExtensionRequest struct {
	Package                   json.RawMessage `json:"package"`
	AcknowledgeUnlistedSource bool            `json:"acknowledgeUnlistedSource"`
}

const maxExtensionPackageRequestBytes = 90 << 20

func (handler *Handler) listExtensions(response http.ResponseWriter, request *http.Request) {
	if !handler.extensionsAvailable(response, request) {
		return
	}
	items, err := handler.extensions.List(request.Context())
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "extension_list_failed", "Extensions could not be loaded.")
		return
	}
	publicItems := make([]extensionResponse, len(items))
	for index := range items {
		publicItems[index] = handler.adminExtensionResponse(request.Context(), items[index])
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": publicItems})
}

func (handler *Handler) installExtension(response http.ResponseWriter, request *http.Request) {
	if !handler.extensionsAvailable(response, request) {
		return
	}
	manifest, executable, digest, ok := handler.decodeVerifiedExtensionPackage(response, request)
	if !ok {
		return
	}
	// An upload is always third party, so it can never claim a reserved ID.
	installed, err := handler.extensions.Install(request.Context(),
		extensions.ThirdPartyOrigin(extensions.UploadSourceID), manifest, executable, digest)
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	writeJSON(response, http.StatusCreated, handler.adminExtensionResponse(request.Context(), installed))
}

func (handler *Handler) upgradeExtension(response http.ResponseWriter, request *http.Request) {
	if !handler.extensionsAvailable(response, request) {
		return
	}
	manifest, executable, digest, ok := handler.decodeVerifiedExtensionPackage(response, request)
	if !ok {
		return
	}
	if manifest.ID != handler.extensionPathID(request) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_extension", "The extension package identity does not match the route.")
		return
	}
	installed, err := handler.extensions.Upgrade(request.Context(),
		extensions.ThirdPartyOrigin(extensions.UploadSourceID), manifest, executable, digest)
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, handler.adminExtensionResponse(request.Context(), installed))
}

func (handler *Handler) decodeVerifiedExtensionPackage(response http.ResponseWriter, request *http.Request) (extensions.Manifest, []byte, string, bool) {
	extendLargeUploadDeadlines(response, request)
	var input installExtensionRequest
	if err := decodeExtensionPackageBody(response, request, &input); err != nil {
		writeAPIError(response, request, 400, "invalid_extension", "The extension package request is invalid.")
		return extensions.Manifest{}, nil, "", false
	}
	if !input.AcknowledgeUnlistedSource {
		writeAPIError(response, request, 400, "extension_unlisted_source_acknowledgement_required", "Acknowledge the unlisted source before uploading a package.")
		return extensions.Manifest{}, nil, "", false
	}
	manifest, executable, digest, err := extensions.VerifyPackage(input.Package)
	if err != nil {
		writeAPIError(response, request, 400, "extension_verification_failed", "The extension package could not be verified.")
		return extensions.Manifest{}, nil, "", false
	}
	return manifest, executable, digest, true
}

func decodeExtensionPackageBody(response http.ResponseWriter, request *http.Request, destination any) error {
	request.Body = http.MaxBytesReader(response, request.Body, maxExtensionPackageRequestBytes)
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

func (handler *Handler) activateExtension(response http.ResponseWriter, request *http.Request) {
	var input struct {
		Digest             string                  `json:"digest"`
		AcknowledgeStorage bool                    `json:"acknowledgeStorage"`
		Permissions        []extensions.Permission `json:"permissions"`
	}
	if !handler.extensionsAvailable(response, request) {
		return
	}
	if decodeJSONBody(response, request, &input) != nil {
		return
	}
	ctx := request.Context()
	if input.AcknowledgeStorage {
		ctx = extensions.WithStorageReview(ctx)
	}
	installed, err := handler.extensions.Approve(ctx, handler.extensionPathID(request),
		input.Digest, input.Permissions)
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, handler.adminExtensionResponse(request.Context(), installed))
}

func (handler *Handler) enableExtension(response http.ResponseWriter, request *http.Request) {
	handler.changeExtensionState(response, request, true)
}
func (handler *Handler) disableExtension(response http.ResponseWriter, request *http.Request) {
	handler.changeExtensionState(response, request, false)
}
func (handler *Handler) changeExtensionState(response http.ResponseWriter, request *http.Request, enabled bool) {
	if !handler.extensionsAvailable(response, request) {
		return
	}
	var item extensions.Installation
	var err error
	if enabled {
		item, err = handler.extensions.Enable(request.Context(), handler.extensionPathID(request))
	} else {
		item, err = handler.extensions.Disable(request.Context(), handler.extensionPathID(request))
	}
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, handler.adminExtensionResponse(request.Context(), item))
}

type extensionResponse struct {
	StorageReviewed     *bool                          `json:"storageReviewed,omitempty"`
	PrivateStorageReady *bool                          `json:"privateStorageReady,omitempty"`
	InvocationRecovery  *extensions.InvocationRecovery `json:"invocationRecovery,omitempty"`
	EventQueueGap       *extensions.EventQueueGap      `json:"eventQueueGap,omitempty"`
	UserDataStorage     string                         `json:"userDataStorage,omitempty"`
	Manifest            extensions.Manifest            `json:"manifest"`
	Digest              string                         `json:"digest"`
	Origin              extensions.Origin              `json:"origin"`
	State               extensions.State               `json:"state"`
	GrantedPermissions  []extensions.Permission        `json:"grantedPermissions"`
	AppliedMigrations   []string                       `json:"appliedMigrations"`
	InstalledAt         time.Time                      `json:"installedAt"`
	UpdatedAt           time.Time                      `json:"updatedAt"`
	// PendingUpdate is a newer version awaiting review beside the running
	// one; UpdateFailure is the last update that could not be applied.
	PendingUpdate *extensions.PendingUpdate `json:"pendingUpdate,omitempty"`
	UpdateFailure *extensions.UpdateFailure `json:"updateFailure,omitempty"`
}

func (handler *Handler) adminExtensionResponse(ctx context.Context, item extensions.Installation) extensionResponse {
	response := toExtensionResponse(item)
	if item.Manifest.ID == extensions.UserDataPluginID {
		response.StorageReviewed = &item.StorageReviewed
		if store, ok := handler.extensions.(interface{ PrivateStorageReady() bool }); ok {
			ready := store.PrivateStorageReady()
			response.PrivateStorageReady = &ready
		}
	}
	response.InvocationRecovery = handler.extensions.InspectInvocationRecovery(ctx, item)
	return response
}

func (handler *Handler) abortExtensionInvocation(response http.ResponseWriter, request *http.Request) {
	if !handler.extensionsAvailable(response, request) {
		return
	}
	request.Body = http.MaxBytesReader(response, request.Body, 16<<10)
	input, err := decodeExtensionAbortRequest(request.Body)
	if err != nil {
		writeExtensionError(response, request, extensions.ErrInvalidRecovery)
		return
	}
	receipt, err := handler.extensions.AbortInvocation(request.Context(), handler.extensionPathID(request), input)
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, receipt)
}

func (handler *Handler) resolveExtensionEventGap(response http.ResponseWriter, request *http.Request) {
	if !handler.extensionsAvailable(response, request) {
		return
	}
	request.Body = http.MaxBytesReader(response, request.Body, 16<<10)
	input, err := decodeEventGapResolveRequest(request.Body)
	if err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_extension_event_gap", "Review the current delivery gap and acknowledge discarded events.")
		return
	}
	item, err := handler.extensions.ResolveEventQueueGap(request.Context(), handler.extensionPathID(request),
		input.ExpectedFirstEventDigest, input.AcknowledgeDiscardedEvents)
	if errors.Is(err, extensions.ErrInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_extension_event_gap", "Review the current delivery gap and acknowledge discarded events.")
		return
	}
	if errors.Is(err, extensions.ErrConflict) {
		writeAPIError(response, request, http.StatusConflict, "extension_event_gap_conflict", "The delivery gap changed. Refresh the plugin and review it again.")
		return
	}
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, handler.adminExtensionResponse(request.Context(), item))
}

type eventGapResolveRequest struct {
	ExpectedFirstEventDigest   string `json:"expectedFirstEventDigest"`
	AcknowledgeDiscardedEvents bool   `json:"acknowledgeDiscardedEvents"`
}

func decodeEventGapResolveRequest(body io.Reader) (eventGapResolveRequest, error) {
	var input eventGapResolveRequest
	decoder := json.NewDecoder(body)
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return input, extensions.ErrInvalid
	}
	fields := make(map[string]json.RawMessage, 2)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return input, extensions.ErrInvalid
		}
		key, ok := token.(string)
		if !ok || (key != "expectedFirstEventDigest" && key != "acknowledgeDiscardedEvents") {
			return input, extensions.ErrInvalid
		}
		if _, exists := fields[key]; exists {
			return input, extensions.ErrInvalid
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return input, extensions.ErrInvalid
		}
		fields[key] = value
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || len(fields) != 2 || decoder.Decode(&struct{}{}) != io.EOF {
		return input, extensions.ErrInvalid
	}
	if err := json.Unmarshal(fields["expectedFirstEventDigest"], &input.ExpectedFirstEventDigest); err != nil {
		return input, extensions.ErrInvalid
	}
	if err := json.Unmarshal(fields["acknowledgeDiscardedEvents"], &input.AcknowledgeDiscardedEvents); err != nil || !input.AcknowledgeDiscardedEvents {
		return input, extensions.ErrInvalid
	}
	return input, nil
}

// Decode exact keys once. encoding/json's struct decoder otherwise accepts
// case-folded keys and silently keeps the last duplicate acknowledgment.
func decodeExtensionAbortRequest(body io.Reader) (extensions.AbortInvocationRequest, error) {
	var input extensions.AbortInvocationRequest
	decoder := json.NewDecoder(body)
	start, err := decoder.Token()
	if err != nil || start != json.Delim('{') {
		return input, extensions.ErrInvalidRecovery
	}
	fields := make(map[string]json.RawMessage, 4)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return input, extensions.ErrInvalidRecovery
		}
		key, ok := token.(string)
		if !ok {
			return input, extensions.ErrInvalidRecovery
		}
		switch key {
		case "expectedDigest", "expectedUpdatedAt", "journalToken", "acknowledgePreservedEffects":
		default:
			return input, extensions.ErrInvalidRecovery
		}
		if _, exists := fields[key]; exists {
			return input, extensions.ErrInvalidRecovery
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return input, extensions.ErrInvalidRecovery
		}
		fields[key] = value
	}
	end, err := decoder.Token()
	if err != nil || end != json.Delim('}') || len(fields) != 4 {
		return input, extensions.ErrInvalidRecovery
	}
	if decoder.Decode(&struct{}{}) != io.EOF {
		return input, extensions.ErrInvalidRecovery
	}
	encoded, err := json.Marshal(fields)
	if err != nil || json.Unmarshal(encoded, &input) != nil {
		return input, extensions.ErrInvalidRecovery
	}
	return input, nil
}

func toExtensionResponse(item extensions.Installation) extensionResponse {
	grants := append([]extensions.Permission(nil), item.GrantedPermissions...)
	if grants == nil {
		grants = []extensions.Permission{}
	}
	migrations := append([]string(nil), item.AppliedMigrations...)
	if migrations == nil {
		migrations = []string{}
	}
	return extensionResponse{UserDataStorage: item.UserDataStorageMode(), EventQueueGap: item.EventQueueGap, Manifest: item.Manifest, Digest: item.Digest, Origin: item.Origin, State: item.State,
		GrantedPermissions: grants, AppliedMigrations: migrations,
		InstalledAt: item.InstalledAt, UpdatedAt: item.UpdatedAt,
		PendingUpdate: item.PendingUpdate, UpdateFailure: item.UpdateFailure}
}

func (handler *Handler) uninstallExtension(response http.ResponseWriter, request *http.Request) {
	if !handler.extensionsAvailable(response, request) {
		return
	}
	deleteData := request.URL.Query().Get("deleteData") == "true"
	if err := handler.extensions.Uninstall(request.Context(), handler.extensionPathID(request), deleteData); err != nil {
		writeExtensionError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) exportExtension(response http.ResponseWriter, request *http.Request) {
	if legacyAwareID(request.PathValue("extensionId")) == extensions.UserDataPluginID {
		writeAPIError(response, request, 403, "private_user_data", "Personal records are excluded from administrative exports and imports.")
		return
	}
	if !handler.extensionsAvailable(response, request) {
		return
	}
	items, err := handler.extensions.List(request.Context())
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	found := false
	for _, item := range items {
		if item.Manifest.ID != handler.extensionPathID(request) {
			continue
		}
		found = true
		if item.Manifest.SensitiveData && request.URL.Query().Get("includeSensitiveData") != "true" {
			writeAPIError(response, request, http.StatusConflict, "sensitive_export_confirmation_required",
				"This extension owns sensitive data. Confirm its protected export explicitly.")
			return
		}
		break
	}
	if !found {
		writeExtensionError(response, request, extensions.ErrNotFound)
		return
	}
	if handler.extensionExportRoot != "" {
		if err := os.MkdirAll(handler.extensionExportRoot, 0o700); err != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "extension_export_failed", "The extension export could not be staged.")
			return
		}
	}
	temporary, err := os.CreateTemp(handler.extensionExportRoot, "velvet-extension-export-*.zip")
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "extension_export_failed", "The extension export could not be staged.")
		return
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := handler.extensions.Export(request.Context(), handler.extensionPathID(request), temporary); err != nil {
		_ = temporary.Close()
		writeExtensionError(response, request, err)
		return
	}
	if _, err := temporary.Seek(0, 0); err != nil {
		_ = temporary.Close()
		writeAPIError(response, request, http.StatusInternalServerError, "extension_export_failed", "The extension export could not be read.")
		return
	}
	defer temporary.Close()
	response.Header().Set("Content-Type", "application/zip")
	response.Header().Set("Content-Disposition", `attachment; filename="velvet-extension-export.zip"`)
	clearDeliveryWriteDeadline(response, request)
	http.ServeContent(response, request, "velvet-extension-export.zip", time.Now().UTC(), temporary)
}

type extensionOwnedDataImporter interface {
	ImportOwnedData(context.Context, string, io.Reader) error
}

func (handler *Handler) restoreExtension(response http.ResponseWriter, request *http.Request) {
	if legacyAwareID(request.PathValue("extensionId")) == extensions.UserDataPluginID {
		writeAPIError(response, request, 403, "private_user_data", "Personal records are excluded from administrative exports and imports.")
		return
	}
	if !handler.extensionsAvailable(response, request) {
		return
	}
	importer, ok := handler.extensions.(extensionOwnedDataImporter)
	if !ok {
		writeAPIError(response, request, http.StatusServiceUnavailable, "extension_restore_unavailable", "Extension restore is unavailable.")
		return
	}
	items, err := handler.extensions.List(request.Context())
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	found := false
	for _, item := range items {
		if item.Manifest.ID != handler.extensionPathID(request) {
			continue
		}
		found = true
		if item.Manifest.SensitiveData && request.URL.Query().Get("includeSensitiveData") != "true" {
			writeAPIError(response, request, http.StatusConflict, "sensitive_restore_confirmation_required",
				"This extension owns sensitive data. Confirm its protected restore explicitly.")
			return
		}
		break
	}
	if !found {
		writeExtensionError(response, request, extensions.ErrNotFound)
		return
	}
	extendLargeUploadDeadlines(response, request)
	if err := importer.ImportOwnedData(request.Context(), handler.extensionPathID(request), request.Body); err != nil {
		writeExtensionError(response, request, err)
		return
	}
	response.WriteHeader(http.StatusNoContent)
}

func (handler *Handler) invokeExtensionTask(response http.ResponseWriter, request *http.Request) {
	handler.invokeExtensionCapability(response, request, "task", request.PathValue("task"))
}

func (handler *Handler) invokeExtensionRoute(response http.ResponseWriter, request *http.Request) {
	name := "/extensions/" + handler.extensionPathID(request) + "/" + request.PathValue("route")
	handler.invokeExtensionCapability(response, request, "route", name)
}

func (handler *Handler) invokeExtensionResource(response http.ResponseWriter, request *http.Request) {
	handler.invokeExtensionCapability(response, request, "resource", request.PathValue("resource"))
}

func (handler *Handler) invokeExtensionCapability(response http.ResponseWriter, request *http.Request, kind, name string) {
	if !handler.extensionsAvailable(response, request) {
		return
	}
	payload := json.RawMessage(`{}`)
	if request.Method == http.MethodGet {
		cursor := strings.TrimSpace(request.URL.Query().Get("cursor"))
		limit := 0
		if raw := strings.TrimSpace(request.URL.Query().Get("limit")); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil || parsed < 1 || parsed > 100 {
				writeAPIError(response, request, http.StatusBadRequest, "invalid_extension_page", "The extension page limit is invalid.")
				return
			}
			limit = parsed
		}
		if len(cursor) > 512 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_extension_page", "The extension cursor is invalid.")
			return
		}
		payload, _ = json.Marshal(map[string]any{"cursor": cursor, "limit": limit})
	} else if request.Method == http.MethodPost || request.Method == http.MethodPut {
		var input struct {
			Payload json.RawMessage `json:"payload"`
		}
		if err := decodeJSONBody(response, request, &input); err != nil || !json.Valid(input.Payload) {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_extension_payload", "The extension payload is invalid.")
			return
		}
		payload = input.Payload
	}
	principal, ok := request.Context().Value(principalContextKey{}).(Principal)
	if !ok || !isAccountSession(principal) || principal.Subject == "" {
		writeAPIError(response, request, http.StatusForbidden, "extension_identity_unavailable",
			"The extension cannot be invoked for this identity.")
		return
	}
	role := string(RoleUser)
	if containsValue(principal.Roles, string(RoleAdmin)) {
		role = string(RoleAdmin)
	}
	issuer := principal.Issuer
	if issuer == "" {
		issuer = handler.authentication.OIDCIssuer
	}
	result, err := handler.extensions.InvokeCapability(request.Context(), handler.extensionPathID(request), kind, name,
		extensions.Invocation{Method: request.Method, Subject: principal.Subject, AccountSubject: extensions.ActorSubject(true, issuer, principal.Subject), Role: role, Payload: payload})
	if err != nil {
		writeExtensionError(response, request, err)
		return
	}
	if !result.OK {
		writeAPIError(response, request, http.StatusBadGateway, "extension_rejected", "The extension rejected the request.")
		return
	}
	writeJSON(response, http.StatusOK, map[string]any{"payload": result.Payload})
}

func writeExtensionError(response http.ResponseWriter, request *http.Request, err error) {
	translated := extensionAPIError(err)
	writeAPIError(response, request, translated.Status, translated.Code, translated.Message)
}

func extensionAPIError(err error) apiError {
	switch {
	case errors.Is(err, extensions.ErrNotFound):
		return apiError{http.StatusNotFound, "extension_not_found", "The extension was not found."}
	case errors.Is(err, extensions.ErrRecoveryRequired):
		return apiError{http.StatusConflict, "extension_recovery_required", "Disable the extension, abort its unfinished invocation, then approve or enable it explicitly."}
	case errors.Is(err, extensions.ErrRecoveryConflict):
		return apiError{http.StatusConflict, "extension_recovery_conflict", "Recovery evidence or extension state changed. Refresh and review it again."}
	case errors.Is(err, extensions.ErrRecoveryBusy):
		return apiError{http.StatusConflict, "extension_recovery_busy", "The extension still has active work. Retry after it drains."}
	case errors.Is(err, extensions.ErrInvalidRecovery):
		return apiError{http.StatusBadRequest, "invalid_extension_recovery", "Supply current recovery preconditions and acknowledge preserved effects."}
	case errors.Is(err, extensions.ErrUserDataHandoffStopped):
		return apiError{http.StatusConflict, "user_data_handoff_stopped",
			"Core's user data from before the user-data plugin has not been imported: the import stopped on a permanent failure. Check the server log for \"user-data handoff stopped\", fix the cause, then disable and enable the user-data plugin (or restart Velvet) to retry the import before restoring."}
	case errors.Is(err, extensions.ErrUserDataHandoffPending):
		return apiError{http.StatusConflict, "user_data_handoff_pending",
			"Core's user data from before the user-data plugin is still being imported. Retry the restore once the import has finished."}
	case errors.Is(err, extensions.ErrExtensionMigrating):
		return apiError{http.StatusConflict, "extension_migrating",
			"The extension is running its migrations. Retry the restore once it is enabled."}
	case errors.Is(err, extensions.ErrChangedDuringRestore):
		return apiError{http.StatusConflict, "extension_changed_during_restore",
			"The extension was upgraded, approved, migrated, disabled, enabled or reinstalled, or Core imported its user data from before the user-data plugin, while the backup was uploaded. Nothing was restored; check the backup still applies and restore again."}
	case errors.Is(err, extensions.ErrUpdateInProgress):
		return apiError{http.StatusConflict, "extension_update_in_progress",
			"An update of this extension is being applied. Retry once it has finished."}
	case errors.Is(err, extensions.ErrClientPluginOrigin):
		return apiError{http.StatusForbidden, "client_plugin_official_only", "Client plugins install only from the official source, as signed releases."}
	case errors.Is(err, extensions.ErrClientPluginSlugTaken):
		return apiError{http.StatusConflict, "client_plugin_slug_taken", "Another enabled client plugin already uses this address. Disable it first."}
	case errors.Is(err, extensions.ErrClientPluginAPIUnsupported):
		return apiError{http.StatusConflict, "client_plugin_api_unsupported", "This client plugin needs a newer Velvet server. Update the server, then enable it."}
	case errors.Is(err, extensions.ErrUpdateFailed):
		return apiError{http.StatusConflict, "extension_update_failed",
			"The update failed after the new version replaced the old one, so the extension is disabled at the new version. Check the server log for the cause, then retry the update."}
	case errors.Is(err, extensions.ErrReservedID):
		return apiError{http.StatusForbidden, "extension_reserved_id",
			"This plugin ID is reserved for official plugins. Install it from the official source."}
	case errors.Is(err, extensions.ErrOriginMismatch):
		return apiError{http.StatusConflict, "extension_origin_mismatch",
			"This package comes from a different kind of source than the installed plugin, so it cannot replace it. Uninstall the plugin first; a reinstall from another kind of source starts with empty data."}
	case errors.Is(err, extensions.ErrConflict):
		return apiError{http.StatusConflict, "extension_conflict", "The extension state conflicts with this operation."}
	case errors.Is(err, extensions.ErrInvalid):
		return apiError{http.StatusBadRequest, "invalid_extension", "The extension request is invalid."}
	default:
		return apiError{http.StatusInternalServerError, "extension_operation_failed", "The extension operation failed."}
	}
}

// extensionPathID is the plugin a request path names. A legacy official ID
// names the plugin's current ID unless an installation still has the
// legacy one, so clients from before the move keep working.
func (handler *Handler) extensionPathID(request *http.Request) string {
	return handler.resolvePluginID(request.Context(), request.PathValue("extensionId"))
}

// resolvePluginID is the installed plugin a client's plugin ID names, as
// extensionPathID resolves it.
func (handler *Handler) resolvePluginID(ctx context.Context, id string) string {
	moved, legacy := pluginid.Canonical(id)
	if !legacy || handler.extensions == nil {
		return id
	}
	items, err := handler.extensions.List(ctx)
	if err != nil {
		return moved
	}
	for _, item := range items {
		if item.Manifest.ID == id {
			return id
		}
	}
	return moved
}

// legacyAwareID trims a plugin ID a client sent and moves a legacy official
// ID to its current one.
func legacyAwareID(value string) string {
	id, _ := pluginid.Canonical(strings.TrimSpace(value))
	return id
}
