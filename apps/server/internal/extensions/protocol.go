package extensions

import (
	"errors"
	"net/http"
	"regexp"
	"strings"
)

// Protocol plugins (Jellyfin plan, "Protocol host (Core, generic)"). A plugin
// with protocol:serve answers a client protocol under the path prefixes its
// manifest declares. Core owns everything around it: the prefixes reach Core
// unchanged through the Web gateway, Core resolves the client's credential
// to the paired user's device principal, serves declared fast paths (images
// and media) itself, invokes the plugin with a protocol request for every
// other route, runs the plugin's batched broker calls as that principal
// under the user's effective client policy, and carries out the directives
// the plugin answers with. Nothing here knows any particular protocol.

// Resource kinds Core serves for a fast path or a serve-resource directive.
const (
	// ProtocolResourceImage is a scene's artwork, by {itemId}.
	ProtocolResourceImage = "image"
	// ProtocolResourceOriginal streams a scene's direct-play file, by {itemId}.
	ProtocolResourceOriginal = "original"
	// ProtocolResourceDownload downloads a scene's original file, by
	// {itemId}; only when the user's policy allows downloads.
	ProtocolResourceDownload = "download"
	// ProtocolResourceHLSMaster is a playback session's master manifest, by
	// a Core-signed {session}.
	ProtocolResourceHLSMaster = "hls-master"
	// ProtocolResourceHLSResource is one resource (playlist or segment) of a
	// playback session, by a Core-signed {session} and {resourceId}.
	ProtocolResourceHLSResource = "hls-resource"
)

// protocolResourceParameters are the pattern parameters each resource kind
// reads; optional ones may be absent from a pattern.
var protocolResourceParameters = map[string]struct{ required, optional []string }{
	ProtocolResourceImage:       {required: []string{"itemId"}, optional: []string{"imageType", "index"}},
	ProtocolResourceOriginal:    {required: []string{"itemId"}},
	ProtocolResourceDownload:    {required: []string{"itemId"}},
	ProtocolResourceHLSMaster:   {required: []string{"session"}},
	ProtocolResourceHLSResource: {required: []string{"session", "resourceId"}},
}

// ProtocolResourceKindKnown reports whether Core serves resource kind.
func ProtocolResourceKindKnown(kind string) bool {
	_, known := protocolResourceParameters[kind]
	return known
}

// ProtocolDeclaration is a protocol plugin's manifest block.
type ProtocolDeclaration struct {
	Prefixes             []string            `json:"prefixes"`
	CaseInsensitivePaths bool                `json:"caseInsensitivePaths,omitempty"`
	Credentials          ProtocolCredentials `json:"credentials"`
	PublicRoutes         []string            `json:"publicRoutes,omitempty"`
	RequestHeaders       []string            `json:"requestHeaders,omitempty"`
	ResponseHeaders      []string            `json:"responseHeaders,omitempty"`
	FastPaths            []ProtocolFastPath  `json:"fastPaths,omitempty"`
}

// ProtocolCredentials lists where a client may present its token: request
// headers, an Authorization (or alias header) scheme whose Token="…"
// parameter carries it, and query parameters.
type ProtocolCredentials struct {
	Headers             []string `json:"headers,omitempty"`
	AuthorizationScheme string   `json:"authorizationScheme,omitempty"`
	// AuthorizationHeaders are further headers read with the scheme, as
	// Authorization is.
	AuthorizationHeaders []string `json:"authorizationHeaders,omitempty"`
	QueryParams          []string `json:"queryParams,omitempty"`
}

// ProtocolFastPath is a route Core serves itself, without the plugin.
type ProtocolFastPath struct {
	Method   string `json:"method"`
	Pattern  string `json:"pattern"`
	Resource string `json:"resource"`
}

var (
	protocolPrefixPattern  = regexp.MustCompile(`^/[a-z][a-z0-9-]{1,31}$`)
	protocolHeaderPattern  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9-]{0,63}$`)
	protocolQueryPattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	protocolSchemePattern  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,31}$`)
	protocolLiteralPattern = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)
	protocolParamPattern   = regexp.MustCompile(`^\{([a-z][A-Za-z0-9]{0,31})\}$`)
)

// reservedProtocolPrefixes are Core's and the Web application's own top-level
// paths, which no protocol may claim. The gateway also refuses a prefix that
// shadows one of its own routes.
var reservedProtocolPrefixes = map[string]struct{}{
	"/api": {}, "/graphql": {}, "/auth": {}, "/assets": {}, "/extensions": {}, "/health": {}, "/healthz": {},
	"/ready": {}, "/readyz": {}, "/metrics": {}, "/static": {}, "/callback": {}, "/login": {}, "/logout": {},
	"/admin": {}, "/settings": {}, "/plugins": {}, "/webxr": {}, "/webxr-input-profiles": {}, "/stash": {},
	"/deovr": {}, "/hub": {}, "/scene": {}, "/scenes": {}, "/performer": {}, "/performers": {}, "/studio": {},
	"/studios": {}, "/tags": {}, "/categories": {}, "/collection": {}, "/favorites": {}, "/galleries": {},
	"/images": {}, "/playlist": {}, "/playlists": {}, "/releases": {}, "/search": {}, "/sfw": {},
	"/jellyfin-login": {}, "/well-known": {}, "/oauth": {}, "/oidc": {}, "/sw": {}, "/manifest": {},
}

// protocolResponseHeaders are the only response headers a plugin may set;
// a manifest names the subset it uses. Core sets its own security headers.
var protocolResponseHeaders = map[string]struct{}{
	"Content-Type": {}, "Cache-Control": {}, "ETag": {}, "Location": {}, "Last-Modified": {},
	"Content-Disposition": {}, "Content-Language": {}, "Retry-After": {}, "Vary": {}, "Accept-Ranges": {},
	"Expires": {}, "Www-Authenticate": {},
}

// ProtocolResponseHeaderAllowed reports whether a plugin may set header.
func ProtocolResponseHeaderAllowed(header string) bool {
	for allowed := range protocolResponseHeaders {
		if strings.EqualFold(allowed, header) {
			return true
		}
	}
	return false
}

// protocolForbiddenRequestHeaders never reach a plugin, whatever it declares.
var protocolForbiddenRequestHeaders = map[string]struct{}{
	"Cookie": {}, "Authorization": {}, "Proxy-Authorization": {}, "Velvet-Acting-Account": {},
	"Velvet-Device-Credential": {}, "Forwarded": {}, "X-Forwarded-For": {}, "X-Real-Ip": {},
}

// protocolMethods are the methods a protocol route may name.
var protocolMethods = map[string]struct{}{
	http.MethodGet: {}, http.MethodHead: {}, http.MethodPost: {}, http.MethodPut: {}, http.MethodDelete: {},
	http.MethodPatch: {}, http.MethodOptions: {},
}

var errProtocolDeclaration = errors.New("extension protocol declaration is invalid")

// validateProtocol checks a manifest's protocol block at install. A plugin
// declares protocol:serve exactly when it declares a protocol, and only a
// protocol plugin may require the protocol brokers.
func validateProtocol(manifest Manifest) error {
	serves := permissionsSubset([]Permission{PermissionProtocolServe}, manifest.Permissions)
	for _, broker := range manifest.RequiredBrokers {
		if _, protocolOnly := protocolBrokers[broker]; protocolOnly && manifest.Protocol == nil {
			return errProtocolDeclaration
		}
	}
	if manifest.Protocol == nil {
		if serves {
			return errProtocolDeclaration
		}
		return nil
	}
	declaration := manifest.Protocol
	if !serves || len(declaration.Prefixes) < 1 || len(declaration.Prefixes) > 4 {
		return errProtocolDeclaration
	}
	seen := map[string]struct{}{}
	for _, prefix := range declaration.Prefixes {
		if !protocolPrefixPattern.MatchString(prefix) {
			return errProtocolDeclaration
		}
		if _, reserved := reservedProtocolPrefixes[prefix]; reserved {
			return errProtocolDeclaration
		}
		if _, duplicate := seen[prefix]; duplicate {
			return errProtocolDeclaration
		}
		seen[prefix] = struct{}{}
	}
	credentials := declaration.Credentials
	if len(credentials.Headers) > 8 || len(credentials.QueryParams) > 8 || len(credentials.AuthorizationHeaders) > 4 ||
		(credentials.AuthorizationScheme != "" && !protocolSchemePattern.MatchString(credentials.AuthorizationScheme)) ||
		(credentials.AuthorizationScheme == "" && len(credentials.AuthorizationHeaders) > 0) {
		return errProtocolDeclaration
	}
	for _, header := range append(append([]string{}, credentials.Headers...), credentials.AuthorizationHeaders...) {
		if !protocolHeaderPattern.MatchString(header) {
			return errProtocolDeclaration
		}
		if _, forbidden := protocolForbiddenRequestHeaders[http.CanonicalHeaderKey(header)]; forbidden {
			return errProtocolDeclaration
		}
	}
	for _, parameter := range credentials.QueryParams {
		if !protocolQueryPattern.MatchString(parameter) {
			return errProtocolDeclaration
		}
	}
	if !validProtocolHeaderList(declaration.RequestHeaders, 32, func(header string) bool {
		_, forbidden := protocolForbiddenRequestHeaders[header]
		return !forbidden
	}) || !validProtocolHeaderList(declaration.ResponseHeaders, 16, ProtocolResponseHeaderAllowed) {
		return errProtocolDeclaration
	}
	if len(declaration.PublicRoutes) > 64 || len(declaration.FastPaths) > 32 {
		return errProtocolDeclaration
	}
	public := map[string]struct{}{}
	for _, route := range declaration.PublicRoutes {
		method, pattern, ok := ParseProtocolRoute(route)
		if !ok {
			return errProtocolDeclaration
		}
		key := method + " " + normalizedProtocolPattern(pattern, declaration.CaseInsensitivePaths)
		if _, duplicate := public[key]; duplicate {
			return errProtocolDeclaration
		}
		public[key] = struct{}{}
	}
	fast := map[string]struct{}{}
	for _, path := range declaration.FastPaths {
		parameters, ok := protocolPatternParameters(path.Pattern)
		resource, known := protocolResourceParameters[path.Resource]
		if _, method := protocolMethods[path.Method]; !ok || !known || !method ||
			(path.Method != http.MethodGet && path.Method != http.MethodHead) {
			return errProtocolDeclaration
		}
		for _, name := range resource.required {
			if _, present := parameters[name]; !present {
				return errProtocolDeclaration
			}
			delete(parameters, name)
		}
		for _, name := range resource.optional {
			delete(parameters, name)
		}
		if len(parameters) != 0 {
			return errProtocolDeclaration
		}
		key := path.Method + " " + normalizedProtocolPattern(path.Pattern, declaration.CaseInsensitivePaths)
		if _, isPublic := public[key]; isPublic {
			return errProtocolDeclaration
		}
		if _, duplicate := fast[key]; duplicate {
			return errProtocolDeclaration
		}
		fast[key] = struct{}{}
	}
	return nil
}

func validProtocolHeaderList(values []string, maximum int, allowed func(string) bool) bool {
	if len(values) > maximum {
		return false
	}
	seen := map[string]struct{}{}
	for _, value := range values {
		canonical := http.CanonicalHeaderKey(value)
		if !protocolHeaderPattern.MatchString(value) || !allowed(canonical) {
			return false
		}
		if _, duplicate := seen[canonical]; duplicate {
			return false
		}
		seen[canonical] = struct{}{}
	}
	return true
}

// ParseProtocolRoute splits "METHOD /pattern" and checks both parts.
func ParseProtocolRoute(route string) (method, pattern string, ok bool) {
	method, pattern, found := strings.Cut(route, " ")
	if !found || len(route) > 240 {
		return "", "", false
	}
	if _, known := protocolMethods[method]; !known {
		return "", "", false
	}
	if _, valid := protocolPatternParameters(pattern); !valid {
		return "", "", false
	}
	return method, pattern, true
}

// protocolPatternParameters checks a route pattern: "/" alone, or segments
// that are each a literal or one {parameter}, and returns its parameters.
func protocolPatternParameters(pattern string) (map[string]struct{}, bool) {
	parameters := map[string]struct{}{}
	if pattern == "/" {
		return parameters, true
	}
	if !strings.HasPrefix(pattern, "/") || strings.HasSuffix(pattern, "/") || len(pattern) > 200 {
		return nil, false
	}
	segments := strings.Split(pattern[1:], "/")
	if len(segments) > 12 {
		return nil, false
	}
	for _, segment := range segments {
		if match := protocolParamPattern.FindStringSubmatch(segment); match != nil {
			if _, duplicate := parameters[match[1]]; duplicate {
				return nil, false
			}
			parameters[match[1]] = struct{}{}
			continue
		}
		if !protocolLiteralPattern.MatchString(segment) {
			return nil, false
		}
	}
	return parameters, true
}

func normalizedProtocolPattern(pattern string, caseInsensitive bool) string {
	if !caseInsensitive {
		return pattern
	}
	segments := strings.Split(pattern, "/")
	for index, segment := range segments {
		if !protocolParamPattern.MatchString(segment) {
			segments[index] = strings.ToLower(segment)
		}
	}
	return strings.Join(segments, "/")
}

// MatchProtocolPattern matches a request path (prefix removed) against a
// declared pattern and returns its parameters. Literal segments compare
// case-insensitively when the protocol says so; parameters never match an
// empty segment.
func MatchProtocolPattern(pattern, path string, caseInsensitive bool) (map[string]string, bool) {
	if pattern == "/" {
		return map[string]string{}, path == "/" || path == ""
	}
	if !strings.HasPrefix(path, "/") {
		return nil, false
	}
	wanted := strings.Split(pattern[1:], "/")
	got := strings.Split(strings.TrimSuffix(path[1:], "/"), "/")
	if len(wanted) != len(got) {
		return nil, false
	}
	parameters := map[string]string{}
	for index, segment := range wanted {
		if match := protocolParamPattern.FindStringSubmatch(segment); match != nil {
			if got[index] == "" {
				return nil, false
			}
			parameters[match[1]] = got[index]
			continue
		}
		if segment != got[index] && !(caseInsensitive && strings.EqualFold(segment, got[index])) {
			return nil, false
		}
	}
	return parameters, true
}

// ProtocolHost is one enabled protocol plugin as the protocol ingress sees it.
type ProtocolHost struct {
	ExtensionID string
	Digest      string
	Protocol    ProtocolDeclaration
}

// ProtocolPrefixesOverlap reports whether two prefix sets share a prefix.
// Prefixes are lower-case by validation, and a request path matches a
// prefix case-insensitively, so equal prefixes are the only overlap.
func ProtocolPrefixesOverlap(left, right []string) bool {
	for _, a := range left {
		for _, b := range right {
			if strings.EqualFold(a, b) {
				return true
			}
		}
	}
	return false
}

// protocolConflict reports whether enabling items[index] would give a prefix
// to two enabled protocols. The first enabled one keeps it.
func protocolConflict(items []Installation, index int) bool {
	candidate := items[index].Manifest.Protocol
	if candidate == nil {
		return false
	}
	for other, item := range items {
		if other != index && item.State == StateEnabled && item.Manifest.Protocol != nil &&
			ProtocolPrefixesOverlap(candidate.Prefixes, item.Manifest.Protocol.Prefixes) {
			return true
		}
	}
	return false
}

// EnabledProtocolHosts lists the enabled protocol plugins that hold
// protocol:serve, in the registry's order.
func EnabledProtocolHosts(items []Installation) []ProtocolHost {
	hosts := []ProtocolHost{}
	for _, item := range items {
		if item.State != StateEnabled || item.Manifest.Protocol == nil || clientOriginAllowed(item.Manifest, item.Origin) != nil ||
			!permissionsSubset([]Permission{PermissionProtocolServe}, item.GrantedPermissions) {
			continue
		}
		hosts = append(hosts, ProtocolHost{ExtensionID: item.Manifest.ID, Digest: item.Digest, Protocol: *item.Manifest.Protocol})
	}
	return hosts
}

// ProtocolUserID is the opaque, per-extension user pseudonym a protocol
// request names its user by: stable for one user and one plugin, unrelated
// across plugins, and never the identity provider's subject.
func (registry *Registry) ProtocolUserID(id, issuer, subject string) (string, error) {
	actor, err := registry.extensionActor(id, ActorSubject(true, issuer, subject), "user")
	if err != nil {
		return "", err
	}
	return actor.ID, nil
}
