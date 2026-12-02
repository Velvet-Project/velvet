package httpapi

import (
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/devicecredential"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Headers the Web gateway's protocol adapters send, together with the
// protocol service token, to act as a player's owner. Core
// ignores them from every other identity: a request carrying a credential
// without the protocol service token is refused, so a credential is never
// accepted from a player, a browser or the network directly.
const (
	// DeviceCredentialHeader carries base64("username:code"), as Basic does.
	DeviceCredentialHeader = "Velvet-Device-Credential"
	// DeviceProtocolHeader names the adapter: jellyfin, deovr, heresphere or browser.
	DeviceProtocolHeader = "Velvet-Device-Protocol"
	// DeviceSourceHeader is the player's address as the gateway saw it,
	// which keys the per-source failure budget.
	DeviceSourceHeader = "Velvet-Device-Source"

	deviceCredentialsPath     = "/api/v1/account/device-credentials"
	maxDeviceCredentialHeader = 256
)

// isDeviceCredentialPath reports the operations whose every answer, refusals
// from central authorization included, is Cache-Control: no-store.
func isDeviceCredentialPath(path string) bool {
	for _, prefix := range []string{deviceCredentialsPath, "/api/v1/admin/device-credentials", "/api/v1/device-credentials",
		"/api/v1/account/device-pairings"} {
		if path == prefix || strings.HasPrefix(path, prefix+"/") {
			return true
		}
	}
	return false
}

// Per-principal admission for credential creation.
const (
	deviceCredentialCreateBurst  = 30
	deviceCredentialCreateRefill = time.Hour
	maxDeviceCredentialRateUsers = 10_000
)

// deviceCredentialFailure is a refused device credential that answers other
// than the generic 401, for the protocol service only: 429 when a failure
// budget refused the attempt, 401 device_credential_unusable for a credential
// that exists but cannot be used now (the gateway must not count it as a
// guess), and 503 when credentials cannot be verified at all. Players never
// see these: the gateway maps every outcome to its protocol's one generic
// error. It is an authentication failure (errors.Is ErrUnauthenticated).
type deviceCredentialFailure struct {
	status     int
	code       string
	message    string
	retryAfter time.Duration
}

func (failure *deviceCredentialFailure) Error() string { return failure.message }
func (failure *deviceCredentialFailure) Is(target error) bool {
	return target == ErrUnauthenticated
}

var (
	errDeviceCredentialUnusable = &deviceCredentialFailure{status: http.StatusUnauthorized,
		code: "device_credential_unusable", message: "Authentication is required."}
	errDeviceCredentialsUnavailable = &deviceCredentialFailure{status: http.StatusServiceUnavailable,
		code: "device_credentials_unavailable", message: "Media player credentials cannot be verified right now."}
)

// applyDeviceCredential turns the protocol service's request carrying a
// device credential into the credential owner's user device principal. Any
// failure is the generic authentication error (or 429 when throttled), so a
// caller learns nothing about which part was wrong. Without a credential
// header the resolved principal is returned unchanged; an OIDC principal is
// also recorded as its credentials' owner being active (or disabled).
func (handler *Handler) applyDeviceCredential(request *http.Request, resolved Principal, err error) (Principal, error) {
	raw := request.Header.Values(DeviceCredentialHeader)
	if len(raw) == 0 {
		if err == nil && resolved.Kind == PrincipalOIDCUser && handler.deviceCredentials != nil && resolved.Subject != "" {
			revoked := handler.deviceCredentials.ObserveOwner(request.Context(), devicecredential.Owner{Issuer: resolved.Issuer,
				Subject: resolved.Subject, AccountID: PrincipalIdentityDigest(resolved)},
				containsValue(resolved.Roles, string(RoleUser)) || containsValue(resolved.Roles, string(RoleAdmin)))
			if revoked > 0 {
				// The owner signed in without a role that may use Velvet.
				handler.recordAuthorizationAuditTarget(request, resolved, "device_credential.revalidate", "owner_disabled",
					fmt.Sprintf("revoked=%d", revoked))
			}
		}
		return resolved, err
	}
	if err != nil || resolved.Kind != PrincipalDeviceToken || resolved.Subject != ProtocolServiceSubject || len(raw) != 1 {
		return Principal{}, ErrUnauthenticated
	}
	if handler.deviceCredentials == nil {
		return Principal{}, errDeviceCredentialsUnavailable
	}
	username, code := decodeDeviceCredentialHeader(raw[0])
	result, authErr := handler.deviceCredentials.Authenticate(request.Context(), devicecredential.Attempt{
		Username: username, Code: code, Protocol: deviceProtocol(request.Header.Get(DeviceProtocolHeader)),
		Source: deviceSource(request),
	})
	var rejection *devicecredential.Rejection
	if errors.As(authErr, &rejection) {
		handler.noticeUnusableDeviceCredential(request, rejection)
		for _, burst := range rejection.Bursts {
			handler.recordAuthorizationAuditTarget(request, Principal{}, "device_credential.authenticate", "failure_burst",
				fmt.Sprintf("scope=%s key=%s failures=%d", burst.Scope, burst.Key, burst.Failures))
		}
		if rejection.RetryAfter > 0 {
			return Principal{}, &deviceCredentialFailure{status: http.StatusTooManyRequests, code: "device_credential_throttled",
				message: "Too many failed sign-in attempts; retry later.", retryAfter: rejection.RetryAfter}
		}
		if rejection.Unusable {
			return Principal{}, errDeviceCredentialUnusable
		}
		return Principal{}, ErrUnauthenticated
	}
	if authErr != nil {
		// A store outage is not a wrong guess: the gateway answers 503 and
		// counts nothing.
		slog.Error("verify device credential", "error_code", "device_credential_store_failed")
		return Principal{}, errDeviceCredentialsUnavailable
	}
	return userDevicePrincipal(result), nil
}

func decodeDeviceCredentialHeader(value string) (username, code string) {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > maxDeviceCredentialHeader {
		return "", ""
	}
	decoded, err := base64.StdEncoding.DecodeString(value)
	if err != nil {
		return "", ""
	}
	username, code, _ = strings.Cut(string(decoded), ":")
	return username, code
}

func deviceProtocol(value string) string {
	switch value = strings.ToLower(strings.TrimSpace(value)); value {
	case devicecredential.ProtocolJellyfin, devicecredential.ProtocolDeoVR, devicecredential.ProtocolHereSphere,
		devicecredential.ProtocolBrowser:
		return value
	}
	return ""
}

// deviceSource is the player's address the gateway forwarded (an address,
// or the /64 an IPv6 client is budgeted under), or the direct peer when it
// sent none or something else. It is trusted only from the protocol service.
func deviceSource(request *http.Request) string {
	value := strings.TrimSpace(request.Header.Get(DeviceSourceHeader))
	if address, err := netip.ParseAddr(value); err == nil {
		return address.Unmap().String()
	}
	if prefix, err := netip.ParsePrefix(value); err == nil {
		return prefix.Masked().String()
	}
	host, _, err := net.SplitHostPort(request.RemoteAddr)
	if err != nil {
		return request.RemoteAddr
	}
	return host
}

type deviceCredentialView struct {
	ID            string     `json:"id"`
	DeviceName    string     `json:"deviceName"`
	Purpose       string     `json:"purpose"`
	CreatedAt     time.Time  `json:"createdAt"`
	LastUsedAt    *time.Time `json:"lastUsedAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
	Paired        bool       `json:"paired"`
	ClientName    string     `json:"clientName"`
	ClientVersion string     `json:"clientVersion"`
}

// deviceCredentialResponse answers a credential. A paired player that named
// no device is named by its client; one that named neither has an empty
// deviceName, and clients show their own translated label for it.
func deviceCredentialResponse(credential storage.DeviceCredential) deviceCredentialView {
	name := credential.DeviceName
	if name == "" {
		name = credential.ClientName
	}
	view := deviceCredentialView{ID: credential.ID, DeviceName: name, Purpose: credential.Purpose,
		CreatedAt: credential.CreatedAt.UTC(), ExpiresAt: credential.ExpiresAt.UTC(),
		Paired: credential.SecretKind == storage.DeviceCredentialTokenSecret, ClientName: credential.ClientName,
		ClientVersion: credential.ClientVersion}
	if !credential.LastUsedAt.IsZero() {
		used := credential.LastUsedAt.UTC()
		view.LastUsedAt = &used
	}
	return view
}

// deviceCredentialManager admits the signed-in account to credential
// management: an OIDC user principal only. A device credential or any other
// device token cannot list, create or revoke credentials, so a leaked player
// credential cannot extend its own access past revocation.
func (handler *Handler) deviceCredentialManager(response http.ResponseWriter, request *http.Request) (Principal, bool) {
	response.Header().Set("Cache-Control", "no-store")
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return Principal{}, false
	}
	if principal.Kind != PrincipalOIDCUser {
		writeAPIError(response, request, http.StatusForbidden, "device_credential_forbidden",
			"Sign in to Velvet to manage media player credentials.")
		return Principal{}, false
	}
	if handler.deviceCredentials == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_credentials_unavailable",
			"Media player credentials are not configured on this server.")
		return Principal{}, false
	}
	return principal, true
}

func (handler *Handler) listDeviceCredentials(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.deviceCredentialManager(response, request)
	if !ok {
		return
	}
	credentials, err := handler.deviceCredentials.List(request.Context(), PrincipalIdentityDigest(principal))
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_credentials_unavailable",
			"Media player credentials are unavailable.")
		return
	}
	items := make([]deviceCredentialView, 0, len(credentials))
	for _, credential := range credentials {
		items = append(items, deviceCredentialResponse(credential))
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *Handler) createDeviceCredential(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.deviceCredentialManager(response, request)
	if !ok {
		return
	}
	if allowed, retryAfter := handler.deviceCredentialLimiter.allow(PrincipalAdmissionKey(principal), time.Now()); !allowed {
		response.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())+1))
		writeAPIError(response, request, http.StatusTooManyRequests, "device_credential_rate_limited",
			"Too many media player credentials were created; retry later.")
		return
	}
	var input struct {
		DeviceName    string `json:"deviceName"`
		Purpose       string `json:"purpose"`
		ExpiresInDays *int   `json:"expiresInDays"`
	}
	if err := decodeJSONBody(response, request, &input); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_device_credential_request",
			"The media player credential request is invalid.")
		return
	}
	days := 0
	if input.ExpiresInDays != nil {
		if days = *input.ExpiresInDays; days < 1 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_device_credential_request",
				"The media player credential request is invalid.")
			return
		}
	}
	account := PrincipalIdentityDigest(principal)
	issued, err := handler.deviceCredentials.Create(request.Context(), devicecredential.Owner{Issuer: principal.Issuer,
		Subject: principal.Subject, AccountID: account}, input.DeviceName, input.Purpose, days)
	switch {
	case errors.Is(err, devicecredential.ErrInvalid):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_device_credential_request",
			"The media player credential request is invalid.")
		return
	case errors.Is(err, devicecredential.ErrLimit):
		writeAPIError(response, request, http.StatusConflict, "device_credential_limit",
			"This account holds the most media player credentials of this kind; revoke one first.")
		return
	case err != nil:
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_credentials_unavailable",
			"Media player credentials are unavailable.")
		return
	}
	handler.recordAuthorizationAuditTarget(request, principal, "device_credential.create", "succeeded",
		fmt.Sprintf("credential=%s purpose=%s", issued.Credential.ID, issued.Credential.Purpose))
	// The code is answered exactly once and never stored or logged.
	writeJSON(response, http.StatusCreated, map[string]any{"credential": deviceCredentialResponse(issued.Credential),
		"username": issued.Username, "code": devicecredential.FormatCode(issued.Code)})
}

func (handler *Handler) revokeDeviceCredential(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.deviceCredentialManager(response, request)
	if !ok {
		return
	}
	id := request.PathValue("credentialId")
	revoked, err := handler.deviceCredentials.Revoke(request.Context(), PrincipalIdentityDigest(principal), id)
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_credentials_unavailable",
			"Media player credentials are unavailable.")
		return
	}
	if !revoked {
		writeAPIError(response, request, http.StatusNotFound, "device_credential_not_found",
			"The media player credential was not found.")
		return
	}
	handler.recordAuthorizationAuditTarget(request, principal, "device_credential.revoke", "succeeded",
		"credential="+strings.ToLower(id))
	response.WriteHeader(http.StatusNoContent)
}

// getCurrentDeviceCredential answers which credential authenticated the
// request. The gateway adapters call it to verify a player's credential
// before serving the player; every other identity gets 403.
func (handler *Handler) getCurrentDeviceCredential(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return
	}
	if principal.Kind != PrincipalUserDevice || handler.deviceCredentials == nil {
		writeAPIError(response, request, http.StatusForbidden, "device_credential_forbidden",
			"Only a media player credential has a current credential.")
		return
	}
	credentials, err := handler.deviceCredentials.List(request.Context(), PrincipalIdentityDigest(principal))
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_credentials_unavailable",
			"Media player credentials are unavailable.")
		return
	}
	for _, credential := range credentials {
		if credential.ID == principal.CredentialID {
			writeJSON(response, http.StatusOK, map[string]any{"credential": deviceCredentialResponse(credential),
				"accountId": PrincipalIdentityDigest(principal)})
			return
		}
	}
	writeAPIError(response, request, http.StatusForbidden, "device_credential_forbidden",
		"Only a media player credential has a current credential.")
}

// revokeAccountDeviceCredentials revokes every media player credential of one
// account, named by its account id (the principal identity digest). For
// administrators only (central authorization): a removed or compromised
// account. Audited with the account id and the count.
func (handler *Handler) revokeAccountDeviceCredentials(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	principal, ok := handler.requireAuthorization(response, request, CommandAdmin)
	if !ok {
		return
	}
	if handler.deviceCredentials == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_credentials_unavailable",
			"Media player credentials are not configured on this server.")
		return
	}
	var input struct {
		AccountID string `json:"accountId"`
	}
	if err := decodeJSONBody(response, request, &input); err != nil || !expectedAccountPattern.MatchString(input.AccountID) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_device_credential_request",
			"The media player credential request is invalid.")
		return
	}
	revoked, err := handler.deviceCredentials.RevokeAccount(request.Context(), input.AccountID, devicecredential.ReasonAdministrator)
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_credentials_unavailable",
			"Media player credentials are unavailable.")
		return
	}
	handler.recordAuthorizationAuditTarget(request, principal, "device_credential.revoke_account", "succeeded",
		fmt.Sprintf("account=%s revoked=%d", input.AccountID, revoked))
	writeJSON(response, http.StatusOK, map[string]any{"revoked": revoked})
}

// revokeDeviceCredentialsOnLogout revokes every media player credential of the
// account an identity provider's back-channel logout token names. Only the
// protocol service (the Web gateway, when VELVET_REVOKE_DEVICE_TOKENS_ON_LOGOUT
// is on) may call it, and it cannot name an account: Core verifies the raw
// logout token itself (signature against the provider's keys, issuer,
// audience, freshness, the logout event, a subject, no nonce), derives the
// account from the verified issuer and subject, and accepts each token id once
// (kept in its own store until the token is too old). A stolen protocol
// service token therefore revokes nothing without a fresh logout token signed
// by the identity provider for that account.
func (handler *Handler) revokeDeviceCredentialsOnLogout(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !ok {
		return
	}
	if principal.Kind != PrincipalDeviceToken || principal.Subject != ProtocolServiceSubject {
		handler.recordAuthorizationAudit(request, principal, "device_credential.revoke_on_logout", "denied")
		writeAuthorizationError(response, request, ErrForbidden)
		return
	}
	if handler.deviceCredentials == nil || handler.logoutTokens == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "logout_revocation_unavailable",
			"Back-channel logout revocation is not configured on this server.")
		return
	}
	var input struct {
		LogoutToken string `json:"logoutToken"`
	}
	if err := decodeJSONBody(response, request, &input); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_logout_token", "The logout token is invalid.")
		return
	}
	claims, err := handler.logoutTokens.VerifyLogoutToken(request.Context(), input.LogoutToken)
	if err != nil {
		handler.recordAuthorizationAudit(request, principal, "device_credential.revoke_on_logout", "rejected")
		writeAPIError(response, request, http.StatusBadRequest, "invalid_logout_token", "The logout token is invalid.")
		return
	}
	account, revoked, err := handler.deviceCredentials.RevokeOnLogout(request.Context(), claims.Issuer, claims.Subject,
		claims.TokenID, claims.ReplayUntil())
	switch {
	case errors.Is(err, devicecredential.ErrLogoutReplayed):
		handler.recordAuthorizationAuditTarget(request, principal, "device_credential.revoke_on_logout", "replayed",
			"account="+account)
		writeAPIError(response, request, http.StatusConflict, "logout_token_replayed", "The logout token was already used.")
		return
	case err != nil:
		writeAPIError(response, request, http.StatusServiceUnavailable, "device_credentials_unavailable",
			"Media player credentials are unavailable.")
		return
	}
	handler.recordAuthorizationAuditTarget(request, principal, "device_credential.revoke_on_logout", "succeeded",
		fmt.Sprintf("account=%s revoked=%d", account, revoked))
	writeJSON(response, http.StatusOK, map[string]any{"revoked": revoked})
}
