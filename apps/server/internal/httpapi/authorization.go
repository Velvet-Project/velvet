package httpapi

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/adminauth"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type PrincipalKind string

const (
	PrincipalOIDCUser    PrincipalKind = "oidc_user"
	PrincipalLocalAdmin  PrincipalKind = "local_admin"
	PrincipalDeviceToken PrincipalKind = "device_token"
	// PrincipalUserDevice is a media player acting for its owner through an
	// account-bound device credential. It carries the owner's
	// issuer and subject, so per-user data and client policy are the
	// owner's, and authorizes as an ordinary user that only reads the
	// catalog: never administrative, never a catalog writer.
	PrincipalUserDevice PrincipalKind = "user_device"
)

// ProtocolServiceSubject is the subject of the protocol service token
// (VELVET_PROTOCOL_SERVICE_TOKEN), the only identity allowed to present a
// device credential on a player's behalf.
const ProtocolServiceSubject = "protocol-service"

// BootstrapDeviceSubject is the subject of the bootstrap device token
// (VELVET_BOOTSTRAP_DEVICE_TOKEN), which the Web gateway uses as its own
// catalog and gateway credential.
const BootstrapDeviceSubject = "bootstrap-device"

type Command string

type Role string

const (
	CommandReadCatalog      Command = "catalog.read"
	CommandWriteCatalog     Command = "catalog.write"
	CommandAdmin            Command = "server.admin"
	CommandDownloadOriginal Command = "media.original.download"
	CommandUseExtension     Command = "extension.use"
	CommandTriggerScan      Command = "scan.trigger"
	// Compatibility aliases keep handler-local guards aligned with the central policy.
	CommandReadCatalogScene      = CommandReadCatalog
	CommandManageCatalog         = CommandWriteCatalog
	RoleUser                Role = "user"
	RoleAdmin               Role = "admin"
)

var (
	ErrUnauthenticated = errors.New("authentication required")
	ErrForbidden       = errors.New("command is not authorized")
)

type Principal struct {
	Kind    PrincipalKind
	Issuer  string
	Subject string
	Roles   []string
	Scopes  []string
	// CredentialID names the device credential of a user device principal.
	CredentialID string
}

// principalIdentity keeps principals distinct when they reuse a subject string.
// OIDC subjects are issuer-local, and a device token is a different kind. A
// user device is its owner: it shares the owner's playback sessions,
// download accounting and offline grant account.
func principalIdentity(principal Principal) string {
	kind := principal.Kind
	if kind == PrincipalUserDevice {
		kind = PrincipalOIDCUser
		if principal.Issuer == adminauth.Issuer {
			kind = PrincipalLocalAdmin
		}
	}
	return string(kind) + "\x00" + principal.Issuer + "\x00" + principal.Subject
}

// isAccountSession excludes restricted player and service credentials.
func isAccountSession(principal Principal) bool {
	return principal.Kind == PrincipalOIDCUser || principal.Kind == PrincipalLocalAdmin
}

// hasAccountIdentity includes the owner's restricted media player sessions.
func hasAccountIdentity(principal Principal) bool {
	return isAccountSession(principal) || principal.Kind == PrincipalUserDevice
}

func localAdministratorPrincipal() Principal {
	return Principal{Kind: PrincipalLocalAdmin, Issuer: adminauth.Issuer,
		Subject: adminauth.Subject, Roles: []string{string(RoleAdmin)}}
}

// PrincipalIdentityDigest is the stored owner key for playback sessions and
// download accounting. SubjectDigest(subject) remains the legacy key.
func PrincipalIdentityDigest(principal Principal) string {
	return storage.SubjectDigest(principalIdentity(principal))
}

// PrincipalAdmissionKey is the in-memory rate-limit bucket for one principal.
func PrincipalAdmissionKey(principal Principal) string {
	return principalIdentity(principal)
}

type IdentityResolver interface {
	ResolveIdentity(*http.Request) (Principal, error)
}

type OIDCIdentityClaims struct {
	Issuer  string
	Subject string
	Roles   []string
	Scopes  []string
}

type OIDCAccessTokenVerifier interface {
	VerifyAccessToken(context.Context, string) (OIDCIdentityClaims, error)
}

type principalContextKey struct{}

type BearerIdentityResolver struct {
	Administrator *adminauth.Service
	// DevelopmentAuth is set only after configuration validates explicit developer mode.
	DevelopmentAuth bool
	oidcVerifier    OIDCAccessTokenVerifier
	deviceDigest    [sha256.Size]byte
	deviceScopes    []string
	hasDevice       bool
	devices         []deviceCredential
}

type deviceCredential struct {
	subject string
	digest  [sha256.Size]byte
	scopes  []string
}

func NewBearerIdentityResolver(oidcVerifier OIDCAccessTokenVerifier, deviceToken string,
	deviceScopes ...string) *BearerIdentityResolver {
	resolver := &BearerIdentityResolver{oidcVerifier: oidcVerifier}
	deviceToken = strings.TrimSpace(deviceToken)
	if deviceToken != "" {
		resolver.deviceDigest = sha256.Sum256([]byte(deviceToken))
		resolver.deviceScopes = uniqueValues(deviceScopes)
		if len(resolver.deviceScopes) == 0 {
			resolver.deviceScopes = []string{"catalog:read"}
		}
		resolver.hasDevice = true
	}
	return resolver
}

func (resolver *BearerIdentityResolver) AddDeviceToken(subject, token string, scopes ...string) {
	subject = strings.TrimSpace(subject)
	token = strings.TrimSpace(token)
	if resolver == nil || subject == "" || token == "" {
		return
	}
	resolver.devices = append(resolver.devices, deviceCredential{subject: subject,
		digest: sha256.Sum256([]byte(token)), scopes: uniqueValues(scopes)})
}

func (resolver *BearerIdentityResolver) ResolveIdentity(request *http.Request) (Principal, error) {
	if resolver.DevelopmentAuth && request.Header.Get("Authorization") == "" {
		return localAdministratorPrincipal(), nil
	}
	scheme, token, found := strings.Cut(strings.TrimSpace(request.Header.Get("Authorization")), " ")
	if !found || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return Principal{}, ErrUnauthenticated
	}
	token = strings.TrimSpace(token)
	if strings.HasPrefix(token, "velvet_admin_") {
		if _, ok := resolver.Administrator.Session(token); ok {
			return localAdministratorPrincipal(), nil
		}
		return Principal{}, ErrUnauthenticated
	}
	if resolver.hasDevice {
		digest := sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare(digest[:], resolver.deviceDigest[:]) == 1 {
			return Principal{Kind: PrincipalDeviceToken, Subject: BootstrapDeviceSubject,
				Scopes: append([]string(nil), resolver.deviceScopes...)}, nil
		}
	}
	for _, device := range resolver.devices {
		digest := sha256.Sum256([]byte(token))
		if subtle.ConstantTimeCompare(digest[:], device.digest[:]) == 1 {
			return Principal{Kind: PrincipalDeviceToken, Subject: device.subject,
				Scopes: append([]string(nil), device.scopes...)}, nil
		}
	}
	if resolver.oidcVerifier == nil {
		return Principal{}, ErrUnauthenticated
	}
	claims, err := resolver.oidcVerifier.VerifyAccessToken(request.Context(), token)
	if err != nil || strings.TrimSpace(claims.Subject) == "" {
		return Principal{}, ErrUnauthenticated
	}
	return Principal{Kind: PrincipalOIDCUser, Issuer: claims.Issuer, Subject: claims.Subject, Roles: claims.Roles, Scopes: claims.Scopes}, nil
}

func (handler *Handler) authorize(request *http.Request, command Command) error {
	_, err := handler.authorizePrincipal(request, command)
	return err
}

func (handler *Handler) authorizePrincipal(request *http.Request, command Command) (Principal, error) {
	principal, cached := request.Context().Value(principalContextKey{}).(Principal)
	if !cached {
		resolved, err := handler.identityResolver.ResolveIdentity(request)
		resolved, err = handler.applyDeviceCredential(request, resolved, err)
		var failure *deviceCredentialFailure
		if errors.As(err, &failure) {
			return Principal{}, err
		}
		if err != nil || resolved.Subject == "" ||
			(!isAccountSession(resolved) && resolved.Kind != PrincipalDeviceToken && resolved.Kind != PrincipalUserDevice) {
			return Principal{}, ErrUnauthenticated
		}
		principal = resolved
	}
	if principal.Kind == PrincipalUserDevice {
		// A media player reads the catalog, plays, and keeps its owner's
		// user data, all of which are catalog reads. It downloads originals
		// (media:download) only while its owner's effective client policy
		// allows downloads. Nothing else.
		if command == CommandReadCatalog {
			return principal, nil
		}
		if command == CommandDownloadOriginal && handler.devicePrincipalMayDownload(request, principal) {
			return principal, nil
		}
		return principal, ErrForbidden
	}
	if isAdministrativePrincipal(principal) {
		return principal, nil
	}
	if command == CommandReadCatalog && principal.Kind == PrincipalOIDCUser &&
		containsValue(principal.Roles, string(RoleUser)) {
		return principal, nil
	}
	if command == CommandUseExtension && principal.Kind == PrincipalOIDCUser &&
		containsValue(principal.Roles, string(RoleUser)) {
		return principal, nil
	}
	if command == CommandReadCatalog && principal.Kind == PrincipalDeviceToken &&
		containsValue(principal.Scopes, "catalog:read") {
		return principal, nil
	}
	if command == CommandWriteCatalog && principal.Kind == PrincipalDeviceToken &&
		containsValue(principal.Scopes, "catalog:write") {
		return principal, nil
	}
	if command == CommandDownloadOriginal && principal.Kind == PrincipalDeviceToken &&
		containsValue(principal.Scopes, "media:download") {
		return principal, nil
	}
	if command == CommandTriggerScan && principal.Kind == PrincipalDeviceToken &&
		containsValue(principal.Scopes, "scan:trigger") {
		return principal, nil
	}
	if command == CommandDownloadOriginal && principal.Kind == PrincipalOIDCUser &&
		containsValue(principal.Roles, string(RoleUser)) && containsValue(principal.Scopes, "media:download") {
		return principal, nil
	}
	return principal, ErrForbidden
}

func (handler *Handler) requireAuthorization(response http.ResponseWriter, request *http.Request,
	command Command) (Principal, bool) {
	principal, err := handler.authorizePrincipal(request, command)
	if err != nil {
		writeAuthorizationError(response, request, err)
		return Principal{}, false
	}
	return principal, true
}

func containsValue(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}

func isAdministrativePrincipal(principal Principal) bool {
	return isAccountSession(principal) && containsValue(principal.Roles, string(RoleAdmin)) ||
		principal.Kind == PrincipalDeviceToken && containsValue(principal.Scopes, "server:admin")
}

func writeAuthorizationError(response http.ResponseWriter, request *http.Request, err error) {
	var failure *deviceCredentialFailure
	if errors.As(err, &failure) {
		switch failure.status {
		case http.StatusTooManyRequests:
			response.Header().Set("Retry-After", strconv.Itoa(max(1, int(failure.retryAfter.Seconds()))))
		case http.StatusServiceUnavailable:
			response.Header().Set("Retry-After", "30")
		default:
			response.Header().Set("WWW-Authenticate", `Bearer realm="velvet"`)
		}
		writeAPIError(response, request, failure.status, failure.code, failure.message)
		return
	}
	if errors.Is(err, ErrUnauthenticated) {
		response.Header().Set("WWW-Authenticate", `Bearer realm="velvet"`)
		writeAPIError(response, request, http.StatusUnauthorized, "authentication_required", "Authentication is required.")
		return
	}
	writeAPIError(response, request, http.StatusForbidden, "command_forbidden", "This identity cannot perform the requested command.")
}

func (handler *Handler) recordAuthorizationAudit(request *http.Request, principal Principal,
	action, outcome string) bool {
	return handler.recordAuthorizationAuditTarget(request, principal, action, outcome, "")
}

// recordAuthorizationAuditTarget also records what the action applied to.
// target holds opaque ids and counts only, never tokens or credentials.
func (handler *Handler) recordAuthorizationAuditTarget(request *http.Request, principal Principal,
	action, outcome, target string) bool {
	params := authorizationAuditParams(request, principal, action, outcome, target)
	// A client disconnect must not erase the authorization decision. Keep
	// the audit synchronous and bounded, and still fail closed on a store error.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(request.Context()), 2*time.Second)
	defer cancel()
	_, err := handler.audit.RecordAuthorizationAuditEvent(ctx, params)
	if err != nil {
		slog.Error("record authorization audit event", "request_id", params.RequestID,
			"action", action, "outcome", outcome, "error_code", "audit_write_failed")
		return false
	}
	return true
}

// authorizationAuditParams is the redacted audit record of principal's
// action, for callers that write it in their own transaction.
func authorizationAuditParams(request *http.Request, principal Principal,
	action, outcome, target string) storage.RecordAuthorizationAuditEventParams {
	actorKind := string(principal.Kind)
	actorRole := "unmapped"
	subject := principal.Subject
	if subject == "" {
		actorKind = "anonymous"
		actorRole = "unauthenticated"
		subject = "anonymous"
	} else if principal.Kind == PrincipalDeviceToken || principal.Kind == PrincipalUserDevice {
		// The published audit vocabulary names every device credential a
		// device token; a user device is recorded under its owner's subject.
		actorKind = string(PrincipalDeviceToken)
		actorRole = "device"
	} else if containsValue(principal.Roles, string(RoleAdmin)) {
		actorRole = string(RoleAdmin)
	} else if containsValue(principal.Roles, string(RoleUser)) {
		actorRole = string(RoleUser)
	}
	digest := sha256.Sum256([]byte(subject))
	requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
	return storage.RecordAuthorizationAuditEventParams{ActorKind: actorKind,
		ActorSubjectDigest: hex.EncodeToString(digest[:]), ActorRole: actorRole,
		Action: action, Outcome: outcome, RequestID: requestID, Target: target}
}
