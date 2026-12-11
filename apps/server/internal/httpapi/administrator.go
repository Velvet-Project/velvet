package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/adminauth"
)

type administratorSessionResponse struct {
	adminauth.Session
	Issuer     string   `json:"issuer"`
	Subject    string   `json:"subject"`
	Roles      []string `json:"roles"`
	AccountPin string   `json:"accountPin"`
	AccountID  string   `json:"accountId"`
}

func administratorResponse(session adminauth.Session) administratorSessionResponse {
	principal := localAdministratorPrincipal()
	return administratorSessionResponse{Session: session, Issuer: principal.Issuer, Subject: principal.Subject,
		Roles: principal.Roles, AccountPin: principalAccount(principal), AccountID: PrincipalIdentityDigest(principal)}
}

func (handler *Handler) loginAdministrator(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	if handler.administrator == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "administrator_login_unavailable", "Administrator sign-in is not configured.")
		return
	}
	// Core budgets the actual peer, never a caller-supplied forwarding header.
	// Web also budgets individual browsers at its own trusted proxy boundary.
	address := anonymousAuditClientID(request.RemoteAddr)
	for _, budget := range []struct {
		limiter *principalRateLimiter
		key     string
	}{
		{handler.administratorLoginLimiter, address}, {handler.administratorGlobalLimiter, "administrator"},
	} {
		if allowed, wait := budget.limiter.allow(budget.key, time.Now()); !allowed {
			response.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
			writeAPIError(response, request, http.StatusTooManyRequests, "administrator_login_throttled", "Too many sign-in attempts; try again later.")
			return
		}
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decodeStrictJSON(http.MaxBytesReader(response, request.Body, 8<<10), &body); err != nil ||
		len(body.Username) > 64 || len(body.Password) > 1024 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "Provide an administrator username and password.")
		return
	}
	session, err := handler.administrator.Login(body.Username, body.Password)
	if errors.Is(err, adminauth.ErrCredentials) {
		handler.recordAuthorizationAudit(request, Principal{}, "administrator.login", "denied")
		writeAPIError(response, request, http.StatusUnauthorized, "administrator_credentials_invalid", "The username or password is incorrect.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "administrator_login_unavailable", "Administrator sign-in is temporarily unavailable.")
		return
	}
	if !handler.recordAuthorizationAudit(request, localAdministratorPrincipal(), "administrator.login", "succeeded") {
		handler.administrator.Revoke(session.AccessToken)
		writeAPIError(response, request, http.StatusServiceUnavailable, "administrator_login_unavailable", "Administrator sign-in is temporarily unavailable.")
		return
	}
	handler.administratorLoginLimiter.refund(address)
	handler.administratorGlobalLimiter.refund("administrator")
	writeJSON(response, http.StatusOK, administratorResponse(session))
}

func administratorBearer(request *http.Request) string {
	scheme, token, ok := strings.Cut(strings.TrimSpace(request.Header.Get("Authorization")), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func (handler *Handler) getAdministratorSession(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	session, ok := handler.administrator.Session(administratorBearer(request))
	if !ok {
		writeAuthorizationError(response, request, ErrUnauthenticated)
		return
	}
	writeJSON(response, http.StatusOK, administratorResponse(session))
}

func (handler *Handler) logoutAdministrator(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	token := administratorBearer(request)
	if _, ok := handler.administrator.Session(token); !ok {
		writeAuthorizationError(response, request, ErrUnauthenticated)
		return
	}
	handler.administrator.Revoke(token)
	response.WriteHeader(http.StatusNoContent)
}
