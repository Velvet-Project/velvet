package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Velvet-Project/velvet-server/internal/devicecredential"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/gatewaypeer"
)

// The protocol host (Jellyfin plan piece 3, "Protocol host (Core,
// generic)"). Every enabled protocol plugin's prefixes reach Core unchanged
// from the Web gateway, which applies no session, CSRF or SPA handling to
// them. For each request Core:
//
//  1. finds the enabled plugin whose prefix the path starts with (none: 404);
//  2. reads the client's token from every location the manifest accepts (a
//     header, the Token="…" parameter of its Authorization scheme, a query
//     parameter) and resolves it to the paired user's device principal;
//  3. serves a declared fast path itself (image, original, download, HLS),
//     with byte ranges, without the plugin; a fast path Core cannot serve
//     (an ID that is not a Velvet ID, a missing or refused resource) is
//     handed to the plugin, which answers in its protocol's own terms;
//  4. otherwise invokes the plugin with a protocol request, runs its batched
//     broker calls as the principal under the user's effective client policy,
//     and writes the plugin's response after carrying out its directives.
//
// Nothing here knows a particular protocol.

const (
	// maximumProtocolRequestBody bounds a protocol request's body.
	maximumProtocolRequestBody = 256 << 10
	// maximumProtocolResponseBody bounds a plugin response's body.
	maximumProtocolResponseBody = 4 << 20
	// Per-credential admission for plugin-handled routes, and per source
	// address for requests without a credential (public routes).
	protocolCredentialBurst  = 240
	protocolCredentialRefill = 30 * time.Second
	protocolAnonymousBurst   = 60
	protocolAnonymousRefill  = 30 * time.Second
	maxProtocolRateKeys      = 20_000
)

// ProtocolExtensionStore is what the protocol host needs of the extension
// registry beyond ExtensionStore.
type ProtocolExtensionStore interface {
	InvokeProtocol(context.Context, string, json.RawMessage) (extensions.Response, error)
	ProtocolUserID(id, issuer, subject string) (string, error)
}

// protocolHostState is the protocol host's process-local state.
type protocolHostState struct {
	// sessionKey signs playback session tokens and resource grants; a
	// restart invalidates them, as for external playback grants.
	sessionKey   []byte
	credentials  *principalRateLimiter
	anonymous    *principalRateLimiter
	gatewayPeers *gatewaypeer.Set
	grants       protocolGrants
}

func newProtocolHostState(gatewayPeers *gatewaypeer.Set) (protocolHostState, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return protocolHostState{}, err
	}
	return protocolHostState{sessionKey: key, gatewayPeers: gatewayPeers,
		credentials: newPrincipalRateLimiter(protocolCredentialBurst, protocolCredentialRefill, maxProtocolRateKeys),
		anonymous:   newPrincipalRateLimiter(protocolAnonymousBurst, protocolAnonymousRefill, maxProtocolRateKeys),
		grants:      newProtocolGrants()}, nil
}

// protocolRequest is what a protocol plugin receives.
type protocolRequest struct {
	Method         string              `json:"method"`
	Path           string              `json:"path"`
	RawQuery       string              `json:"rawQuery"`
	Query          map[string][]string `json:"query"`
	Headers        map[string]string   `json:"headers"`
	BodyText       *string             `json:"bodyText,omitempty"`
	BodyBase64     *string             `json:"bodyBase64,omitempty"`
	Principal      *protocolPrincipal  `json:"principal"`
	Authentication string              `json:"authentication"`
	Public         bool                `json:"public"`
	PublicOrigin   string              `json:"publicOrigin"`
	Prefix         string              `json:"prefix"`
}

// protocolPrincipal is the request's user as a plugin sees it: an opaque
// per-plugin user pseudonym, never the identity provider's subject.
type protocolPrincipal struct {
	Kind          string `json:"kind"`
	UserID        string `json:"userId"`
	DisplayName   string `json:"displayName"`
	CredentialID  string `json:"credentialId"`
	ClientName    string `json:"clientName"`
	ClientVersion string `json:"clientVersion"`
	DeviceName    string `json:"deviceName"`
	DeviceID      string `json:"deviceId"`
}

// Authentication states a plugin is told.
const (
	protocolAuthenticated = "authenticated"
	protocolNoCredential  = "none"
	protocolInvalid       = "invalid"
	protocolUnavailable   = "unavailable"
)

// protocolResponse is a plugin's answer.
type protocolResponse struct {
	Status     int                 `json:"status"`
	Headers    map[string]string   `json:"headers"`
	Body       json.RawMessage     `json:"body"`
	BodyText   *string             `json:"bodyText"`
	BodyBase64 *string             `json:"bodyBase64"`
	Directives []protocolDirective `json:"directives"`
}

// protocolDirective asks Core to do what a plugin must not do itself.
type protocolDirective struct {
	Type string `json:"type"`
	// issue-credential: redeem a pairing code (via code) or an approved
	// QuickConnect pairing (via quick-connect), write the token at InsertAt,
	// the user's pseudonym at UserIDAt and the account's username at
	// UserNameAt.
	Via        string `json:"via,omitempty"`
	Value      string `json:"value,omitempty"`
	InsertAt   string `json:"insertAt,omitempty"`
	UserIDAt   string `json:"userIdAt,omitempty"`
	UserNameAt string `json:"userNameAt,omitempty"`
	// initiate-pairing: start a QuickConnect pairing.
	InsertCodeAt   string `json:"insertCodeAt,omitempty"`
	InsertSecretAt string `json:"insertSecretAt,omitempty"`
	// pairing-status: write whether the pairing polled with Secret is
	// approved at InsertAt.
	Secret string          `json:"secret,omitempty"`
	Client *protocolClient `json:"client,omitempty"`
	// redirect-resource and serve-resource: a Core resource (resource kinds
	// in internal/extensions/protocol.go), by scene ID, or by a Core-signed
	// session token and resource ID.
	Kind       string `json:"kind,omitempty"`
	ID         string `json:"id,omitempty"`
	Session    string `json:"session,omitempty"`
	ResourceID string `json:"resourceId,omitempty"`
	// redirect-resource: 302 (default), 303 or 307.
	RedirectStatus int `json:"redirectStatus,omitempty"`
	// What Core answers when the directive fails: FailureStatus (default
	// 401) and FailureBody (default empty).
	FailureStatus int             `json:"failureStatus,omitempty"`
	FailureBody   json.RawMessage `json:"failureBody,omitempty"`
}

type protocolClient struct {
	ClientName    string `json:"clientName"`
	ClientVersion string `json:"clientVersion"`
	DeviceName    string `json:"deviceName"`
	DeviceID      string `json:"deviceId"`
}

// protocolHosts lists the enabled protocol plugins.
func (handler *Handler) protocolHosts(ctx context.Context) ([]extensions.ProtocolHost, error) {
	if handler.extensions == nil {
		return nil, nil
	}
	if _, ok := handler.extensions.(ProtocolExtensionStore); !ok {
		return nil, nil
	}
	items, err := handler.extensions.List(ctx)
	if err != nil {
		return nil, err
	}
	return extensions.EnabledProtocolHosts(items), nil
}

// matchProtocolHost finds the protocol whose prefix starts path, and the
// path with the prefix removed ("/" for the bare prefix).
func matchProtocolHost(hosts []extensions.ProtocolHost, path string) (extensions.ProtocolHost, string, string, bool) {
	for _, host := range hosts {
		for _, prefix := range host.Protocol.Prefixes {
			if len(path) < len(prefix) || !strings.EqualFold(path[:len(prefix)], prefix) {
				continue
			}
			rest := path[len(prefix):]
			if rest == "" {
				return host, prefix, "/", true
			}
			if strings.HasPrefix(rest, "/") {
				return host, prefix, rest, true
			}
		}
	}
	return extensions.ProtocolHost{}, "", "", false
}

// listProtocolPrefixes answers the enabled protocols' prefixes, which the
// Web gateway forwards to Core unchanged.
func (handler *Handler) listProtocolPrefixes(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Cache-Control", "no-store")
	hosts, err := handler.protocolHosts(request.Context())
	if err != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "protocols_unavailable", "Protocols could not be listed.")
		return
	}
	type item struct {
		ExtensionID string   `json:"extensionId"`
		Prefixes    []string `json:"prefixes"`
	}
	items := []item{}
	for _, host := range hosts {
		items = append(items, item{ExtensionID: host.ExtensionID, Prefixes: append([]string{}, host.Protocol.Prefixes...)})
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

// serveProtocol answers every request no table route matches: a protocol
// prefix's request, or Go's plain 404.
func (handler *Handler) serveProtocol(response http.ResponseWriter, request *http.Request) {
	hosts, err := handler.protocolHosts(request.Context())
	if err != nil {
		writeProtocolEmpty(response, http.StatusServiceUnavailable)
		return
	}
	host, prefix, path, ok := matchProtocolHost(hosts, request.URL.Path)
	if !ok {
		http.NotFound(response, request)
		return
	}
	declaration := host.Protocol
	public := protocolRouteListed(declaration.PublicRoutes, request.Method, path, declaration.CaseInsensitivePaths)
	token := protocolCredentialToken(request, declaration.Credentials)
	authentication := protocolNoCredential
	var principal Principal
	var credential protocolPrincipal
	if token != "" {
		resolved, info, authErr := handler.authenticateProtocolToken(request, host.ExtensionID, token)
		switch {
		case authErr == nil:
			principal, credential, authentication = resolved, info, protocolAuthenticated
		case errors.Is(authErr, errDeviceCredentialsUnavailable):
			authentication = protocolUnavailable
		default:
			authentication = protocolInvalid
		}
	}
	source := handler.protocolSource(request)
	if authentication == protocolAuthenticated {
		if allowed, retry := handler.protocolHost.credentials.allow(principal.CredentialID, time.Now()); !allowed {
			writeRetryAfter(response, retry)
			writeProtocolEmpty(response, http.StatusTooManyRequests)
			return
		}
	} else if allowed, retry := handler.protocolHost.anonymous.allow(sourceBudgetKey(source), time.Now()); !allowed {
		writeRetryAfter(response, retry)
		writeProtocolEmpty(response, http.StatusTooManyRequests)
		return
	}
	if authentication == protocolAuthenticated && !public {
		if fast, parameters, ok := protocolFastPath(declaration, request.Method, path); ok {
			if handler.serveProtocolFastPath(response, request, host, principal, fast.Resource, parameters) {
				return
			}
		}
	}
	body, err := io.ReadAll(io.LimitReader(request.Body, maximumProtocolRequestBody+1))
	if err != nil {
		writeProtocolEmpty(response, http.StatusBadRequest)
		return
	}
	if len(body) > maximumProtocolRequestBody {
		writeProtocolEmpty(response, http.StatusRequestEntityTooLarge)
		return
	}
	query := protocolRequestQuery(request, declaration.Credentials)
	input := protocolRequest{Method: request.Method, Path: path, RawQuery: query.Encode(),
		Query: query, Headers: protocolRequestHeaders(request, declaration),
		Authentication: authentication, Public: public, PublicOrigin: handler.externalPlayback.origin, Prefix: prefix}
	if len(body) > 0 {
		if utf8.Valid(body) {
			text := string(body)
			input.BodyText = &text
		} else {
			encoded := base64.StdEncoding.EncodeToString(body)
			input.BodyBase64 = &encoded
		}
	}
	if authentication == protocolAuthenticated {
		input.Principal = &credential
	}
	payload, err := json.Marshal(input)
	if err != nil {
		writeProtocolEmpty(response, http.StatusInternalServerError)
		return
	}
	ctx := request.Context()
	if authentication == protocolAuthenticated {
		ctx = extensions.WithBrokerPrincipal(ctx, protocolBrokerPrincipal{principal: principal, extensionID: host.ExtensionID,
			remoteAddr: request.RemoteAddr})
	}
	store := handler.extensions.(ProtocolExtensionStore)
	result, err := store.InvokeProtocol(ctx, host.ExtensionID, payload)
	if err != nil || !result.OK {
		if errors.Is(err, extensions.ErrNotFound) {
			writeProtocolEmpty(response, http.StatusNotFound)
			return
		}
		slog.Warn("protocol plugin failed", "extension_id", host.ExtensionID, "error_class", protocolFailureClass(err))
		if errors.Is(err, extensions.ErrConflict) {
			writeRetryAfter(response, time.Second)
		}
		writeProtocolEmpty(response, http.StatusServiceUnavailable)
		return
	}
	var answer protocolResponse
	decoder := json.NewDecoder(bytes.NewReader(result.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&answer); err != nil || !validProtocolResponse(answer) {
		slog.Warn("protocol plugin answered an invalid response", "extension_id", host.ExtensionID)
		writeProtocolEmpty(response, http.StatusServiceUnavailable)
		return
	}
	if answer.Status == 0 {
		answer.Status = http.StatusOK
	}
	// Without a usable credential a plugin may only refuse a route it did
	// not declare public, and may carry out no directive but the pairing
	// ones a public route needs.
	if !public && authentication != protocolAuthenticated && answer.Status < http.StatusBadRequest {
		writeProtocolEmpty(response, http.StatusUnauthorized)
		return
	}
	call := protocolCall{handler: handler, request: request, response: response, host: host, principal: principal,
		authenticated: authentication == protocolAuthenticated, public: public, source: source}
	call.write(answer)
}

func protocolFailureClass(err error) string {
	switch {
	case err == nil:
		return "rejected"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, extensions.ErrConflict):
		return "busy"
	case errors.Is(err, extensions.ErrInvalid):
		return "invalid"
	default:
		return "failed"
	}
}

// protocolRouteListed reports whether "METHOD pattern" in routes matches.
// HEAD matches a listed GET route.
func protocolRouteListed(routes []string, method, path string, caseInsensitive bool) bool {
	for _, route := range routes {
		listedMethod, pattern, ok := extensions.ParseProtocolRoute(route)
		if !ok || (listedMethod != method && !(method == http.MethodHead && listedMethod == http.MethodGet)) {
			continue
		}
		if _, matched := extensions.MatchProtocolPattern(pattern, path, caseInsensitive); matched {
			return true
		}
	}
	return false
}

func protocolFastPath(declaration extensions.ProtocolDeclaration, method, path string) (extensions.ProtocolFastPath, map[string]string, bool) {
	for _, fast := range declaration.FastPaths {
		if fast.Method != method && !(method == http.MethodHead && fast.Method == http.MethodGet) {
			continue
		}
		if parameters, ok := extensions.MatchProtocolPattern(fast.Pattern, path, declaration.CaseInsensitivePaths); ok {
			return fast, parameters, true
		}
	}
	return extensions.ProtocolFastPath{}, nil, false
}

// protocolCredentialToken reads the client's token from the first accepted
// location that holds one: the declared headers, the scheme's Token="…" in
// Authorization or a declared alias header, then the query parameters.
func protocolCredentialToken(request *http.Request, credentials extensions.ProtocolCredentials) string {
	for _, header := range credentials.Headers {
		if value := strings.TrimSpace(request.Header.Get(header)); value != "" && len(value) <= 512 {
			return value
		}
	}
	if credentials.AuthorizationScheme != "" {
		for _, header := range append([]string{"Authorization"}, credentials.AuthorizationHeaders...) {
			if token := schemeToken(request.Header.Get(header), credentials.AuthorizationScheme); token != "" {
				return token
			}
		}
	}
	query := request.URL.Query()
	for _, parameter := range credentials.QueryParams {
		if value := strings.TrimSpace(query.Get(parameter)); value != "" && len(value) <= 512 {
			return value
		}
	}
	return ""
}

// schemeToken parses `<scheme> key="value", …` and returns Token's value.
// Keys compare case-insensitively; values may be quoted or bare.
func schemeToken(value, scheme string) string {
	value = strings.TrimSpace(value)
	if len(value) > 4096 || len(value) <= len(scheme) || !strings.EqualFold(value[:len(scheme)], scheme) ||
		(value[len(scheme)] != ' ' && value[len(scheme)] != '\t') {
		return ""
	}
	for key, parameter := range schemeParameters(value[len(scheme)+1:]) {
		if strings.EqualFold(key, "token") && len(parameter) <= 512 {
			return strings.TrimSpace(parameter)
		}
	}
	return ""
}

func schemeParameters(value string) map[string]string {
	parameters := map[string]string{}
	for len(value) > 0 {
		value = strings.TrimLeft(value, " \t,")
		equals := strings.IndexByte(value, '=')
		if equals <= 0 {
			break
		}
		key := strings.TrimSpace(value[:equals])
		value = strings.TrimLeft(value[equals+1:], " \t")
		var parameter string
		if strings.HasPrefix(value, `"`) {
			end := strings.IndexByte(value[1:], '"')
			if end < 0 {
				break
			}
			parameter, value = value[1:end+1], value[end+2:]
		} else {
			end := strings.IndexByte(value, ',')
			if end < 0 {
				end = len(value)
			}
			parameter, value = value[:end], value[end:]
		}
		if _, exists := parameters[key]; !exists {
			parameters[key] = parameter
		}
	}
	return parameters
}

// Core consumes credentials. Both query representations sent to a module
// must omit them, including repeated values and differently cased names.
func protocolRequestQuery(request *http.Request, credentials extensions.ProtocolCredentials) url.Values {
	query := request.URL.Query()
	for key := range query {
		if protocolCredentialField(key, credentials.QueryParams) {
			query.Del(key)
		}
	}
	return query
}

func protocolCredentialField(key string, fields []string) bool {
	for _, name := range fields {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

// protocolRequestHeaders passes only the declared request headers, by their
// lower-case names.
func protocolRequestHeaders(request *http.Request, declaration extensions.ProtocolDeclaration) map[string]string {
	headers := map[string]string{}
	for _, name := range declaration.RequestHeaders {
		if protocolCredentialField(name, declaration.Credentials.Headers) || protocolCredentialField(name, declaration.Credentials.AuthorizationHeaders) {
			continue
		}
		if value := request.Header.Get(name); value != "" {
			headers[strings.ToLower(name)] = value
		}
	}
	return headers
}

// protocolSource is the client's address: the gateway's word for it when
// the request came from a configured gateway peer, otherwise the peer.
func (handler *Handler) protocolSource(request *http.Request) string {
	if handler.protocolHost.gatewayPeers.Contains(request.RemoteAddr) {
		if value := strings.TrimSpace(request.Header.Get(DeviceSourceHeader)); value != "" {
			if address, err := netip.ParseAddr(value); err == nil {
				return address.Unmap().String()
			}
		}
	}
	host, _, err := net.SplitHostPort(request.RemoteAddr)
	if err != nil {
		return request.RemoteAddr
	}
	return host
}

// authenticateProtocolToken resolves a paired player's token, and what the
// plugin is told about it.
func (handler *Handler) authenticateProtocolToken(request *http.Request, extensionID, token string) (Principal, protocolPrincipal, error) {
	if handler.deviceCredentials == nil {
		return Principal{}, protocolPrincipal{}, errDeviceCredentialsUnavailable
	}
	result, err := handler.deviceCredentials.AuthenticateToken(request.Context(), token)
	var rejection *devicecredential.Rejection
	if errors.As(err, &rejection) {
		handler.noticeUnusableDeviceCredential(request, rejection)
		return Principal{}, protocolPrincipal{}, ErrUnauthenticated
	}
	if err != nil {
		slog.Error("verify protocol device token", "error_code", "device_credential_store_failed")
		return Principal{}, protocolPrincipal{}, errDeviceCredentialsUnavailable
	}
	principal := userDevicePrincipal(result)
	userID, err := handler.extensions.(ProtocolExtensionStore).ProtocolUserID(extensionID, principal.Issuer, principal.Subject)
	if err != nil {
		return Principal{}, protocolPrincipal{}, errDeviceCredentialsUnavailable
	}
	credential := result.Credential
	return principal, protocolPrincipal{Kind: "user-device", UserID: userID,
		DisplayName: handler.deviceCredentials.Username(credential.AccountID), CredentialID: credential.ID,
		ClientName: credential.ClientName, ClientVersion: credential.ClientVersion, DeviceName: credential.DeviceName,
		DeviceID: credential.DeviceID}, nil
}

func validProtocolResponse(answer protocolResponse) bool {
	bodies := 0
	if len(answer.Body) > 0 && string(answer.Body) != "null" {
		bodies++
	}
	if answer.BodyText != nil {
		bodies++
	}
	if answer.BodyBase64 != nil {
		bodies++
	}
	return bodies <= 1 && (answer.Status == 0 || (answer.Status >= 200 && answer.Status <= 599)) &&
		len(answer.Headers) <= 32 && len(answer.Directives) <= 4
}

// protocolCall carries out one plugin response.
type protocolCall struct {
	handler       *Handler
	request       *http.Request
	response      http.ResponseWriter
	host          extensions.ProtocolHost
	principal     Principal
	authenticated bool
	public        bool
	source        string
}

// errDirectiveRefused is a directive Core would not or could not carry out.
var errDirectiveRefused = errors.New("protocol directive refused")

func (call protocolCall) write(answer protocolResponse) {
	var body []byte
	var document any
	contentType := ""
	switch {
	case len(answer.Body) > 0 && string(answer.Body) != "null":
		if err := json.Unmarshal(answer.Body, &document); err != nil {
			writeProtocolEmpty(call.response, http.StatusServiceUnavailable)
			return
		}
		contentType = "application/json; charset=utf-8"
	case answer.BodyText != nil:
		body = []byte(*answer.BodyText)
	case answer.BodyBase64 != nil:
		decoded, err := base64.StdEncoding.DecodeString(*answer.BodyBase64)
		if err != nil {
			writeProtocolEmpty(call.response, http.StatusServiceUnavailable)
			return
		}
		body = decoded
	}
	for _, directive := range answer.Directives {
		var err error
		document, err = call.apply(directive, document)
		if errors.Is(err, errDirectiveHandled) {
			return
		}
		if err != nil {
			status := directive.FailureStatus
			if status < 400 || status > 599 {
				status = http.StatusUnauthorized
			}
			var throttled *deviceCredentialFailure
			if errors.As(err, &throttled) && throttled.status == http.StatusTooManyRequests {
				writeRetryAfter(call.response, throttled.retryAfter)
				status = http.StatusTooManyRequests
			}
			call.writeFailure(status, directive.FailureBody)
			return
		}
	}
	if document != nil {
		encoded, err := json.Marshal(document)
		if err != nil {
			writeProtocolEmpty(call.response, http.StatusServiceUnavailable)
			return
		}
		body = encoded
	}
	if len(body) > maximumProtocolResponseBody {
		writeProtocolEmpty(call.response, http.StatusServiceUnavailable)
		return
	}
	header := call.response.Header()
	for name, value := range answer.Headers {
		if !protocolResponseHeaderDeclared(call.host.Protocol, name) || strings.ContainsAny(value, "\r\n") {
			continue
		}
		header.Set(name, value)
	}
	if header.Get("Content-Type") == "" && contentType != "" {
		header.Set("Content-Type", contentType)
	}
	if location := header.Get("Location"); location != "" && !safeProtocolLocation(location) {
		header.Del("Location")
	}
	header.Set("Content-Length", strconv.Itoa(len(body)))
	call.response.WriteHeader(answer.Status)
	if call.request.Method != http.MethodHead && answer.Status != http.StatusNoContent && answer.Status != http.StatusNotModified {
		_, _ = call.response.Write(body)
	}
}

func (call protocolCall) writeFailure(status int, body json.RawMessage) {
	if len(body) == 0 || !json.Valid(body) || len(body) > 64<<10 {
		writeProtocolEmpty(call.response, status)
		return
	}
	call.response.Header().Set("Content-Type", "application/json; charset=utf-8")
	call.response.Header().Set("Content-Length", strconv.Itoa(len(body)))
	call.response.WriteHeader(status)
	if call.request.Method != http.MethodHead {
		_, _ = call.response.Write(body)
	}
}

// safeProtocolLocation allows only same-origin relative redirects.
func safeProtocolLocation(location string) bool {
	return strings.HasPrefix(location, "/") && !strings.HasPrefix(location, "//") && !strings.ContainsAny(location, "\\\r\n")
}

func protocolResponseHeaderDeclared(declaration extensions.ProtocolDeclaration, name string) bool {
	for _, declared := range declaration.ResponseHeaders {
		if strings.EqualFold(declared, name) {
			return extensions.ProtocolResponseHeaderAllowed(name)
		}
	}
	return false
}

// errDirectiveHandled reports a directive that wrote the whole response.
var errDirectiveHandled = errors.New("protocol directive answered the request")

func (call protocolCall) apply(directive protocolDirective, document any) (any, error) {
	handler, request := call.handler, call.request
	client := devicecredential.Client{}
	if directive.Client != nil {
		client = devicecredential.Client{ClientName: directive.Client.ClientName, ClientVersion: directive.Client.ClientVersion,
			DeviceName: directive.Client.DeviceName, DeviceID: directive.Client.DeviceID}
	}
	switch directive.Type {
	case "issue-credential":
		if !call.public || directive.InsertAt == "" || directive.Value == "" ||
			(directive.Via != RedeemPairingCodeVia && directive.Via != RedeemQuickConnectVia) {
			return document, errDirectiveRefused
		}
		issued, err := handler.redeemDevicePairing(request, directive.Via, directive.Value, call.source, client)
		if err != nil {
			return document, err
		}
		if document, err = setJSONPointer(document, directive.InsertAt, issued.Token); err != nil {
			return document, err
		}
		if directive.UserIDAt != "" {
			userID, err := handler.extensions.(ProtocolExtensionStore).ProtocolUserID(call.host.ExtensionID,
				issued.Owner.Issuer, issued.Owner.Subject)
			if err != nil {
				return document, err
			}
			if document, err = setJSONPointer(document, directive.UserIDAt, userID); err != nil {
				return document, err
			}
		}
		if directive.UserNameAt != "" {
			return setJSONPointer(document, directive.UserNameAt, handler.deviceCredentials.Username(issued.Owner.AccountID))
		}
		return document, nil
	case "initiate-pairing":
		if !call.public || directive.InsertCodeAt == "" || directive.InsertSecretAt == "" {
			return document, errDirectiveRefused
		}
		started, err := handler.initiateQuickConnect(request, call.source, client)
		if err != nil {
			return document, err
		}
		handler.recordAuthorizationAuditTarget(request, Principal{}, "device_pairing.initiate", "succeeded",
			fmt.Sprintf("pairing=%s extension=%s", started.PairingID, call.host.ExtensionID))
		if document, err = setJSONPointer(document, directive.InsertCodeAt, started.Code); err != nil {
			return document, err
		}
		return setJSONPointer(document, directive.InsertSecretAt, started.Secret)
	case "pairing-status":
		if !call.public || directive.InsertAt == "" || directive.Secret == "" {
			return document, errDirectiveRefused
		}
		approved, err := handler.quickConnectStatus(request, directive.Secret)
		if err != nil {
			return document, err
		}
		return setJSONPointer(document, directive.InsertAt, approved)
	case "revoke-credential":
		if !call.authenticated {
			return document, errDirectiveRefused
		}
		return document, handler.revokeCallingDeviceCredential(request, call.principal)
	case "redirect-resource":
		if !call.authenticated {
			return document, errDirectiveRefused
		}
		status := directive.RedirectStatus
		if status == 0 {
			status = http.StatusFound
		}
		if status != http.StatusFound && status != http.StatusSeeOther && status != http.StatusTemporaryRedirect {
			return document, errDirectiveRefused
		}
		location, err := handler.protocolResourceGrant(request, call.host, call.principal, directive)
		if err != nil {
			return document, err
		}
		call.response.Header().Set("Location", location)
		call.response.Header().Set("Cache-Control", "private, no-store")
		call.response.Header().Set("Content-Length", "0")
		call.response.WriteHeader(status)
		return document, errDirectiveHandled
	case "serve-resource":
		if !call.authenticated {
			return document, errDirectiveRefused
		}
		if handler.serveProtocolResource(call.response, request, call.host, call.principal, directive.Kind,
			protocolResourceTarget{SceneID: directive.ID, Session: directive.Session, ResourceID: directive.ResourceID}, true) {
			return document, errDirectiveHandled
		}
		return document, errDirectiveRefused
	}
	return document, errDirectiveRefused
}

// setJSONPointer writes value at an RFC 6901 pointer into a JSON document,
// creating objects on the way. "" or "/" replaces nothing: it is refused.
func setJSONPointer(document any, pointer string, value any) (any, error) {
	if !strings.HasPrefix(pointer, "/") || len(pointer) > 256 {
		return document, errDirectiveRefused
	}
	if document == nil {
		document = map[string]any{}
	}
	parts := strings.Split(pointer[1:], "/")
	current := document
	for index, raw := range parts {
		key := strings.ReplaceAll(strings.ReplaceAll(raw, "~1", "/"), "~0", "~")
		object, ok := current.(map[string]any)
		if !ok {
			return document, errDirectiveRefused
		}
		if index == len(parts)-1 {
			object[key] = value
			return document, nil
		}
		next, exists := object[key]
		if !exists || next == nil {
			next = map[string]any{}
			object[key] = next
		}
		current = next
	}
	return document, nil
}

// writeProtocolEmpty answers status with an empty JSON object for errors
// (the protocols' clients parse JSON) and no body otherwise.
func writeProtocolEmpty(response http.ResponseWriter, status int) {
	response.Header().Del("Content-Range")
	if status >= http.StatusBadRequest {
		response.Header().Set("Content-Type", "application/json; charset=utf-8")
		response.Header().Set("Content-Length", "2")
		response.WriteHeader(status)
		_, _ = response.Write([]byte("{}"))
		return
	}
	response.WriteHeader(status)
}
