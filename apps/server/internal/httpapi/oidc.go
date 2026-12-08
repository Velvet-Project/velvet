package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

type oidcAccessTokenVerifier struct {
	verifier *oidc.IDTokenVerifier
	issuer   string
	clientID string
}

// OIDCProviderConfig is an operator-approved issuer and audience pair.
// Subjects are qualified by the verified issuer for user-data operations.
type OIDCProviderConfig struct {
	Issuer   string
	ClientID string
}

type oidcAccessTokenVerifiers struct {
	verifiers []*oidcAccessTokenVerifier
	// lastRejectionLog is the monotonic time of the last rejection debug log,
	// in nanoseconds since oidcRejectionLogEpoch plus one interval (zero never logged).
	lastRejectionLog atomic.Int64
	logger           *slog.Logger // nil logs to slog.Default()
}

// oidcRejectionLogInterval bounds rejection debug logs to one per interval.
const oidcRejectionLogInterval = 10 * time.Second

var oidcRejectionLogEpoch = time.Now()

func NewOIDCAccessTokenVerifier(ctx context.Context, issuer, clientID string, additional ...OIDCProviderConfig) (OIDCAccessTokenVerifier, error) {
	providers := append([]OIDCProviderConfig{{Issuer: issuer, ClientID: clientID}}, additional...)
	verifiers := &oidcAccessTokenVerifiers{verifiers: make([]*oidcAccessTokenVerifier, 0, len(providers))}
	for _, configured := range providers {
		if strings.TrimSpace(configured.Issuer) == "" || strings.TrimSpace(configured.ClientID) == "" {
			return nil, fmt.Errorf("OIDC issuer and client ID must not be empty")
		}
		issuer := strings.TrimSpace(configured.Issuer)
		provider, err := oidc.NewProvider(ctx, issuer)
		if err != nil {
			return nil, fmt.Errorf("discover OIDC provider: %w", err)
		}
		clientID := strings.TrimSpace(configured.ClientID)
		verifiers.verifiers = append(verifiers.verifiers, &oidcAccessTokenVerifier{issuer: issuer, clientID: clientID,
			verifier: provider.Verifier(&oidc.Config{ClientID: clientID})})
	}
	return verifiers, nil
}

// OIDCVerifierClients lists the issuer/client pairs a verifier from
// NewOIDCAccessTokenVerifier accepts, primary first, so system info
// advertises exactly what validation trusts. Other verifiers list none.
func OIDCVerifierClients(verifier OIDCAccessTokenVerifier) []OIDCProviderConfig {
	verifiers, ok := verifier.(*oidcAccessTokenVerifiers)
	if !ok || verifiers == nil {
		return nil
	}
	clients := make([]OIDCProviderConfig, 0, len(verifiers.verifiers))
	for _, configured := range verifiers.verifiers {
		clients = append(clients, OIDCProviderConfig{Issuer: configured.issuer, ClientID: configured.clientID})
	}
	return clients
}

func (verifiers *oidcAccessTokenVerifiers) VerifyAccessToken(ctx context.Context, rawToken string) (OIDCIdentityClaims, error) {
	// Only preconfigured providers are consulted. Token claims never select a discovery URL.
	for _, verifier := range verifiers.verifiers {
		if claims, err := verifier.VerifyAccessToken(ctx, rawToken); err == nil {
			return claims, nil
		}
	}
	verifiers.logRejection(ctx, rawToken)
	return OIDCIdentityClaims{}, ErrUnauthenticated
}

// logRejection logs a rejected JWT's unverified iss and aud at debug level, at
// most once per interval, so an operator can see which issuer or client a
// native app signed in with. The token itself is never logged.
func (verifiers *oidcAccessTokenVerifiers) logRejection(ctx context.Context, rawToken string) {
	logger := verifiers.logger
	if logger == nil {
		logger = slog.Default()
	}
	if !logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	// Monotonic, so a wall-clock step back cannot silence the log.
	now := int64(time.Since(oidcRejectionLogEpoch)) + int64(oidcRejectionLogInterval)
	last := verifiers.lastRejectionLog.Load()
	if now-last < int64(oidcRejectionLogInterval) {
		return
	}
	issuer, audience, ok := unverifiedIssuerAndAudience(rawToken)
	if !ok || !verifiers.lastRejectionLog.CompareAndSwap(last, now) {
		return
	}
	logger.DebugContext(ctx, "OIDC bearer token rejected", "token_issuer", issuer, "token_audience", audience)
}

// unverifiedIssuerAndAudience reads iss and aud from a JWT payload without
// verifying it. Only for diagnostics: the values are attacker-controlled.
func unverifiedIssuerAndAudience(rawToken string) (string, []string, bool) {
	_, rest, found := strings.Cut(rawToken, ".")
	payload, _, found2 := strings.Cut(rest, ".")
	if !found || !found2 || payload == "" || len(payload) > 16<<10 {
		return "", nil, false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return "", nil, false
	}
	var claims struct {
		Issuer   string          `json:"iss"`
		Audience json.RawMessage `json:"aud"`
	}
	if json.Unmarshal(decoded, &claims) != nil {
		return "", nil, false
	}
	var audience []string
	var single string
	if json.Unmarshal(claims.Audience, &single) == nil {
		audience = []string{single}
	} else if json.Unmarshal(claims.Audience, &audience) != nil {
		audience = nil
	}
	if len(audience) > 4 {
		audience = audience[:4]
	}
	for index := range audience {
		audience[index] = truncateLogValue(audience[index])
	}
	return truncateLogValue(claims.Issuer), audience, true
}

func truncateLogValue(value string) string {
	const limit = 256
	if len(value) <= limit {
		return value
	}
	return strings.ToValidUTF8(value[:limit], "") + "…"
}

func (verifier *oidcAccessTokenVerifier) VerifyAccessToken(ctx context.Context, rawToken string) (OIDCIdentityClaims, error) {
	token, err := verifier.verifier.Verify(ctx, rawToken)
	if err != nil {
		return OIDCIdentityClaims{}, fmt.Errorf("verify OIDC token: %w", err)
	}
	var claims struct {
		Subject         string   `json:"sub"`
		Scope           string   `json:"scope"`
		Scopes          []string `json:"scp"`
		Roles           []string `json:"roles"`
		AuthorizedParty string   `json:"azp"`
		RealmAccess     struct {
			Roles []string `json:"roles"`
		} `json:"realm_access"`
	}
	if err := token.Claims(&claims); err != nil {
		return OIDCIdentityClaims{}, fmt.Errorf("decode OIDC claims: %w", err)
	}
	if strings.TrimSpace(claims.Subject) == "" {
		return OIDCIdentityClaims{}, ErrUnauthenticated
	}
	if strings.TrimSpace(claims.AuthorizedParty) != "" && claims.AuthorizedParty != verifier.clientID {
		return OIDCIdentityClaims{}, ErrUnauthenticated
	}
	// Bearer tokens must be access tokens, not ID tokens. Acceptance requires positive
	// access-token evidence: a JOSE header typed at+jwt, or an OAuth scope (scope/scp).
	// OIDC ID tokens never define a scope. Authentik access tokens keep the
	// authorization-request nonce and add scope, so nonce alone cannot reject them, and a
	// markerless token with neither typing nor a scope is not an access token either.
	tokenType, typed := joseTokenType(rawToken)
	accessTokenEvidence := (typed && isAccessTokenType(tokenType)) ||
		strings.TrimSpace(claims.Scope) != "" || len(claims.Scopes) > 0
	if !accessTokenEvidence {
		return OIDCIdentityClaims{}, ErrUnauthenticated
	}
	return OIDCIdentityClaims{
		Issuer:  token.Issuer,
		Subject: claims.Subject,
		Scopes:  uniqueValues(append(strings.Fields(claims.Scope), claims.Scopes...)),
		Roles:   normalizeOIDCRoles(append(claims.Roles, claims.RealmAccess.Roles...)),
	}, nil
}

func joseTokenType(rawToken string) (string, bool) {
	header, _, found := strings.Cut(rawToken, ".")
	if !found || len(header) > 4096 {
		return "", false
	}
	decoded, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil {
		return "", false
	}
	var fields struct {
		Type string `json:"typ"`
	}
	if json.Unmarshal(decoded, &fields) != nil || strings.TrimSpace(fields.Type) == "" {
		return "", false
	}
	return strings.TrimSpace(fields.Type), true
}

func isAccessTokenType(tokenType string) bool {
	tokenType = strings.ToLower(strings.TrimSpace(tokenType))
	return tokenType == "at+jwt" || tokenType == "application/at+jwt"
}

func normalizeOIDCRoles(values []string) []string {
	roles := uniqueValues(values)
	if containsValue(roles, string(RoleAdmin)) {
		return []string{string(RoleAdmin)}
	}
	if containsValue(roles, string(RoleUser)) {
		return []string{string(RoleUser)}
	}
	return nil
}

func uniqueValues(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		result = append(result, value)
	}
	return result
}
