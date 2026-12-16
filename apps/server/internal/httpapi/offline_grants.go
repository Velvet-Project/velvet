package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/offlineauthorization"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

// OfflineGrantStore records issued offline playback grants and their
// revocation. Absent, the grant operations answer 503.
type OfflineGrantStore interface {
	ClientDownloadReservationExpiry(ctx context.Context, environment, subjectDigest, libraryID, reservationID string, now time.Time) (time.Time, bool, error)
	RecordOfflineGrant(ctx context.Context, grant storage.OfflineGrant, now time.Time) (string, error)
	OfflineGrants(ctx context.Context, environment, accountID, installationID string, ids []string, now time.Time) ([]storage.OfflineGrant, error)
	RevokeOfflineGrants(ctx context.Context, revocation storage.OfflineGrantRevocation, now time.Time) (int64, error)
}

// Per-principal admission for grant issue and revocation. Issue allows a
// device to refresh a full download quota at once; revocation is rare.
const (
	offlineGrantIssueBurst   = 300
	offlineGrantRevokeBurst  = 30
	offlineGrantRateRefill   = time.Hour
	maxOfflineGrantRateUsers = 10_000
)

// offlineGrantAdmitted spends one token from limiter for principal and
// answers 429 when none is left.
func (handler *Handler) offlineGrantAdmitted(response http.ResponseWriter, request *http.Request, limiter *principalRateLimiter, principal Principal) bool {
	allowed, retryAfter := limiter.allow(PrincipalAdmissionKey(principal), time.Now())
	if !allowed {
		response.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
		writeAPIError(response, request, http.StatusTooManyRequests, "offline_grant_rate_limited", "Too many offline playback grant requests; retry later.")
	}
	return allowed
}

// Old clients (including strict JSON decoders) receive the original grant.
// Progress is optional: a missing user-data provider must never prevent playback.
func (handler *Handler) offlineProgress(request *http.Request, principal Principal) *offlineauthorization.Progress {
	if request.Header.Get("Velvet-Offline-Progress") != "v1" || !handler.homeRailsPrincipalAllowed(principal) {
		return nil
	}
	ctx, cancel := context.WithTimeout(request.Context(), 2*time.Second)
	defer cancel()
	capabilities := handler.homeRails.Capabilities(ctx)
	if !capabilities.Available || !capabilities.Sync {
		return nil
	}
	subject, role := handler.accountActor(principal)
	result, err := handler.homeRails.Invoke(ctx, subject, role, userdata.Request{Operation: userdata.OpGetClearGenerations})
	if err != nil || !result.ClearGenerations.Valid() {
		return nil
	}
	return &offlineauthorization.Progress{Resume: result.ClearGenerations[userdata.CategoryResume], History: result.ClearGenerations[userdata.CategoryHistory]}
}

type offlineGrantRequest struct {
	InstallationID string `json:"installationId"`
	SceneID        string `json:"sceneId"`
	RenditionID    string `json:"renditionId"`
	// DeviceDownloadID asks for the grant of a device download's converted
	// copy instead of the original.
	DeviceDownloadID string `json:"deviceDownloadId"`
}

type offlineGrantStatusRequest struct {
	InstallationID string   `json:"installationId"`
	GrantIDs       []string `json:"grantIds"`
}

type offlineGrantRevocationRequest struct {
	Scope          string   `json:"scope"`
	InstallationID string   `json:"installationId"`
	GrantIDs       []string `json:"grantIds"`
}

type offlineGrantAdminRevocationRequest struct {
	AccountID      string `json:"accountId"`
	InstallationID string `json:"installationId"`
}

type offlineGrantStatus struct {
	GrantID string `json:"grantId"`
	Status  string `json:"status"`
	Reason  string `json:"reason,omitempty"`
}

func (handler *Handler) offlineGrantsUnavailable(response http.ResponseWriter, request *http.Request) bool {
	if handler.offlineAuthorization == nil || handler.offlineGrants == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "offline_authorization_unavailable", "Offline playback grants are unavailable.")
		return true
	}
	return false
}

// offlineMediaPermitted is the policy and content gate shared by download
// authorization and offline playback grants.
func offlineMediaPermitted(policy storage.EffectiveClientPolicy, location storage.OriginalMediaLocation) bool {
	return offlinePolicyPermitted(policy) &&
		location.SizeBytes > 0 && location.SHA256 != "" && location.Width > 0 && location.Height > 0 &&
		location.Width <= policy.Rules.MaxPlaybackWidth && location.Height <= policy.Rules.MaxPlaybackHeight &&
		location.Bitrate >= 0 && location.Bitrate <= policy.Rules.MaxPlaybackBitrate
}

func offlinePolicyPermitted(policy storage.EffectiveClientPolicy) bool {
	return policy.Rules.DownloadsAllowed && policy.Rules.OfflineStorageAllowed && policy.Rules.OriginalMediaAllowed &&
		containsValue(policy.Rules.AllowedRenditionClasses, "offline") && containsValue(policy.Rules.AllowedRenditionClasses, "original")
}

// issueOfflineGrant issues or refreshes the offline playback grant for one
// downloaded rendition on one installation.
func (handler *Handler) issueOfflineGrant(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandDownloadOriginal)
	if !ok || refuseUserDeviceOffline(response, request, principal) || handler.offlineGrantsUnavailable(response, request) || !handler.offlineGrantAdmitted(response, request, handler.offlineGrantIssueLimiter, principal) {
		return
	}
	var input offlineGrantRequest
	err := decodeJSONBody(response, request, &input)
	input.InstallationID = canonicalPlaybackSelectorUUID(input.InstallationID)
	input.SceneID, input.RenditionID = canonicalPlaybackSelectorUUID(input.SceneID), canonicalPlaybackSelectorUUID(input.RenditionID)
	input.DeviceDownloadID = canonicalPlaybackSelectorUUID(input.DeviceDownloadID)
	if err != nil || !offlineauthorization.ValidUUID(input.InstallationID) ||
		input.SceneID == "" || len(input.SceneID) > 64 || input.RenditionID == "" || len(input.RenditionID) > 64 ||
		input.DeviceDownloadID != "" && !offlineauthorization.ValidUUID(input.DeviceDownloadID) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_offline_grant_request", "The offline playback grant request is invalid.")
		return
	}
	location, err := handler.playbackSessions.ResolveRenditionOriginal(request.Context(), input.SceneID, input.RenditionID)
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Downloadable media was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Downloadable media could not be resolved.")
		return
	}
	policy, err := handler.resolveClientPolicy(request, principal, location.LibraryID, "")
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "Download policy is unavailable.")
		return
	}
	account := PrincipalIdentityDigest(principal)
	now := time.Now().UTC().Truncate(time.Second)
	// The grant binds the original, or a device download's converted copy.
	content, size, reservation, converted := location.SHA256, location.SizeBytes, downloadReservationID(input.RenditionID, location.SHA256), false
	if input.DeviceDownloadID != "" {
		if handler.deviceDownloadsUnavailable(response, request) {
			return
		}
		state, err := handler.deviceDownloads.DeviceDownload(request.Context(), handler.deployment.Mode, account, input.DeviceDownloadID, now)
		if errors.Is(err, storage.ErrDeviceDownloadNotFound) || err == nil && (state.Download.InstallationID != input.InstallationID ||
			state.Download.SceneID != input.SceneID || state.Download.RenditionID != input.RenditionID) {
			writeAPIError(response, request, http.StatusNotFound, "device_download_not_found", "The device download was not found.")
			return
		}
		if err != nil {
			writeAPIError(response, request, http.StatusServiceUnavailable, "offline_authorization_unavailable", "Offline playback grants are unavailable.")
			return
		}
		if state.Download.ContentSHA256 == "" {
			writeAPIError(response, request, http.StatusForbidden, "offline_grant_denied", "The device download is not ready.")
			return
		}
		content, size, converted = state.Download.ContentSHA256, state.Download.SizeBytes, true
		reservation = downloadReservationID(input.RenditionID, state.Download.RequestKey)
	}
	if converted && !convertedDownloadPermitted(policy) || !converted && !offlineMediaPermitted(policy, location) {
		writeAPIError(response, request, http.StatusForbidden, "offline_grant_denied", "Server policy or content identity does not permit offline playback.")
		return
	}
	reservedUntil, reserved, err := handler.offlineGrants.ClientDownloadReservationExpiry(request.Context(), handler.deployment.Mode, account,
		location.LibraryID, reservation, now)
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "offline_authorization_unavailable", "Offline playback grants are unavailable.")
		return
	}
	if !reserved {
		writeAPIError(response, request, http.StatusForbidden, "offline_grant_denied", "Authorize the download before asking for an offline playback grant.")
		return
	}
	lifetime := min(offlineauthorization.GrantLifetime, time.Duration(policy.Rules.DownloadRetentionHours)*time.Hour,
		offlineauthorization.MaximumLifetime, reservedUntil.UTC().Truncate(time.Second).Sub(now))
	expiresAt := now.Add(lifetime)
	if expiresAt.Sub(now) < time.Minute {
		writeAPIError(response, request, http.StatusForbidden, "offline_grant_denied", "The download authorization ends too soon; renew it first.")
		return
	}
	// Recorded before the token exists, so every token handed out can be revoked.
	grantID, err := handler.offlineGrants.RecordOfflineGrant(request.Context(), storage.OfflineGrant{Environment: handler.deployment.Mode,
		AccountID: account, InstallationID: input.InstallationID, LibraryID: location.LibraryID, SceneID: input.SceneID,
		RenditionID: input.RenditionID, ContentSHA256: content, Converted: converted, IssuedAt: now, ExpiresAt: expiresAt}, now)
	if errors.Is(err, storage.ErrOfflineGrantInstallationLimit) {
		writeAPIError(response, request, http.StatusForbidden, "offline_grant_denied", "Too many devices hold offline downloads for this account.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "offline_authorization_unavailable", "Offline playback grants are unavailable.")
		return
	}
	token, err := handler.offlineAuthorization.IssueGrant(offlineauthorization.GrantClaims{
		Progress: handler.offlineProgress(request, principal),
		ID:       grantID, Subject: account, Installation: input.InstallationID, Environment: handler.deployment.Mode,
		LibraryID: location.LibraryID, SceneID: input.SceneID, EditionID: location.EditionID, PresentationID: location.PresentationID,
		RenditionID: input.RenditionID, SHA256: content, SizeBytes: size, PolicyRevision: policy.Revision,
		Permissions: offlineauthorization.Permissions{Immersive: clientXRModeAllowed("immersive", policy.Rules),
			Passthrough: clientXRModeAllowed("passthrough", policy.Rules), MixedReality: clientXRModeAllowed("mixed_reality", policy.Rules)},
	}, now, expiresAt)
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "offline_authorization_unavailable", "Offline playback grant could not be issued.")
		return
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, map[string]any{"grantId": grantID, "token": token, "issuedAt": now, "expiresAt": expiresAt,
		"refreshAfter": now.Add(expiresAt.Sub(now) / 2).Truncate(time.Second)})
}

// checkOfflineGrants reports the state of an installation's grants so a
// device that is online learns of revocation.
func (handler *Handler) checkOfflineGrants(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok || handler.offlineGrantsUnavailable(response, request) {
		return
	}
	var input offlineGrantStatusRequest
	err := decodeJSONBody(response, request, &input)
	input.InstallationID = canonicalPlaybackSelectorUUID(input.InstallationID)
	canonicalOfflineGrantIDs(input.GrantIDs)
	if err != nil || !offlineauthorization.ValidUUID(input.InstallationID) ||
		len(input.GrantIDs) == 0 || len(input.GrantIDs) > 1000 || !uniqueGrantIDs(input.GrantIDs) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_offline_grant_request", "The offline playback grant request is invalid.")
		return
	}
	now := time.Now().UTC()
	records, err := handler.offlineGrants.OfflineGrants(request.Context(), handler.deployment.Mode, PrincipalIdentityDigest(principal), input.InstallationID, input.GrantIDs, now)
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "offline_authorization_unavailable", "Offline playback grants are unavailable.")
		return
	}
	_, authorityErr := handler.authorizePrincipal(request, CommandDownloadOriginal)
	known := make(map[string]storage.OfflineGrant, len(records))
	policies := map[string]storage.EffectiveClientPolicy{}
	for _, record := range records {
		known[record.ID] = record
		if _, resolved := policies[record.LibraryID]; resolved || authorityErr != nil || !record.RevokedAt.IsZero() {
			continue
		}
		policy, err := handler.resolveClientPolicy(request, principal, record.LibraryID, "")
		if err != nil {
			writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "Download policy is unavailable.")
			return
		}
		policies[record.LibraryID] = policy
	}
	// A converted copy's grant does not need original media.
	permitted := func(record storage.OfflineGrant) bool {
		if record.Converted {
			return convertedDownloadPermitted(policies[record.LibraryID])
		}
		return offlinePolicyPermitted(policies[record.LibraryID])
	}
	statuses := make([]offlineGrantStatus, 0, len(input.GrantIDs))
	for _, id := range input.GrantIDs {
		record, found := known[id]
		status := offlineGrantStatus{GrantID: id, Status: "active"}
		switch {
		case !found:
			status.Status = "unknown"
		case !record.RevokedAt.IsZero():
			status.Status, status.Reason = "revoked", "revoked"
		case !record.ExpiresAt.After(now):
			status.Status = "expired"
		case authorityErr != nil:
			status.Status, status.Reason = "revoked", "authority"
		case !permitted(record):
			status.Status, status.Reason = "revoked", "policy"
		}
		statuses = append(statuses, status)
	}
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, map[string]any{"checkedAt": now.Truncate(time.Second), "grants": statuses})
}

// revokeOfflineGrants lets an account revoke its own grants: listed grants
// of one installation, a whole installation, or every installation.
func (handler *Handler) revokeOfflineGrants(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok || handler.offlineGrantsUnavailable(response, request) || !handler.offlineGrantAdmitted(response, request, handler.offlineGrantRevokeLimiter, principal) {
		return
	}
	var input offlineGrantRevocationRequest
	err := decodeJSONBody(response, request, &input)
	input.InstallationID = canonicalPlaybackSelectorUUID(input.InstallationID)
	canonicalOfflineGrantIDs(input.GrantIDs)
	valid := err == nil
	switch input.Scope {
	case "grants":
		valid = valid && offlineauthorization.ValidUUID(input.InstallationID) && len(input.GrantIDs) > 0 && len(input.GrantIDs) <= 1000 && uniqueGrantIDs(input.GrantIDs)
	case "installation":
		valid = valid && offlineauthorization.ValidUUID(input.InstallationID) && input.GrantIDs == nil
	case "account":
		valid = valid && input.InstallationID == "" && input.GrantIDs == nil
	default:
		valid = false
	}
	if !valid {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_offline_grant_request", "The offline playback grant request is invalid.")
		return
	}
	revoked, err := handler.offlineGrants.RevokeOfflineGrants(request.Context(), storage.OfflineGrantRevocation{Environment: handler.deployment.Mode,
		AccountID: PrincipalIdentityDigest(principal), InstallationID: input.InstallationID, GrantIDs: input.GrantIDs}, time.Now().UTC())
	if err == nil && input.Scope != "grants" {
		// Signing out or losing a device also ends its downloads in progress.
		err = handler.endDeviceDownloads(request.Context(), storage.DeviceDownloadRevocation{Environment: handler.deployment.Mode,
			AccountID: PrincipalIdentityDigest(principal), InstallationID: input.InstallationID})
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "offline_authorization_unavailable", "Offline playback grants are unavailable.")
		return
	}
	handler.recordAuthorizationAuditTarget(request, principal, "offline_grant.revoke."+input.Scope, "succeeded",
		offlineGrantAuditTarget(PrincipalIdentityDigest(principal), input.InstallationID, revoked))
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, map[string]any{"revoked": revoked})
}

// adminRevokeOfflineGrants revokes another account's grants, all of them or
// one installation's.
func (handler *Handler) adminRevokeOfflineGrants(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandAdmin)
	if !ok || handler.offlineGrantsUnavailable(response, request) || !handler.offlineGrantAdmitted(response, request, handler.offlineGrantRevokeLimiter, principal) {
		return
	}
	var input offlineGrantAdminRevocationRequest
	err := decodeJSONBody(response, request, &input)
	input.InstallationID = canonicalPlaybackSelectorUUID(input.InstallationID)
	if err != nil || len(input.AccountID) != 64 || strings.Trim(input.AccountID, "0123456789abcdef") != "" ||
		input.InstallationID != "" && !offlineauthorization.ValidUUID(input.InstallationID) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_offline_grant_request", "The offline playback grant request is invalid.")
		return
	}
	revoked, err := handler.offlineGrants.RevokeOfflineGrants(request.Context(), storage.OfflineGrantRevocation{Environment: handler.deployment.Mode,
		AccountID: input.AccountID, InstallationID: input.InstallationID}, time.Now().UTC())
	if err == nil {
		err = handler.endDeviceDownloads(request.Context(), storage.DeviceDownloadRevocation{Environment: handler.deployment.Mode,
			AccountID: input.AccountID, InstallationID: input.InstallationID})
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "offline_authorization_unavailable", "Offline playback grants are unavailable.")
		return
	}
	handler.recordAuthorizationAuditTarget(request, principal, "offline_grant.admin_revoke", "succeeded",
		offlineGrantAuditTarget(input.AccountID, input.InstallationID, revoked))
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, map[string]any{"revoked": revoked})
}

// offlineGrantAuditTarget names a revocation's account, installation (or all)
// and count with opaque ids only.
func offlineGrantAuditTarget(account, installation string, revoked int64) string {
	if installation == "" {
		installation = "all"
	}
	return fmt.Sprintf("account=%s installation=%s revoked=%d", account, installation, revoked)
}

// canonicalOfflineGrantIDs lowercases UUID hex digits in place, since clients
// may encode UUIDs in either case; duplicates that differ only in case are then
// rejected by uniqueGrantIDs.
func canonicalOfflineGrantIDs(ids []string) {
	for index, id := range ids {
		ids[index] = canonicalPlaybackSelectorUUID(id)
	}
}

func uniqueGrantIDs(ids []string) bool {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !offlineauthorization.ValidUUID(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}
